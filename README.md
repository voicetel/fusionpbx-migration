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

    cmd/fusion-migrate       migration assistant CLI (ingest → model → map → media → report → verify)
    cmd/fusion-runtime       VoiceML webhook service interpreting migrated configs
    internal/ingest          DB/dump readers, version detection, table snapshots, audio extraction
    internal/model           normalized intermediate representation (IR)
    internal/mapping         IR → VoiceML resource provisioning
    internal/media           S3 upload of database-extracted audio, migrated_url write-back
    internal/report          migration report generation
    internal/runtime         dialplan/IVR/call-flow interpreter → TwiML
    internal/verify          offline scenario replay and TwiML golden comparison
    scenarios/reference      shipped reference scenario suite (ir.json + cases/*.json)
    docs/mapping-matrix.md   FusionPBX feature → VoiceML mechanism matrix
    docs/cutover-runbook.md  per-site migration and cutover procedure

## Pipeline

1. **ingest** — detect FusionPBX version (from `v_default_settings` /
   `v_vars`), read every `v_*` table into JSON snapshots. Works against a live
   connection or a restored dump; the two are indistinguishable downstream.
2. **model** — build the normalized IR: domains, extensions, destinations,
   dialplans (+details), IVR menus, ring groups, call flows, time conditions,
   call-center queues/agents/tiers, conference centers, gateways, voicemails,
   recordings, follow-me, call blocking, music on hold, PIN numbers, ACLs.
3. **map** — provision VoiceML resources via the tenant REST API and emit the
   fusion-runtime config document for rule-driven features.
4. **media** — `fusion-migrate media --ir ir.json --snapshot snapshot/
   --bucket <bucket> --region <region> [--prefix <prefix>]` uploads the
   database-held audio extracted at ingest (voicemail greetings and messages,
   mailbox names, the recording library) to S3 and records each `migrated_url`
   in the IR. Filesystem-held media (for example `recordings/` and `storage/`
   trees outside the database) are copied and URL-mapped separately — see
   `docs/cutover-runbook.md` step 6.
5. **runtime** — `fusion-runtime` serves as the VoiceUrl/webhook for migrated
   numbers: it resolves the inbound destination, walks the migrated dialplan,
   and returns TwiML that VoiceML's interpreter executes. It verifies
   `X-Twilio-Signature` with the tenant API key (`--auth-token-file` or
   `$FUSION_RUNTIME_AUTH_TOKEN`), and persists call-flow/follow-me toggles in
   `--state-file`. One process can serve several tenants (repeat `--config`,
   routed by domain UUID), and `--store=postgres` keeps sessions and toggles
   in PostgreSQL so a restart, deploy or second instance keeps calls alive —
   see `docs/runtime-deployment.md`.
6. **report** — per-feature status with manual follow-ups (voicemail audio,
   hardware phone re-provisioning, fax, presence/BLF).
7. **verify** — `fusion-migrate verify --suite scenarios/reference` (or
   `make verify`) replays the scenario suite against the runtime interpreter
   and compares the emitted TwiML against the pinned golden expects.

## Known gaps and approximations

See `docs/mapping-matrix.md` for the full matrix. Headlines:

- **Voicemail** migrates as TwiML composition, not as a native platform
  feature. Shipped in v0.1.0–v0.2.1: mailbox configuration, greetings and
  existing messages are copied as data; going-forward calls get a greeting plus
  `<Record>` (the recording lands in the platform's Recording resource);
  `*97` retrieval plays migrated messages, and `fusion-migrate media` uploads
  their audio to S3. Since task #12, messages recorded *after* cutover are
  also retrievable: the `<Record>` action callback files the platform
  recording into a mailbox index (state file) and `*97` lists and plays it
  from its platform URL — live playback of that URL additionally needs the
  platform to authorize its own `<Play>` fetch of Recording URLs
  (callBroadcast #832); until then such messages are audible as their filed
  transcription (the deposit wires the transcription callback). There is no
  native mailbox system or server-side email delivery; deleting from `*97`
  hides a message and keeps the platform recording, and the message-waiting
  lamp has no VoiceML equivalent (platform question: callBroadcast #833).
  Email delivery remains the customer's own recording-callback wiring.
- **Hardware desk phones** are no longer an unsupported dead end: VoiceML Apps
  serves desk phones from a FusionPBX-compatible template corpus (387
  vendor/family models), with FusionPBX-compatible provisioning URLs and
  keys/settings. The migration of the FusionPBX device inventory (devices,
  lines, keys, settings, profiles) is being added in tasks #1–#3; `map` does
  not yet create desk-phone records automatically (task #3 is blocked on a
  machine write endpoint in apps.voiceml.org). Phones still require
  re-provisioning with the migrated credentials and provisioning URL.
- **Fax**, **operator panel / BLF / presence**, **meetings (video)** remain
  gaps.
- **Gateways/BYO trunks** — VoiceML now carries BYOC trunks
  (`<Number byoc="…">`, `POST /Calls Byoc=`, conference participants; v1
  `/ByocTrunks`, `/ConnectionPolicies`, `/SourceIpMappings`), so a gateway can
  be mapped to a BYOC trunk instead of falling back to VoiceML's carrier.
  `fusion-runtime` does not yet emit `<Number byoc>` for mapped gateways
  (tracked as task #10); today gateway bridges dial as plain numbers over the
  VoiceML carrier.

## Reference install

`www.pbx.voicetel.com` is the first migration target and the schema reference.
It runs FusionPBX `ce872e84` (2020-02-10, `git describe` `4.4.0-5098` — the
"4.5" development line between tags 4.4.1 and 5.0.1, not a 5.0.x tag), which is
the supported floor of the version range above. HTTPS reachable; SSH/DB access
path still to be arranged with the operator (live validation is task #19).
