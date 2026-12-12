# UIS private auth self-heal

Status: used 2026-11-11. No secrets. The operating agent repairs this itself; do not stop at a generic escalation.

This is **UIS CLI**, account `ACCOUNT`, binary `$HOME/.local/bin/uis`. A different CLI's session or 401 is not this recipe. Do not rotate another system's passwords for a UIS cabinet error.

## Detect

Treat as **auth** only on an explicit envelope, for example:

- `ok: false` and `error.code` `authentication_required`
- message like `Credentials or private session required`
- `error.details.recovery` containing `auth refresh --surface private --no-input`
- `error.details.stage` `cabinet_http`
- CLI exit 3 when the JSON says auth

Do **not** treat these as auth:

- process killed / exit 143 / SIGTERM / OpenClaw `timeoutSeconds` too short
- provider/transport timeout, HTTP 5xx, empty page, exit 6
- a 401 from a different CLI

`account doctor` and `auth status` only prove **files exist**. `session_present` / `cabinet_session_present: true` is not live report access.

Staff/cabinet reads can succeed while **private call search** fails: `staff employees list` uses `private.cabinet`; `calls search --source private` needs the report-constructor JWT (`private.report_constructor`). Repair on the failing command, not on a green status.

## Repair (once)

Check `error.details.stage` first. On `credential_process`, the credential source failed (for example, a rate-limited vault). Stop the run and retry the original read after the source recovers and `error.details.retry_at` (UTC) passes. The CLI backs off for 10 minutes even for an explicit private refresh or login. On versions without `retry_at`, still avoid immediate refresh or login.

The stage also names a login that stopped at the one-time code. UIS accepted the captcha and the password, so do not touch the solver:

| stage (also in `auto_refresh.stage`) | Do |
| --- | --- |
| `sso_otp_required` | configure `otp_process` ([AUTHENTICATION.md](AUTHENTICATION.md#one-time-code-contract)), then one `auth login` |
| `sso_otp_unavailable` | run the `otp_process` command by hand with `UIS_OTP_SINCE` five minutes back; fix the mailbox access it reports |
| `sso_invalid_code`, `sso_expired_code`, `sso_otp_rejected` | one more `auth login` after three minutes |
| `sso_too_many_attempts`, `sso_ip_block` | no login attempts until `retry_at`; every attempt extends the wait |

For other recoverable session errors, the CLI tries one automatic private refresh and one re-read when a credential_process is configured. Writes and principal mismatches do not auto-refresh. `UIS_NO_AUTO_REFRESH=1` disables automatic refresh. If `error.details.auto_refresh` reports an attempt or a recent failure, skip the explicit refresh step below. A recent failure is reported as `skipped_recent_failure` for up to 10 minutes.

Use the configured account name and its `expected_login`, never an agent alias.

```sh
uis --account ACCOUNT --json account doctor
uis --account ACCOUNT --json auth status
```

If the profile is missing, credential_process is unset, or the binary is not `$HOME/.local/bin/uis`, name that blocker and stop. Do not invent another account.

When the error suggests private refresh and the CLI has not already tried or skipped it, run **one** private refresh. Captcha via credential_process can take **minutes**. Use a long CLI timeout; do not SIGTERM at 20–45s.

```sh
uis --account ACCOUNT --json --no-input --timeout 180s \
  auth refresh --surface private
```

Default `auth refresh` / `auth login` surface is Data API and does **not** renew the cabinet JWT. Always `--surface private --no-input`.

If refresh fails with a UIS session or login error and the credential source is available, try **one** login with the same flags:

```sh
uis --account ACCOUNT --json --no-input --timeout 180s \
  auth login --surface private
```

`--no-input` uses credential_process + 2Captcha (`YandexSmartCaptchaTaskProxyless`). Headed browser only if AUTHENTICATION.md requires it; use the configured managed browser profile, not a personal one. The mailed one-time code is read by `otp_process`. Stop on a passkey or password prompt.

Do not refresh twice in the same incident. Do not use login as transport recovery.

## Re-read

Repeat the **same** failed private read (tiny window, `--retries 0`). Proof is JSON `ok: true` without secrets, plus `auth status` principal + `updated_at`.

Example probe:

```sh
uis --account ACCOUNT --json --timeout 60s --retries 0 \
  calls search --source private \
  --from "YYYY-MM-DD HH:MM:SS" --till "YYYY-MM-DD HH:MM:SS" --limit 1
```

## If still blocked

Tell humans the **exact** next physical step, not a generic escalate:

| Blocker | Next step |
| --- | --- |
| passkey / password in headed login | owner completes that prompt in the configured managed browser profile |
| 2Captcha zero balance / unsolvable / no `captcha.2captcha_api_key` | top up or restore credential-process captcha field |
| credential_process missing `portal.login` / `portal.password` | restore `uis-credentials` helper; do not paste passwords in chat |
| principal mismatch vs `expected_login` | staged session discarded; owner checks UIS login identity |
| refresh/login still `authentication_required` after one cycle | paste sanitized `error.code` + `stage` + `recovery`; stop |
| timeout/SIGTERM during refresh | rerun **the same** refresh with ≥180s; do not assume auth is dead |
| a different CLI's 401 | that is not this recipe; use that CLI's own skill |

Never print tokens, JWTs, passwords, cookies, recording URLs, or SIP logins.

See [AUTHENTICATION.md](AUTHENTICATION.md) for the login ladder and captcha contract.
