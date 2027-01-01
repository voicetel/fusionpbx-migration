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
# on the FusionPBX host — plain text with data only: no -Fc, -Ft, -Fd or --schema-only
pg_dump -U fusionpbx -h 127.0.0.1 fusionpbx > pbx.sql
# or, for a SQLite install: copy the .db file
```

or point the tool at the live database with a `postgres://` DSN. A login
that can only read is sufficient, but it needs `SELECT` on the tables
(`GRANT SELECT ON ALL TABLES IN SCHEMA public TO <login>`, again after a
FusionPBX upgrade that adds tables); `ingest` names those it may not read.

The dump contains SIP passwords, password hashes and PINs. Treat the dump,
the snapshot JSON (it also holds the extracted voicemail/recording audio), the
IR (`ir.json`) and the state ledger (`state.json`) as credential-bearing: keep
them `0600`, never commit or share them, and clean up after the cutover as the
end of step 11 says.
`runtime.json` (written by `map --execute`) has no SIP, gateway or device
passwords and no settings that hold one, but it keeps the PINs that callers
enter (voicemail, conference, call flow, PIN lists), so it is confidential too
and stays `0600`; `map` refuses to run on it. The report is not a credential file, but it
still reveals site details — keep it with the migration files.

## 2. Ingest + model

```bash
fusion-migrate ingest --source pbx.sql --out snapshot/
fusion-migrate model  --snapshot snapshot/ --out ir.json
```

`ingest` counts histories, text messages, logs and portal accounts but does not copy them.
`--include-table` captures such a table all the same, and `--exclude-table`
leaves another one out (a name or `prefix*`, comma separated).

A FusionPBX server often hosts several customers, one domain each. In one
VoiceML account they would share bills, numbers and the extension directory that
desk phones download, so build one IR per customer and give each its own
account, `state.json` and `fusion-runtime`:

```bash
fusion-migrate model --snapshot snapshot/ --domain a.example.com --out a/ir.json
fusion-migrate model --snapshot snapshot/ --domain b.example.com --out b/ir.json
```

A gateway of another domain that the customer's outbound routes dial comes along,
without its password. Whether the customer may keep using that carrier account
is for you to settle before `--map-gateway`.

Domains that belong together can stay in one IR. Then `map --client-domain`
chooses the one that Voice SDK clients are called on, which is the first SIP
domain the account ever had.

Check the model log for the version line: the supported version window starts
at the reference install's commit (`4.4.0-baseline`, which reports 4.5.11), and `model` prints `OUT OF RANGE — verify the install
before trusting this IR` when the source's `v_software` version is older or
absent (it never guesses from the schema shape). Nothing fails at this point:
`model` and `report` (which repeats the warning at the top) both complete, so
read that line and the report warning and compare a few rows against the
source before trusting the IR — an out-of-range install may have missing or
renamed columns.

The releases 4.4.0 and 4.4.1 are out of range. Upgrade such an install before the
export. Then open and save each rule under Apps > Call Block and choose its action
again: older versions keep the action in another column, which the upgrade does not
carry over, and a rule without one blocks nobody, in FusionPBX or after the migration.

For a site outside North America, check the switch variable
`default_countrycode` (Advanced > Variables in FusionPBX). FusionPBX's installer
writes 1. `fusion-runtime` adds this code to dialed numbers and caller IDs that
have none, so with the 1 left in place ten-digit national numbers are dialed as
North American ones. Set it to the site's country code, `default_exitcode` to
what users dial before an international number, and run `ingest` and `model`
again, and `media` and `map` if they were already run. The report warns when the
variable does not fit the inbound numbers.

## 3. Map (dry run first, always)

```bash
fusion-migrate map --ir ir.json --state state.json            # dry run
fusion-migrate map --ir ir.json --state state.json --execute \
    --base-url https://<tenant-host> --account-sid AC... \
    --api-key-file key.txt \
    --runtime-base-url https://<runtime-host> \
    --runtime-out runtime.json
```

The dry run prints the ordered provisioning plan and writes nothing. Review
it, then execute. `--execute` requires both `--base-url` and
`--runtime-base-url` (https; `--allow-insecure-http` is for labs only) and the
API key via `--api-key-file` or `$VOICEML_API_KEY`. The map step is re-runnable:
keyed resources record their SIDs in `state.json` (written `0600`, updated
after every created resource; one ledger per account), a resource that already
exists on the tenant under the planned name is adopted and updated instead of
duplicated, domain mappings are asserted on every run, and
phone numbers are looked up by E.164 and updated in place (a number the tenant
does not own is **skipped**, never claimed — port it first, step 9).

Give a re-run the same flags as the first run. What an
earlier run created and the plan no longer has is listed as `left over` and
stays active on VoiceML unless you prune it. The phone of an extension that was disabled since can
still register, an address removed from an ACL can still call without a
password, and without its `--map-gateway` a gateway's calls go over VoiceML's
carrier again.

An extension whose number changed in FusionPBX gets a new credential in place
of the old one, and `map` prints a note. Run `devices --execute` again for desk
phones already imported into VoiceML Apps, which keep the deleted login until
then, and `codes` for its app. Configure any other phone with the new number by
hand. When two extensions exchanged their numbers, the first run fails
for one of them; run `map` again.

An ACL that `--map-acl` now gives to another domain is taken off the former one,
so its addresses can no longer call that one without a password. If both the ACL
and the former domain were on the account before the migration, `map` keeps the
mapping and prints a note, once: remove it by hand if it is not wanted.

`--prune` deletes what is left over. Try it without `--execute` first and read
the list: a flag you forgot makes a trunk or ACL in use look left over. With
`--execute`, `map` prunes last, after it wrote `runtime.json`, and only if
nothing failed. Restart `fusion-runtime` with the new `runtime.json` right
after. Kept are phone numbers, resources that were on the account before the
migration, and what the plan skipped although FusionPBX still has it. An
extension that was deleted and made again under the same number keeps its
credential; the dry run cannot tell and lists it. Desk phones in VoiceML Apps
are not touched. An extension enabled again later gets a new credential, and
another password if `map` had generated the old one.

Add `--check-tenant` (with the same credentials) to the dry run to list what
would be adopted. SIP domain names are shared by all VoiceML accounts, and a
name held by another account only shows when the domain is created: that domain
then fails before anything else of it is created, and needs another
`--domain-label`. A SIP domain keeps its name: later runs take it from the
ledger, need no `--domain-label`, and refuse another one. `--max-rps` paces a
large site.

Extensions without a password, or with one VoiceML refuses, get no credential.
`--generate-passwords=weak` chooses new ones for both (`missing` for the first
kind only, `all` for every extension). They are kept in `state.json` under
`passwords`, by extension, and later runs reuse them even without the flag, so
keep that file. Provisioned desk phones and the VoiceML apps read the password
from the credential; a device configured by hand has to be given the new one.

Calls from migrated devices always run through `fusion-runtime`, which sets the
caller ID per extension. Texts sent from the VoiceML apps do not: until a number
has texted the extension, the app sends from the number the domain's credential
list is named after, and without one the text is refused. If the site will text
from the apps, pass `--list-caller-id <domain>=+1...` with a number the tenant
owns, one per domain.

Calls that FusionPBX sent through a gateway go over VoiceML's carrier. To keep
a customer's own carrier, add `--map-gateway <gateway name or uuid>=byoc`, comma
separated for several. It makes a BYOC trunk with the gateway's address as its
target. Before the cutover:

- Have the carrier admit VoiceML's signalling addresses. VoiceML neither
  registers nor answers a password challenge, so the gateway's username and
  password are of no use there.
- Check that the carrier takes numbers in E.164 (`+12165550101`).
- A gateway that uses TLS is skipped, because VoiceML cannot place calls over
  TLS yet; its calls go over VoiceML's carrier. If the carrier also takes UDP or
  TCP, set that transport on the gateway in FusionPBX and export again.
- Make a test call and look at the called leg's notifications. When the trunk
  cannot place a call (no answer from the carrier, a 5xx, 401 or 403), it goes
  out over VoiceML's carrier with the warning `32401`: the call succeeds, but
  not over the customer's carrier.

Trunks carry outbound calls only. Port the numbers, or have the carrier send
their calls to the SIP domain and admit its addresses with `--map-acl`. For
numbers that stay with the carrier:

- The carrier calls `sip:<number>@<SIP domain>`. The number goes through the
  inbound routes as it did on FusionPBX.
- Verify each number with VoiceML as an outgoing caller ID. When a call is
  forwarded to an outside number, the runtime presents the number that was
  called, and VoiceML refuses a number that is neither yours nor verified
  (`13214`).
- Admit only addresses you trust. VoiceML asks them for no password, so a call
  from there that names an extension as its caller is that extension's call,
  with its voicemail, feature codes and outside calls.
- Make a test call. This path was checked in the source and with generated
  webhooks, not yet with a live call.

`--execute` writes the enriched IR with provisioned SIDs folded in and the
passwords removed to `--runtime-out` (default `runtime.json`; it must
differ from `--ir`). Keep `ir.json` for later re-runs and `runtime.json` for `fusion-runtime` and the report.
Other optional flags: `--sip-domain-suffix`, `--domain-label name=label`,
`--assign-destinations`, `--assign-phone E164=domain`, `--map-acl
acl=domain`, `--show-form` (passwords redacted). `--assign-destinations`
leaves out a number that is an inbound destination of several domains and says
so; `--assign-phone` decides which domain gets it.

## 4. Deploy fusion-runtime

```bash
fusion-runtime --config runtime.json --addr :8090 \
    --base-url https://<runtime-host> \
    --auth-token-file tenant-api-key.txt \
    --state-file runtime-state.json
```

Put it behind TLS (a reverse proxy or `--tls-cert`/`--tls-key`) and point each
migrated Application/number's voice webhook at
`https://<runtime-host>/domain/{uuid}/voice`. Every webhook must carry a valid
`X-Twilio-Signature`; `--auth-token-file` (or `$FUSION_RUNTIME_AUTH_TOKEN`)
supplies the tenant API key used to verify it. `--insecure-skip-signature` is
lab-only. `--state-file` persists across restarts what users change by phone
(call-flow and follow-me toggles, call forwarding, do not disturb, agents
logged in and out, voicemail PINs and greetings), the numbers redial (`*870`)
and call return (`*69`) dial, voicemail message status and the post-cutover
voicemail message index. It holds PINs: it is written `0600`; keep it and its
backups private. `docs/runtime-deployment.md` has the details. Per-call state (variable
table, IVR retry counters, pending actions) is in memory: run one instance per
tenant and expect a restart to drop calls in progress, or use
`--store=postgres` ([runtime-deployment.md](runtime-deployment.md)). After `map` writes a new `runtime.json`, reload the config
in place with `SIGHUP`. The runtime refuses a config that still carries
passwords; use the `runtime.json` that `map` wrote (`--allow-credentials-in-config`
is lab-only). Optional: `--default-tz <IANA zone>`, `--max-sessions`, `--log-pii`. Set
`--default-tz` to the FusionPBX server's zone (the `Time zone` line of
`timedatectl` on it, for example `America/New_York`; an abbreviation such as
`EST` is refused or has no summer time) whenever the site has time conditions or
conference rooms with a start or stop time:
FreeSWITCH reads those rooms, holidays (`date-time`), `dst` and `${strftime}` in its server's zone, and
opening hours too unless the dialplan sets `timezone`. Without the flag
fusion-runtime warns at start and uses each call's zone or FusionPBX's time
zone setting, which is `UTC` unless somebody changed it. The report names the
dialplans and conference centers that need the flag.

## 5. Report

```bash
fusion-migrate report --ir runtime.json --state state.json --out report.json
```

Walk the report with the operator: `migrated` rows need no action;
`approximated` rows name the behavioral difference (e.g. a call-center queue
without an ACD); `not-migratable` rows are gaps (fax, online/offline
presence, operator panel, feature lamps); `manual-follow-up` rows are tasks
(device re-provisioning, media uploads, emergency addresses). BLF of
extension calls is provided by VoiceML's SIP servers (`Event: dialog`, also
between phones on different SIP servers; tested with test phones, not yet with
a migrated phone); the
report notes that migrated BLF keys need a check. Voicemail appears as approximated/migrated
for deposit, migrated messages and `*97` retrieval; post-cutover messages are
filed into the mailbox index by the `<Record>` action and listed by `*97`
(#12; the platform plays an account's own Recording URLs, which
nobody has heard on a live call yet: leave a message and listen
to it with `*97` before the cutover, and watch the phone's waiting lamp go on
and off: `fusion-runtime` reports the counts and VoiceML notifies phones that
subscribe to `message-summary`, so set the phone to subscribe).

## 6. Media migration (site-gated)

**Database-held audio** (voicemail greetings and messages, mailbox names, the
recording library — anything FusionPBX stores as base64 in the database) is
extracted to `snapshot/media/` during `ingest`. Upload it to S3 and write the
resulting `migrated_url` values back into the IR:

```bash
fusion-migrate media --ir ir.json --snapshot snapshot/ \
    --bucket <bucket> --region <region> [--prefix <prefix>]
```

It needs AWS credentials in the ambient chain and skips audio that already has
a `migrated_url`. Run it after `model` and before the final `map --execute`;
if it runs after a map, re-run `map --execute` once so `runtime.json` picks up
the URLs.

**Audio in files.** FusionPBX keeps the recording library (IVR and conference
greetings, announcements) and voicemail in files unless
`recordings/storage_type` and `voicemail/storage_type` are `base64`. Copy the
directories and upload them:

```bash
rsync -a pbx-host:/var/lib/fusionpbx/recordings/ media/recordings/
rsync -a pbx-host:/var/lib/freeswitch/storage/voicemail/ media/voicemail/
fusion-migrate media --ir ir.json \
    --recordings media/recordings/ --voicemail media/voicemail/ \
    --bucket <bucket> --region <region> [--prefix <prefix>]
```

It expects `<domain>/<file>` for recordings and
`[default/]<domain>/<mailbox>/<file>` for voicemail (the source paths differ
between installs), and names the recordings, greetings and messages it does
not find. The bucket's access rules decide who can fetch voicemail by URL.
The runtime
finds the URL by domain and file name, also where a dialplan has the full
path, so nothing in the IR needs editing. Common FreeSWITCH prompts are
spoken instead. A sound that has no URL is left out; the report lists each
one under `sounds` with where it is used. For such a file, set the reference
in the IR to an `https://` URL, which is played as it is.

MOH files are a reported follow-up (the runtime does not play hold music).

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
expects). For a step of the called party's leg (`confirm`), give the step a
`call` of its own and the caller's `call_sid` as `parent_call_sid`;
`cases/follow-me-rejected.json` is an example. Generate expects deliberately:

```bash
fusion-migrate verify --suite scenarios/<site> --update   # rewrites expects
git diff scenarios/<site>                                  # review every expect
fusion-migrate verify --suite scenarios/<site>             # must pass clean
```

Never commit an `--update` result without reading the diff — it pins whatever
the runtime currently does, bugs included. `--json <file>` saves the results for
a CI job.

## 8. Live A/B verification

For each scenario in the site suite, place the equivalent call against both
systems and compare observable behavior (answers, prompts, DTMF paths,
terminal states, caller ID presented):

1. **Source:** call the DID/extension on the live FusionPBX install.
2. **Target:** call the migrated VoiceML number. Before porting, use a test
   number of the tenant. The inbound routes do not know that number, and a call
   to it would only be hung up, so its voice webhook (POST) names the number it
   stands for, without the `+`:
   `https://<runtime-host>/domain/{uuid}/voice?transfer_to=12165550101&context=public`.
   Change `transfer_to` for the next number, and give the test number its former
   webhook back in the end: `map` and `teardown` do not touch it.
3. Record both legs; compare against the suite's expects.
4. Re-run any mismatch through the offline suite first: if it reproduces
   there, it is a runtime/IR bug — fix, `--update` with review, redeploy.

Also verify: inbound caller ID presentation, outbound calls from
re-provisioned devices (SIP credentials come from the map step), call-block
behavior for a known blocked number, one time-condition branch on each side
of its boundary, and a **BLF key**: watch an extension from a desk phone, call
it from another phone, and confirm the lamp changes to busy and back to idle.
BLF was tested with test phones and not yet with a migrated phone. If the
site's phones register at different SIP servers, watch an extension at another
server too. A phone must be registered to watch a key. Feature lamps (call flow, do not disturb, parking, agent status)
have no counterpart.

## 9. Cutover

1. Freeze source changes (no FusionPBX edits after the final dump). If the
   configuration moved or voicemail was left since, make a new dump and run
   `ingest`, `model`, `media` (step 6, with a fresh copy of the audio
   directories) and `map --execute` again. `model` writes a new IR: without
   `media` no greeting, recording or migrated message plays, and changes made
   to the IR by hand have to be made again.
2. Port or switch the numbers: either port DIDs to the VoiceML carrier, or
   repoint the carrier's inbound routing (SIP trunk / DID mapping) at the
   VoiceML tenant. This is a carrier-side operation outside the tool.
3. As each number lands on the tenant, re-run
   `fusion-migrate map --execute` — the previously-skipped phone-number
   updates now apply (voice webhook → fusion-runtime). A number that had a
   `VoiceFallbackUrl` keeps it, and `map` prints a note the first time: its calls
   go there when `fusion-runtime` fails, so remove an address of the former setup.
4. Settle emergency calls (step 10), then move the endpoints. Desk phones
   first:

   ```bash
   fusion-migrate devices --ir ir.json --state state.json        # dry run
   fusion-migrate devices --ir ir.json --state state.json --execute \
       --apps-url https://<apps-host> --account-sid AC... --api-key-file key.txt
   ```

   This can be done days before the switch. The phones follow when their
   provisioning address points at `https://<apps-host>/app/provision/`; only the
   host changes. If the tool reports a generated password, it has to be entered
   on the phones too (`provisioning_access` in `state.json`). Move them in small
   groups: VoiceML serves 30 files a minute to one address until a phone there
   has succeeded, and ten failed requests in ten minutes ban the office's
   address for an hour, for SIP as well. Do not download files to try it out.

   A phone's configuration holds its SIP password. When all phones are in
   offices with fixed addresses, add `--allowed-cidr 198.51.100.0/24,…` (at most
   16 networks): nobody else can then fetch the files. By default any address
   with the provisioning credential can.

   The dry run names the phones whose template VoiceML cannot render. It takes a
   similar model for some; `--model-override <vendor/model>=<vendor/model>`
   chooses another, and `--no-default-models` turns the replacement off. Lines 2
   and up use TCP and port 7060 unless `--line-transport` and `--line-port` say
   otherwise; with `--line-transport tls` the default port is 7061. The
   VoiceML SIP edge listens on 7060 (UDP/TCP) and 7061 (TLS); port 5060 is
   closed on every node. VoiceML Apps writes 7060 for line 1 since its release
   v0.22.4 of 2026-12-29; before that it wrote 5060, and a phone with that port
   cannot register until it fetches its file again. Move one phone first and
   look at the SIP port it was given. VoiceML Apps up to v0.22.4 also turns
   line sharing on for every line of a Grandstream GXV3370, GXV3480 or GRP261x,
   and gives several Yealink models the word `private` where a number belongs.
   A later release corrects it, and the phones have to fetch their files again
   after that. We have not seen what a phone does with it: with one of these
   models, make and take a call on the first phone before moving the others.

   Look at the clock of the first phone of every make. FusionPBX 5.4 and later
   work out the time offset and the daylight saving dates from the domain's
   time zone whenever a phone fetches its file. `devices` sends the values for
   the year in which it runs. VoiceML Apps does not work them out again, so for
   phones that need the dates run `devices` again each year. VoiceML Apps up to
   v0.22.4 refuses the date on which daylight saving ends. `devices` then sends
   the phone without it and says so in the phone's result; run `devices` again
   after VoiceML Apps has been updated.

   Tell the users that the phone book of a desk phone changes only when the
   phone fetches it again. `devices` carries over the names of the extensions
   FusionPBX shows, its hidden flags and a domain's phone-book off switch; the
   domain's personal contacts (`v_contacts`) are not imported, as the migration
   report says.

   ATAs and third-party
   softphones are configured by hand: server `<label>.vml.voice.tel` (the
   domain's SIP domain), port 7060 over UDP/TCP or 7061 over TLS, with the
   extension's credential username and password. Do not rely on DNS SRV: it
   names 7061 for every transport.

   For the VoiceML apps, create one
   sign-in code per extension and hand the list out privately:

   ```bash
   fusion-migrate codes --ir ir.json --state state.json          # dry run
   fusion-migrate codes --ir ir.json --state state.json --execute \
       --base-url https://<tenant-host> --account-sid AC... \
       --api-key-file key.txt --out codes.csv
   ```

   A code works once and expires after 30 days, so do this close to the
   cutover. A re-run creates codes only where none is valid; `--extension`
   with `--renew` replaces a lost or used one. Do not try the codes out from
   the migration host: ten failed activations from one address within ten
   minutes ban it, for SIP as well.
5. Check that the phones and apps came across. Before the switch, on the
   FusionPBX server, save what is registered there:
   `fs_cli -x "show registrations" > registrations.txt`. Afterwards:

   ```bash
   fusion-migrate status --ir runtime.json --state state.json \
       --base-url https://<tenant-host> --account-sid AC... --api-key-file key.txt \
       --source-registrations registrations.txt --require 1000,1001 --watch 30s
   ```

   It marks extensions that were online on FusionPBX and are missing now, and
   returns when the required ones are registered. Without `--watch` it looks
   once and fails if one is not. `--json <file>` saves the result for a script.
6. Have the call-center agents log in. Until then each has the status of the
   agent's edit form in FusionPBX, because the database does not have who is
   logged in today; the report's `queues` rows name those who are not available.
   `*22` logs in and out and asks for the PIN, `*23` asks for the agent's id as
   well. A queue calls nobody who is logged out or on break.
7. Smoke-test every scenario from step 8 on the real DIDs.

## 10. Emergency calls

Do this before the phones move (step 9.4); VoiceML refuses a 911 call that
presents no number, or one that is not the account's.

1. Work off the report's `emergency_calls` rows: every extension needs an
   emergency or outbound caller ID number that the account owns, and a dialplan
   has to send 911 out.
2. Have an emergency address registered with VoiceML for each of those numbers.
   The registration with the present carrier does not move with the number.
3. From a phone at each site, dial 933 (or 922): it reads the registered
   address back. **Never test with 911.**

A gateway mapped to a BYOC trunk sends 911 to the customer's own carrier, where
the address must be registered instead; a call the trunk cannot place goes out
over VoiceML's carrier, so register it on both sides.

## 11. Rollback

Keep the source FusionPBX install running and untouched through a burn-in
period (recommend ≥ 1 week). Rollback = repoint carrier inbound routing to
the FusionPBX SBC and re-provision devices to their old SIP credentials; no
state lives in VoiceML that the source system needs. 

To remove the migration from the tenant (an abandoned migration, a rehearsal):

```bash
fusion-migrate teardown --state state.json                    # dry run
fusion-migrate teardown --state state.json --execute \
    --base-url https://<tenant-host> --account-sid AC... --api-key-file key.txt
```

Once desk phones were imported (`devices --execute`), teardown also needs
`--apps-url https://<apps-host>`: it deletes the imported phones from VoiceML
Apps first, and refuses to run without the address rather than leave them
behind. The dry run lists the phones it would delete.

Phone numbers get the routing back that they had before `map`, unless someone
changed them since; then everything the ledger records is deleted. Resources
that were on the tenant before the migration are kept (`--include-adopted`
deletes those too), with the settings `map` gave them. A teardown that fails
part-way can be repeated.

After burn-in, take the final dump for the archive, decommission the source, and
delete the working copies that hold passwords or voicemail: the dump, `snapshot/`,
the copied audio in `media/`, `ir.json`, `codes.csv` and `key.txt`. `fusion-runtime`
goes on with its own `runtime.json`, API key and state file. Keep `state.json` with
the archive: it holds passwords too, but `teardown`, `status` and any later `map`
need it, and it is the only record of the passwords this tool generated.
