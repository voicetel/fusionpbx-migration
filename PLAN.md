# Project plan

## Phase 0 — Scaffold (done with initial commit)

Repo, plan, mapping matrix, compiling skeleton.

## Phase 1 — Ingest

Reader core that produces JSON snapshots of every `v_*` table.

- Sources: live PostgreSQL (`pgx`), live SQLite (`modernc.org/sqlite` or
  `mattn/go-sqlite3`), restored `pg_dump` (restore to ephemeral PG or parse
  plain-format dumps), copied `.db` sqlite file.
- Version detection: `v_default_settings` (`software_version`) with fallback
  fingerprinting (table/column presence, e.g. `v_xml_cdr_json` ⇒ ≥5.6,
  `v_providers` ⇒ ≥5.4-era, `v_email_logs` ⇒ ≤ baseline-era). The reference
  install predates tagged 5.x (commit `4.4.0-baseline`, 2020-02-10), so detection
  must handle untagged development-line versions: record the raw
  `software_version` plus a fingerprint verdict, never assume a tag.
- Schema is read from the database itself (`information_schema` /
  `sqlite_master`) — never hardcoded per version; drift across 5.0→5.6 is
  additive, verified by table-list diff.
- Snapshot format: `snapshot/<table>.json` (array of row objects, columns as
  strings — FusionPBX stores most values as text).
- Output is version-stamped: `snapshot/meta.json` {version, backend, domain
  count, captured_at}.

Deliverable: `fusion-migrate ingest --source <dsn|file> --out <dir>`; run
against a dump of the reference install (pbx.example.com, `4.4.0-baseline`).

## Phase 2 — Model (IR)

Typed intermediate representation in `internal/model`, built from snapshots.
Priority tables (call-handling core):

domains, extensions, destinations, dialplans + dialplan_details, ivr_menus +
ivr_menu_options, ring_groups + ring_group_destinations + ring_group_users,
call_flows, time_conditions, call_center_queues + call_center_agents +
call_center_tiers, conference_centers + conference_rooms, gateways, voicemails
(+ greetings metadata), recordings, follow_me + follow_me_destinations,
call_block, music_on_hold, pin_numbers, access_controls + access_control_nodes,
number_translations, users/groups (report-only).

Rules:
- Everything keyed by FusionPBX UUID; the IR keeps original UUIDs so runtime
  state and reports can round-trip.
- Domain-scoped throughout (FusionPBX is multi-domain; VoiceML tenant =
  domain, SIP domain label derived from it).
- Unparsed dialplan actions/conditions are kept verbatim, never dropped; the
  interpreter decides at call time what it can honor.

Deliverable: `fusion-migrate model --snapshot <dir> --out <ir.json>` +
validation report (unknown tables/columns, dangling references).

## Phase 3 — Map (VoiceML provisioning)

`internal/mapping` provisions via the tenant REST API (AccountSid + API key):

1. SIP Domain per FusionPBX domain; Credential List + Credentials per
   extension (username/password/outbound caller-ID strategy per the platform
   identity model — credential-list `friendly_name` E.164 = trunk identity;
   per-extension CID stays runtime-side).
2. Phone numbers: create IncomingPhoneNumbers for migrated DIDs (operator
   ports the numbers/carrier separately — the tool points VoiceUrl at
   fusion-runtime).
3. Applications: one per migrated domain (VoiceUrl → fusion-runtime
   `/domain/<uuid>/voice`).
4. Queues/Conferences: created lazily by runtime on first use (VoiceML
   auto-creates on `<Enqueue>`/`<Conference>`); mapping records the names.
5. Everything else → the runtime config document (`runtime.json`):
   dialplans, IVRs, call flows, time conditions, ring groups, follow-me,
   forwarding, blocking, MOH playlists, PINs.

Idempotent: every create is recorded in a state file keyed by FusionPBX UUID;
re-runs update instead of duplicating. Teardown-by-state supported.

Deliverable: `fusion-migrate map --ir <ir.json> --api <base> --account <sid>
--key <key> --state <state.json> [--dry-run]`.

## Phase 4 — fusion-runtime

Webhook service (`cmd/fusion-runtime`), the fidelity heart of the project:

- Loads `runtime.json` (hot-reload on migration re-runs).
- `POST /domain/:uuid/voice` — inbound VoiceUrl: resolves destination
  (DID → `v_destinations` equivalent), walks the public/default dialplan
  (conditions: caller-id, destination_number regex, time; actions: bridge,
  transfer, ivr, ring_group, voicemail, hangup, set-var…), emits TwiML.
- Action coverage ladder: bridge→`<Dial>`, ivr→`<Gather>`+submenu state,
  ring_group→`<Dial>` multi-child, queue→`<Enqueue>`/agent dispatch,
  conference→`<Dial><Conference>`, voicemail→`<Record>`+store,
  hangup→`<Hangup>`/`<Reject>`, playback→`<Play>`/`<Say>`,
  set/export vars→interpreter variable table, transfer→`<Redirect>`.
- Per-call state (call-flow position, gather retries, variable table) kept
  keyed by CallSid, with TTL.
- Unsupported actions: logged + reported (never silently dropped), default
  continuation matches FusionPBX's break/inline semantics as closely as
  TwiML allows.

Deliverable: runtime passing scenario tests replayed from the reference
install's real dialplan (golden TwiML assertions).

## Phase 5 — Media migration

- Recordings library + IVR greetings/announcements + MOH files → S3 bucket
  (or platform media store), URL rewrite table into `runtime.json`.
- Voicemail message audio (if the operator wants history) → archive export.
- Source access: rsync/scp of `/var/lib/fusionpbx/recordings`,
  `/var/lib/fusionpbx/storage` — arranged per site.

## Phase 6 — Report & verification

- `fusion-migrate report`: per-feature status (migrated / approximated /
  not-migratable + why), device re-provisioning list, manual follow-ups.
- Verification harness: for N representative scenarios (direct extension
  call, IVR path, ring group, time-condition branch, queue, conference,
  voicemail fallback), place equivalent calls against the source FusionPBX
  and the migrated VoiceML tenant and compare observable behavior (answers,
  prompts, DTMF paths, terminal states).
- Cutover runbook per site (number porting/carrier switch is out of scope of
  the tool, in scope of the runbook).

## Ordering & dependencies

P1 → P2 → P3/P4 (parallelizable) → P5 → P6. The reference install's dump
(P1 input) gates everything; DB access to pbx.example.com is the first
operator-side dependency.

## Out of scope (unless the operator reopens)

- FusionPBX older than `4.4.0-baseline` (2020-02-10), the reference install's floor.
- Number porting / carrier migration mechanics.
- Reimplementing fax, presence/BLF, operator panel, meetings on VoiceML.
- callBroadcast platform changes — if gaps justify new platform features
  (voicemail being the obvious candidate), those become separate callBroadcast
  MCP tasks.
