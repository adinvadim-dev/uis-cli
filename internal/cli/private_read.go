package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"uis-cli/internal/portal"
	"uis-cli/internal/profile"
)

// noAutoRefreshEnv disables the one automatic private-session refresh for reads.
const noAutoRefreshEnv = "UIS_NO_AUTO_REFRESH"

// refreshBackoff pauses the automatic refresh after one failed. Every attempt
// reads the credential vault (rate-limited) and may buy a captcha; parallel or
// repeated reads after a provider-side login change must not burn both.
// Explicit refresh bypasses provider backoff, but shares credential backoff.
const refreshBackoff = 10 * time.Minute

func refreshFailedMarker(name string) string {
	return filepath.Join(profile.State(name), "auto-refresh-failed")
}

func credentialFailedMarker(name string) string {
	return filepath.Join(profile.State(name), "private-credential-failed")
}

func credentialRetryAt(name string) time.Time {
	if st, err := os.Stat(credentialFailedMarker(name)); err == nil {
		at := st.ModTime().Add(refreshBackoff)
		if time.Now().Before(at) {
			return at
		}
	}
	return time.Time{}
}

var exitCodeNames = map[int]string{1: "execution_failed", 2: "invalid_usage", 3: "authentication_required", 4: "permission_denied", 5: "not_found", 6: "provider_error", 7: "capability_unavailable", 8: "rate_limited", 9: "outcome_unknown", 10: "confirmation_required"}

// privateRead runs a read-only private operation with one self-heal: when the
// stored session is expired, missing or unloadable and the account has a
// credential_process, it performs the same refresh as
// `auth refresh --surface private --no-input` and retries the read once.
// Mutations must keep using privateClient directly: they never refresh or replay.
func privateRead(ctx context.Context, g *globalFlags, read func(*portal.Client) error) error {
	c, e := privateClient(g)
	return retryPrivateRead(ctx, g, c, e, read)
}

// retryPrivateRead is privateRead for callers that already opened the client
// (for example the auto-source selector). openErr is the opening failure, if any.
func retryPrivateRead(ctx context.Context, g *globalFlags, c *portal.Client, openErr error, read func(*portal.Client) error) error {
	first := openErr
	if first == nil {
		first = operationError(read(c))
	}
	if first == nil || !refreshableAuthError(first) {
		return first
	}
	name, account, e := profileFor(g)
	if e != nil || !autoRefreshAvailable(account) {
		return first
	}
	renewed, e := renewPrivateSession(ctx, g, name, account)
	if e != nil {
		return withAutoRefresh(first, "refresh_failed", e)
	}
	if renewed {
		return rereadPrivate(g, read, first)
	}
	if len(account.CredentialProcess.Command) == 0 {
		return first
	}
	if at := credentialRetryAt(name); !at.IsZero() {
		return withAutoRefresh(credentialError("Credential source recently failed", at), "skipped_recent_failure", nil)
	}
	marker := refreshFailedMarker(name)
	if st, err := os.Stat(marker); err == nil && time.Since(st.ModTime()) < refreshBackoff {
		return withAutoRefresh(first, "skipped_recent_failure", nil)
	}
	if g.Verbose {
		fmt.Fprintln(os.Stderr, "uis: private session rejected; refreshing it once automatically ("+noAutoRefreshEnv+"=1 disables)")
	}
	if e = loginPrivateSession(ctx, g, name, account); e != nil {
		var ee *ExitError
		if errors.As(e, &ee) && ee.Details["stage"] == "credential_process" {
			return withAutoRefresh(e, "refresh_failed", e)
		}
		if os.MkdirAll(filepath.Dir(marker), 0o700) == nil {
			_ = os.WriteFile(marker, []byte("failed"), 0o600)
		}
		return withAutoRefresh(first, "refresh_failed", e)
	}
	return rereadPrivate(g, read, first)
}

// rereadPrivate repeats the read once with the replaced session.
func rereadPrivate(g *globalFlags, read func(*portal.Client) error, first error) error {
	c, e := privateClient(g)
	if e == nil {
		e = operationError(read(c))
	}
	if e == nil {
		return nil
	}
	if refreshableAuthError(e) {
		return withAutoRefresh(first, "retry_failed", e)
	}
	return withAutoRefresh(e, "refreshed", nil)
}

// refreshableAuthError accepts only expired/missing private sessions: exit 3
// carrying the private recovery hint. Principal mismatch never qualifies.
func refreshableAuthError(e error) bool {
	var ee *ExitError
	if !errors.As(e, &ee) || ee.Code != 3 || ee.Details["recovery"] != privateAuthRecovery {
		return false
	}
	stage, _ := ee.Details["stage"].(string)
	return stage != "principal_mismatch" && stage != "credential_binding"
}

func autoRefreshAvailable(a profile.Account) bool {
	if v := os.Getenv(noAutoRefreshEnv); v == "1" || v == "true" {
		return false
	}
	return portal.NormalizeLogin(a.ExpectedLogin) != "" && a.ExpectedCustomerID == ""
}

// withAutoRefresh records the attempt on the returned error without changing
// its code, message contract or existing recovery details.
func withAutoRefresh(e error, outcome string, cause error) error {
	var ee *ExitError
	if !errors.As(e, &ee) {
		return e
	}
	details := map[string]interface{}{}
	for k, v := range ee.Details {
		details[k] = v
	}
	msg := ee.Msg
	attempt := map[string]interface{}{"attempted": true, "outcome": outcome}
	if cause != nil {
		code := 1
		var ce *ExitError
		if errors.As(cause, &ce) {
			code = ce.Code
		}
		attempt["error_code"] = exitCodeNames[code]
		if ce != nil {
			// Name where the login stopped: the original read only says "expired".
			for _, k := range []string{"stage", "action", "retry_at"} {
				if v := ce.Details[k]; v != nil && v != "" {
					attempt[k] = v
				}
			}
			if action, _ := ce.Details["action"].(string); action != "" {
				// The read's own hint would only repeat the paid login.
				delete(details, "recovery")
				msg = strings.ReplaceAll(msg, "; run "+privateAuthRecovery, "") + "; " + action
			}
		}
	}
	details["auto_refresh"] = attempt
	if outcome != "refreshed" {
		msg += "; automatic private refresh attempted (" + outcome + ")"
	}
	return &ExitError{Code: ee.Code, Msg: msg, Details: details}
}

// renewPrivateSession swaps an expired session for a fresh one through the stored
// SSO session. It is free: no vault read, captcha or one-time code. false without
// an error means there is no usable SSO session and a full login is needed.
func renewPrivateSession(ctx context.Context, g *globalFlags, name string, a profile.Account) (bool, error) {
	dir := profile.State(name)
	s, err := portal.LoadSession(dir)
	if err != nil || s.SSOToken == "" || a.ExpectedCustomerID != "" {
		return false, nil
	}
	to, err := timeout(g)
	if err != nil {
		return false, err
	}
	err = portal.RenewAndPromote(ctx, dir, a.ExpectedLogin, to)
	var pe *portal.Error
	if errors.As(err, &pe) && pe.Code == 3 {
		if pe.Stage == "sso_session_rejected" {
			return false, portal.ForgetSSO(dir, s.SSOToken)
		}
		return false, nil
	}
	if err != nil {
		return false, operationError(err)
	}
	_ = os.Remove(refreshFailedMarker(name))
	return true, nil
}

// refreshPrivateSession renews through the SSO session and logs in only when UIS
// no longer accepts it.
func refreshPrivateSession(ctx context.Context, g *globalFlags, name string, a profile.Account) error {
	if renewed, err := renewPrivateSession(ctx, g, name, a); renewed || err != nil {
		return err
	}
	return loginPrivateSession(ctx, g, name, a)
}

// loginPrivateSession is the non-interactive full login behind
// `auth login --surface private`, also used when no SSO session is left. It promotes
// the staged session only after credential binding and an authenticated read.
func loginPrivateSession(ctx context.Context, g *globalFlags, name string, a profile.Account) error {
	if portal.NormalizeLogin(a.ExpectedLogin) == "" {
		return exitf(3, "Configure expected_login before private login")
	}
	if a.ExpectedCustomerID != "" {
		return exitf(7, "Customer identity probe unavailable; previous session preserved")
	}
	to, err := timeout(g)
	if err != nil {
		return err
	}
	if at := credentialRetryAt(name); !at.IsZero() {
		return credentialError("Credential source recently failed", at)
	}
	const captchaField = "captcha.2captcha_api_key"
	fields, err := profile.ResolveWithOptional(ctx, a, []string{"portal.login", "portal.password"}, []string{captchaField})
	if err != nil {
		return recordCredentialFailure(name, err.Error())
	}
	var otp portal.OTPSource
	if len(a.OTPProcess.Command) > 0 {
		otp = func(ctx context.Context, since time.Time, channel string) (string, error) {
			return profile.ResolveOTP(ctx, a, since, channel)
		}
	}
	err = portal.LoginAndPromote(ctx, profile.State(name), a.ExpectedLogin, a.ExpectedCustomerID, fields["portal.login"], fields["portal.password"], to, func() (string, error) {
		if fields[captchaField] == "" {
			return "", recordCredentialFailure(name, "Credential field unavailable: "+captchaField)
		}
		return fields[captchaField], nil
	}, otp)
	if err != nil {
		var ce *portal.CaptchaError
		if errors.As(err, &ce) {
			return exitf(6, "%s", ce)
		}
		return operationError(err)
	}
	_ = os.Remove(refreshFailedMarker(name))
	_ = os.Remove(credentialFailedMarker(name))
	return nil
}

func recordCredentialFailure(name, message string) error {
	marker := credentialFailedMarker(name)
	if os.MkdirAll(filepath.Dir(marker), 0o700) == nil {
		_ = os.WriteFile(marker, []byte("failed"), 0o600)
	}
	return credentialError(message, credentialRetryAt(name))
}

// A credential error keeps exit 3, but gives a retry time and omits the
// immediate refresh hint used for an expired UIS session.
func credentialError(message string, retryAt time.Time) error {
	details := map[string]interface{}{"stage": "credential_process"}
	if !retryAt.IsZero() {
		at := retryAt.UTC().Format(time.RFC3339Nano)
		details["retry_at"] = at
		message += "; retry the original command after the credential source recovers and the cooldown ends at " + at
	} else {
		message += "; retry the original command after the credential source recovers"
	}
	return &ExitError{Code: 3, Msg: message, Details: details}
}
