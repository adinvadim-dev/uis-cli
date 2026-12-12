package portal

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

const appOrigin = "https://app.uiscom.ru"
const goOrigin = "https://uis-prod-msk-comagic-api.uiscom.ru"
const userAgent = "Mozilla/5.0"
const ssoOrigin = "https://sso.uiscom.ru"

// cabinetCheckURL answers a visitor with an SSO session by issuing the domain
// `auth` cookie that holds the cabinet JWT. go.uiscom.ru itself never issues it.
const cabinetCheckURL = "https://uis-prod-msk-uc-sso-api.uiscom.ru/sso/check"

// loginSteps bounds one redirect chain. The denied-silent-auth path below takes 7 steps.
const loginSteps = 12

// Since 2026-11-25 sso.uiscom.ru/oauth2/authorize no longer forwards a visitor
// without an SSO session to the login form: it answers the client callback with
// error=access_denied and the callback returns 401. The login then opens the
// form itself, once, so a paid captcha never loops.
func ssoLoginURL(origin string) string {
	return "https://sso.uiscom.ru/login?continue=" + url.QueryEscape(origin+"/")
}

func ssoCallbackError(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && strings.HasSuffix(u.Path, "/sso/callback") && u.Query().Has("error")
}

// NormalizeLogin matches login labels case-insensitively; passwords are untouched.
func NormalizeLogin(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// OTPSource returns the one-time code UIS sent after since through channel
// (for example "email").
type OTPSource func(ctx context.Context, since time.Time, channel string) (string, error)

// LoginAndPromote binds credentials to a successful read, not an independently
// reported provider identity. No write verification callback is installed.
func LoginAndPromote(ctx context.Context, dir, expected, customer, login, password string, timeout time.Duration, captchaKey func() (string, error), otp OTPSource) error {
	if NormalizeLogin(expected) == "" || NormalizeLogin(login) != NormalizeLogin(expected) {
		return &Error{Code: 3, Stage: "credential_binding"}
	}
	// There is no observed endpoint to verify a customer ID.
	if customer != "" {
		return &Error{Code: 7, Stage: "customer_probe_unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	l := newLoginFlow(timeout)
	l.key, l.otp = captchaKey, otp
	b, _, err := l.request(ctx, "POST", "https://www.uiscom.ru/api/", url.Values{"method": {"login"}, "params[email]": {login}, "params[password]": {password}, "params[token]": {"0token"}})
	if err != nil {
		return err
	}
	var legacy struct {
		Success  bool   `json:"success"`
		Redirect string `json:"redirect_url"`
	}
	if json.Unmarshal(b, &legacy) != nil || !legacy.Success {
		return &Error{Code: 3, Stage: "legacy_login"}
	}
	next := legacy.Redirect
	if next == "" {
		next = appOrigin
	}
	return l.promote(ctx, dir, next, NormalizeLogin(expected), login, password, timeout)
}

// RenewAndPromote replaces an expired session using only the stored SSO session:
// no credentials, captcha or one-time code. Code 3 means UIS no longer accepts it.
func RenewAndPromote(ctx context.Context, dir, expected string, timeout time.Duration) error {
	old, err := LoadSession(dir)
	if err != nil || old.SSOToken == "" {
		return &Error{Code: 3, Stage: "sso_session_missing"}
	}
	if NormalizeLogin(expected) == "" || NormalizeLogin(old.Login) != NormalizeLogin(expected) {
		return &Error{Code: 3, Stage: "principal_mismatch"}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	l := newLoginFlow(timeout)
	sso, _ := url.Parse(ssoOrigin + "/")
	l.http.Jar.SetCookies(sso, []*http.Cookie{{Name: "access_token", Value: old.SSOToken, Path: "/", Secure: true}})
	return l.promote(ctx, dir, appOrigin+"/", NormalizeLogin(expected), "", "", timeout)
}

// ForgetSSO drops a rejected SSO session and keeps the other tokens, so later
// reads do not repeat a renewal UIS already refused.
func ForgetSSO(dir, rejected string) error {
	s, err := LoadSession(dir)
	if err != nil || s.SSOToken != rejected {
		return err
	}
	s.SSOToken = ""
	return writeSession(dir, s)
}

// promote collects every surface token from a jar that holds, or is about to
// obtain, an SSO session. An empty password forbids the login form.
func (l *loginFlow) promote(ctx context.Context, dir, next, expected, login, password string, timeout time.Duration) error {
	app, err := l.follow(ctx, next, appOrigin, login, password, password != "")
	if err != nil {
		return err
	}
	goToken, err := l.follow(ctx, goOrigin+"/billing/service", goOrigin, "", "", false)
	if err != nil {
		return err
	}
	s := Session{AppToken: app, GoToken: goToken, CabinetToken: l.cabinetJWT(ctx), SSOToken: l.token(ssoOrigin)}
	if principal := tokenLogin(s.SSOToken); principal != "" && principal != expected {
		return &Error{Code: 3, Stage: "principal_mismatch"}
	}
	return Promote(dir, s, expected, func(s Session) (string, error) {
		c := New(s, timeout)
		v, err := c.Read(ctx, "tech-support-web-type", nil)
		if err != nil {
			return "", err
		}
		if _, err = Rows(v); err != nil {
			return "", err
		}
		return expected, nil
	})
}

// tokenLogin reads the login claim; an opaque token yields "".
func tokenLogin(token string) string {
	var claims struct {
		Login string `json:"login"`
		Subd  struct {
			Login string `json:"login"`
		} `json:"subd"`
	}
	decodeClaims(token, &claims)
	if claims.Subd.Login != "" {
		return NormalizeLogin(claims.Subd.Login)
	}
	return NormalizeLogin(claims.Login)
}

// TokenExpiry reads the exp claim without verifying the signature.
func TokenExpiry(token string) time.Time {
	var claims struct {
		Exp int64 `json:"exp"`
	}
	decodeClaims(token, &claims)
	if claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0).UTC()
}

func decodeClaims(token string, out interface{}) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return
	}
	if b, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
		_ = json.Unmarshal(b, out)
	}
}

type loginFlow struct {
	http *http.Client
	key  func() (string, error)
	otp  OTPSource
	// submittedAt is when the password form was sent: an older code is stale.
	submittedAt time.Time
}

func newLoginFlow(timeout time.Duration) *loginFlow {
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	return &loginFlow{http: &http.Client{Jar: jar, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func trusted(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch u.Host {
	case "www.uiscom.ru", "app.uiscom.ru", "sso.uiscom.ru", "go.uiscom.ru", "uis-prod-msk-comagic-api.uiscom.ru", "uis-prod-msk-uc-sso-api.uiscom.ru":
		return true
	}
	return false
}
func (l *loginFlow) request(ctx context.Context, method, raw string, form url.Values) ([]byte, string, error) {
	if !trusted(raw) {
		return nil, "", &Error{Code: 7, Stage: "untrusted_redirect"}
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r, e := http.NewRequestWithContext(ctx, method, raw, body)
	if e != nil {
		return nil, "", &Error{Code: 7, Stage: "login_url"}
	}
	r.Header.Set("User-Agent", userAgent)
	r.Header.Set("Referer", raw)
	if raw == "https://www.uiscom.ru/api/" {
		r.Header.Set("Referer", "https://www.uiscom.ru/user/#login")
	}
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	resp, e := l.http.Do(r)
	if e != nil {
		return nil, "", &Error{Code: 6, Stage: "login_transport"}
	}
	defer resp.Body.Close()
	b, e := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if e != nil || len(b) > 2<<20 {
		return nil, "", &Error{Code: 7, Stage: "login_response"}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc, e := resp.Location()
		if e != nil {
			return nil, "", &Error{Code: 7, Stage: "login_redirect"}
		}
		return b, loc.String(), nil
	}
	if resp.StatusCode != 200 {
		if e := ssoPageError(raw, b); e != nil {
			return nil, "", e
		}
		code := 6
		switch resp.StatusCode {
		case 401:
			code = 3
		case 403:
			code = 4
		case 429:
			code = 8
		}
		return nil, "", &Error{Code: code, Stage: "login_http"}
	}
	return b, "", nil
}

var appData = regexp.MustCompile(`(?:window\.)?APP_DATA\s*=\s*`)

type ssoData struct {
	Page    string `json:"page"`
	Project string `json:"project"`
	Code    struct {
		Channel string `json:"channel"`
	} `json:"code"`
	Error struct {
		Type        string `json:"type"`
		RefreshTime int    `json:"refresh_time"`
	} `json:"error_data"`
	Form struct {
		CSRF       string      `json:"csrf"`
		Identity   string      `json:"identity_provider"`
		NotTrusted interface{} `json:"not_trusted_device"`
	} `json:"form_data"`
	Captcha struct {
		Type    string `json:"type"`
		SiteKey string `json:"site_key"`
	} `json:"captcha"`
}

func parseSSOPage(b []byte) (ssoData, bool) {
	var d ssoData
	m := appData.FindIndex(b)
	if m == nil {
		return d, false
	}
	return d, json.NewDecoder(strings.NewReader(string(b[m[1]:]))).Decode(&d) == nil
}

// ssoPageError names the refusal an SSO form reports. Only known types become a
// stage; provider text never does.
func ssoPageError(raw string, b []byte) error {
	u, e := url.Parse(raw)
	if e != nil || u.Host != "sso.uiscom.ru" {
		return nil
	}
	d, _ := parseSSOPage(b)
	code := 3
	switch d.Error.Type {
	case "too_many_attempts", "ip_block":
		code = 8
	case "invalid_code", "expired_code", "login":
	default:
		return nil
	}
	out := &Error{Code: code, Stage: "sso_" + d.Error.Type}
	if d.Error.RefreshTime > 0 {
		out.RetryAt = time.Now().UTC().Add(time.Duration(d.Error.RefreshTime) * time.Second)
	}
	return out
}

// submitCode answers the one-time-code page once. UIS limits attempts, so a
// refused code is an error, never a retry.
func (l *loginFlow) submitCode(ctx context.Context, page string, d ssoData) (string, error) {
	if l.otp == nil || l.submittedAt.IsZero() {
		return "", &Error{Code: 3, Stage: "sso_otp_required"}
	}
	if d.Form.CSRF == "" {
		return "", &Error{Code: 7, Stage: "sso_schema"}
	}
	code, e := l.otp(ctx, l.submittedAt, d.Code.Channel)
	if e != nil {
		return "", &Error{Code: 3, Stage: "sso_otp_unavailable"}
	}
	b, loc, e := l.request(ctx, "POST", page, url.Values{"action": {"verify_code"}, "csrf": {d.Form.CSRF}, "code": {code}})
	if e != nil {
		return "", e
	}
	if loc == "" {
		if e = ssoPageError(page, b); e != nil {
			return "", e
		}
		return "", &Error{Code: 3, Stage: "sso_otp_rejected"}
	}
	return loc, nil
}

func (l *loginFlow) follow(ctx context.Context, next, origin, login, password string, allowCaptcha bool) (string, error) {
	openedForm, codeSent := false, false
	for i := 0; i < loginSteps; i++ {
		current := next
		b, loc, e := l.request(ctx, "GET", current, nil)
		if e != nil {
			if allowCaptcha && !openedForm && ssoCallbackError(current) {
				openedForm = true
				next = ssoLoginURL(origin)
				continue
			}
			if password == "" && ssoCallbackError(current) {
				return "", &Error{Code: 3, Stage: "sso_session_rejected"}
			}
			return "", e
		}
		if token := l.token(origin); token != "" {
			return token, nil
		}
		if loc != "" {
			next = loc
			continue
		}
		u, _ := url.Parse(current)
		if u.Host != "sso.uiscom.ru" || appData.FindIndex(b) == nil {
			break
		}
		d, valid := parseSSOPage(b)
		if valid && d.Page == "login_code" && !codeSent {
			codeSent = true
			if next, e = l.submitCode(ctx, current, d); e != nil {
				return "", e
			}
			continue
		}
		if !allowCaptcha {
			break
		}
		openedForm = true
		if !valid || d.Form.CSRF == "" || d.Captcha.Type != "yandex" || d.Captcha.SiteKey == "" {
			return "", &Error{Code: 7, Stage: "sso_schema"}
		}
		nt := "false"
		switch v := d.Form.NotTrusted.(type) {
		case bool:
			if v {
				nt = "true"
			}
		case string:
			nt = v
		case nil:
		default:
			return "", &Error{Code: 7, Stage: "sso_schema"}
		}
		key, e := l.key()
		if e != nil {
			return "", e
		}
		// The solver sees public metadata only: strip query, fragment and user info.
		publicURL := u.Scheme + "://" + u.Host + u.Path
		solver := NewCaptcha(l.http.Transport)
		token, e := solver.Solve(ctx, key, publicURL, d.Captcha.SiteKey)
		if e != nil {
			return "", e
		}

		// The mail carries whole seconds, and its clock is not ours.
		l.submittedAt = time.Now().Add(-5 * time.Second)
		b, loc, e = l.request(ctx, "POST", current, url.Values{"username": {login}, "password": {password}, "project": {d.Project}, "csrf": {d.Form.CSRF}, "identity_provider": {d.Form.Identity}, "not_trusted_device": {nt}, "smart-token": {token}})
		if e != nil {
			return "", e
		}
		if token := l.token(origin); token != "" {
			return token, nil
		}
		if loc == "" {
			if e = ssoPageError(current, b); e != nil {
				return "", e
			}
			return "", &Error{Code: 3, Stage: "sso_login"}
		}
		next = loc
		allowCaptcha = false
	}
	return "", &Error{Code: 7, Stage: "token_not_issued"}
}
func (l *loginFlow) token(origin string) string {
	u, _ := url.Parse(origin + "/")
	for _, c := range l.http.Jar.Cookies(u) {
		if c.Name == "access_token" && c.Value != "" && c.Value != `""` {
			return c.Value
		}
	}
	return ""
}

// The new cabinet keeps a third credential in the domain auth cookie. It is
// optional for legacy support-only sessions; call search requires it explicitly.
func (l *loginFlow) cabinetJWT(ctx context.Context) string {
	next := cabinetCheckURL
	for i := 0; i < 8; i++ {
		_, loc, err := l.request(ctx, "GET", next, nil)
		if err != nil {
			return ""
		}
		u, _ := url.Parse("https://go.uiscom.ru/")
		for _, c := range l.http.Jar.Cookies(u) {
			if c.Name != "auth" {
				continue
			}
			raw, err := url.QueryUnescape(c.Value)
			if err != nil {
				continue
			}
			var auth struct {
				JWT string `json:"jwt"`
			}
			if json.Unmarshal([]byte(raw), &auth) == nil && auth.JWT != "" {
				return auth.JWT
			}
		}
		if loc == "" {
			break
		}
		next = loc
	}
	return ""
}
