# Implementation status

This document records implementation limits without changing the frozen specs.

## Available

Data API search, report legs, call comments/tags, filter/report discovery and all existing generated commands share one send-once mutation boundary. JSON-RPC response IDs are verified. Transient retries apply only to read method namespaces. Provider bodies and credential-helper stderr are suppressed from errors. JSON output uses `uis.cli/v1`; legacy exit codes 10/11/12 map to auth 3, rate 8, provider 6 (permission 4 and ambiguity 9 are distinct).

Non-secret TOML profiles, lazy strict credential_process, environment token precedence, safe account names and per-account state directories are implemented. A reusable session promotion boundary runs a binding verifier before atomic replacement. It preserves the previous session on mismatch or error. App and go tokens remain separate.

Private support adapters implement GET ticket/thread/topic/contact reads, multipart ticket plus initial comment, multipart reply and PUT close/reopen with status reconciliation. Scripted tests exercise wire contracts; no production readiness is inferred. A two-stage create error retains known provider ticket identity. Mutation preflight requires a verified principal callback and cannot be bypassed by force. The CLI has no verified production callback yet.

The authorized fallback archive uses local SQLite / FTS4 (CGO), staying on Go 1.25 instead of requiring crawlkit's Go 1.27. `support sync` writes pages and cursors transactionally, revisits all tickets/threads and advances final freshness only on complete success. Failed sync retains older freshness and marks degradation; partial records remain queryable. It restarts discovery on the next run rather than trusting undocumented durable offsets. No attachment bytes or bearer download locators are preserved. Live reads do not populate the archive.

## capability_unavailable and follow-up

- **Private login / refresh:** implemented from Medivey’s read-only reference ladder: legacy login, trusted HTTPS redirects, SSO APP_DATA with fresh CSRF, native Yandex SmartCaptcha and app token, then separate Go/billing SSO and token. A fresh cookie jar uses Go cookie handling with the public suffix list. Redirects are bounded and limited to known UIS hosts. Neither mutations nor callback replay are copied.
- **Principal policy for reads:** require account `expected_login`; compare trimmed, case-normalized credential `portal.login` before any network request. After separate tokens are obtained, `GET /infopin/tech-support-web-type` must succeed with the Go token and parse as rows. Only then atomically promote. This is **credential-binding + successful authenticated read until a dedicated /me exists**, not an independently provider-reported principal. No fake identity endpoint exists. A configured `expected_customer_id` fails closed because no observed probe can verify it. Failed login, probe, mismatch or drift preserves the previous session.
- **Captcha:** take the optional `captcha.2captcha_api_key` from the same credential-process response as the portal credentials and require it on challenge. Create one `YandexSmartCaptchaTaskProxyless`; poll at five-second intervals with a two-minute deadline inside a four-minute login deadline. Only site key, sanitized public page URL (query/fragment removed) and user-agent leave UIS; cookies, CSRF, login/password never go to 2Captcha. HTTP/provider/schema/cancellation failures are typed, provider text is suppressed, ambiguous creates are never recreated. Headed human fallback remains follow-up; `--no-input` challenges require 2Captcha. Help and dry-run start neither credentials nor network/captcha.
- **Private support mutations:** enabled when a promoted session exists (frozen CLI_SPEC priority: communicate with UIS support). Each create/reply/close/reopen re-checks account binding and runs `GET /infopin/tech-support-web-type` before dispatch (same authenticated-read evidence as login). No separate CSRF token was established for infopin cookie writes in research; session drift fails the probe and blocks the write. Attachments are validated locally before the ticket POST so a bad path cannot orphan a ticket. Confirmation/`--force` and send-once/`outcome_unknown` still apply. Live write compatibility on this account remains unverified without separate authorization. A dedicated provider `/me` or CSRF write contract would strengthen this further but is not available from research.
- **Private support reads / sync and call details:** enabled with the promoted account-bound session. `support sync` and live ticket/topic/contact reads use Go; `calls show` uses app Bearer details and retains its explicit Data API fallback. Live battle (2026-10-30, account medivey): unfiltered `GET /infopin/tech-support` and `GET /infopin/tech-support-comment?tech_support_id=&is_ticket=` succeed; query params `offset`/`limit`/`category`/`sort`/`order` on those resources return HTTP 500, so the CLI fetches the full working set and pages/filters locally. Topic list keeps `is_available`/`is_active_customer` and omits `sort=order_num` for the same reason. `_q` text search on tickets works server-side.
- **Topics / contacts:** active-customer topics only; trial-topic discovery and phone/email selector subcommands are not implemented. Create requires existing explicit IDs (`customer-phone` / `customer-email` identities, not virtual numbers).
- **Rapid / saved filters / reports:** execute documented read methods; account entitlement is not cached or independently probed. Provider refusals return provider/auth/quota errors, not an invented successful capability. `capability probe` currently reports static readiness, not a live entitlement test.
- **Archive:** crawlkit migration, exact crawlctl manifest interoperability, failed-page inventory, incremental resume, attachment bytes, pruning/deletion reconciliation and per-thread completion markers remain follow-up work. The compatible schema label does not certify crawlctl integration.
- **Recording download:** implemented (2026-11-16). `recording download <id> --output PATH [--leg all|N]` verifies the call through private `call_details_data` (header ID = requested ID), then reads `call_records` from the report constructor over a ±1h window around the header start time (both surfaces report the same cabinet wall time live; a ±1 day window exceeded the 30s timeout). Each link must be `https://app.uiscom.ru|app.comagic.ru/system/media/talk/<same id>/<token>/`; anything else fails closed (exit 7). Live probe: these links serve `audio/mpeg` without credentials, so the download sends no session token. The header `talk_file` (`record-id:seconds`) count is reported as `detail_recording_files`; the numeric record IDs are not media locators (`/system/media/talk/<id>/<record-id>/` returns 404). Bytes go to private temp files and are published only after every leg succeeds; existing outputs need `--force`.
- **Secondary commands:** private balance is not implemented. Saved-filter writes, sales, recognition, exports, chats, CDR archives and originate remain out of scope.

Opt-in [production E2E](PRODUCTION_E2E.md) exercises fresh captcha-backed login and read compatibility. A separately authorized support-write scenario uses one clearly marked test ticket, verifies messages and status through live reads, and closes it at the end. Writes still require explicit opt-in and account fixtures; arbitrary generated mutations are not part of the suite. Live infopin stores `waiting_operator` after creation/reopening; reopen reconciliation accepts that stored state as well as `created`, without replaying the PUT after an uncertain response.

Private login and call-search compatibility were also verified live for this change; see the extension below.

## Review corrections

The implementation review caught and corrected default-profile fallthrough to a legacy token, logout crossing authentication surfaces, live search ignoring its positional query, writable archive initialization during live reads, and incomplete redaction of typed comment slices, nested parameter arrays and recording locators. Focused regression tests retain these contracts. Structured RPC error groups follow [UIS error handling](https://www.uiscom.ru/academiya/spravochnyj-centr/dokumentatsiya-api/data_api/): explicit auth/permission/quota/validation/unavailable rejections are distinct from unresolved writes.

Employee search uses `employees` / `jsquery` (`#.employee_id = ID`) per the provider array schema; legs keep their separate `employee_id` predicate. Local FTS search applies the requested page offset. Reopen checks known closure dates against the 14-day UI rule before dispatch; unknown dates remain subject to server validation.

Annotation commands resolve the selected session through `get.calls_report` and use its verified `communication_id` for the send-once write. Missing identity fails closed; dry-run describes the preflight without network. Config edits preserve unrequested on-disk credentials rather than persisting effective environment/profile credentials. Local search applies status before pagination.

## Private call search (2026-10-30)

Typed report-constructor adapter and read-allowlisted cabinet RPC discovery use the separate auth.jwt captured during private login. Search dates, filters, sorting and offsets are sent server-side; numbers retain precision and page schema/identity are checked. Existing Data API commands and explicit --source dataapi remain compatible. Private errors do not trigger key-based fallback or login. Private employee/scenario names are supported; numeric ID filtering is intentionally unavailable until its wire contract is observed. No standalone quick-search endpoint, snapshot consistency, timezone or retention claim is made. The live matrix and remaining evidence limits are in [05-private-call-search-live.md](research/05-private-call-search-live.md).

## Autodial

Outgoing campaign Data API methods are merged by make spec and generated by make gen. Private contracts are implemented by portal/autodial.go (reads/import/catalogs), autodial_campaigns.go (validated create/update and reconciliation), autodial_controls.go (transition metadata, clear), and autodial_rpc.go (keyless outgoing RPC). The CLI keeps dry-run plans value-redacted and independent of credentials/session I/O. JSON parameter decoding preserves integer IDs across generated, raw and private paths.

Supervisor creation requires a full editor DTO; empty drafts returned 500. Valid POST/PUT return empty HTTP 200 responses. A future start is required in account timezone; creation becomes planned. Create recovers an identity with a before/after exact-name list and checks saved fields; update merges current values, restricts planned edits and verifies requested effects. Contact replacement combines logical RPC deletion with PUT and is not atomic. Known uncertain writes retain campaign_id and exit 9. There are no automatic mutation retries.

Cabinet mutation result.data={} plus metadata={} is an acknowledgement, not a completed effect. Keyless RPC reads back status/phone_numbers and only then returns verified=true. High-level status commands enforce next_statuses. Clear rejects finalized contacts before any removal; deleted historical rows remain. Terminal repeated clear/cancel are no-ops. The API's physical DELETE returned 405; audio preview is deliberately gated because it initiates calls.

Production direct probes established valid future creation and contact/employee PUT, and the actual CLI established contact RPC addition/removal and cancellation. The sole authorized residue is cancelled and has no active contacts. Read/import/stop-list and keyless listing have command-level production coverage. Fresh lifecycle writes have a separate opt-in/journal and are not automatically repeated. See [coverage and proof limits](research/06-autodial-coverage.md).

## Private employee operations

`staff` provides current-state employee cards, group catalog/membership, three
softphone switches and SIP line registration/recent rows through the cabinet REST
API. Patches preserve the fresh writable DTO, dispatch once and verify requested
effects by exact-ID read-back. Explicit safe projections exclude SIP credentials,
locators, IPs, contact details and arbitrary response fields. Existing generated
Data API commands are unchanged. See the [coverage matrix](research/10-employees-coverage.md)
for source evidence, read-only live verification and explicit deferrals (notably
registration reset, credential rotation, SIP reassignment, roles/licenses and group
CRUD). No production employee write was performed for this feature.

## Softphone onboarding (2026-12-14)

`staff onboard` creates or completes an employee for the UIS Softphone through
documented Data API writes (`create.employees`, `update.employees`,
`create.sip_lines`) plus cabinet writes: card credentials and role, licences,
telephony and click-to-call auto-answer. The Data API `operator` block is not
used: the account has no «Консультант» component and UIS refuses the whole call.
The cabinet wire contracts (card credentials, `employee-license`, `billing/limit`,
telephony activation, the role wiped by a save without `app_role_id`) were
established live in Medivey on 2026-12-14 while onboarding five operators;
uis-cli mirrors them with fixture tests and no new production write. The standard comes from read-only
production observation of all employees and the 17 softphone operators' cabinet
cards. `--check` was verified live and read-only against three production
operators (ready, partially configured, legacy without a SIP line). No
production employee was created or changed for this feature; the first live
create remains an explicitly authorized step. Medivey ships the same standard in
its `/cc` user card and `medivey cc user uis-softphone`.

## Operator comparison (2026-11-10)

Private search adds opt-in analysis fields and bounded multi-page collection.
Live reads confirmed `call_type.value_id=auto_out_calls` while MAV was `Нет` on
the same calls. The offline helper compares explicitly bound employee identities
with existing Medivey snapshots, checks dates/duplicates/coverage and exposes
source counts separately from map transfers. It does not establish per-call
links from masked phones or restore unavailable historical membership.
See [the command recipe and limits](OPERATOR_COMPARISON.md).

- **Recording link:** `recording link ID --leg N --audience-approved` verifies a complete credential-free download before explicitly disclosing one provider recording capability. Exact expiry is unknown (provider retention); see [the disclosure contract](RECORDING_LINKS.md). Ordinary downloads still suppress locators.
