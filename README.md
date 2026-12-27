# fusionpbx-migration

Migration assistant that reads a FusionPBX installation's full configuration and
recreates the same features and functionality on the VoiceML platform
(Twilio-compatible voice on FreeSWITCH/OpenSIPS).

## Scope (operator decisions, 2026-12-08)

- **Versions:** the range is
  [`ce872e84`…master](https://github.com/fusionpbx/fusionpbx/compare/ce872e8480e651e2cec3112cadd0f2110e2cf2ec...master).
  The floor is the exact commit running on the reference install
  `www.pbx.voicetel.com`: `ce872e84` (2020-02-10, `git describe` =
  `4.4.0-5098`, the "4.5" development era between tags 4.4.1 and 5.0.1 —
  confirmed by matching the live login page's asset fingerprints:
  jquery-3.4.1, tempusdominus, `themes/default/css.php`). The ceiling is
  master (5.6+). Across that whole range the `v_`-prefixed schema drifts only
  additively (98 → 99 declared tables; 6 removed, 7 added; every core
  call-handling table unchanged) on PostgreSQL or SQLite, so one
  introspection-based reader covers everything.
- **Input:** live database connection (PostgreSQL or SQLite) *or* dump files
  (`pg_dump` output, `.db` sqlite file), through the same reader core.
- **Fidelity:** runtime interpreter. Dialplans, IVRs, call flows, time
  conditions and other rule-driven features migrate **as data**; a VoiceML
  webhook service (`fusion-runtime`) evaluates the rules per call and emits
  TwiML. No lossy static compilation.
- **Output:** VoiceML resources created through the tenant REST API (SIP
  domains, credential lists, phone numbers, applications, queues, conferences),
  fusion-runtime configuration, migrated media (recordings, greetings,
  announcements), and a migration report listing everything that migrated,
  partially migrated, or could not migrate.

## Layout

    cmd/fusion-migrate       migration assistant CLI (ingest, model, map, codes, devices, media, report, status, teardown, verify)
    cmd/fusion-runtime       VoiceML webhook service interpreting migrated configs (multi-tenant, optional shared store)
    internal/ingest          DB/dump readers, version detection, table snapshots, audio extraction
    internal/model           normalized intermediate representation (IR), domain selection, device inventory
    internal/mapping         IR → VoiceML resource provisioning, adoption, codes, status, teardown
    internal/devices         FusionPBX desk-phone translation and VoiceML Apps import
    internal/media           S3 upload of database-extracted audio, migrated_url write-back
    internal/report          migration report generation
    internal/runtime         dialplan/IVR/call-flow interpreter → TwiML
    internal/verify          offline scenario replay and TwiML golden comparison
    scenarios/reference      shipped reference scenario suite (ir.json + cases/*.json)
    docs/mapping-matrix.md   FusionPBX feature → VoiceML mechanism matrix
    docs/devices.md          desk-phone model, translation rules, import and teardown
    docs/runtime-deployment.md  running fusion-runtime (multi-tenant, PostgreSQL store)
    docs/cutover-runbook.md  per-site migration and cutover procedure

## Pipeline

1. **ingest** — detect FusionPBX version (from `v_software.software_version`,
   left blank when that table or row is absent; there is no schema
   fingerprinting fallback), read every `v_*` table into JSON snapshots. Works
   against a live connection or a restored dump; the two are indistinguishable
   downstream.
2. **model** — build the normalized IR: domains, extensions, destinations,
   dialplans (from dialplan_xml + details), IVR menus, ring groups, call flows,
   time conditions, call-center queues/agents/tiers, conference centers,
   gateways, voicemails, recordings, follow-me, call blocking, music on hold,
   PIN numbers, ACLs, and the desk-phone inventory (devices, lines, keys,
   settings, profiles). `--domain <name,...>` builds one IR for the named
   FusionPBX domains (one per VoiceML account for multi-customer installs).
3. **map** — provision VoiceML resources via the tenant REST API (validating
   credentials/domain labels first, adopting resources that already exist,
   optionally generating missing/weak SIP passwords with `--generate-passwords`,
   setting `--client-domain`, `--list-caller-id`, `--map-acl`, and
   `--map-gateway`), and emit the
   fusion-runtime config document for rule-driven features. `--check-tenant`
   previews what would be adopted. A credential's app sign-in code is minted by
   `fusion-migrate codes`; desk phones are imported by `fusion-migrate devices`
   (next step).
4. **codes / devices** — `fusion-migrate codes --ir ir.json --state state.json
   --out codes.csv` creates one single-use VoiceML app sign-in code per migrated
   extension (run close to cutover; 30-day expiry; `--renew` replaces valid
   codes). `fusion-migrate devices --ir ir.json --state state.json --apps-url
   <apps-host>` translates the FusionPBX device inventory into VoiceML Apps
   desk-phone records (template substitution, profile flattening, lines/keys/
   settings filtering, per-domain provisioning credential) and imports them in
   batches; see `docs/devices.md`.
5. **media** — `fusion-migrate media --ir ir.json --snapshot snapshot/
   --bucket <bucket> --region <region> [--prefix <prefix>]` uploads the
   database-held audio extracted at ingest (voicemail greetings and messages,
   mailbox names, the recording library) to S3 and records each `migrated_url`
   in the IR. `--recordings <dir>` and `--voicemail <dir>` upload from
   copies of FusionPBX's directories, where most installs keep the audio — see
   `docs/cutover-runbook.md` step 6.
6. **runtime** — `fusion-runtime` serves as the VoiceUrl/webhook for migrated
   numbers: it resolves the inbound destination, walks the migrated dialplan,
   and returns TwiML that VoiceML's interpreter executes. It verifies
   `X-Twilio-Signature` with the tenant API key (`--auth-token-file` or
   `$FUSION_RUNTIME_AUTH_TOKEN`), and persists what users change by
   phone (call flows, follow-me, forwarding, do not disturb, agent logins,
   voicemail PINs and greetings) and the voicemail message index in
   `--state-file`. One process can serve several
   tenants (repeat `--config`, routed by domain UUID), and `--store=postgres`
   keeps sessions and toggles in PostgreSQL so a restart, deploy or second
   instance keeps calls alive — see `docs/runtime-deployment.md`.
7. **report** — per-feature status with manual follow-ups (voicemail audio,
   desk phones, codes, fax, presence/BLF, remaining gaps); pass `--state
   state.json` on the IR to include generated passwords and imported devices.
8. **verify** — `fusion-migrate verify --suite scenarios/reference` (or
   `make verify`) replays the scenario suite against the runtime interpreter
   and compares the emitted TwiML against the pinned golden expects.
9. **status / teardown** — `fusion-migrate status` compares the tenant's SIP
   Registrations with migrated extensions (optionally against
   `fs_cli -x "show registrations"` from the source, with `--require` and
   `--watch` to gate cutover). `fusion-migrate teardown` restores phone-number
   routing and deletes what the state ledger records (adopted resources kept
   unless `--include-adopted`).

## Known gaps and approximations

See `docs/mapping-matrix.md` for the full matrix. Headlines:

- **Voicemail** migrates as TwiML composition, not as a native platform
  feature. Shipped in v0.1.0–v0.2.1: mailbox configuration, greetings and
  existing messages are copied as data; going-forward calls get a greeting plus
  `<Record>` (the recording lands in the platform's Recording resource);
  `*97` retrieval plays migrated messages, and `fusion-migrate media` uploads
  their audio to S3. Since v0.3.0, messages recorded *after* cutover
  are also retrievable: the `<Record>` action callback files the platform
  recording into a mailbox index (state file) and `*97` lists and plays it
  from its platform URL, which VoiceML fetches with the call's account
  (callBroadcast #832; not tried on a live call yet). There is no
  native mailbox system or server-side email delivery; deleting from `*97`
  hides a message and keeps the platform recording. The runtime reports each
  mailbox's new and saved messages to VoiceML, which lights the
  message-waiting lamp of phones that subscribe to it (callBroadcast #833; not
  tried with a phone yet).
  Email delivery remains the customer's own recording-callback wiring.
- **Hardware desk phones** are supported: VoiceML Apps serves desk phones from
  a FusionPBX-compatible template corpus (388 catalogue model IDs), with
  FusionPBX-compatible provisioning URLs and keys/settings. `fusion-migrate
  devices` loads the FusionPBX inventory (devices, lines, keys, settings,
  profiles), translates it (substituting disabled/dangling template models,
  flattening profiles, filtering foreign-vendor keys and settings the target
  does not accept, never copying server/proxy fields), sets a provisioning
  credential per domain, and imports the phones through VoiceML Apps in
  batches; every substitution or dropped element is reported per phone. Phones
  still re-provision against the migrated provisioning URL (host changes only);
  ATAs and third-party softphones are configured by hand. See `docs/devices.md`.
- **Fax**, **operator panel / BLF / presence**, **meetings (video)** remain
  gaps.
- **Gateways/BYO trunks** — `map --map-gateway <name>=byoc` sends the calls
  through a FusionPBX gateway to its own carrier over a VoiceML BYOC trunk;
  any other gateway's calls go over VoiceML's carrier. The carrier has to
  admit VoiceML's addresses, since VoiceML neither registers nor answers a
  password challenge. Outbound only, and not over TLS. See the cutover runbook,
  step 3.

## Reference install

`www.pbx.voicetel.com` is the first migration target and the schema reference.
It runs FusionPBX `ce872e84` (2020-02-10, `git describe` `4.4.0-5098` — the
"4.5" development line between tags 4.4.1 and 5.0.1, not a 5.0.x tag), which is
the supported floor of the version range above. HTTPS reachable; SSH/DB access
path still to be arranged with the operator (live validation is task #19).
