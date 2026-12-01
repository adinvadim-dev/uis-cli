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
   - Derive go/infopin session via separate SSO client as Medivey billing does.
   - Discover a stable principal (login/email/customer id from a read-only endpoint or balance/support bootstrap). Compare to `expected_login` / configured binding.
   - On match: promote staged session atomically. On mismatch/timeout/drift: discard stage; keep previous promoted session.
4. `uis auth status` shows account, principal labels, session ages, captcha helper presence — no secrets.
5. `uis auth refresh` re-stages; `logout` deletes promoted sessions only after confirmation or `--force`.

`--no-input` login requires credential_process + captcha key (or fails closed). Headed human captcha is interactive-only.

## Captcha adapter

- Read the optional `captcha.2captcha_api_key` from the same credential document as the portal login and password. Require it only on a challenge.
- Send only public challenge metadata (`websiteURL`, `websiteKey`, user-agent). Never send UIS cookies, CSRF, passwords, or account bodies.
- CreateTask once; poll getTaskResult with ≥5s delay and wall-clock deadline.
- Ambiguous paid-task outcome: do not create a duplicate task; fail with structured error.
- Map provider `errorId` and HTTP failures to typed outcomes.

## Principal and drift

Private reads with a configured credential_process automatically refresh an expired, missing or unloadable session once, then retry the read. Mutations, principal mismatch and `UIS_NO_AUTO_REFRESH=1` never trigger automatic refresh. After a non-credential automatic refresh failure, reads skip automatic refresh for 10 minutes (`details.auto_refresh.outcome: skipped_recent_failure`). An explicit private login or refresh can still run in that case.

If credentials cannot be resolved, both the failed call and subsequent calls that need private login return exit 3 with `details.stage: credential_process` and omit the immediate refresh hint. The CLI pauses **all private login and refresh attempts for that account**, including explicit ones, for 10 minutes. `details.retry_at` gives the UTC time to retry the original command after the source has recovered. Successful reads using an existing session continue during the cooldown. The marker stores no secrets. The default Data API login and refresh stay separate.

Since 2026-11-25 UIS answers a silent SSO authorisation without a session with `sso/callback?error=…` (HTTP 401). Private login then opens `sso.uiscom.ru/login` once and submits the captcha form there.

Before any private mutation:

- Require promoted session for the selected account.
- Re-check principal binding.
- Treat unexpected HTML/login redirect on a JSON endpoint as auth/drift → exit 3 or 7.
- Distinguish 401 (auth) from 403 (permission) — do not auto-replay mutations on either.

## Redaction

Logs and `--verbose` must redact: tokens, cookies, CSRF, `smart-token`, passwords, credential-process stdout, authorization headers, raw support message bodies in crash dumps unless explicitly writing to a user-requested file.

## Cabinet report JWT

Private login also visits the go cabinet with the staged cookie jar and extracts the JSON `auth.jwt` cookie into `cabinet_token`. This third credential is distinct from app/infopin tokens. Private report-constructor and cabinet RPC reads send Authorization Bearer, X-Auth-Token and X-Auth-Type jwt; they never require or resolve dataapi.access_token. Legacy sessions remain readable for support/details; refresh private auth to enable report search. `auth status` shows cabinet_session_present, never the credential. Capture is optional for support-only login compatibility; search fails with auth error when missing. Credential binding remains the existing login + authenticated-support-read policy, not a dedicated provider principal assertion.
