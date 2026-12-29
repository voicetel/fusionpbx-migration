# Project plan

Status (reviewed 2026-12-29, after v0.4.3; see CHANGELOG.md):
Phases 0–4 and the offline half of Phase 6 are shipped; Phase 5 covers
database-held audio and leaves filesystem media to the runbook; the live
reference-install run (Phase 1 input and Phase 6 live A/B) is still pending
task #19. Open follow-ups are tracked in the projectMCP `fusionpbx-migration`
project; the phase sections below keep the original design and mark what
shipped.

## Phase 0 — Scaffold (done with initial commit)

Repo, plan, mapping matrix, compiling skeleton.

## Phase 1 — Ingest

Reader core that produces JSON snapshots of every `v_*` table.

- Sources: live PostgreSQL (`pgx`), live SQLite (`modernc.org/sqlite` or
  `mattn/go-sqlite3`), restored `pg_dump` (restore to ephemeral PG or parse
  plain-format dumps), copied `.db` sqlite file.
- Version detection: `v_software.software_version`, recorded as-is and left
  empty when the table or row is absent. There is no schema-fingerprinting
  fallback (`BaselineOK` compares the recorded version string with the
  `4.4.0-baseline` floor; an empty version reports out of range). The reference
  install predates tagged 5.x (commit `4.4.0-baseline`, 2020-02-10), so the raw
  `software_version` is kept rather than assuming a tag.
- Schema is read from the database itself (`information_schema` /
  `sqlite_master`) — never hardcoded per version; drift across 5.0→5.6 is
  additive, verified by table-list diff.
- Snapshot format: `snapshot/<table>.json` (array of row objects, columns as
  strings — FusionPBX stores most values as text).
- Output is version-stamped: `snapshot/meta.json` {version, backend, domain
  count, captured_at}.

Deliverable: `fusion-migrate ingest --source <dsn|file> --out <dir>`; run
against a dump of the reference install (pbx.example.com, `4.4.0-baseline`).
**Status: shipped** (live PostgreSQL, SQLite file and plain `pg_dump`
readers, `v_software` version detection, policy exclusions, base64 audio
extraction).
The run against the reference dump is still pending access (task #19).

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
**Status: shipped** for the call-handling core **and** the device inventory
(v_devices/lines/keys/settings/profiles, #1); unmapped rows/tables and model
warnings are preserved in the IR and listed by `report`. Multi-domain
installs split with `model --domain <name>` (one IR per VoiceML account, #18).

## Phase 3 — Map (VoiceML provisioning)

`internal/mapping` provisions via the tenant REST API (AccountSid + API key):

1. SIP Domain per FusionPBX domain; Credential List + Credentials per
   extension (username/password/outbound caller-ID strategy per the platform
   identity model — credential-list `friendly_name` E.164 = trunk identity;
   per-extension CID stays runtime-side).
2. Phone numbers: look up each migrated DID already owned by the tenant by
   `PhoneNumber` and point its VoiceUrl at fusion-runtime. The tool never
   creates or claims numbers: a DID not on the tenant is skipped until it is
   ported or claimed (operator action, separate from the tool).
3. Applications: one per migrated domain (VoiceUrl → fusion-runtime
   `/domain/<uuid>/voice`).
4. Queues/Conferences: created lazily by runtime on first use (VoiceML
   auto-creates on `<Enqueue>`/`<Conference>`); mapping records the names.
5. Everything else → the runtime config document (`runtime.json`):
   dialplans, IVRs, call flows, time conditions, ring groups, follow-me,
   forwarding, blocking, MOH playlists, PINs.

Idempotent: every create is recorded in a state file keyed by FusionPBX UUID;
re-runs update instead of duplicating. Teardown-by-state supported.

Deliverable: `fusion-migrate map --ir <ir.json> --state <state.json>` (dry run
by default) and with `--execute --base-url <url> --account-sid <sid>
--api-key-file <file> --runtime-base-url <url> [--runtime-out runtime.json]`.
**Status: shipped**: plan, executor and state ledger, input validation,
adoption of existing resources, generated passwords, app provision codes
(`codes`), desk-phone translation/import into VoiceML Apps (`devices`; see
docs/devices.md), host status check (`status`), teardown-by-state (`teardown`),
ACL opt-in, credential-list caller-ID naming, `--client-domain`, and a
`runtime.json` without passwords (it keeps the PINs callers enter).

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
**Status: shipped** (`cmd/fusion-runtime` with signature verification, reload
on SIGHUP, persisted toggles with `--state-file`, and the TwiML action
ladder). Post-cutover voicemail retrieval (#12) shipped on task-12: the
mailbox index in the state file, `*97` merged lists, transcription callback.
Ring-group/follow-me multi-target dialling and the 10-noun `<Dial>` cap
shipped on #11 (oversized simultaneous groups ring in rounds), shared state in
Postgres for several instances on #13, and call recording on #36. Gateway calls
over a BYOC trunk (#10), the post-cutover voicemail retrieval check (#12) and
withheld caller ID (#102) have since shipped. The tracker holds open
follow-ups; the live A/B run (#19) remains blocked on reference-install
access.

## Phase 5 — Media migration

- Recordings library + IVR greetings/announcements + MOH files → S3 bucket
  (or platform media store), URL rewrite table into `runtime.json`.
- Voicemail message audio (if the operator wants history) → archive export.
- Source access: rsync/scp of `/var/lib/fusionpbx/recordings`,
  `/var/lib/fusionpbx/storage` — arranged per site.

**Status: shipped for database-held audio** — ingest extracts base64 media
(voicemail messages/greetings, mailbox names, recording library) to
`snapshot/media/`; `fusion-migrate media --ir ir.json --snapshot snapshot/
--bucket <bucket> --region <region> [--prefix <prefix>]` uploads it to S3 and
writes `migrated_url` into the IR. Recordings and voicemail kept in files are copied from the
FusionPBX host and uploaded with `--recordings <dir>` and `--voicemail <dir>`;
see `docs/cutover-runbook.md`. Hold music is not uploaded.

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

**Status: offline half shipped** — `fusion-migrate report` and the replay
harness `fusion-migrate verify --suite scenarios/reference` (`make verify`)
with the shipped reference suite. The live A/B half against a real FusionPBX
install and VoiceML tenant is still pending access (task #19). The runbook is
`docs/cutover-runbook.md`.

## Ordering & dependencies

P1 → P2 → P3/P4 (parallelizable) → P5 → P6. The reference install's dump
(P1 input) gates full validation; DB access to pbx.example.com is the
first operator-side dependency (task #19). The offline toolchain, mapping,
runtime, media upload and replay verification are already built against
fixtures and the reference suite.

## Out of scope (unless the operator reopens)

- FusionPBX older than `4.4.0-baseline` (2020-02-10), the reference install's floor.
- Number porting / carrier migration mechanics.
- Reimplementing fax, meetings on VoiceML, the operator panel, online/offline
  presence, or the lamps of FusionPBX features (call flow, do not disturb,
  parking, agent status). Desk-phone keys/settings are no longer a dead end on
  the platform (VoiceML Apps provisions desk phones from the FusionPBX
  template corpus, and `fusion-migrate devices` imports the inventory as
  shipped in #1–#3). BLF of extension calls is provided by VoiceML's SIP
  servers (`Event: dialog`, also between phones on different SIP servers; tested
  with test phones, not yet with a migrated phone), so migrated BLF keys need a
  check rather than being a pure gap (#288); the operator panel, online/offline
  presence and feature lamps remain unimplemented.
- VoiceML platform changes — if gaps justify new platform features
  (voicemail being the obvious candidate), those become separate VoiceML
  MCP tasks. Platform capabilities that already exist (BYOC trunks, per-domain
  recording/transfer settings, provision codes, Voice SDK client domains) are
  used where the tracker tasks landed them (provision codes #6, client domain
  selection #18; per-domain recording/transfer intentionally unused, #16;
  gateways `map --map-gateway` #10); of the Voice v2 configuration resources VoiceML
  offers those for recordings, which the migration does not need.
