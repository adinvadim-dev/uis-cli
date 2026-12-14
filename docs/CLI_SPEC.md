# CLI_SPEC — `uis`

Status: frozen 2026-10-29 from to-cli research + user priorities (grilling skipped).

## Name

`uis` — command-line client for UIS / CoMagic: private cabinet support and call workflows, plus the public Data API.

## One-liner

Search and detail calls, manage UIS tech-support tickets, and call the Data API — safely for humans and agents.

## USAGE

```text
uis [global flags] <command> [subcommand] [args]
```

## Command tree

```text
uis auth login|status|logout|refresh
uis auth export --out FILE   # stored private session → new 0600 file
uis account add|list|show|use|remove|doctor
uis capability list|probe

uis support sync|status|doctor
uis support ticket list|show|search|create|reply|close|reopen
uis support topic list
uis support contact list

uis calls search|show|legs|comment|tag
uis filters list|show|rapid
uis reports list

uis balance show
uis recording download
uis recording link

# Existing generated Data API surface (kept)
uis <resource> <action> ...
uis call <method> [--param|--params-json]
uis config path|show|set
uis completion bash|zsh|fish|powershell
```

Commands may appear in help before their adapter is fully live. An unavailable live command fails closed with `capability_unavailable` (exit 7), never with a guessed request.

## Global flags

| Flag | Contract |
| --- | --- |
| `--account NAME` | Select local account profile. Falls back to `UIS_ACCOUNT`. No prompt for account name. |
| `--json` | Exactly one versioned JSON success or error envelope. Mutually exclusive with `--plain`. |
| `--plain` | Stable line-oriented text. Mutually exclusive with `--json`. |
| `--no-input` | Disable all prompts and interactive login. |
| `-n`, `--dry-run` | Local validation + redacted plan only. Zero network, credential_process, captcha, or session I/O. |
| `-f`, `--force` | Satisfy confirmation for a requested mutation. Never bypasses auth, capability, identity, drift, timeout, or redaction checks. |
| `--no-color` | Disable ANSI color (also off for non-TTY, `NO_COLOR`, `TERM=dumb`). |
| `--timeout DURATION` | Bound one network operation. Default `30s`; must be `>0` and `≤5m`. |
| `-q`, `--quiet` / `-v`, `--verbose` | Less / more stderr diagnostics. |
| `-h`, `--help` / `--version` | Help / version on stdout. |

## I/O contract

- **stdout:** primary data (human table/KV, `--json` envelope, or `--plain` lines).
- **stderr:** diagnostics, progress, confirmations prompts, errors when not using `--json` (JSON errors still go to stdout as the single envelope).
- Secrets, cookies, CSRF, bearer tokens, raw provider error bodies, phone numbers in verbose logs: never printed.

### JSON envelope

Success:

```json
{
  "ok": true,
  "schemaVersion": "uis.cli/v1",
  "command": "calls show",
  "data": {}
}
```

Error:

```json
{
  "ok": false,
  "schemaVersion": "uis.cli/v1",
  "command": "support ticket create",
  "error": {
    "code": "outcome_unknown",
    "message": "human-safe summary",
    "details": {}
  }
}
```

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Generic execution failure |
| 2 | Invalid usage / validation |
| 3 | Authentication required / expired |
| 4 | Permission denied |
| 5 | Not found |
| 6 | Provider / HTTP / API error |
| 7 | Capability unavailable / contract drift / unsupported |
| 8 | Rate limited |
| 9 | Mutation `outcome_unknown` (dispatch may have occurred) |
| 10 | Confirmation required (`--no-input` without `--force`) |

Legacy codes 10–12 from the earlier Data API client are remapped into this table; keep a compatibility note in CHANGELOG.

## Safety rules

- Classify by method semantics, not HTTP verb (Data API uses POST for reads).
- **Retries:** automatic retries only for classified reads. Mutations are sent once.
- After possible dispatch: bounded read-after-write; if ambiguous → `outcome_unknown` (exit 9), never blind retry.
- Destructive or externally disclosing mutations need TTY confirmation or `--force`.
- `--dry-run` never starts `credential_process`, captcha, browser, or network.
- Session refresh must not replay a compound mutation callback (do not copy Medivey’s `withUisPrivateSession` whole-callback replay around writes).

## Domain commands

### `auth` / `account` / `capability`

See [AUTHENTICATION.md](AUTHENTICATION.md).

### `support`

Private cabinet support (`infopin` on the go/comagic API host). Customer chats are out of scope.

| Command | Behavior |
| --- | --- |
| `support sync` | Network sync into local crawlkit archive (tickets + comments). |
| `support status` | Local freshness / checkpoints / degraded flags. |
| `support doctor` | Credential presence, session principal, archive health (no secret values). |
| `support ticket list` | **Local** by default (archive). `--live` forces network list. Filters: `--status`, `--query`, `--limit`, `--page`. |
| `support ticket show <id>` | Local by default; `--live` refreshes that ticket + thread. |
| `support ticket search <query>` | Local FTS over archived subject/body. |
| `support ticket create` | Two-step: create ticket then initial comment (+ optional `--attachment`). Requires topic + contact/phone/email IDs or interactive pickers. Message via `--body` / `--file` / stdin (exactly one). Max context 500 chars (cabinet UI limit; fail closed if exceeded unless server probe raises it). |
| `support ticket reply <id>` | Comment + optional attachments. |
| `support ticket close <id>` | PUT status close intent; reconcile stored status names. |
| `support ticket reopen <id>` | PUT reopen; respect 14-day UI rule as soft client check, report server refusal. |
| `support topic list` | Live topics (`tech-support-web-type`, available). |
| `support contact list` | Live contacts for ticket create. |

Create/reply/close/reopen: confirm or `--force`. Dry-run shows account, topic/contact IDs, attachment count — does not read attachment bytes.

Never fabricate ticket IDs (ignore cabinet `Date.now()` fallback). Require provider `id` before step-2 comment.

### `calls`

| Command | Behavior | Network |
| --- | --- | --- |
| `calls search` | Quick search: `--id`, `--phone`, `--from`, `--till`, `--direction`, `--lost`, `--transfer`, `--employee-id`, `--virtual-number`, `--scenario-id`, `--limit`, `--offset`, `--filter-json`. Defaults to bound private cabinet report; `--source dataapi` retains `get.calls_report`. `--source private` requires cabinet JWT. Private `--employee` / `--scenario` use catalog names; numeric ID flags require Data API. `--sort call_start_date_time|communication_id --order asc|desc` are private-only. | Live |
| `calls show <session-id>` | Private `call_details_data` when private session available; else reduced Data API fallback with explicit `source` provenance. `--date-hint` optional. | Live |
| `calls legs <session-id>` | `get.call_legs_report` filtered by `call_session_id` within date window. | Live |
| `calls comment <session-id>` | `create.communication_comment` once; confirm text. | Live mutation |
| `calls tag <session-id> --add|--remove <tag-id>` | `set`/`unset.tag_communications`; confirm. | Live mutation |

Recording playback URLs stay inside adapters except the explicit audience-approved `recording link` disclosure path (see [recording links](RECORDING_LINKS.md)); `recording download <communication_id> --output PATH [--leg all|N]` writes bytes to an explicit path after identity checks (implemented; see README “Recordings”).

### `filters` / `reports`

| Command | Behavior |
| --- | --- |
| `filters list --report-type T` | `get.report_filters` |
| `filters rapid --report-type T` | `get.report_rapid_filters` when available; else capability_unavailable |
| `filters show` | Saved custom filters read (`get.custom_filters`) when available |
| `reports list` | `get.reports_list` |

Creating/deleting saved filters and `set.report_state` are **out of v1 command tree** (deferred mutations).

### Secondary reads

- `balance show` — private directory balance.
- Generated Data API resource commands remain available.

## Config / env precedence

flags > env > project config > user config > defaults

Env (non-secret):

- `UIS_ACCOUNT`
- `UIS_CONFIG`
- `UIS_HOST` / `UIS_API_VERSION` (Data API)
- `UIS_TIMEOUT` / `UIS_RETRIES` (retries apply to reads only)

Secrets never via flags. See AUTHENTICATION.md.

## Completion

`uis completion <shell>` prints a script to stdout.

## Examples

```bash
uis account doctor
uis auth login          # interactive private + data-api routing as configured
uis --json calls search --phone 79001234567 --from "2026-10-01 00:00:00" --till "2026-10-29 23:59:59"
uis calls show 5525810772
uis calls legs 5525810772 --from "2026-10-20 00:00:00" --till "2026-10-29 23:59:59"
uis support sync
uis support ticket list --status open
uis support ticket show 12345
uis --dry-run support ticket create --topic-id 1 --contact-id 2 --phone-id 3 --email-id 4 --file ./msg.txt
uis --force support ticket reply 12345 --body "Нужен статус по инциденту"
uis filters list --report-type calls
uis --json call get.calls_report --params-json '{"date_from":"...","date_till":"...","limit":10}'
```

## Deferred (named)

- Account-wide CDR / communications crawl archive
- Customer chat archive
- Support rating; creating contacts/phones/emails from support flow
- Sales tags; tag dictionary CRUD; recognition tasks
- Saved-filter create/delete; report-state writes; export/scheduled-export/Google Sheets
- Call API originate/transfer control plane
- Public `create.tech_support_ticket` as general support path

## Private call search extension (2026-10-30)

Search and filters/reports discovery accept `--source auto|private|dataapi`. Auto selects an existing bound private session; private auth/provider/schema errors never silently fall back. Search source is `private.report_constructor`; discovery source is `private.cabinet_rpc` (RPC host with cabinet JWT, no API key). Private filter-json uses the catalog's cabinet schema. Empty search is success, possibly with unknown total. A page is bounded and has no snapshot guarantee. Dry-run never reads sessions: explicit private describes its private query; auto retains the legacy Data API-compatible plan without resolving its runtime source. See [live findings](research/05-private-call-search-live.md) and README for values, paging and identity limits.

## Autodial extension (2026-10-30)

`autodial list|get|statuses|calls|subscribers|employees|stop-list|export|validate` uses the private supervisor surface with cabinet JWT; no automatic fallback to advertising campaigns or Data API. `get`, `calls`, `subscribers`, `update`, `status`, `delete` require a positive campaign ID. List/export/validate inputs use `--payload-file`; plans omit payload values and never resolve sessions. List requires explicit ordered cabinet dates. Outputs use the standard envelope with `source=private.supervisor`, scrubbed data, and completeness limitations.

`create|update|status|clear` and status aliases `start|pause|resume|stop|cancel|complete|schedule` are confirmed mutations with preflight and read-back verification. `status` takes a payload containing only status; aliases accept no payload. Create requires contacts, employees, caller rule/reference and future account-local begin_date. Planned edits accept only contacts/employees. Clear logically removes eligible rows, retaining history. `listen` stays dry-run-only (exit 7 on dispatch); `delete` is capability-unavailable. Import parses CSV/XLSX without saving; --input-file is bounded to 10 MiB, dry-run reads no bytes. Catalogs caller-rules/numbers/groups, scenarios use supervisor; caller-lists uses private.comagic; media/schedules/timezone use private.cabinet_rpc. All use the standard envelope. See [coverage](research/06-autodial-coverage.md) for payload fields and proof limits.

The four generated `auto-call-*` methods and their low-level `call` equivalents accept `--source auto|private|dataapi`. Auto selects an existing bound cabinet session; only absence permits key-based fallback. Expired/mismatched sessions and provider errors do not silently switch credentials. Private uses cabinet JWT against RPC, strips access_token, and preserves the result's data/metadata shape with source=private.cabinet_rpc. Write confirmation precedes dispatch; preflight checks the configured binding/authenticated support read. Ambiguous writes return outcome_unknown and are never replayed. Explicit private routing of unrelated low-level methods is unavailable. No API key is required for the cabinet route; write entitlement is not implied by successful reads.

Private `autodial exclude|include --payload-file JSON` are enabled mutations with confirmation, binding/authentication preflight, one POST/DELETE with numa in the query, HTTP 204 acknowledgement and read-after-write verification. A missing/failed read-back, unexpected successful acknowledgement or ambiguous transport failure returns outcome_unknown (9), without repeating the write. Dry-run remains value-redacted and does not read sessions.

## Cabinet staff (current-state operations)

`uis [--account ACCOUNT] [--json|--plain] staff` uses the promoted private session.
The existing generated employee/SIP Data API commands keep their old contract.

```text
staff employees list
staff employees get ID
staff employees groups ID
staff employees update ID --payload-file FILE
staff groups list
staff groups get ID
staff softphone get ID
staff softphone update ID --payload-file FILE
staff sip-lines list [--employee-id ID]
staff sip-lines get ID
staff sip-lines update ID --payload-file FILE
staff licences ID
staff licences set ID [--va on|off] [--call-center on|off]
staff limits
staff onboard …   (see Softphone onboarding below)
```

Every read is live and carries source/observation time. Lists fetch the cabinet's
whole array; SIP employee filtering is local. IDs are canonical positive integers.
No secrets are printed, even in JSON. No raw-output escape hatch exists.

Employee patch fields: `first_name`, `last_name` (nonempty), `description`, `email`,
`phone` (strings), `schedule_id`, `main_staff_group_id` (positive numeric ID/null),
`staff_group_ids` (unique numeric IDs; empty array clears membership).
Softphone patch fields: `is_need_hide_numbers`,
`is_click_to_call_auto_answer_enabled`, `is_out_calls_auto_answer_enabled`
(booleans). SIP patch fields: `state` (`active` or `manual_lock`),
`channels_count` (1 or 2), `is_multiterminal` (boolean).

Updates accept exactly one JSON object, ≤1 MiB, with no unsupported fields.
`--dry-run` validates without config/session/credential/network I/O and reports
field names, verb/path and read-back requirement, never values. Live writes require
confirmation or `--force`; `--no-input` fails without it. A fresh GET supplies an explicit writable DTO merged
with the narrow patch; auth/credential/computed fields are excluded. Unknown
nested writable fields fail before dispatch. One PUT is dispatched, then a
bounded fresh GET verifies requested effects and unchanged rights/ownership/settings. Unchanged patches are verified no-ops. Cancellation/ambiguous dispatch
never resends the mutation. Exit 9 means unknown outcome: re-read the same ID
before retrying. Other errors use the existing CLI exit taxonomy/envelope.
See [coverage and deferrals](research/10-employees-coverage.md).

### Softphone onboarding

```text
staff onboard --email EMAIL --last-name NAME [--first-name NAME] --group-id ID [--group-id ID] --virtual-number 7XXXXXXXXXX [--password-file FILE] [--call-center-licence]
staff onboard --employee-id ID [--group-id ID] [--virtual-number 7XXXXXXXXXX] [--reset-password] [--password-file FILE] [--call-center-licence]
staff onboard --check (--employee-id ID | --email EMAIL) [--group-id ID]
```

Creates or completes one employee for the UIS Softphone, combining the Data API
key and the promoted private session. The standard was observed on the 17
operators already working in the softphone (2026-12-14): every call type and
direction with `call_recording: all`; workplace login = email with a password
(the Softphone, web RMO and UIS Mobile sign in with it); the `va` licence with
telephony on; an `in_out` SIP line on a fixed virtual number, listed in the
employee phones with 2 channels and 30 s dial time; cabinet card click-to-call
auto-answer on. Hiding numbers, outgoing auto-answer and multiterminal vary per
operator and are never changed. Groups are added, never removed; other phones
are kept.

The account has no «Консультант» component, so the Data API `operator` block is
refused (`parameter_component_disabled`) and never sent. Login and password are set
on the cabinet card (`PUT /common/employee-staff/{id}` with `login`, `password`,
the current `app_role_id` or «Оператор» 230008 for a card without one, and
`is_checked: false`), verified by read-back of the login, the cabinet user behind it
and the role; the Data API `login` mirrors it afterwards.

Steps: create the employee (or fix its call profile/groups) → card credentials →
`va` (and, with `--call-center-licence`, `call_center_employee` when a seat is free;
otherwise a warning) → telephony on → SIP line (UIS may create one itself when `va`
is given; it is read before creating) → phone params → click-to-call auto-answer.
Before any write the command needs the private session (exit 3 with the recovery
command) and a free `va` seat unless the employee already holds it (exit 7).

Each step derives from a fresh read: a rerun continues from the first missing
step, an employee created by an earlier run is found again by its login or, before
credentials are set, by its email; nothing is deleted. One confirmation (or
`--force`) covers the workflow; each write is still sent once. A generated
password is printed once in `softphone_password` (on create, missing credentials
or `--reset-password`) and never stored; on a failure after it was issued the
error points to `--reset-password`. `--password-file FILE` sets a known password
instead (first line, 8–64 characters, never printed; `password_set` reports it);
an existing login keeps its password unless `--reset-password`. `--check` performs
only reads, and without a private session reports the cabinet checks as not
verified. `--dry-run` lists the steps without config, credential or network I/O.

Examples (synthetic IDs; JSON goes in a private local file):

```sh
uis --account medivey --json staff employees get 123
uis --account medivey --json staff employees groups 123
uis --account medivey --json staff softphone get 123
uis --account medivey --json staff sip-lines list --employee-id 123
uis --dry-run --json staff softphone update 123 --payload-file softphone.json
uis --account medivey --force --json staff softphone update 123 --payload-file softphone.json
```

Card writes always resend the current `app_role_id`: a save without it clears the
employee's cabinet role (verified live 2026-12-14). It is the only rights field sent.

### Licences and seats

`staff licences ID` reads every licence flag of one employee from
`GET /common/employee-license`; `staff licences set` gives or takes `va`
(«Сотрудник ВАТС», telephony) and `call_center_employee` («Сотрудник КЦ», the
autodial operator directory) with one `PUT /common/employee-license/-1` carrying the
employee's full flag map, verified by read-back. Giving needs a free purchased seat
(`GET /billing/limit`: `value` = purchased, `real_value` = used); without one the
command exits 7 (`staff_no_seat`) before any write. Seats are never bought here:
billing counts purchased seats, so reassigning within that count is free.
`staff limits` shows purchased/used/free for both pools.

Write compatibility limit: the frontend submits a full form; the server's minimal
required DTO and omission semantics have not been verified by a live write. The
CLI excludes auth/credential fields and checks unchanged rights/configuration in
read-back. A rejection or unrelated change is a blocker, not permission to resend
a wider payload. No version/ETag concurrency contract was observed; the initial
GET minimizes stale state but cannot prevent a simultaneous cabinet edit.

## Operator analysis fields and bounded private paging

`calls search --source private --analysis` adds `call_talk_duration`,
`call_total_duration`, `call_type` and `is_mass_auto_call_enabled` to the existing
field projection. The raw MAV flag is not a classifier. `--all` requires explicit
`--from` and `--till`, without `--date-hint`, and accepts `--max-pages 1..100`
(default 25). It has independent 50,000-row and 150-second bounds. Complete
coverage requires offset zero and exhaustion of the stable reported total;
page/row caps return an incomplete result and `next_offset`. Without `--sort`,
`--all` pages by `communication_id asc`: start time is not unique, so offset pages
over it repeat or skip calls. Drift, duplicate IDs and short pages fail closed
with exit 7; JSON keeps the generic exit-7 message and names the case in
`error.details.reason` (`population_changed`, `repeated_communication_id`,
`count_mismatch`, `short_page`) with `pages_read`, `rows_discarded` and `hint`. `--slice <duration>` (with `--all
--source private` only; whole minutes, ≥1m, ≤744 windows; no `--offset`) splits
the closed window into consecutive closed sub-windows, reads each with its own
150-second budget and `--max-pages`, retries a window once on `cabinet_transport`,
`cabinet_response_size` or an exit-7 unstable reason, and fails the whole command
with `details.failed_slice` and `windows_completed` if the retry fails. The
output keeps the `--all` shape; rows are deduplicated by `communication_id`,
`query_scope.slice` names the slice, and `coverage` adds `windows`,
`empty_windows`, `retried_windows`, `duplicates_removed` and per-window `slices`
(an empty window without a provider total counts as covered). Source fallback and implicit refresh remain
unavailable for these flags. Dates keep literal cabinet wall-time semantics.
The [employee comparison recipe](OPERATOR_COMPARISON.md) and linked offline
helper explain two-CLI identity binding and the separate populations.
