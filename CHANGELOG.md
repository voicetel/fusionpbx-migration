# Changelog

All notable changes to `fusionpbx-migration` are documented here. Releases are
tagged `vMAJOR.MINOR.PATCH`; binaries for linux/amd64 and linux/arm64 plus `SHA256SUMS` are
attached by the Release workflow.

## Unreleased

### Fixed

- `devices` sends the name and hidden flag of each extension and turns a domain's
  desk-phone phone book off where FusionPBX had it off, through the VoiceML Apps import
  API (#439).
- `devices` sends a site's own settings for an LDAP directory, headsets and port VLANs,
  which VoiceML Apps accepts after v0.22.4. An older one gets the phone without them, and
  the phone's result names what was left out (#438).
- With the setting `voicemail/not_found_message` on, a caller to an extension without a
  mailbox hears that it does not answer and has no voicemail, as in FusionPBX.
  `fusion-runtime` ignored the setting (#437).
- `devices` sends the hour and weekday on which daylight saving starts, and the date on
  which it ends, which VoiceML Apps accepts after v0.22.4. An older one refuses a phone
  with them; `devices` then sends the phone again without them and says so (#436).
- `devices` works out the time offset and the daylight saving dates from the domain's time
  zone, as FusionPBX 5.4 and later do. A Polycom phone was given no offset, so it could
  show the wrong time. The dates are those of the current year. Run `devices` again if
  you have imported phones already (#435).
- A menu or mailbox option whose expression has a parenthesis but no capture group, such
  as `(?:2|3)`, kept a literal `$1` in what it dials. It becomes empty, as in FusionPBX
  (#434).
- `devices` and the report name the phones whose keys park calls or show a lamp that
  FusionPBX switches itself (call flow, do not disturb, forwarding, agent, voicemail).
  They were imported without a word that they do not work, or stay dark (#433).
- The report, the mapping matrix and the cutover runbook say what becomes of the phone
  book of desk phones: it lists extensions by number, without names or contacts (#432).
- A conference PIN works at every conference center of the domain, as in FusionPBX.
  `fusion-runtime` refused it at any center but the room's own, so a site with two
  numbers for its conferences turned callers away (#431).
- `devices` does not send a phone's disabled lines any more. FusionPBX leaves them out of
  the phone's configuration, VoiceML Apps writes them there, and the phone registered
  them. A disabled row also pushed out an enabled one of the same line number. Run
  `devices` again if your phones have disabled lines (#430).
- `devices` takes over a phone's firmware version and location, which were lost without
  a word. Without the version a Grandstream phone was given no firmware server. If your
  phones have either, run `model`, `media` (if you uploaded audio), `map` and `devices`
  again (#429).
- The cutover runbook says that VoiceML Apps up to v0.22.4 turns line sharing on for
  some Grandstream phones, and what to check (#427).
- The mapping matrix says that paging through the phone system (`*8`, `*724`, paging
  groups) is not carried out, and that the settings for multicast paging between the
  phones are (#425).
- `devices` sends the shared line setting of lines 2 and up as FusionPBX has it. It was
  read as yes or no: `shared`, which Polycom and Cisco phones need, came out private,
  and the `1` of a Yealink or the `on` of a Snom came out as `shared`. For line 1, which
  VoiceML never shares, the setting is now in the `line1_override` warning. If your
  phones have shared lines, run `model`, `media` (if you uploaded audio), `map` and
  `devices` again (#426).
- `devices` imports a phone whose line has the number alias of its extension as user ID,
  as phones have it with `xml_handler.reg_as_number_alias`. It was left out with
  `missing_extension`. `status --source-registrations` knows such a phone was online.
  Run `devices` again if the report names phones without an extension (#428).

## v0.4.6 — 2026-12-30

**Upgrading from v0.4.5:** replace both binaries and restart `fusion-runtime`; most
fixes need no more than that. If the runtime uses `--store-dsn`, do it soon: it could
stop storing changes and new voicemail messages without anybody noticing until the next
restart lost them (#422, #423). If its log has had `unsupported Unicode escape sequence`
since the last start, that has happened: what users changed by phone since then, and
the messages in the voicemail list since then, have to be set or looked up again after
the restart. The recordings themselves are in the VoiceML account.

Some fixes need a further step:

- Run `model`, `media` (if you uploaded audio) and `map` again if a dialplan has several
  `<extension>` elements (#411). A new IR has no audio URLs, so without `media`
  greetings and messages stop playing.
- Run `model` and `report` again to see whether `domain/dial_string` was changed (#408),
  and `ingest` before them to see whether audio was missed (#412).
- Delete snapshots made by earlier versions once they are no longer needed (#413).

### Fixed

- The mapping matrix says that `fail_on_single_reject` is not carried out: with a
  dialplan from FusionPBX 5.0 or older, declining a call on one phone of an extension
  ended the ringing of its other phones too (#414).
- The report names the domains whose setting `domain/dial_string`, with which FusionPBX
  calls every extension, was changed. The runtime always rings the registered phones,
  so whatever else the setting did was lost without a word (#408, #410).
- A dialplan with several `<extension>` elements in its XML, which FusionPBX allows, is
  hunted one extension after the other. The runtime took them for one, so only calls
  that matched the first got anywhere, and it ignored the first one's `continue`. Run
  `model` and `map` again if you have such a dialplan. The report counts it once
  (#411, #415).
- `ingest` and the report say when the database has columns with files that this version
  does not know, and when a column it reads audio from does not exist. After a change
  in FusionPBX, that audio would have been left behind without a word (#412).
- `ingest` no longer copies text messages (`v_messages`, `v_message_media`), logins of
  other databases (`v_databases`), the event socket password (`v_settings`) and passkeys
  of portal users into the snapshot. Nothing used them. Delete old snapshots that are no
  longer needed; they hold what the database had in these tables (#413).
- The report says what the tables of FusionPBX's own portal and of paging groups are,
  instead of only "table not modeled" (#413).
- A caller's name of three characters, such as `}0,`, no longer adds a target to a
  `bridge` when the dialplan puts the name in a longer text. The runtime then dialled
  one digit of the caller's choice (#409).
- `*72` to `*74`, `*77` to `*79` and the agent status say what they changed also when
  the state file or the database cannot be written. The change was in effect, but the
  caller heard only the hang-up, and dialing `*77` once more undid it (#417).
- A change made by phone while the database was away no longer overwrites a newer one
  that was made just as the database came back (#418), nor when another request makes
  that newer change while the queued one is being sent (#420).
- A variable of the calling extension that the dialplan removes, such as the ring time
  with `unset call_timeout`, stays removed. After the next unanswered `bridge` or
  transfer, the extension's own value was back: the phones rang for a shorter time, or
  a caller ID was shown that the dialplan had taken away (#421).
- With `--store-dsn`, a phone that transferred a call to a number with a NUL character
  (`%00`) in it could stop the runtime from storing anything until it was restarted:
  changes made by phone and the list of new voicemail messages were in memory only,
  and the restart lost them (#422).
  In a database whose encoding is not UTF-8, some rare characters in a caller's name
  or number had the same effect (#423).

## v0.4.5 — 2026-12-29

**Security:** in v0.4.4 and earlier, when `map` had to make a SIP domain again after
`devices` had run, the new domain had no provisioning password, and `devices` did not
say so. Whoever knew a phone's MAC address could download its SIP passwords. If that
may have happened, run `devices --execute` with this version at once (#384).

**Upgrading from v0.4.4:** replace both binaries and restart `fusion-runtime`; most
fixes need no more than that. Some need a further step:

- Run `model`, `media` (if you uploaded audio) and `map` again for the settings that
  `model` read wrongly (#375) and for conditions with both a field and a time (#391).
  A new IR has no audio URLs, so without `media` greetings and messages stop playing.
- Run `devices` again as well if phones have lines in another domain of the
  installation (#381).
- If `ingest` read the database with `sslpassword` in the URL, delete the old
  snapshot and configuration files or change that password (#376).
- If `map` ran again without the `--domain-label` of the first run, see #385 below.

### Fixed

- A dialplan condition, IVR option, voicemail option or number translation whose
  expression uses PCRE features Go cannot compile (look-around, backreferences,
  possessive quantifiers) now matches as FreeSWITCH does instead of silently never
  matching. Expressions that neither engine can read, such as those with `\h` or
  `\K`, are reported as warnings (#403, #404, #405).
- `map` records what a phone number did before it changes the number. When the answer
  to that change was lost, the next run took the number for one that had always
  pointed at `fusion-runtime`, and `teardown` could not restore it (#370).
- `devices` records the phones of a batch before it imports them. When the answer was
  lost, the next run took them for phones that the account had before the migration,
  and `teardown` left them in VoiceML Apps (#372).
- A mailbox that forwards its messages without keeping them keeps a message when all
  the mailboxes it forwards to were deleted. The message was in no mailbox (#373).
- `map`, `report` and `status` refuse to write over a file they read. A `--runtime-out`
  that was the ledger replaced it, with the generated passwords and what `teardown`
  needs; `report --out` and `status --json` could replace the ledger or the IR (#374).
- `model` reads the settings of a domain in their order, as FusionPBX does. With two
  provisioning passwords, or a setting saved twice, it could take the wrong one (#375).
- `ingest` keeps no password of the database connection in the snapshot. `sslpassword`
  in a `postgres://` URL stayed in clear and also reached the configuration, as did a
  password with `://` or an escaped space in a `key=value` string. If you used one of
  these, delete the old snapshot and configuration files or change the password (#376).
- `model` and `report` say that FusionPBX versions before 4.5.11, such as 4.4.0 and
  4.4.1, are outside the supported range. They counted as supported, though their call
  block rules, for one, do not migrate (#377).
- An IVR option can use `{caller_id_number}`, `{caller_id_name}`, `{accountcode}` and
  `{uuid}`, as in FusionPBX. They were passed on as text (#378). Other variables, such
  as `${domain_name}`, are not filled in there, as FusionPBX drops the `$` (#382).
- A second `devices --execute` leaves the provisioning credential alone on a SIP domain
  that served phones before the migration. The first run did, but the next one replaced
  it, which locked those phones out (#395).
- The dialplan goes on after `respond` with a code below 400, such as `180 Ringing`, as
  on FreeSWITCH; only `302` ends the call. Every such code ended it (#396, #399).
- A name with an apostrophe in the variables of a `bridge`, such as `Joe's`, no longer
  swallows what comes after it: the other variables, and the next targets, which did not
  ring (#398).
- An IVR option that matches digits with a regular expression fills in `{group.1}` to
  `{group.3}` like `$1` to `$3`, and keeps only the digit of `$0`, `$4` and higher, as
  in FusionPBX. `transfer 100$0` went to another extension than there (#393).
- `model --out` refuses to write over the snapshot's `meta.json` and tables, and
  `verify --json` over the suite's `ir.json` and anything in `cases/` (#379). `codes`
  and `devices` refuse a `--state` that is the IR.
- The commands also see that an output is a file they read when the path goes through
  a link to a directory, or when the input is itself a link (#380).
- A desk-phone line that registers in another domain of the installation keeps that
  domain. `devices` looked its user up in the phone's domain, so the line got the same
  number there, somebody else's extension, or was left out. If you have such phones,
  run `model`, `map` and `devices` again (#381).
- `devices` sets the provisioning username and password again for a SIP domain that
  `map` had to make again. It called them "in force", but the new domain had none, and
  whoever knew a phone's MAC address could download its SIP passwords. The first run
  with a ledger from an older version sets those of the ledger once more; if you
  changed them in VoiceML Apps since, change them there again afterwards (#384).
- `map` keeps the name of a SIP domain it has made. Run again without the first run's
  `--domain-label`, it reported success, but wrote a name that VoiceML does not have to
  the ledger and `runtime.json`: calls from phones were then handled as calls from
  outside, and calls to phones failed. If that happened, run `map --execute` once
  without `--domain-label` and reload `fusion-runtime`. Options that ask for another
  name are refused, because VoiceML does not rename a domain (#385).
- `codes` hands out no codes of disabled extensions, nor those of a login or a SIP
  domain that has been replaced, which no longer work (#386).
- `report` counts the app codes that no longer work because the login or the SIP domain
  was replaced (#388), and those of extensions that are disabled or gone. The latter may
  still sign an app in until `map --prune --execute` removes the login (#390).
- A dialplan condition typed in the XML editor with both a field and a time, such as
  `destination_number` and `hour`, runs when either of them matches, as in FreeSWITCH.
  The runtime wanted both. `model` warns about such a condition, because its author
  most likely meant both as well (#391). Run `model` and `map` again to see it.
- The variables of a `bridge` are read as FreeSWITCH reads them. A comma after a backslash,
  as in `Joe\, Jr`, belongs to the value (#400); a single apostrophe at either end of a
  value stays, and pairs of them inside it go (#401).

## v0.4.4 — 2026-12-29

**Upgrading from v0.4.3:** replace both binaries. The configuration does not have to
be made again, unless phones lack the keys of a device profile from another domain
(#359): then run `model` with the new `fusion-migrate`, `media` if you uploaded
audio, and `devices` again.

### Fixed

- A phone keeps the keys and settings of a device profile that belongs to another
  domain, as when FusionPBX moved the phone there with its profile. They were left
  out, and `model --domain` dropped the profile itself (#359).
- When the address given for the API redirects elsewhere, `map`, `teardown`,
  `devices` and the message-waiting lamps report an error that names the new
  address. A change became a read on the way and was reported as done (#366).
- `fusion-runtime` with `--tls-cert` takes over a renewed certificate by itself
  within a minute, and on `SIGHUP`. It served the one it had read at the start
  until that expired, and then no call could be handled. Behind a reverse proxy
  nothing changes (#367).

### Documentation

- The deployment guide says how to reset a forgotten voicemail PIN and bring back
  a deleted message in the PostgreSQL store; it did so for the state file only.
  Its example commands and systemd unit pass `--default-tz` (#357).
- The report and the guides say that BLF works between phones on different SIP
  servers, which the platform now supports (#364).

## v0.4.3 — 2026-12-29

**Security:** in v0.4.2 and earlier, a caller's name could add targets to a dial
string when a dialplan puts the name in a `bridge`, so a caller could make the
runtime dial a number of their choice. Upgrade `fusion-runtime` on every site that
is already running it (#332, #335).

**Upgrading from v0.4.2:** install both binaries, run `model`, `media` (if you
uploaded audio) and `map` again and restart `fusion-runtime` with the new
`runtime.json`. A new IR has no audio URLs, so without `media` greetings and
messages stop playing.

- Give `fusion-runtime` the zone of the old FusionPBX server with
  `--default-tz` (the `Time zone` line of `timedatectl` there). Opening hours,
  holidays and conference room times depend on it.
- If you mapped an ACL with deny entries, look at what `map` lists as left over:
  those networks are still admitted until `--prune` or a deletion by hand.
- `map --assign-destinations` leaves out numbers that it took before: those of
  two or more domains, and those in another context than `public`. Read the plan
  before `--execute`.
- Run `ingest` again first if it read a live PostgreSQL with a restricted login,
  if a plain dump may have been cut off, or if an earlier `ingest` was stopped.

### Fixed

- `date-time` conditions accept FreeSWITCH's datetime forms, including unpadded hyphenated dates, compact 14-digit values and time-only ranges based on the server date, and reject slash dates that FreeSWITCH does not accept (#349).
- `model` warns when the IR it replaces had the URLs of uploaded audio. The new
  IR has none, so greetings, recordings and migrated voicemail messages stop
  playing unless `media` runs again before `map`. The upgrade notes of v0.4.1
  and v0.4.2 and step 9 of the cutover runbook left that out and are corrected
  (#297).
- `media` writes a URL that can be fetched when the S3 bucket's name has a dot
  (`audio.example.com`); the certificate check failed on the former one. If your
  bucket has such a name, run `model`, `media` and `map` again, because `media`
  skips audio that has a URL (#298).
- A call from an extension has the variables `directory_full_name`,
  `directory-visible` and `directory-exten-visible`, as FusionPBX's directory
  gives them (#299).
- The report names enabled mailboxes with `voicemail_tutorial` as a manual
  follow-up and says the first-login voicemail tutorial is not played:
  FusionPBX opens the tutorial to record a name, change the PIN and record a
  greeting, while `fusion-runtime` opens the main menu (#301).
- `map --assign-destinations` leaves out a number that is an inbound destination
  of two or more domains, and the plan and the report name them. Until now the
  last domain got its calls without a word. `--assign-phone <number>=<domain>`
  decides (#302).
- `map --assign-phone` refuses a number that is not E.164, `codes --extension` an
  extension that is not there, and `devices --line-transport` and `--line-port`
  what is no transport or port. They were planned or ignored until now (#303).
- `model --domain` keeps a gateway of another domain that a kept route dials,
  without its password. It was left out without a word, `--map-gateway` could
  not name it, and its calls went over VoiceML's carrier (#304).
- `model` warns of a gateway that FusionPBX loads on one server only (its
  `hostname`), as it does for dialplans (#305).
- An inbound destination saved as "Global" in FusionPBX belongs to the domain
  that its dialplan sets, so `map --assign-destinations` assigns its number and
  `model --domain` leaves it out for another customer. The number was skipped
  with `no such domain ""` while the report counted it as assigned. One whose
  dialplan sets no domain is named, for `--assign-phone` (#307).
- An IVR menu option on `#` runs. The key counted as no entry, so the caller
  heard the greeting again until the menu gave up (#308).
- A phrase that was set to "Global" or given to another domain after its steps
  were made plays in the domain of its steps, where FusionPBX plays it. It was
  silent, and the report named it as a missing sound (#309).
- A phone that calls a busy number shows busy, and one that calls a number that
  no dialplan takes shows that it does not exist, as on FusionPBX. Both were
  told that the call was declined. The cause in `hangup USER_BUSY` counts too
  (#310).
- A caller who presses only the terminator of a `read` that keeps it (`+#`) has
  entered it, and `read_terminator_used` names the key. It counted as no entry
  (#311).
- `map --map-acl` leaves out an allowed network that has a denied address in it,
  and an entry without a type. FusionPBX refuses such addresses, but VoiceML
  admitted them without a password. If you mapped an ACL with deny entries, run
  `map` again: what it lists as left over is still admitted until `--prune` or
  a deletion by hand (#314).
- `map` says when a number it takes over has a `VoiceFallbackUrl`. It keeps the
  address, which gets the number's calls when `fusion-runtime` fails (#315).
- `map --assign-destinations` leaves out a number whose inbound destinations are
  all in another context than `public`, and the plan names it. `fusion-runtime`
  starts calls from outside in `public`, so it would hang up on the callers. If
  you still want the number on `fusion-runtime`, use `--assign-phone` (#316).
- The report names inbound destinations in a non-public context also when the
  site has no others. It said nothing about them, although no inbound call
  works there (#318).
- Contexts such as `public@example.com`, `example.com.public` and `Public` count
  as non-public there, because a call that starts in `public` does not get their
  dialplans (#319).
- `devices` no longer reports a source line 1 using `sip_port=7060` as an
  override; 7060 is the target's own port (#306).
- `map --map-gateway` brackets a bare IPv6 gateway proxy in the BYOC policy
  target. It emitted the malformed `sip:2001:db8::1` instead of
  `sip:[2001:db8::1]` (#312).
- The report names enabled inbound destinations with a non-public
  `destination_context` as manual follow-ups, since `fusion-runtime` starts
  calls from outside in `public` (#313).
- `devices --allowed-cidr` validates and normalizes the list before any request:
  bare IPs become `/32` or `/128`, prefixes are masked and deduplicated, and at
  most 16 networks are accepted. Invalid or over-long lists used to reach the
  import API after the domain's provisioning credential had changed (#317).
- A phone can transfer a call it has placed, also to an outside number. VoiceML
  refused the transfer of an outside call, and a transferred extension went on
  as an outside caller with the number of the one who called it, so it could not
  be sent to an outside number. The phone that transferred rings no further
  destination of its dialplan (#321).
- The report also checks the options of voicemail boxes: applications and scripts
  that `fusion-runtime` skips, recordings that were not uploaded, and patterns
  that never match (#322).
- `ingest` refuses a name in `--include-table` or `--exclude-table` that matches
  no table of the source. With a misspelled one, the table was missing from the
  snapshot, or was captured although it was to be left out (#323, #326).
- The report names extensions that send an e-mail for a missed call as a manual
  follow-up, because `fusion-runtime` sends none. It named ring groups only
  (#327).
- Called phones show the name that FusionPBX gives a call: the prefix of a ring
  group, queue or menu, the name of the calling extension, or the one that a
  dialplan sets. The runtime worked these names out and then left them out of
  the `<Dial>` (#328).
- `map` leaves out an ACL's allow node for every address (`0.0.0.0/0`) and says
  so. VoiceML would have admitted nobody by it (#330).
- `devices` no longer says that phones only need the new address when FusionPBX
  has a provisioning password but does not ask phones for it: it has to be
  entered on them (#329).
- Security: a caller's name can no longer add targets to a dial string. With a
  dialplan that puts the caller's name in a `bridge`, a name with brackets,
  quotes or commas made the runtime dial a number of the caller's choice
  (#332, #335; FusionPBX fixed the same in its scripts on 2026-12-28).
- The report names IVR menus that are set to another language or voice than
  FusionPBX's English default as a manual follow-up, because `fusion-runtime`
  speaks its prompts in English (#333).
- `ingest` refuses a plain dump that was cut off between two tables. It read the
  tables after the cut as empty, so the migration went on without them (#334).
- `ingest` from a live PostgreSQL refuses a login that may not read some of the
  tables, and names them. They were missing from the snapshot without a word
  (#337).
- After an `ingest` that was stopped, by a full disk for example, the next one
  replaces an audio file that was cut off, and `model` refuses the unfinished
  snapshot. The cut-off audio was kept and uploaded (#338).
- The report names the SIP headers that dialplans set for the called phone and
  `fusion-runtime` does not send, among them `Alert-Info`, an inbound
  destination's distinctive ring (#340).
- The report names the agents of each queue who start logged out or on break
  and so get no calls. Their status is the one of the edit form in FusionPBX;
  who is logged in today is not in the database (#344).
- A failed `<Dial><Sip>` leg's `DialSipResponseCode` becomes the FreeSWITCH
  hangup cause as sofia maps it (403 `CALL_REJECTED`, 404 `UNALLOCATED_NUMBER`,
  484 `INVALID_NUMBER_FORMAT`, 408/504 `RECOVERY_ON_TIMER_EXPIRE`, …) for
  `originate_disposition`, `continue_on_fail` and `failure_handler`;
  `continue_on_fail`/`failure_causes` match FreeSWITCH's cause numbers, and
  follow-me and ring-group timeout destinations run on the causes their scripts
  name (#341).
- A queue agent whose contact goes through `sofia/gateway`, or sets its own
  `group_confirm_key`, is asked to press 1 before the caller is connected, as
  `callcenter.conf.lua` adds it, so an outside voicemail does not take the
  caller; agents on the site's phones are not asked (#343).
- `fusion-runtime --default-tz` is used for `date-time` (holiday) and `dst`
  conditions, which FreeSWITCH reads in the server's time zone; without it the
  runtime warns at start and the report names the dialplans, and the runbook
  says how to find the server's zone (#342).
- The commands carry the time zone data themselves: on Debian 13, or a host
  without `tzdata`, a domain zone such as `US/Eastern` was unknown and its time
  conditions ran in the host's zone (#346).
- Opening hours follow `fusion-runtime --default-tz` when the dialplan sets no
  `timezone`, as they followed the server's clock in FreeSWITCH. FusionPBX's time
  zone setting came first until now, and that is `UTC` on a site where nobody
  saved it, so such a site opened and closed hours off. Without the flag the
  setting still counts, also in the spelling of FusionPBX versions since June
  2026; the warning at start and the report now name dialplans with ordinary
  hours too. `tod_tz_offset` goes before `timezone`, as in FreeSWITCH. In
  `verify` scenarios `time_zone` works like the flag (#347).
- A `tz-offset` time condition whose value is not a number matches, as in
  FreeSWITCH, which ignores the value and compares the current offset with
  itself; a fractional number is truncated like `atoi` (`-4.5` means `-4`).
  The runtime rejected both and never matched (#348).
- Conference rooms with a start or stop time and `${strftime}` follow
  `--default-tz` whatever `timezone` the dialplan sets, as they followed the
  server's clock on FusionPBX, and `strftime_tz` without a zone is GMT. The
  warning at start and the report name such rooms, and conditions on
  `${strftime}` (#351).
- The report names conference centers whose moderators FusionPBX asks for an
  account code (`conference_center/account_code_enabled`); `fusion-runtime` does
  not ask (#352).
- `fusion-runtime` started with `--state-file` and `--store=postgres` copies the
  file into a store that has no state yet, and says so. Until now it ignored the
  file without a word, so after the move `*97` no longer listed the messages
  left since the cutover, and PINs, forwarding and agent logins set by phone
  were gone. The deployment guide describes the move, and what to do when a
  second `--config` is added (#354).
- A setting that FusionPBX keeps as a list, such as several provisioning
  passwords, gives its first value, and default settings apply in their order,
  as in FusionPBX. `devices` could take over another password than the one that
  FusionPBX writes for the phones (#353).
- The report says that an IVR menu's separate inter-digit timeout is not
  reproduced (#336).

## v0.4.2 — 2026-12-28

**Upgrading from v0.4.1:** v0.4.1 cannot complete `map --execute` against
VoiceML; use this version for every step from `model` on. Install both
binaries, run `model`, `media` (if you uploaded audio) and `map` again and
restart `fusion-runtime` with the new `runtime.json`. A new IR has no audio
URLs, so without `media` greetings and messages stop playing. If a `map --execute` of an earlier version stopped after the SIP
domain, run it again: it adopts the domain, and a later `teardown` then needs
`--include-adopted` to delete it. Run `devices --execute` again if phones with
more than one line were imported, and have those phones fetch their
configuration again.

### Fixed

- `map --execute`, `--check-tenant`, `status`, `codes` and `teardown` work
  against the platform. They asked for the 2010-04-01 API without
  `.json` in the path, which VoiceML, like Twilio, answers in XML. `map` stopped
  at its first operation, after the SIP domain had been created; run it again
  and it adopts that domain (#282).
- A call from an extension has the variables `default_language`,
  `default_dialect` and `default_voice` from the extension's language settings,
  and `call_group`, as FusionPBX's directory gives them; `${user_data(...)}`
  answers for them as well (#276).
- A voicemail with transcription enabled emits a standard Twilio `<Record>`
  (`transcribe` and `transcribeCallback`) without `transcribeCallbackMethod`,
  which is not a `<Record>` attribute. VoiceML logged a `12200` schema warning
  Notification on every transcribed voicemail deposit; Twilio posts the
  transcription callback via `POST` in both cases (#278).
- `model` warns about an enabled extension that sets a registration limit, a
  forced contact or expiry, `force_ping`, a media path or its own codec list.
  VoiceML has no setting for these on a single extension, and they were dropped
  without a word (#280). A `nibble_account` gets a warning of its own: nothing
  charges calls to it on VoiceML (#281).
- A caller stays in ringing until somebody picks up, as with FusionPBX. The
  runtime's `<Dial>` had no `answerOnBridge`, so VoiceML answered callers, and
  their carriers charged them, as soon as a phone rang, also when nobody took
  the call. A dialplan's `answer` still answers at once (#283).
- The request VoiceML sends when a caller has hung up during a prompt no longer
  runs the dialplan once more for the ended call (#284).
- A caller who hides the number, with `*67` or through a DISA with
  `privacy=true`, is not shown any more. Calls to the site's phones and over a
  gateway mapped as `byoc` carry no number. VoiceML's own carrier takes no such
  call: the caller hears that it was not placed. Before, the call went out with
  the number and nothing said so. Emergency calls always show it (#102).
- A caller with a hidden number reaches an outside number the call is forwarded
  to, such as a mobile in a ring group. VoiceML's carrier refuses calls without
  a number, so the call presents the number that was called (#285).
- `devices` gives lines 2 and up port 7060, or 7061 with `--line-transport tls`.
  They got 5060, where VoiceML has no SIP server. Line 1 is written by VoiceML
  Apps, which has the same fix: until its release is
  live, a provisioned phone cannot register. The runbook has the server and
  ports for phones configured by hand and says how to check one phone first
  (#286, #292).
- `fusion-runtime` checks the signature of a webhook with a repeated form field
  as VoiceML now makes it: over the first value only (#287).
- A recording started by a dialplan on a call placed by a phone writes both
  parties separately (stereo), as on FusionPBX: `model` seeds the fixed
  directory variables of an extension, including `record_stereo=true`,
  `transfer_fallback_extension`, `export_vars` and the default `limit_max` of
  5 (#290).
- The report and docs describe VoiceML's BLF support for extension calls (SIP
  `Event: dialog`, lab-proven only; cross-server BLF awaits
  the cross-server rollout) and list online presence, the operator panel and
  feature lamps as the remaining gaps; the cutover runbook has a BLF check
  (#288).
- The report names enabled mailboxes with a `voicemail_sms_to` address as a
  manual follow-up: FusionPBX can send SMS new-message notices
  (`voicemail/voicemail_to_sms`, `send_sms.lua`), which the migration does not
  (#293).

## v0.4.1 — 2026-12-28

**Upgrading from v0.4.0:** install both binaries and restart `fusion-runtime`
with the new `runtime.json` (run `model`, `media` and `map` again first so the
directory and report fixes reach them; run `map --execute` for number, trunk or
ACL changes, and `devices --execute` after `model` for phone and profile fixes).
A new IR has no audio URLs, so without `media` greetings and messages stop
playing.

- **If you use DISA, or callers can put text into dialplan variables:** read
  the security entries below. DISA checks its PIN in constant time and refuses
  telephone destinations to outside callers without a proper caller ID
  (#232, #233); a caller's name and addresses and a transfer's target are no
  longer evaluated for `${...}` references (#272).
- **If you took the source from a data-only `pg_dump`** (no `CREATE TABLE`
  statements): re-run `model` from that snapshot, then `media` and `map`, and
  `devices --execute` where phones are imported — `t`/`f` booleans in device,
  do-not-disturb, forwarding and IVR settings were read wrong (#252, #253).
- **If `map` says an extension got a new login:** its phone keeps the old login
  until `devices --execute` runs again.

This release was tested with the scenario suite, generated webhooks and a
simulated VoiceML account, not with live calls or a live account.

### Added

- Reference scenarios for call flows (initial destination, three wrong PINs,
  PIN toggle by feature code, later call routed by the new flow position),
  call block (inbound busy, number-prefix reject and extension routing, an
  outbound rule scoped to one extension, and non-matching calls passing
  through), emergency routing (911 with `emergency_caller_id_number` over
  `outbound_caller_id_number`, and 933 rewritten to address check 922), and
  user-defined phrases (FreeSWITCH prompt, text, recording-library file,
  pauses and URL in order via `phrase` and `phrase:` playback) (#237).

### Security

- DISA is hardened (#232): the PIN is compared in constant time; the
  authenticated caller presents the DISA caller ID — the dialplan's
  `outbound_caller_id_*`, else that of the calling extension or, for a call from
  outside, of the extension behind the DISA number — on inside and outside
  destinations alike (before, their own caller ID presented); a call from
  outside with no such caller ID does not reach telephone numbers, instead of
  going out as the caller's own number (#233).

### Fixed

- **Calls between phones ring again** when `effective_caller_id_number` holds the
  extension's own number, as it usually does in FusionPBX. The runtime sent
  that number as `callerId`, and VoiceML refuses one that is not a number of
  the account (21210), also for a phone. Only an outside number is presented
  now. Without one, VoiceML passes the caller's own identity to a phone, and a
  call to an outside number shows the extension's outbound number (#239).
- A ring group without a caller ID number of its own presents the one that the
  dialplan set, as a bridge does. Its members saw the caller's own number, and
  a DISA call did not ring the group's outside numbers (#240).
- A bridge or ring-group target of a kind the runtime does not know is no longer
  dialed as a telephone number made of its digits: `loopback/app=…`, a feature
  code such as `*991001`, or `null/1` could call a stranger. The log names the
  target. `${sofia_contact(…)}`, `${group_call(…)}` and
  `sofia/<profile>/<user>%<domain>`, usual in hand-written dialplans, now ring
  the phone or the call group (#241).
- A ring-group or follow-me destination that is a number of the domain itself is
  no longer sent to the carrier. The members of another ring group ring as part
  of the group; a menu, queue, call flow or conference is left out, because a
  called leg has no dialplan. The report names both (#244).
- An outside number in a ring group, a follow-me or a `loopback/` target goes
  through the domain's outbound routes, as in FusionPBX: a prefix the route
  strips is no longer dialed, and a gateway mapped with `--map-gateway` is used
  for it. A number that a time condition or another dialplan answers rings where
  that leads, or not at all, instead of going to the carrier. A number that no
  route takes is still dialed as written, and the log says so (#245).
- DISA no longer invents `callerId` from an extension's bare internal number
  when neither the dialplan nor the extension sets an outside caller ID. VoiceML
  refuses an unowned explicit `callerId` with 21210 on `<Sip>` as well as
  `<Number>`, so that fallback broke inside extension bridges and let outside
  legs from outside callers past the runtime's refusal (failing on the
  platform instead of `<Hangup>`). Only an outside number (`+…` from
  `outbound_caller_id_number` or `effective_caller_id_number`) is used; with
  none, inside `<Dial>` omits `callerId` and a phone's outside DISA call emits
  `<Dial>` with no `callerId`, as a non-DISA call of that phone does (#236).
- `map` prints a note when an extension gets a new login. A desk phone already
  imported into VoiceML Apps keeps the deleted one until `devices --execute` runs
  again. The notes of v0.4.0 mention only the phone's own configuration and `codes`.
- `media` writes a working URL for a file with a plus sign in its name. VoiceML
  could not fetch the audio before. If you have such files, run `model`, `media`
  and `map` again: a URL that is in the IR already is kept.
- A DISA call no longer fails with an error when the last member of a ring
  group is offline and its "not registered" destination is an outside number
  that DISA may not call. The group's timeout destination follows (#247).
- `ingest` refuses a tar-format dump (`pg_dump -Ft`), as it did the custom
  format, and ends with an error when the source has no domain, such as a
  schema-only dump. Both gave an empty snapshot and exit code 0 (#249).
- A phone keeps the programmable keys of a device profile that has keys for
  several vendors. The key of another vendor with the same number took their
  place and was then left out. If you have such profiles, run `devices` again
  (#251).
- `model` reads Postgres `t`/`f` booleans in the device tables too (as #51
  already did for the other tables). With a data-only `pg_dump` (which has no
  `CREATE TABLE` column types to convert `t`/`f` from) or text-typed boolean
  columns, disabled profiles, phones, lines and settings came out enabled,
  shared lines came out unshared, and protected keys came out unprotected.
  Run `model` again from that snapshot, then `map` and `devices` as needed (#252).
- With a data-only `pg_dump`, do not disturb, call forwarding on busy and on no
  answer, and direct dial of an IVR menu came out off for everybody. Run `model`
  again from that snapshot, then `media` and `map` (#253).
- A name given twice with different values in `--map-acl`, `--assign-phone`,
  `--domain-label`, `--list-caller-id`, `--map-gateway` or `--model-override` is
  refused. The last value won without a word: of one ACL for two domains, only
  the second got it (#255).
- The mapping matrix said that VoiceML does not offer Voice v2 Recording
  Configurations. It does now; the migration does not use them (#258).
- The mapping matrix said that a ring-group member set to confirm is asked twice;
  it is three times (#260).
- The report names the settings of a gateway that do not migrate, such as the
  From user and the codecs (#259), where an enabled gateway has them set to
  something other than FusionPBX's defaults (#261).
- The report leaves disabled mailboxes out: their messages, greetings and
  e-mail addresses no longer ask for a follow-up (#263).
- The runbook's comparison before the numbers are ported works: it said to call a
  test number as it is, which the runtime hangs up. The number's webhook has to
  name the number it stands for (#265).
- The `call-block` reference scenario now reaches the domain context through a
  real transfer query, as VoiceML sends it, instead of a replay-only context
  field the HTTP server ignores. A new CI test replays every reference
  scenario through the real HTTP webhook handler with verified signatures and
  checks it gives the same TwiML as `fusion-migrate verify` (#267).
- An outside call that is forwarded to an outside number goes through. The
  runtime asked for the caller's own number as `callerId`, as FusionPBX's call
  forwarding sets it, and VoiceML refuses a number that is not the account's
  (21210). It passes the caller's number on when none is asked for (#268).
- Calls caught in a forwarding circle (or forwarded to an extension that
  forwards again) no longer answer with `<Redirect>` without end. Like
  FreeSWITCH's `switch_ivr_session_transfer`, the runtime counts transfers per
  call — `max_session_transfers` if non-empty, else `max_forwards`, starting
  from 70 when unset — and hangs up with `EXCHANGE_ROUTING_ERROR` and a log
  line when the budget runs out (#269).
- A call from a phone has the variables `${caller_id_number}` and
  `${caller_id_name}` that FusionPBX's directory gives it: the extension's
  number alias, or its number without one, and its number. The name was
  empty, and the alias was not used (#266).
- `caller_id_name` and `caller_id_number` keep the value that a dialplan or a
  menu's caller ID prefix gave them for the rest of the call. The caller's own
  replaced it after a transfer or a pressed key (#270).
- A variable substring with the smallest 64-bit integer as its negative offset
  (`${x:-9223372036854775808}`, possible in a migrated or hand-written dialplan)
  no longer panics the runtime. The offset arithmetic overflowed and sliced
  before the start of the value, which dropped the webhook HTTP connection
  with no TwiML. As in FreeSWITCH, an offset reaching further back than the
  value is long keeps the whole value (#271).
- **Security:** a caller could choose a name with `${...}` references in it.
  The runtime evaluated them, and a name that refers to itself several times
  kept it busy without end. As in FreeSWITCH, the caller's name and addresses
  and a transfer's target can no longer hold a reference, and one expansion
  follows at most 10,000 of them (#272).
- `${user_data(...)}` answers for an extension's `caller_id_name`,
  `caller_id_number`, `domain_name`, `domain_uuid` and `extension_uuid`, which
  FusionPBX's directory gives every user; an extension setting of the same
  name takes precedence (#273).

## v0.4.0 — 2026-12-27

**Upgrading from v0.3.3:** install both binaries, run `map --execute` again with
the same `state.json` and flags, and restart `fusion-runtime` with the new
`runtime.json`. `model` and `media` need not run again.

- If you ever gave an ACL to another domain with `--map-acl`, do this soon: its
  addresses can still call the former domain without a password. The first run
  takes each ACL in `--map-acl` off all migrated domains but the one named
  there. If you mapped one to a second migrated domain by hand, map it there
  again afterwards.
- An extension whose number changed in FusionPBX since the first `map` gets a new
  login. Configure its phone with the new number, and run `codes` again for its
  app.

This release was tested with the scenario suite, generated webhooks and a
simulated VoiceML account, not with live calls or a live account.

### Added

- `map --prune` deletes what earlier runs created and the plan no longer has,
  such as the login of an extension that was deleted in FusionPBX. A dry run
  shows it first. Phone numbers, and resources that were on the account before
  the migration, are never pruned.

### Changed

- The state keeps the entry of a voicemail message deleted by phone for 30 days,
  with the time of deletion, before removing it. It used to go at once. The
  caller cannot reach the message in either case.
- The report lists notifications and SIP profiles as `approximated`, as the
  mapping matrix does. It called them not migratable.

### Fixed

- `map` replaces the login of an extension whose number changed in FusionPBX.
  It kept the old number as the username, so the phone could not register under
  the new one.
- `map` works again for an extension, ACL or domain that was deleted in
  FusionPBX and made again under the same name. Its new entry takes over the
  resource of the old one; each run used to fail with "already belongs to".
- An ACL that `--map-acl` moves to another domain is taken off the former one. It
  used to stay there, so its addresses could still call that domain without a
  password. The first `map --execute` with this version also clears such
  mappings left by earlier runs, unless both the ACL and the domain were on the
  account before the migration.
- Released binaries print the plain version. Of v0.3.3, all but
  `fusion-migrate` for amd64 print `v0.3.3+dirty`; their code is that of the tag.

## v0.3.3 — 2026-12-27

**Upgrading from v0.3.2:** install both binaries and restart `fusion-runtime`.

- If the site has dialplans whose conditions use `regex="any"`, `"all"` or
  `"xor"`, run `model`, `media` and `map` again with the same `state.json` and
  flags, on the snapshot you have, before the restart. A new IR has no audio
  URLs, so without `media` greetings and messages stop playing.
- Check the start commands and service files. Both programs now stop at an
  argument that is no flag, and `--state-file` of `fusion-runtime` must not name
  the `--state` file of `fusion-migrate`.
- On an IVR run by `ivr_menu.lua`, `menu-sub` no longer opens the sub-menu, as
  in FusionPBX. The `ivr` application, the default, still does.

This release was tested with the scenario suite and generated webhooks, not with
live calls.

### Added

- `fusion-migrate version` and `fusion-runtime --version` print the version, and
  the runtime logs it when it starts.

### Fixed

- Forward on busy and on no answer: after several bridges, or one with `|`, a
  first busy phone counts, as in `failure_handler.lua`. The call follows the
  forward on busy even when a later phone did not answer.
- `playback {loops=N}tone_stream://…` repeats the tone N times, and without end
  for `-1`, as the stock milliwatt test `*9197` asks for. It played once.
- A `read` in a dialplan now reports `read_result` as `success`, `timeout` or
  `failure` like FreeSWITCH, and carries out `=`, `+` and `x` terminators
  (ending at the terminator, keeping or requiring it as the prefix says):
  the platform's `<Gather>` callback already sends `FinishedOnKey`.
- `*21` (toggling follow-me by phone) now also turns off do-not-disturb and
  forward-all on the extension, as `follow_me.lua` does: an extension in
  do-not-disturb or forwarding all calls follows its rule again after `*21`.
  An extension without a follow-me rule gets the same instead of a hangup.
- On an IVR run by `ivr_menu.lua`, `menu-exit`, `menu-top`, `menu-back`,
  `menu-sub` and `menu-play-sound` options are skipped, as the script skips them,
  and the digits count as unmatched input. `menu-exit` used to hang up the caller
  and `menu-sub` to open the sub-menu. The `ivr` application, FusionPBX's default,
  still carries them out.
- Both programs refuse an argument that is no flag. They used to ignore it and
  every flag after it, so `--insecure-skip-signature false` accepted unsigned
  webhooks; a flag is turned off with `=false`.
- `fusion-runtime` refuses a `--state-file` that is the ledger of
  `fusion-migrate`, and `fusion-migrate` a `--state` file that is the runtime's.
  Each used to accept the other's file and write over it. With the ledger, the
  generated passwords and the record of what to tear down were lost. The README's
  quick start named the same file for both.
- `model`: a condition with `regex="any"`, `"all"` or `"xor"` is read from the
  dialplan editor's rows too, for a dialplan without usable XML. Its tests were
  ignored, so the dialplan did not match. Run `model` again to pick this up.
- `set` with an empty value removes the variable, so the domain's or global one
  applies again, and `_undef_` is stored as an ordinary value, both as in
  FreeSWITCH.
- A caller ID that is no number, such as `_undef_` or `Unknown`, is left out of
  the `<Dial>`; VoiceML refused the call. `anonymous` is still sent. A phone's
  call to an outside number then presents the extension's own number.
- `set` splits at the first `=` or, without one, at the first comma; `export`
  splits at `=` only. A name alone removes the variable, as in FreeSWITCH.
- `export` with a `nolocal:` or `_nolocal_` prefix leaves the caller's own
  variable alone. An exported `origination_caller_id_number` still reaches the
  called phone.

## v0.3.2 — 2026-12-27

**Upgrading from v0.3.1:** install both binaries and run `model`, `media` and
`map` again with the same `state.json` and flags, on the snapshot you have. A new
IR has no audio URLs, so without `media` greetings and messages stop playing. Then
restart `fusion-runtime` with the new `runtime.json`, and read the new report.

- The state file or store of `fusion-runtime` holds voicemail PINs from now on.
  Keep it and its backups private.
- `fusion-runtime` does not start with two `--config` files of the same domain.
- Commands fail where they did nothing before: `status` and `codes` without their
  `--state` file, `map` and `devices` on names that the IR does not have.
- `map` lists what is left over from earlier runs, and deletes none of it.
- A gateway mapped with TLS keeps its trunk, which cannot carry a call. Delete it,
  or point its target at UDP or TCP.

This release was tested with the scenario suite and generated webhooks, not with
live calls.

### Added

- `*97` has the advanced menu of FusionPBX (`5`): users record a greeting or
  choose another, and change their PIN. The changes are kept in the state file or
  store, which holds PINs from now on. Not tried on a live call yet.

### Fixed

- `$1` in an anti-action, or in an action whose condition has no parentheses, is
  left as it is, as in FreeSWITCH. It was removed.
- A condition on a field without `$` reads the call's own fields only, in upper or
  lower case, as in FreeSWITCH; a variable has to be written `${name}`. The runtime
  also read variables by their bare name.
- `map --execute --generate-passwords` checks that the ledger belongs to the account
  before it writes the passwords it generated into it. It used to change the
  ledger of another account and only then refuse.
- A control character or a byte that is not UTF-8, in a caller's name for
  example, no longer makes the TwiML invalid XML, which lost the call: the
  former is left out, the latter replaced.
- `fusion-runtime` no longer panics when a `respond` action has empty or
  whitespace-only data (for example from an unset variable): it emits
  `<Hangup/>`, as it already did for unmapped codes.
- Dialplan XML with an `<expression>` outside a condition or regex test (or
  inside an action) no longer crashes `model` or silently rewrites the
  condition's pattern: it is reported and the editor's rows are used.
- A caller who says nothing, or hangs up at the beep, no longer leaves an empty
  voicemail message with the message lamp on. As in FusionPBX, a recording no
  longer than `voicemail/message_silence_seconds` (3 by default) is asked for
  again, up to three times, and one of a second or less is never filed.
- `devices`: a phone lent to another user (hot desking, `device_uuid_alternate`)
  is imported with the lines and keys it has now, and reported, instead of
  silently with its own. A device whose MAC is all zeros is no longer imported.
- `devices`: phones keep the keys and settings of a disabled device profile, as
  in FusionPBX.
- `devices`: a lent phone (`device_uuid_alternate`) takes the alternate's model
  template when both have the same vendor and the alternate is enabled, as in
  FusionPBX; a disabled phone no longer borrows an alternate's lines.
- The report no longer calls FIFO queues covered by the call-center queues: the
  runtime does not carry them out, and no longer warns that a ring group which
  forwards as a whole drops its members' "not registered" destinations.
- Dialplan XML typed by hand: a pattern in an `<expression>` element is read. It
  was ignored before, and the dialplan took every call. The text of an action,
  `loop` and nested conditions are read as FreeSWITCH reads them; a dialplan with
  a nested condition that cannot be carried over is reported. Run `model` again
  to pick this up.
- `fusion-runtime` refuses two `--config` files with the same domain, at startup
  and on `SIGHUP`. It used to start, and every webhook of the second account got
  a 403.
- `set_global` now sets a process-wide variable shared by all calls on the same
  `fusion-runtime` process (as FreeSWITCH's core variable), instead of a
  per-call channel variable. `name=` or `name` without `=` removes it. It is
  not shared across instances using `--store=postgres`. A reload (`SIGHUP`) sets
  the variables of `runtime.json` again and keeps the others; a restart forgets
  them.
- `map --check-tenant` also lists the credentials, IP addresses and connection
  policy targets that exist on the tenant. It skipped them before, though
  `--execute` adopts them.
- `*97` now accepts a one-digit voicemail PIN in the advanced menu when
  password complexity is off (the FusionPBX default), as FusionPBX's
  `change_password.lua` does. It refused one before.
- `map`: a resource whose update fails on a re-run stays in `runtime.json`. It
  was left out before, which moved a trunk's calls to VoiceML's carrier or
  turned the message lamps off.
- `map` lists what earlier runs created and the plan no longer has, such as the
  credential of an extension disabled since. It stays active until it is
  deleted on VoiceML.
- A called party who hangs up is no longer rung again when the runtime has lost
  the call's state, after a restart or a conversation of four hours. The call
  ends.
- Time conditions with an empty value (`wday=""`, `time-of-day=""`,
  `date-time=""`, `hour=""`, …) now match only what FreeSWITCH's
  `switch_xml_std_datetime_check` matches instead of matching all day.
- A call that a carrier sends to the SIP domain (`map --map-acl`) reaches the
  inbound routes. The runtime took the whole `sip:` address for the dialed number
  and hung up. Forwarded to an outside number, such a call now presents the number
  that was called; VoiceML refused it without one.
- `status` and `codes` refuse a `--state` file that does not exist. `status`
  reported nothing missing, and `codes --execute` replaced the list to hand out
  with an empty one.
- `media --voicemail` chooses a mailbox's standard greeting file in the order
  FusionPBX's `play_greeting.lua` uses (`.ogg`, then `.mp3`, then `.wav`);
  a `.wav` greeting used to win over the other two.
- `map --domain-label` and `devices --model-override` refuse an entry that
  names no domain or no device template in the IR. A mistyped or
  differently-cased name was ignored without a word, and the domain or phone
  got the derived value instead.
- The `*97` advanced menu allows three invalid entries to re-prompt and hangs
  up on the fourth, as `advanced.lua` does. It hung up on the third.
- Voicemail retrieval (`*97`) hangs up without playing a message when an
  external caller enters an unknown or disabled mailbox id, as
  `check_password.lua` does; it used to say the extension was not valid first.
- The mapping matrix and the report no longer promise what the tool does not do:
  importing call history or contacts, running call broadcasts, and changing call
  forwarding through an API. FusionPBX's audio streams are named as a gap.
- `devices` prints VoiceML Apps' warning when the phones were imported but their
  zero-touch registrations could not be scheduled for an update.
- An IVR menu's caller-ID prefix now sets both `caller_id_name` and
  `effective_caller_id_name` as `ivr_menu.lua` does, and is not applied to an
  unnamed caller.
- `map --map-gateway` skips a gateway that uses TLS and says why. VoiceML cannot
  place calls over TLS yet, so the trunk it made could not carry one. For one
  mapped earlier, delete the trunk or point its target at UDP or TCP.
- A dial string such as `sofia/internal/1001@pbx.example.com;transport=tcp`
  rings the migrated extension. With URI parameters or as `sips:` it was sent to
  the old PBX's name.
- A mailbox's DTMF options (`v_voicemail_options`) keep their
  `voicemail_option_order`, as `record_message.lua` reads them, instead of the
  order the rows happened to be in the snapshot.
- A called party who has to accept the call is asked three times, as FusionPBX's
  `confirm.lua` does. It was two, for a limit of 30 seconds that VoiceML no longer
  has.
- Deleting a voicemail message left after the cutover removes its index entry
  and status from the runtime's state instead of keeping them for ever; deleted
  entries already in a state file or store are dropped when the state is loaded.

## v0.3.1 — 2026-12-26

**Upgrading from v0.3.0:** install both binaries and restart `fusion-runtime`.
`runtime.json` stays as it is. Run `report` again for the corrected warnings.
From an older version, follow the upgrade steps of v0.3.0.

If you issue Voice SDK access tokens: a client whose identity is an extension
number now calls as that extension. Give such an identity only to that
extension's user.

This release was tested with the scenario suite and generated webhooks, not with
live calls.

### Fixed

- A `bridge` in a hand-written dialplan keeps its own caller ID
  (`origination_caller_id_number`) and ring times (`originate_timeout`, a
  `leg_timeout` shorter than the call timeout), and its variables in braces no
  longer apply to the bridges after it.
- When an extension calls a ring group, follow-me or bridge with an outside
  number and no outside caller ID is set, the call presents the extension's
  outbound number, or the site's default. VoiceML refused such calls, and the
  inside phones that ring together with the outside number did not ring either.
- A call flow's PIN with a digit too many is wrong. It was accepted, because the
  prompt ended at the length of the PIN. As on FusionPBX, callers now end the PIN
  with `#` or wait five seconds.
- Outside North America, a national number dialed without its 0 that begins with
  the digits of the country's own code (`331234567` in France) gets the code.
  This now works in 14 more countries. In Germany and Austria such digits can
  also be a number that has its code, and are still taken as one.
- Ring group members in do not disturb no longer count for the group's ring
  times: when one other member is left, it rings for its own timeout.
- The report's country warning also sees inbound numbers entered in full
  (`+44…`) or with a foreign area code and no country code, and no longer counts
  outbound destinations.
- Follow-me applies when the extension is dialed, as on FusionPBX. Queues, call
  groups and a `bridge` to `user/…` also rang the follow-me destinations of
  their extensions, such as mobiles; now they ring the phone. A
  `loopback/<extension>` target still follows it, and now call forwarding too.
- A call to an extension with follow-me and do not disturb both on goes to the
  busy destination or voicemail. It was hung up.
- A call placed by a Voice SDK client whose identity is an extension is a call
  of that extension: outbound routes, feature codes and its caller ID work as
  from its phone. It was treated as a call from outside.
- The report's country warning also appears where `default_countrycode` is set
  to another country than that of the inbound numbers, not only where it is 1 or
  missing.
- The report's list of ring-group members that VoiceML cannot replace while
  their phone is offline includes members entered by their number alias, and
  follows call forwarding in groups that do.

## v0.3.0 — 2026-12-26

**Upgrading from v0.2.1:** install both binaries and run `ingest`, `model`,
`media` and `map` again with the same `state.json`. A new IR has no audio URLs,
so without `media` greetings and messages stop playing. Then restart
`fusion-runtime` with the new `runtime.json` and read the new report. Do it soon
if a call flow or a conference has a PIN: see Security.

This release was tested with the scenario suite and generated webhooks. The
live comparison with a FusionPBX server is still to be done, so follow the
runbook's live verification before a cutover.

### Security

- A call flow with a PIN but no feature code asks every caller for the PIN, as
  FusionPBX does; before, everybody was let through. A wrong PIN can be entered
  again, three times in all, and disabled call flows stay disabled. Run `model`
  and `map` again for the last.
- A conference with a PIN (FusionPBX's Conferences app) let everybody in without
  it. The runtime asks for the PIN now, three times as
  FreeSWITCH does. Its flags (`mute`, `moderator`, `wait-mod`, `endconf`) apply
  too; written in quotes, as FusionPBX writes them, they were ignored.

### Added

- `fusion-migrate codes` creates single-use sign-in codes for the VoiceML apps,
  one per migrated extension.
- `fusion-migrate devices` imports desk phones with their lines, keys and
  settings into VoiceML Apps (`docs/devices.md`).
- `fusion-migrate status` shows which migrated extensions have registered;
  `--require` and `--watch` hold a cutover until they have.
- `fusion-migrate teardown` undoes a migration from its state ledger.
- `fusion-migrate model --domain` builds the IR for selected domains, one per
  VoiceML account.
- `map` adopts resources that exist on the tenant instead of failing or making
  duplicates (`--check-tenant` lists them), and checks SIP usernames, passwords
  and domain labels before it plans. New options: `--generate-passwords`,
  `--client-domain`, `--list-caller-id` and `--max-rps`.
- `fusion-runtime` serves several tenants from one process (repeat `--config`),
  and `--store=postgres` keeps calls and settings in PostgreSQL, so that a
  restart or a second instance keeps calls alive.
- Blind transfers from a called phone run through the migrated dialplan.
- Calls that FusionPBX records are recorded.
- `*97` lists and plays messages left after the cutover too.
- Message-waiting lamps: `fusion-runtime` reports each mailbox's new and saved
  messages to VoiceML, which notifies the phones. Extensions whose lamp follows
  another mailbox (`mwi_account`) are covered. Run `model` and `map` again; the
  runtime's host needs outgoing HTTPS to the VoiceML API.
- Ring-group members and follow-me destinations set to confirm are asked to
  press 1 before the caller is connected, so a mobile's voicemail no longer
  takes the call. Call screening works: the caller says a name and the person
  called hears it. Before, the caller was recorded without being told, and the
  call went through unasked.
- `${regex(…)}`, `${cond(…)}` and `${strftime_tz(…)}` in dialplans are
  evaluated.
- Call return (`*69`) and redial (`*870`) work: the runtime keeps the switch's
  `hash` table.
- A call group chosen as a destination (`bridge:group/sales@…`) rings its
  extensions; before, nobody rang. Run `model` and `map` again. A group of a
  domain that was not migrated rings nobody.
- A recording chosen as a destination (`streamfile.lua`) plays wherever a
  dialplan, call flow or ring group runs it, and in phrases of installations
  that keep recordings in the database. The report says that the keys to pause
  or rewind it do nothing. Voicemail greetings in OGG files are uploaded.
- The report names the API calls in dialplans (`${db(…)}`, `${curl(…)}`, …) that
  the runtime does not evaluate.
- The report names what the runtime skips in IVR options and in the
  destinations of call flows and ring groups too, not only in dialplans.
- The report's list of sounds callers will not hear covers IVR options and the
  recordings chosen as destinations of dialplans, call flows and ring groups.
- The report names extensions whose outside calls VoiceML refuses for want of
  a caller ID, and each unknown `app.lua` command by itself.
- FusionPBX's switch variables (`v_vars`) are migrated, so `${name}` in a
  dialplan finds them; among them are the site-wide default caller IDs. Run
  `model` and `map` again.
- Emergency calls: a 911 call without an emergency caller ID presents the
  extension's outbound one instead of being refused, a prefix added by the
  route is dropped, and 933 reaches VoiceML's address check (922). The report
  names extensions whose 911 calls VoiceML would refuse, and the runbook has a
  step for emergency addresses.
- The report names extensions with a dial string of their own and dialplans
  that ran on one server of a cluster only.
- Callers wait in a call-center queue: agents ring round after round until the
  queue's maximum wait is over. Before, the timeout action ran after the first
  round. Run `map` again: `runtime.json` now holds the limits for a queue
  without agents.
- Call-center agents log in, log out and take a break by phone (`*22`–`*24`).
  Run `map` again: `runtime.json` now holds the agents' ids and PINs.
- `fusion-runtime` runs `read`, `execute_extension`, `say`, `multiset` and
  `multiunset`, and `${strepoch()}`.
- Forward on busy, no answer and not registered: `fusion-runtime` runs
  `app.lua failure_handler` after a failed bridge.
- DISA (`disa.lua`): PIN, then a number dialled from inside. Without a PIN,
  calls from outside are refused.
- Call forwarding (`*72`–`*74`) and do not disturb (`*77`–`*79`) can be
  changed by phone.
- The report names every application and script that dialplans use and
  `fusion-runtime` does not carry out.
- Number translations (`v_number_translations`) are migrated: `fusion-runtime`
  runs the `translate` application and `${translate(number profile)}`.
- `map --map-gateway <name or uuid>=byoc` keeps a customer's carrier for
  outbound calls: the gateway becomes a VoiceML BYOC trunk, and
  `fusion-runtime` dials its bridges as `<Number byoc="…">`.
- CI now runs `gosec`, `govulncheck` and `deadcode -test`; the lint step fails
  when `golangci-lint` is missing instead of silently skipping.
- Release workflow builds `fusion-migrate` and `fusion-runtime` for
  linux/amd64 and linux/arm64 with `SHA256SUMS` and publishes a GitHub
  release from the matching CHANGELOG section.

### Changed

- `fusion-runtime` reads the `--auth-token-file` files again on `SIGHUP`, so a
  rotated API key needs no restart.
- Documentation refresh: README, mapping matrix, PLAN and cutover runbook now
  reflect the shipped `media` and `verify` steps, credential-bearing task
  outputs, current platform capabilities (desk-phone provisioning, BYOC
  trunks, provision codes, per-domain recording/transfer, Voice SDK client
  domains, multi-target sequential `<Dial>`), and the reference install
  version (`4.4.0-baseline` / 4.4.0).
- CI actions moved to Node 24 majors (`actions/checkout@v7`,
  `actions/setup-go@v7`, `golangci/golangci-lint-action@v10`).
- Go toolchain pinned to go1.26.12; product naming aligned on VoiceML.

### Fixed

- Booleans in `pg_dump` files (`t`/`f`) are read; enabled items could be taken
  for disabled ones.
- Dialplans are built from the XML that the switch runs; one changed in the XML
  editor migrated in its old version.
- An extension's voicemail is found by its mailbox; before, no extension of a
  real installation had one.
- Time conditions that test for daylight saving time are right south of the
  equator too.
- The report no longer calls conferences "not modeled": their calls run from
  their dialplans. It says what is lost with conference profiles and controls,
  and that the users assigned to ring groups and conferences do not affect calls.
- A call to a phone that is offline no longer goes to the extension's no-answer
  destination; FusionPBX has a setting of its own for that.
- Sites outside North America: numbers without a country code get the one of
  FusionPBX's `default_countrycode`, not always +1, when dialed and as caller
  ID. The report says which country applies, and where the setting does not fit
  the inbound numbers.
- A ring-group member whose phone is offline is replaced by that extension's
  "not registered" destination in groups that ring one member after another. The
  report names the members of the other groups, where VoiceML cannot do it.
- Ring groups ring as long as FusionPBX rings them: the group's call timeout
  ends the ringing, a member set to 0 seconds is not rung, and a rollover group
  goes to its timeout destination in time. Enterprise groups of FusionPBX before
  March 2025, which ignored the call timeout, can ring shorter than before.
- The report gives the real reason why an inbound destination is no complete
  phone number (too short, too long, beginning with 0, no country code).
- Direct dial in an IVR menu takes as many digits as the settings
  `ivr_menu/direct_dial_digits_min` and `_max` allow (FusionPBX ships 2 and 8;
  2 to 11 without them).
- IVR menus behave as FreeSWITCH's `ivr` application, which FusionPBX uses
  unless it is set to `ivr_menu.lua`: silent prompts and wrong entries are
  counted apart, extensions longer than 5 digits can be dialled, sounds and calls
  that fail return to the menu, and sub-menus, "back", "top" and "exit" work.
- A follow-me call that the called party rejects by pressing 2 no longer goes
  to voicemail or the no-answer destination. It returns to the dialplan as in
  FusionPBX, which can tell a rejected call from an unanswered one.
- With `--store=postgres`, two calls that change settings at the same moment
  (call flow, do not disturb, voicemail) no longer make the runtime work with
  the older state until the next request.
- The `record` application ends on the keys in `playback_terminators`, or on
  `*` alone, and plays no beep of its own; before, any key ended it.
- Extensions of the type *virtual*, which no phone may register as, get no SIP
  credential, password or app code, and `status` leaves them out. Run `model`
  again. Credentials that an earlier `map` made for them stay until removed.
- A follow-me call that nobody takes goes to the user's no-answer destination
  or to voicemail, as in FusionPBX; before, the caller was hung up on.
- An inbound number whose local part begins with the digits of its area code,
  or whose area code begins like the country code, is reported and assigned as
  the right number. Run `map` again.
- Inbound numbers whose area code FusionPBX keeps in a field of its own are
  assigned with it. Run `model` and `map` again.
- A ring group that forwards its calls passes on its toll permission and caller
  ID, so the outbound route no longer refuses the forward. Run `model` and
  `map` again.
- Variables set for a single extension (`v_extension_settings`) apply to its
  calls, and the report names the parameters that do not. Run `model` and `map`
  again.
- A desk phone whose first line names an unknown extension is left out and
  reported; before, it could be set up with another user's extension.
- An outside call from an extension has the direction `outbound` from the start,
  as FusionPBX's own dialplans set it: outbound call-block rules, the default
  outbound caller ID and recording by direction apply to it. The runtime called
  it `local` until the outbound route ran.
- Dialplans in the context `${domain_name}` run for every domain; before, they
  never ran. Global dialplans no longer run for calls in the `public` context,
  as in FusionPBX.
- OGG recordings kept in the database are uploaded as OGG. Audio there that
  cannot be decoded no longer stops `ingest`, which names it and goes on.
- When a call over the first outbound route fails, the next route is tried
  where `continue_on_fail` lists the causes by number, as FusionPBX has written
  it since 5.0.1; before, the call ended. `failure_causes` is read too, and
  without either a dialplan goes on after no answer.
- A default caller ID that refers to another switch variable
  (`$${main_number}`) counts, for 911 calls and in the report.
- A caller who does not enter a mailbox number is let go after three prompts.
- `${strftime(…)}` formats as on the switch (`%F`, `%T`, padded `%j` and `%e`,
  `<epoch>|<format>`), and a condition may use it more than once.
- Dialplan expressions written as `/…/i` or as `_1NXXNXXXXXX` match as on
  FreeSWITCH, and `${1}` and `$10` in actions stand for the captures. Before,
  such routes never matched and the report did not say so.
- `fusion-migrate media --voicemail <dir>` uploads greetings, messages and
  mailbox names that FusionPBX keeps in files. The report called them copied
  when no audio had been found.
- Phrases made in FusionPBX (`v_phrases`) are migrated and play as greetings
  and in dialplans. Run `map` again.
- A ring group's greeting plays before its members ring, and the report names
  the groups that use an exit key, missed-call email, call screening or a wait
  announcement. Run `map` again.
- Greetings and sounds from the recording library play: `fusion-runtime` now
  uses the uploaded file's URL instead of the bare file name. New
  `fusion-migrate media --recordings <dir>` uploads libraries that FusionPBX
  keeps in files. The report lists each sound callers will not hear.
  Tones (`tone_stream://`) are played too.
- Conference rooms: the room ends when the moderator leaves if it is set to,
  a recorded room tells each caller so, and rooms without sounds do not beep.
  Run `map` again.
- IVR menus: options disabled in FusionPBX no longer work after the
  migration, and a menu's PIN is asked for. Run `map` again.
- Call block rules apply as in FusionPBX: only where the `call_block` dialplan
  is enabled, by direction and extension, also rules for all domains, by name
  and by the beginning of a number, and to another destination. Rules for
  outbound calls used to reject inbound ones. Run `map` again.
- A repeated or late request for a call-flow PIN or a voicemail menu no longer
  counts: it could switch the flow back or answer the next prompt.
- Queues no longer ring agents who are on a break.
- Ring groups follow their members' call forwarding and follow-me when the
  group is set to, and leave out disabled destinations. Run `map` again to get
  these settings into `runtime.json`.
- `*97` plays messages of the same second in the same order every time.
- Several `fusion-runtime` instances on one PostgreSQL store no longer work
  with old call state or undo each other's settings and voicemail changes.
- Extensions with do not disturb on no longer ring; follow-me is off for them
  and for extensions with call forwarding on, as in FusionPBX.
- Security hardening for gosec taint findings; removed unreachable runtime
  helpers flagged by `deadcode`.

## v0.2.1 — 2026-12-09

### Changed

- Ingest extracts the recording library and mailbox name audio as media files
  in addition to voicemail messages and greetings.
- Model/report adjustments for media-backed recordings.

## v0.2.0 — 2026-12-09

### Added

- `fusion-migrate media`: uploads database-extracted voicemail greetings,
  message audio and mailbox names to S3 and records `migrated_url` in the IR.
- `*97` voicemail retrieval as a TwiML `<Gather>` state machine, with a
  reference scenario (`voicemail-retrieval`).
- Report surfaces voicemail email delivery as a manual follow-up.

## v0.1.0 — 2026-12-09

### Added

- Initial usable milestone: `ingest` (version detection; live PostgreSQL,
  SQLite and plain `pg_dump` readers; base64 media extraction), `model`
  (normalized IR), `map` (VoiceML provisioning plan, executor, state ledger),
  `report`, and the `fusion-runtime` dialplan/IVR/call-flow interpreter.
- Voicemail mailbox/greeting/message data copy and going-forward TwiML
  `<Record>` composition.
