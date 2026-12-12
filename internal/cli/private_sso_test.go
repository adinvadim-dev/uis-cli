package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uis-cli/internal/portal"
	"uis-cli/internal/profile"
)

const ssoSession = `{"login":"fixture@example.invalid","cabinet_token":"stale-cabinet","go_token":"stale-go","app_token":"stale-app","sso_token":"fixture-sso"}`

// routeSSO makes app.uiscom.ru issue tokens only to a visitor whose SSO cookie is accepted.
func (f *refreshFixture) routeSSO(accepted string) {
	f.routes["app.uiscom.ru/"] = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://sso.uiscom.ru/oauth2/authorize?prompt=none", 307)
	}
	f.routes["sso.uiscom.ru/oauth2/authorize"] = func(w http.ResponseWriter, r *http.Request) {
		if c, e := r.Cookie("access_token"); e != nil || c.Value != accepted {
			http.Redirect(w, r, "https://app.uiscom.ru/sso/callback?error=access_denied", 307)
			return
		}
		http.Redirect(w, r, "https://app.uiscom.ru/sso/callback?code=1", 307)
	}
	f.routes["app.uiscom.ru/sso/callback"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("error") {
			http.Error(w, "", 401)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "access_token", Value: "fresh-app", Path: "/"})
		fmt.Fprint(w, "ok")
	}
}

func (f *refreshFixture) session() portal.Session {
	f.t.Helper()
	s, err := portal.LoadSession(filepath.Dir(f.sessionPath))
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func TestPrivateSSORenewal(t *testing.T) {
	t.Run("expired_session_renews_without_login", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.routeSSO("fixture-sso")
		f.writeSession(ssoSession)
		// A broken vault must not matter: renewal needs no credentials.
		if err := os.WriteFile(credentialFailedMarker("fixture"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := f.run(privateSearch...); r.code != 0 || f.logins != 0 {
			t.Fatalf("exit=%d logins=%d %s", r.code, f.logins, r.out)
		}
		if s := f.session(); s.SSOToken != "fixture-sso" || s.CabinetToken != "fresh-cabinet" || s.Login != "fixture@example.invalid" {
			t.Fatal("renewed session lost the SSO session or the principal")
		}
	})
	t.Run("rejected_sso_session_falls_back_to_one_login", func(t *testing.T) {
		f := newRefreshFixture(t)
		f.routeSSO("another-sso")
		f.writeSession(ssoSession)
		f.failLogin = true
		if r := f.run(privateSearch...); r.code != 3 || f.logins != 1 {
			t.Fatalf("exit=%d logins=%d %s", r.code, f.logins, r.out)
		}
		if f.session().SSOToken != "" {
			t.Fatal("rejected SSO session kept")
		}
	})
	t.Run("foreign_principal_is_not_promoted", func(t *testing.T) {
		f := newRefreshFixture(t)
		// {"subd":{"login":"other@example.invalid"}}
		foreign := "e30.eyJzdWJkIjp7ImxvZ2luIjoib3RoZXJAZXhhbXBsZS5pbnZhbGlkIn19.sig"
		f.routeSSO(foreign)
		f.writeSession(strings.Replace(ssoSession, "fixture-sso", foreign, 1))
		f.failLogin = true
		if r := f.run(privateSearch...); r.code != 3 || f.session().AppToken != "stale-app" {
			t.Fatalf("foreign session promoted: exit=%d", r.code)
		}
	})
}

// UIS asks a new device for a mailed code after the password form.
func TestPrivateLoginOneTimeCode(t *testing.T) {
	f := newRefreshFixture(t)
	f.writeSession(staleSession)
	f.routeSSO("fixture-sso")
	limited := false
	f.routes["www.uiscom.ru/api/"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"success":true,"redirect_url":"https://app.uiscom.ru/"}`)
	}
	f.routes["sso.uiscom.ru/login"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && limited {
			w.WriteHeader(401)
			fmt.Fprint(w, `<script>window.APP_DATA = {"page":"login","error_data":{"refresh_time":180,"type":"too_many_attempts"}};</script>`)
			return
		}
		if r.Method == "POST" {
			http.Redirect(w, r, "https://sso.uiscom.ru/ru/login/2fa", 302)
			return
		}
		fmt.Fprint(w, `<script>window.APP_DATA = {"page":"login","form_data":{"csrf":"c1","not_trusted_device":false},"captcha":{"type":"yandex","site_key":"public-site"}};</script>`)
	}
	f.routes["sso.uiscom.ru/ru/login/2fa"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			r.ParseForm()
			if r.Form.Get("action") != "verify_code" || r.Form.Get("csrf") != "c2" || r.Form.Get("code") != "123456" {
				t.Error("one-time code form")
			}
			http.SetCookie(w, &http.Cookie{Name: "access_token", Value: "fixture-sso", Path: "/"})
			http.Redirect(w, r, "https://app.uiscom.ru/", 302)
			return
		}
		fmt.Fprint(w, `<script>window.APP_DATA = {"page":"login_code","code":{"channel":"email","refresh_time":60},"form_data":{"csrf":"c2"},"error_data":null};</script>`)
	}
	f.routes["api.2captcha.com/createTask"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"errorId":0,"taskId":42}`) }
	f.routes["api.2captcha.com/getTaskResult"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"errorId":0,"status":"ready","solution":{"token":"solved"}}`)
	}
	a := profile.Account{ExpectedLogin: "fixture@example.invalid"}
	a.CredentialProcess.Command = []string{"sh", "-c", `printf '%s' '{"schemaVersion":"uis.credential-process/v1","fields":{"portal.login":"fixture@example.invalid","portal.password":"fixture-password","captcha.2captcha_api_key":"k"}}'`}
	save := func() {
		t.Helper()
		if err := profile.Save(profile.Path(), profile.Config{DefaultAccount: "fixture", Accounts: map[string]profile.Account{"fixture": a}}); err != nil {
			t.Fatal(err)
		}
	}
	save()

	// Without a code source the read names the missing step and offers no refresh loop.
	r := f.run(privateSearch...)
	attempt, _ := r.details["auto_refresh"].(map[string]interface{})
	if r.code != 3 || attempt["stage"] != "sso_otp_required" || attempt["action"] == nil || r.details["recovery"] != nil {
		t.Fatalf("exit=%d details=%v", r.code, r.details)
	}

	if err := withAutoRefresh(operationError(&portal.Error{Code: 3, Stage: "cabinet_http"}), "refresh_failed", operationError(&portal.Error{Code: 3, Stage: "sso_otp_required"})); strings.Contains(err.Error(), privateAuthRecovery) || !strings.Contains(err.Error(), "otp_process") {
		t.Fatalf("plain message repeats the login hint: %v", err)
	}

	since := filepath.Join(t.TempDir(), "since")
	a.OTPProcess.Command = []string{"sh", "-c", `printf '%s %s' "$UIS_OTP_SINCE" "$UIS_OTP_CHANNEL" > "$1"; printf '%s' '{"schemaVersion":"uis.otp-process/v1","code":"123456"}'`, "helper", since}
	save()
	started := time.Now()
	if r = f.run("auth", "login", "--surface", "private", "--no-input"); r.code != 0 {
		t.Fatal(r.out)
	}
	b, _ := os.ReadFile(since)
	stamp, channel, _ := strings.Cut(string(b), " ")
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil || channel != "email" || at.Before(started.Add(-10*time.Second)) {
		t.Fatalf("otp_process environment: %q", b)
	}
	if f.session().SSOToken != "fixture-sso" {
		t.Fatal("login did not keep the SSO session")
	}

	limited = true
	r = f.run("auth", "login", "--surface", "private", "--no-input")
	if r.code != 8 || r.details["stage"] != "sso_too_many_attempts" || r.details["retry_at"] == nil {
		t.Fatalf("limiter: exit=%d %s", r.code, r.out)
	}
}

func TestAuthExport(t *testing.T) {
	f := newRefreshFixture(t)
	f.writeSession(ssoSession)
	out := filepath.Join(t.TempDir(), "export.json")
	if r := f.run("--dry-run", "auth", "export", "--out", out); r.code != 0 {
		t.Fatal(r.out)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("dry-run wrote the session")
	}
	r := f.run("auth", "export", "--out", out)
	if r.code != 0 || strings.Contains(r.out, "fixture-sso") {
		t.Fatal("export failed or printed the session")
	}
	st, err := os.Stat(out)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("export mode: %v %v", st, err)
	}
	var doc struct {
		Schema string            `json:"schema"`
		Login  string            `json:"login_hint"`
		Tokens map[string]string `json:"tokens"`
	}
	b, _ := os.ReadFile(out)
	if json.Unmarshal(b, &doc) != nil || doc.Schema != sessionExportSchema || doc.Login != "fixture@example.invalid" || doc.Tokens["sso_token"] != "fixture-sso" || doc.Tokens["cabinet_token"] != "stale-cabinet" {
		t.Fatal("export document")
	}
	if r = f.run("auth", "export", "--out", out); r.code != 2 {
		t.Fatal("existing file overwritten")
	}
}
