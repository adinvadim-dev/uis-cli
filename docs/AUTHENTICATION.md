# AUTHENTICATION — `uis`

Status: frozen 2026-10-29.

## Boundary

`uis` never embeds a vendor secret store. Account profiles are non-secret TOML. When a network adapter needs a secret field, the CLI runs the profile’s external `credential_process` and parses one strict JSON document from its stdout. Help, local validation, `--dry-run`, and pure local archive queries never start `credential_process`.

## Profiles

User config default path: `$XDG_CONFIG_HOME/uis/config.toml` (fallback `~/.config/uis/config.toml`), override with `UIS_CONFIG`.

```toml
default_account = "medivey"

[accounts.medivey]
alias = "medivey"
# Expected principal labels for promotion checks (non-secret)
expected_login = "user@example.com"
# optional: expected_customer_id = "…"

[accounts.medivey.credential_process]
command = ["op", "run", "--", "uis-cred", "medivey"]
```

Commands:

```text
uis account add|list|show|use|remove|doctor
uis --account NAME …
```

`doctor` reports presence of credential fields and session files, never values.

## Credential-process contract

```json
{
  "schemaVersion": "uis.credential-process/v1",
  "fields": {
    "dataapi.access_token": "<optional>",
    "portal.login": "<optional>",
    "portal.password": "<optional>",
    "captcha.2captcha_api_key": "<optional>"
  }
}
```

Field rules:

- Adapters request only the fields they need.
- Missing required field → exit 3 with actionable message.
- Unknown fields ignored.
- Stdout must be exactly one JSON object; stderr from the helper is not parsed as credentials.

Env overrides for automation (still never flags):

- `UIS_TOKEN` → Data API token (overrides process for dataapi only)
- Prefer process for portal password and captcha key

## One-time code contract

Since 2026-12 UIS asks an unknown device for a one-time code after the password form (`sso.uiscom.ru/ru/login/2fa`, sent by email). Configure a helper that returns it:

```toml
[accounts.medivey.otp_process]
command = ["/path/to/uis-otp-himalaya.py", "--mail-account", "MAILBOX"]
```

The helper gets `UIS_OTP_SINCE` (RFC 3339, UTC) and `UIS_OTP_CHANNEL`, waits for a message sent at or after that time (two minutes at most) and prints one document: `{"schemaVersion":"uis.otp-process/v1","code":"123456"}`. `tools/uis-otp-himalaya.py` does this for a mailbox configured in himalaya. The CLI submits a code once.

## Surfaces and sessions

| Surface | Host(s) | Credential | Session artifact |
| --- | --- | --- | --- |
| Data API | `dataapi.uiscom.ru/v2.0` | `dataapi.access_token` | none (token per request) |
| App cabinet | `app.uiscom.ru` | `portal.login` + `portal.password` (+ captcha) | staged then promoted cookie/token store |
| Go / infopin / billing | `uis-prod-msk-comagic-api.uiscom.ru`, `go.uiscom.ru` | same portal login via separate SSO `prompt=none` | separate billing/support session store |

App Bearer tokens are **not** assumed valid for infopin/billing. Support commands use the go/infopin session.

Session files live under `$XDG_STATE_HOME/uis/accounts/<name>/` (fallback `~/.local/state/uis/…`) with restrictive permissions. They hold cookies/tokens only — never passwords.

## Login ladder (`uis auth login`)

1. Resolve account profile (no secret yet).
2. For Data API-only workflows: obtain `dataapi.access_token` and optionally verify with a tiny read (`get.account` when available).
3. For private workflows:
   - Stage a **new** session directory.
   - Run legacy login POST → trusted redirects → SSO SmartCaptcha solve (2Captcha `YandexSmartCaptchaTaskProxyless` or headed human fallback) → capture app `access_token`.
   - When UIS shows the one-time-code page, run `otp_process` and submit the code once.
   - Derive go/infopin session via separate SSO client as Medivey billing does.
   - Discover a stable principal (login/email/customer id from a read-only endpoint or balance/support bootstrap). Compare to `expected_login` / configured binding.
   - On match: promote staged session atomically. On mismatch/timeout/drift: discard stage; keep previous promoted session.
4. `uis auth status` shows account, principal labels, session ages, captcha helper presence — no secrets.
5. `uis auth refresh` renews through the stored SSO session first and logs in only when UIS rejects it; `uis auth login` always performs the full login; `logout` deletes promoted sessions only after confirmation or `--force`.

`--no-input` login requires credential_process + captcha key (or fails closed). Headed human captcha is interactive-only.

## Captcha adapter

- Read the optional `captcha.2captcha_api_key` from the same credential document as the portal login and password. Require it only on a challenge.
- Send only public challenge metadata (`websiteURL`, `websiteKey`, user-agent). Never send UIS cookies, CSRF, passwords, or account bodies.
- CreateTask once; poll getTaskResult with ≥5s delay and wall-clock deadline.
- Ambiguous paid-task outcome: do not create a duplicate task; fail with structured error.
- Map provider `errorId` and HTTP failures to typed outcomes.

## Principal and drift

The SSO session in `session.json` lives 30 days (`auth status` → `sso_expires_at`). While UIS accepts it, an expired app, billing or cabinet token is reissued with no credentials, captcha or code. A rejected SSO session is forgotten and the full login runs.

Private reads automatically refresh an expired, missing or unloadable session once, then retry the read; the full login part needs credential_process. Mutations, principal mismatch and `UIS_NO_AUTO_REFRESH=1` never trigger automatic refresh. After a non-credential automatic refresh failure, reads skip automatic refresh for 10 minutes (`details.auto_refresh.outcome: skipped_recent_failure`). An explicit private login or refresh can still run in that case.

If credentials cannot be resolved, both the failed call and subsequent calls that need private login return exit 3 with `details.stage: credential_process` and omit the immediate refresh hint. The CLI pauses **all private login and refresh attempts for that account**, including explicit ones, for 10 minutes. `details.retry_at` gives the UTC time to retry the original command after the source has recovered. Successful reads using an existing session continue during the cooldown. The marker stores no secrets. The default Data API login and refresh stay separate.

Since 2026-11-25 UIS answers a silent SSO authorisation without a session with `sso/callback?error=…` (HTTP 401). Private login then opens `sso.uiscom.ru/login` once and submits the captcha form there.

A login that stops at the code or at the UIS limiter names the stage: `sso_otp_required`, `sso_otp_unavailable`, `sso_otp_rejected`, `sso_invalid_code`, `sso_expired_code` (with `details.action`), `sso_too_many_attempts` and `sso_ip_block` (exit 8, `details.retry_at`). After a failed automatic refresh the same fields are in `details.auto_refresh`.

## Session export

`uis auth export --out FILE` writes the stored session as `medivey.uis-session-export/v1` (tokens `app_token`, `go_token`, `cabinet_token`, `sso_token`) to a new 0600 file. Stdout names the file only. The file is a live login: import it, then delete it; never send it through chat.

Before any private mutation:

- Require promoted session for the selected account.
- Re-check principal binding.
- Treat unexpected HTML/login redirect on a JSON endpoint as auth/drift → exit 3 or 7.
- Distinguish 401 (auth) from 403 (permission) — do not auto-replay mutations on either.

## Redaction

Logs and `--verbose` must redact: tokens, cookies, CSRF, `smart-token`, passwords, credential-process stdout, authorization headers, raw support message bodies in crash dumps unless explicitly writing to a user-requested file.

## Cabinet report JWT

Private login also visits `uis-prod-msk-uc-sso-api.uiscom.ru/sso/check` with the staged cookie jar and extracts the JSON `auth.jwt` cookie into `cabinet_token`. This third credential is distinct from app/infopin tokens. Private report-constructor and cabinet RPC reads send Authorization Bearer, X-Auth-Token and X-Auth-Type jwt; they never require or resolve dataapi.access_token. Legacy sessions remain readable for support/details; refresh private auth to enable report search. `auth status` shows cabinet_session_present, never the credential. Capture is optional for support-only login compatibility; search fails with auth error when missing. Credential binding remains the existing login + authenticated-support-read policy, not a dedicated provider principal assertion.
