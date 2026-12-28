# fusionpbx-migration

**Migrate a FusionPBX PBX to VoiceML — configuration, phones, media and
calls — with a report of everything that moved.**

`fusionpbx-migration` reads a FusionPBX installation's full configuration and
recreates the same features and functionality on the VoiceML platform
(Twilio-compatible voice on FreeSWITCH/OpenSIPS). It is two tools:

- **`fusion-migrate`** — the migration assistant CLI: `ingest`, `model`,
  `map`, `codes`, `devices`, `media`, `report`, `status`, `teardown`,
  `verify`.
- **`fusion-runtime`** — a VoiceML webhook service that interprets the
  migrated configuration per call and emits TwiML, so calls behave as they
  did on FusionPBX.

## How it works

    FusionPBX (PostgreSQL / SQLite / pg_dump)
        │
        ▼  ingest — snapshot every v_* table, extract base64 audio
    ┌──────────────┐  JSON tables   ┌──────────────┐  IR (ir.json)
    │    model     │ ─────────────► │     map      │ ────────► VoiceML
    │ normalized IR│                │ provision:   │           resources:
    └──────────────┘                │ SIP domains, ┘           SIP domains,
         │                          │ credentials,             credential
         │ media: S3 upload         │ mappings, apps           lists, apps,
         ▼                          └──────────────┘           numbers
    media store ◄── migrated_url written back into the IR
                                         │
   PSTN call ─► VoiceML ──VoiceUrl──► ┌─┴──────────────┐  TwiML  VoiceML
                                      │ fusion-runtime │ ───────► executes:
                                      │ dialplan, IVR, │           calls,
                                      │ call flow, *97,│           ringing,
                                      │ agent status … │           recording
                                      └────────────────┘

1. **ingest** — detect the FusionPBX version (from `v_software.software_version`,
   left blank when that table or row is absent; there is no schema
   fingerprinting fallback), read every `v_*` table into JSON snapshots, and
   extract base64-held audio to files. Works against a live connection or a
   restored dump; the two are indistinguishable downstream.
2. **model** — build the normalized IR: domains, extensions, destinations,
   dialplans (from `dialplan_xml` + details), IVR menus, ring groups, call
   flows, time conditions, call-center queues/agents/tiers, conference
   centers, gateways, voicemails, recordings, follow-me, call blocking, music
   on hold, PIN numbers, ACLs, and the desk-phone inventory (devices, lines,
   keys, settings, profiles). `--domain <name,...>` builds one IR for the
   named FusionPBX domains (one per VoiceML account for multi-customer
   installs).
3. **map** — provision the VoiceML resources via the tenant REST API
   (validating credentials and domain labels first, adopting resources that
   already exist, optionally generating missing or weak SIP passwords with
   `--generate-passwords`, setting `--client-domain`, `--list-caller-id`,
   `--map-acl` and `--map-gateway`), and emit the fusion-runtime config for
   rule-driven features. `--check-tenant` previews what would be adopted.
4. **codes / devices** — `codes` mints one single-use VoiceML app sign-in
   code per migrated extension (run close to cutover; 30-day expiry;
   `--renew` replaces valid codes). `devices` translates the FusionPBX device
   inventory into VoiceML Apps desk-phone records (template substitution,
   profile flattening, lines/keys/settings filtering, a per-domain
   provisioning credential) and imports them in batches.
5. **media** — upload the database-held audio extracted at ingest (voicemail
   greetings and messages, mailbox names, the recording library) to S3 and
   record each `migrated_url` in the IR. `--recordings <dir>` and
   `--voicemail <dir>` upload from copies of FusionPBX's directories, where
   most installs keep the audio.
6. **runtime** — `fusion-runtime` serves as the VoiceUrl/webhook for migrated
   numbers: it resolves the inbound destination, walks the migrated dialplan,
   and returns the TwiML VoiceML executes. It verifies `X-Twilio-Signature`
   with the tenant API key, persists what users change by phone (call flows,
   follow-me, forwarding, do not disturb, agent logins, voicemail PINs and
   greetings) and the voicemail message index in `--state-file`, and can
   serve several tenants from one process (`--store=postgres` keeps sessions
   and toggles in PostgreSQL so a restart, deploy or second instance keeps
   calls alive).
7. **report** — per-feature status with manual follow-ups; pass `--state
   state.json` to include generated passwords and imported devices.
8. **verify** — replay the shipped scenario suite against the runtime
   interpreter and compare the emitted TwiML against pinned golden expects.
9. **status / teardown** — `status` compares the tenant's SIP Registrations
   with migrated extensions (optionally against
   `fs_cli -x "show registrations"` from the source, with `--require` and
   `--watch` to gate cutover). `teardown` restores phone-number routing and
   deletes what the state ledger records. `map --prune` deletes only what the
   current plan no longer has.

## Quick start

```sh
# 1. snapshot the source install and build the IR
fusion-migrate ingest --source postgres://… --out snapshot/
fusion-migrate model  --snapshot snapshot/ --out ir.json

# 2. upload the audio that the database holds
fusion-migrate media  --ir ir.json --snapshot snapshot/ \
    --bucket <bucket> --region <region>

# 3. preview, then provision the VoiceML resources
fusion-migrate map --ir ir.json --state state.json
fusion-migrate map --ir ir.json --state state.json --execute \
    --base-url https://<tenant-host> --account-sid AC… --api-key-file key.txt \
    --runtime-base-url https://<runtime-host> --runtime-out runtime.json

# 4. serve the migrated calls; the runtime's state file is not the ledger above
fusion-runtime --config runtime.json \
    --base-url https://<runtime-host> --auth-token-file key.txt \
    --state-file runtime-state.json

# 5. sign-in codes and desk phones (dry runs; --execute carries them out)
fusion-migrate codes   --ir ir.json --state state.json
fusion-migrate devices --ir ir.json --state state.json
```

The full per-site procedure, including number routing and the cutover
sequence, is the [`docs/cutover-runbook.md`](docs/cutover-runbook.md).

## Repository layout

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
    internal/version         the version that the programs print
    scenarios/reference      shipped reference scenario suite (ir.json + cases/*.json)
    docs/RELEASING.md        how releases are cut
    docs/mapping-matrix.md   FusionPBX feature → VoiceML mechanism matrix
    docs/devices.md          desk-phone model, translation rules, import and teardown
    docs/runtime-deployment.md  running fusion-runtime (multi-tenant, PostgreSQL store)
    docs/cutover-runbook.md  per-site migration and cutover procedure

## Requirements

- **Go** (the version in `go.mod`; no CGO needed for the tools themselves).
- **Source install:** PostgreSQL (live connection) or a `pg_dump`/SQLite
  snapshot of it.
- **Target:** a VoiceML account with owned numbers; VoiceML Apps for desk
  phones; an S3 bucket for database-held audio.
- **fusion-runtime host:** any Linux box reachable by VoiceML (TLS at a
  reverse proxy or via `--tls-cert`), PostgreSQL reachable when
  `--store=postgres`.

## Supported FusionPBX versions

The supported range is
[`ce872e84`…master](https://github.com/fusionpbx/fusionpbx/compare/ce872e8480e651e2cec3112cadd0f2110e2cf2ec...master)
(2020-02-10 — the "4.5" development era — through 5.6+). Across that whole
range the `v_`-prefixed schema drifts only additively (98 → 99 declared
tables; 6 removed, 7 added; every core call-handling table unchanged) on
PostgreSQL or SQLite, so one introspection-based reader covers everything.
The reference install is `www.pbx.voicetel.com` (FusionPBX `ce872e84`,
`git describe` `4.4.0-5098`).

## Known gaps and approximations

See [`docs/mapping-matrix.md`](docs/mapping-matrix.md) for the full matrix.
Headlines:

- **Voicemail** migrates as Twilio's TwiML composition, not as a native
  platform feature: mailbox configuration, greetings and existing messages
  are copied as data; going-forward calls get a greeting plus `<Record>` (the
  recording lands in the platform's Recording resource); `*97` retrieval
  lists migrated messages and, since v0.3.0, messages recorded *after*
  cutover too — the `<Record>` action callback files the platform recording
  into a mailbox index and `*97` lists and plays it from its platform URL.
  The runtime reports each mailbox's new and saved messages to VoiceML,
  which lights the message-waiting lamp of subscribing phones. There is no
  native mailbox system or server-side email delivery; deleting a message in
  `*97` keeps the platform recording. Email delivery remains
  the customer's own recording-callback wiring.
- **Hardware desk phones** are supported: VoiceML Apps serves desk phones
  from a FusionPBX-compatible template corpus (388 catalogue model IDs) with
  FusionPBX-compatible provisioning URLs, keys and settings. `fusion-migrate
  devices` loads the FusionPBX inventory, translates it (substituting
  disabled or dangling template models, flattening profiles, filtering
  foreign-vendor keys and settings the target does not accept, never copying
  server/proxy fields), sets a provisioning credential per domain, and
  imports the phones in batches; every substitution or dropped element is
  reported per phone. Phones re-provision against the migrated provisioning
  URL (host changes only); ATAs and third-party softphones are configured by
  hand. See [`docs/devices.md`](docs/devices.md).
- **Fax** and **meetings (video)** remain gaps. The **operator panel**,
  online/offline **presence**, and the **lamps of features** (call flow, do
  not disturb, parking, agent status) have no VoiceML counterpart. **BLF of
  extension calls** is provided by VoiceML's SIP servers (`Event: dialog`),
  but has been proven in a lab only and not yet tried with a migrated phone;
  BLF between phones on different SIP servers waits for rollout
  (callBroadcast-opensips #29). `fusion-migrate devices` imports BLF keys;
  check each migrated phone's BLF keys before cutover.
- **Gateways / BYO trunks** — `map --map-gateway <name>=byoc` sends calls
  through a FusionPBX gateway to its own carrier over a VoiceML BYOC trunk;
  any other gateway's calls go over VoiceML's carrier. The carrier has to
  admit VoiceML's addresses, since VoiceML neither registers nor answers a
  password challenge. Outbound only, and not over TLS. See the cutover
  runbook, step 3.

## Releases

Binaries (`fusion-migrate`, `fusion-runtime` — linux/amd64 and arm64, with
`SHA256SUMS`) are attached to each [release](https://github.com/voicetel/fusionpbx-migration/releases).
`CHANGELOG.md` describes what each version changed; `docs/RELEASING.md`
documents how releases are cut. `fusion-migrate version` and
`fusion-runtime --version` print what is installed.
