# fusionpbx-migration

Migration assistant that reads a FusionPBX installation's full configuration and
recreates the same features and functionality on the VoiceML platform
(callBroadcast — Twilio-compatible voice on FreeSWITCH/OpenSIPS).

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

    cmd/fusion-migrate    migration assistant CLI (ingest → model → map → report)
    cmd/fusion-runtime    VoiceML webhook service interpreting migrated configs
    internal/ingest       DB/dump readers, version detection, table snapshots
    internal/model        normalized intermediate representation (IR)
    internal/mapping      IR → VoiceML resource provisioning
    internal/report       migration report generation
    internal/runtime      dialplan/IVR/call-flow interpreter → TwiML
    docs/mapping-matrix.md FusionPBX feature → VoiceML mechanism matrix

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
4. **runtime** — `fusion-runtime` serves as the VoiceUrl/webhook for migrated
   numbers: it resolves the inbound destination, walks the migrated dialplan,
   and returns TwiML that VoiceML's interpreter executes.
5. **report** — per-feature status with manual follow-ups (voicemail audio,
   hardware phone re-provisioning, fax, presence/BLF).

## Known gaps (no VoiceML counterpart today)

See `docs/mapping-matrix.md` for the full matrix. Headlines:

- **Voicemail** as a native system (boxes, greetings, MWI, message UI) —
  candidate for a new VoiceML feature or an app-hosted runtime equivalent.
- **Hardware phone provisioning** for FusionPBX-supported brands (Yealink,
  Polycom, Grandstream, …) — VoiceML provisions its own app ecosystem
  (browser/mobile/desktop, activation codes); physical phones need
  re-provisioning decisions per site.
- **Fax**, **operator panel / BLF / presence**, **meetings (video)**.
- **Gateways/BYO trunks** — VoiceML models ByocTrunks/ConnectionPolicies
  (v1 API) but enforcement is incomplete (callBroadcast tasks #337/#363).

## Reference install

`www.pbx.voicetel.com` (FusionPBX 5.0.x) is the first migration target and the
schema reference. HTTPS reachable; SSH/DB access path to be arranged with the
operator.
