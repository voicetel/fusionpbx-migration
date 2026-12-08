# Cutover runbook — FusionPBX → VoiceML

Per-site procedure for moving a FusionPBX install onto the VoiceML platform
with `fusion-migrate` + `fusion-runtime`. Number porting and carrier switching
are **out of scope of the tool** and are covered in step 9 as operator actions.

Prerequisites:

- The source dump or DB access (step 1).
- A VoiceML tenant: account SID + API key, and the tenant's base URL.
- A host for `fusion-runtime` reachable from the VoiceML platform over HTTPS
  (webhook target), plus its `runtime.json` and `ir.json`.
- Review `report.json` (step 5) with the customer **before** scheduling the
  cutover: every `not-migratable` and `manual-follow-up` row is an accepted
  behavior change or a task somebody owns.

## 1. Capture the source configuration

Either (preferred, no production access needed at migration time):

```bash
# on the FusionPBX host — plain text only, custom format is not accepted
pg_dump -U fusionpbx -h 127.0.0.1 fusionpbx > pbx.sql
# or, for a SQLite install: copy the .db file
```

or point the tool at the live database with a `postgres://` DSN (read-only
credentials are sufficient).

The dump contains SIP passwords, password hashes and PINs. Keep it under
`0600`, never commit it, and delete it after the migration. All tool outputs
(snapshot JSON, IR, report, state) are credential-scrubbed, but the dump
itself is not.

## 2. Ingest + model

```bash
fusion-migrate ingest --source pbx.sql --out snapshot/
fusion-migrate model  --snapshot snapshot/ --out ir.json
```

Check the model log for a `baseline` note: the supported version window starts
at the reference install's commit (`4.4.0-baseline`, 4.4.0). Older installs may
have missing or renamed columns; the ingester fails loudly rather than
guessing.

## 3. Map (dry run first, always)

```bash
fusion-migrate map --ir ir.json --state state.json            # dry run
fusion-migrate map --ir ir.json --state state.json --execute \
    --base-url https://<tenant-host> --account-sid AC... \
    --api-key-file key.txt --runtime-out runtime.json
```

The dry run prints the ordered provisioning plan and writes nothing. Review
it, then execute. The map step is re-runnable: keyed resources record their
SIDs in `state.json`, domain mappings are idempotent upserts, and phone
numbers are looked up by E.164 and updated in place (a number the tenant does
not own is **skipped**, never claimed — port it first, step 9).

`--execute` writes the enriched IR (provisioned SIDs folded in) to
`--runtime-out` (default: the `--ir` path). That enriched file is what
`fusion-runtime` and the report consume — keep it.

## 4. Deploy fusion-runtime

```bash
fusion-runtime --config runtime.json --addr :8090 \
    --base-url https://<runtime-host>
```

Put it behind TLS (reverse proxy or platform tunnel) and point each migrated
Application/number's voice webhook at
`https://<runtime-host>/domain/{uuid}/voice`. The runtime is stateless across
calls except for an in-memory session map (call vars, IVR retry counters,
call-flow toggles): run one instance per site, or accept that a call-flow
feature-code toggle only affects the instance that served it (documented
approximation).

## 5. Report

```bash
fusion-migrate report --ir runtime.json --out report.json
```

Walk the report with the operator: `migrated` rows need no action;
`approximated` rows name the behavioral difference (e.g. call-center ACD
strategy → platform queue); `not-migratable` rows are gaps (native voicemail,
fax, presence, operator panel); `manual-follow-up` rows are tasks (device
re-provisioning, media uploads, queue membership).

## 6. Media migration (site-gated)

Recordings, IVR greetings, announcements and MOH live on the source
filesystem, not in the database:

```bash
rsync -a pbx-host:/var/lib/fusionpbx/recordings/ media/recordings/
rsync -a pbx-host:/var/lib/fusionpbx/storage/   media/storage/
```

Upload to the tenant's media store or an S3 bucket, then rewrite local file
paths in the IR (greeting/sound URLs) to the hosted URLs before step 4's
final restart. The runtime plays any `http(s)://` URL verbatim and notes local
paths it cannot serve.

## 7. Replay verification (offline)

```bash
fusion-migrate verify --suite scenarios/reference
```

The shipped suite pins the runtime's TwiML for the representative scenarios
(direct extension, IVR path, ring group, time-condition open/closed, queue,
conference, voicemail fallback). Build a **per-site suite** from that install's
IR: copy `scenarios/reference`, replace `ir.json` with the site's enriched IR,
and write one case file per real dialed number the customer cares about
(`cases/<name>.json`: a call spec plus ordered webhook steps with exact TwiML
expects). Generate expects deliberately:

```bash
fusion-migrate verify --suite scenarios/<site> --update   # rewrites expects
git diff scenarios/<site>                                  # review every expect
fusion-migrate verify --suite scenarios/<site>             # must pass clean
```

Never commit an `--update` result without reading the diff — it pins whatever
the runtime currently does, bugs included.

## 8. Live A/B verification

For each scenario in the site suite, place the equivalent call against both
systems and compare observable behavior (answers, prompts, DTMF paths,
terminal states, caller ID presented):

1. **Source:** call the DID/extension on the live FusionPBX install.
2. **Target:** call the migrated VoiceML number (before porting, use the
   tenant's test DIDs with the same destination numbers — the runtime keys on
   `destination_number`, not on the dialed DID).
3. Record both legs; compare against the suite's expects.
4. Re-run any mismatch through the offline suite first: if it reproduces
   there, it is a runtime/IR bug — fix, `--update` with review, redeploy.

Also verify: inbound caller ID presentation, outbound calls from
re-provisioned devices (SIP credentials come from the map step), call-block
behavior for a known blocked number, and one time-condition branch on each
side of its boundary.

## 9. Cutover

1. Freeze source changes (no FusionPBX edits after the final dump; re-run
   steps 2–3 if the config moved).
2. Port or switch the numbers: either port DIDs to the VoiceML carrier, or
   repoint the carrier's inbound routing (SIP trunk / DID mapping) at the
   VoiceML tenant. This is a carrier-side operation outside the tool.
3. As each number lands on the tenant, re-run
   `fusion-migrate map --execute` — the previously-skipped phone-number
   updates now apply (voice webhook → fusion-runtime).
4. Re-provision devices (phones/ATA/softphones) to the migrated SIP
   credentials from the report's follow-up list.
5. Smoke-test every scenario from step 8 on the real DIDs.

## 10. Rollback

Keep the source FusionPBX install running and untouched through a burn-in
period (recommend ≥ 1 week). Rollback = repoint carrier inbound routing to
the FusionPBX SBC and re-provision devices to their old SIP credentials; no
state lives in VoiceML that the source system needs. After burn-in, take the
final dump for the archive, decommission the source, and delete the dump and
`state.json`/`key.txt` working copies.
