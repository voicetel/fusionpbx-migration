# FusionPBX → VoiceML mapping matrix

Status legend:

- **FULL** — direct VoiceML counterpart; migrates to platform resources.
- **RUNTIME** — rule/logic feature; migrates as data interpreted by
  `fusion-runtime` (VoiceML webhook → TwiML).
- **PARTIAL** — counterpart exists but semantics differ; migrates with
  documented approximations.
- **GAP** — no VoiceML counterpart; lands in the migration report as
  not-migratable (or as a candidate VoiceML feature request).
- **MEDIA** — file/audio migration (to S3 / the platform media store).

VoiceML side re-verified against the platform of 2026-12-26: callBroadcast
`331c71d0` (OpenAPI 0.9.21) and apps.voiceml.org `fc7635dc` (desk provisioning
and provisioning codes); route registration in `internal/httpapi/handler.go`,
TwiML dispatch in `internal/twiml/twiml.go`. Platform capabilities added after
the original 2026-12-08 review are listed in the last section. FusionPBX side
verified against the reference baseline `4.4.0-baseline` (2020-02-10, the install at
pbx.example.com) and tags 5.0.1/5.6.5/master of `~/Sync/fusionpbx` (table
drift baseline→master: 6 removed, 7 added; core call-handling tables unchanged).

## Identity & endpoints

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Domains (`v_domains`, `v_domain_settings`) | SIP Domain (`<label>.vml.voice.tel`) + tenant account; domain settings → runtime config | FULL |
| Extensions (`v_extensions`, `v_extension_settings`, `v_extension_users`) | SIP Credential List + Credentials; devices REGISTER via OpenSIPS (digest auth, Auth/Registrations mapping); per-credential provision codes for the apps; enabled `v_extension_settings` `variable` rows join `Extension.Vars` (winning over same-name column variables, secret-bearing names excluded); an extension of the type `virtual` gets no credential, password or code (#105) | PARTIAL — VoiceML caller-ID identity is per credential-list (`friendly_name` E.164 → From rewrite + number-only RPID), not per extension; per-extension outbound CID handled at runtime via `<Dial callerId>` (enforced owned ∪ verified, 21210). Credential rules are stricter than the create endpoint: username `^[A-Za-z0-9]{1,32}$`, password 12–32 chars from `A-Za-z0-9!@#$%^&*()_=+{}.,?[]-` with digit/upper/lower, domain label `^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$` (validated by `map`, #4). `v_extension_settings` `param` rows (registration/voicemail parameters) are not applied; each is named in the report for manual follow-up (#96) |
| Users (`v_users`, `v_user_settings`, `v_user_groups`) | Portal user accounts (no per-extension user model) | GAP — user/group semantics reported, not migrated |
| Devices & desk-phone provisioning (`v_devices`, `v_device_lines`, `v_device_keys`, `v_device_settings`, `v_device_profiles`, vendor apps: yealink/polycom/grandstream/…) | VoiceML Apps desk-phone provisioning: FusionPBX-compatible template corpus (388 catalogue model IDs) + `/app/provision/*` alias, template/lines/keys/settings, MAC-keyed records; softphone apps use `POST …/Credentials/{Sid}/ProvisionCodes` activation codes; browser/mobile/desktop apps | PARTIAL (shipped) — `fusion-migrate devices` models the inventory (#1), translates it (#2: template substitution for disabled/dangling models, profile flattening, vendor/validity filtering of keys and settings) and imports it via the VoiceML Apps API (#3), setting each domain's provisioning credential first; disabled/unsupported elements and dropped settings are reported per phone (docs/devices.md). Phones still re-provision against the new provisioning URL (host changes only); activation codes are minted by `fusion-migrate codes` |
| Voice SDK client domains (access tokens, `client:` identities) | Token-only Voice SDK clients register under `<account-sid-lower>.vml.voice.tel`; the account's first-created registration-enabled `*.vml.voice.tel` domain is the account's client domain, and `client:<identity>` routes to it; access tokens come from the account's API keys/signing key | FULL — `map --client-domain <domain>` creates that domain first; multi-domain installs are split into one IR/account per domain with `model --domain` (#18 shipped) |
| Access controls (`v_access_controls`, `v_access_control_nodes`) | SIP IpAccessControlLists + IpAddresses | FULL |
| Registrations (`v_registrations` — runtime state) | SIP Registrations resource (live view: per-AOR status, contacts, user agent, active call) | FULL (state, not config) — post-cutover check is `fusion-migrate status` (`--source-registrations`, `--require`, `--watch`; #15 shipped) |
| PIN numbers (`v_pin_numbers`) | Runtime `<Gather>` digit validation | RUNTIME |

## Inbound routing & call handling

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Destinations / inbound routes (`v_destinations`) | IncomingPhoneNumbers VoiceUrl → fusion-runtime; E.164 form (`E164()`) is `destination_prefix` + `destination_area_code` + `destination_number` (with `+1` NANP national form only for a 3-digit NANP area code or bare 10-digit number, and `+`-prefixed numbers taken as entered). `destination_trunk_prefix` is modeled as `Destination.TrunkPrefix` | RUNTIME — `destination_trunk_prefix` is FusionPBX's national dialing prefix (`to_regex` national form `trunk_prefix+area+number`), not an E.164 country code, so it is never prepended into `+` E.164. Non-NANP area codes with an empty `destination_prefix` (and patterns) get no E.164 and never a fabricated `+1...`; the report names each numeric unprefixed destination for explicit `map --assign-phone` |
| Dialplans — public/default/custom (`v_dialplans`, `v_dialplan_details`) | fusion-runtime interpreter (conditions/actions → TwiML); the core of the project | RUNTIME |
| Switch variables (`v_vars`) | Runtime: `${name}` falls back to them after the call's own variables. Provisioning variables and those that hold a password are left out of `runtime.json`; those the switch computes with a command are reported | RUNTIME (#68) |
| Dialplan — outbound rules (`v_dialplans` context outbound, `v_number_translations` where present) | fusion-runtime normalization + platform carrier routing or BYOC trunks (see Gateways row) | RUNTIME — a number without a country code gets that of the switch variable `default_countrycode` (1 when it is missing; the installer writes 1 too, so the report compares it with the inbound numbers), for dialing and caller IDs; numbers after `default_exitcode` or `00`, or with a leading 0, are read as dialed in that country (#124); number translations apply where a dialplan uses the `translate` application or `${translate(...)}` (#17) |
| IVR menus (`v_ivr_menus`, `v_ivr_menu_options`) | Runtime → `<Gather>`/`<Play>`/`<Say>`/`<Dial>`/`<Redirect>`; disabled options are left out; menus follow the rules of what the dialplan runs, the `ivr` application (FusionPBX's default; it alone has the PIN and sub-menus) or `ivr_menu.lua` | RUNTIME (#59, #114) |
| Ring groups (`v_ring_groups`, `v_ring_group_destinations`, `v_ring_group_users`) | Runtime → `<Dial>` with several `<Sip>`/`<Number>` children: simultaneous/enterprise ring together; sequence/random/rollover ring member-by-member as separate `<Dial>` steps, members' call forwarding and follow-me followed when the group is set to; each member keeping its own timeout (the platform's `sequential="true"` gives every noun the whole `<Dial>` timeout, so it cannot carry FusionPBX's per-member timeouts) | RUNTIME — simultaneous groups beyond Twilio's 10-noun `<Dial>` cap ring in rounds of 10, a round only ringing when nobody answered the earlier round (the platform refuses a larger `<Dial>` outright); the greeting plays first (#61); exit key, missed-call email, call screening and wait announcement are reported per group; a member set to confirm (`destination_prompt`) is asked to press 1 through the target's `url` (#101): twice, not three times, because the platform connects the call after 30 seconds of that document, and where members ring together the first to pick up ends the ringing of the others, whatever they press; the group's call timeout ends a round, members set to 0 seconds are left out, and a rollover group goes to its timeout destination once unanswered members add up to the call timeout (#122); for enterprise groups FusionPBX honours the call timeout since March 2025 only; the "not registered" destination of a member whose phone is offline rings where members ring one after another, and is reported per group where they ring together (#123); per-member delay is not reproduced (#11, checked against the platform 2026-12-26; shipped) |
| Call groups (`v_extensions.call_group`) as a destination, `bridge:group/<name>@<domain>` | Runtime → the group's enabled extensions ring together, with their do-not-disturb and follow-me | RUNTIME (#75) — picking up a call of the group (`*8`) is not carried out |
| Call flows (`v_call_flows`) | Runtime (stateful flow position). The PIN protects the feature code or, in a flow without one, every call to it; three tries as in `call_flow.lua` (#121) | RUNTIME |
| Time conditions (`v_time_conditions`) | Runtime server-side schedule evaluation → branch | RUNTIME |
| Follow me (`v_follow_me`, `v_follow_me_destinations`) | Runtime → one `<Dial>` ringing the destinations together, bounded by the longest delay+timeout (TwiML has no per-leg delay) | RUNTIME — destinations beyond Twilio's 10-noun `<Dial>` cap ring in rounds of 10; a destination set to confirm (`follow_me_prompt`) is asked to press 1 as in a ring group (#101); when nobody takes the call it goes to the no-answer forward, else to voicemail (#104); per-destination delay not reproduced (#11, 2026-12-26; shipped) |
| Call forwarding (`v_extensions.forward_*` columns) | Runtime setting, admin-editable via runtime API | RUNTIME |
| Call block (`v_call_block`) | Runtime, where the `call_block` dialplan runs it (FusionPBX ships that dialplan disabled): rules by direction, extension, name, number or its beginning, for one domain or all; busy and reject → `<Reject>`, extension, IVR, ring group and voicemail → that number. *Hold* rejects instead of playing music; the count of blocked calls is not kept | RUNTIME (#58) |
| Feature codes (from dialplan + apps) | Runtime interpretation. The report has one `dialplans` row for each application or script that enabled dialplans use and the runtime skips, with the dialplans' names: among them paging, pickup, eavesdropping, parking, the directory, wake-up calls | RUNTIME, with the reported GAPs (#32) |
| Feature codes during a call (`bind_digit_action`, `bind_meta_app`: transfer, record on demand) | `<Dial>` does not report keys pressed while it is connected; transfer from the phone (REFER, see Transfers row) | GAP — reported |
| Do not disturb, and call forwarding by phone (`*72`–`*74`, `*77`–`*79`) | Runtime: do not disturb makes a bridge busy and leaves the extension out of ring groups, follow-me and queues; both can be changed by phone and are kept with the other toggles. Not updated: busy-lamp fields, the phone's own indicator (`feature_sync`), the user's call-center status; forwarding of another extension by PIN (`request_id=true`) is refused | RUNTIME (#48) |
| Call screening of an extension (`call_screen_enabled`, the `call_screen` dialplan) and `group_confirm_key`/`group_confirm_file` | Runtime: the caller says a name (`<Record>`); the person called hears it and presses the key, through the `url` of the `<Sip>`/`<Number>`. Any other answer hangs up and the dialplan goes on. A `group_confirm_file` script other than `confirm.lua` is not run, and a key of several digits is not asked for | RUNTIME (#101) |
| Call return (`*69`) and redial (`*870`), the `hash` application | Runtime: a hash table kept with the toggles, shared by instances and kept over a restart | RUNTIME (#77) — at most 5000 entries; the calls' own uuids, which pick-up and listening in need, are not kept |
| Call-center agents by phone (`app.lua agent_status`: `*22` log in or out, `*23` with the agent's id asked for, `*24` break) | Runtime: the agent's id and PIN are checked and the status is kept with the other toggles; queues ring available agents only. `agent_authorized=true` skips the PIN for phones of the domain only. Not updated: busy-lamp fields, the user's status in the web interface | RUNTIME (#49) |
| DISA (`disa.lua`) | Runtime: PIN, number, then the dialplan. Differs from FusionPBX in one case: without a `pin_number` and a `predefined_destination`, a call from outside is hung up on instead of let through. The caller ID cannot be withheld | RUNTIME (#50) |
| Digits asked for by a dialplan (`read`), `execute_extension`, `say` | `<Gather>` that comes back to the dialplan; the other extension's actions run in place; `<Say>` for dates, times, numbers and digits, in English | RUNTIME (#32) |
| Forward on busy, no answer or not registered (`app.lua failure_handler`) | Runtime, after the `<Dial>` failed; a phone that is not registered is told by `DialSipResponseCode` 480. No missed-call e-mail | RUNTIME (#32) |
| Click to call | `POST /Calls` with `<Dial>` TwiML | FULL |
| Call broadcast app (`v_call_broadcasts`) | Migration tool drives `POST /Calls` campaigns + `<Play>`/`<Say>` | PARTIAL |
| Phrases (`v_phrases`, `v_phrase_details`) | Runtime: the recordings, FreeSWITCH prompts, text and pauses of a phrase as `<Play>`, `<Say>` and `<Pause>` in order | RUNTIME (#63) — pauses in whole seconds, those under half a second are dropped; other `execute` steps are reported |
| Tones (`tones` app) | Runtime tone URLs / `<Play>` | PARTIAL |

## Queues, conferences, voicemail

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Call center queues (`v_call_center_queues`, `v_call_center_agents`, `v_call_center_tiers`) | Runtime: rings the available agents in tier order (`ring-all` and `ring-progressively` together), with 12 seconds of ringing between the rounds, until `queue_max_wait_time` is over (4 hours without one) or no agent was available for `queue_max_wait_time_with_no_agent`; then the timeout action | PARTIAL — no native ACD: callers are not kept in order, strategies such as longest-idle-agent use the tier order, and hold music, announcements, exit keys, wrap-up, the agents' delays and `agent_max_no_answer` are not reproduced |
| FIFO (`v_fifo*`, legacy) | Same as queues | PARTIAL |
| Conference centers (`v_conference_centers`, `v_conference_rooms`, `v_conference_room_users`) | VoiceML Conferences + `<Dial><Conference>` (muted/beep/start-endConferenceOnEnter/Exit, waitUrl, record, maxParticipants); a recorded room says so to each caller | PARTIAL — profiles/controls subset; callers' names and the number of members are not announced; `moderator_endconf` ends the room when the first moderator leaves, FreeSWITCH when the last does (#60) |
| Conferences app (`v_conferences`, run from its dialplan) | The `conference` application as `<Dial><Conference>`; the PIN in the dialplan is asked for with `<Gather>`, three tries (#115) | RUNTIME — flags `mute`, `moderator`, `wait-mod`, `endconf`; as in FreeSWITCH, several flags inside one pair of quotes (`'mute\|endconf'`, which is how FusionPBX writes them) do not apply. FusionPBX of 2020 kept the PIN out of the dialplan and never asked for it; saving the conference in a current FusionPBX puts it there |
| Conference profiles/controls (`v_conference_profiles`, `v_conference_controls`) | Conference attributes where Twilio models them | PARTIAL |
| Voicemail (`v_voicemails`, `v_voicemail_greetings`, `v_voicemail_messages`, `v_voicemail_options`, `v_voicemail_destinations`) | TwiML composition: greeting + `<Record>` (recording stored in the platform Recording resource); migrated mailbox config, greetings and message audio; `*97` retrieval as `<Gather>` state machine, listing migrated **and** post-cutover messages in FusionPBX's order (`ORDER BY created_epoch`, `voicemail/message_order` honored); greeting selection per mailbox (`greeting_id`, `voicemail_greeting_number`, `skip_greeting`, the alternate number of the default greeting), instructions and after-recording menu, limits (`message_max_length`, `message_silence_seconds`), `v_voicemail_options` keys while the greeting plays, `*` into the mailbox with `voicemail/remote_access`, the alternate destination, copies (`v_voicemail_destinations`), and the `*97` message keys incl. return call and forward, the introduction of a forwarded message before it; media upload to S3 | PARTIAL — no native mailbox system or server-side email delivery (email is the customer's recording-callback wiring, as on Twilio). Post-cutover messages: the mailbox `<Record>` action callback files the platform recording into a mailbox index (state file; pointers and flags only) and `*97` plays it from its platform URL, which VoiceML fetches with the call's account (callBroadcast #832; not tried on a live call yet). Transcription files through the `<Record>` transcribeCallback. Delete from `*97` hides; the platform recording is kept. A copy or a forwarded message is another pointer to the same recording. Not offered by phone: the advanced menu (greetings, name, password), emailing a message, a new introduction when forwarding, the deletion queue. `message_silence_threshold` only matters when it is 0 (no silence detection). Waiting lamp: the runtime reports the new and saved messages to the SIP domain's `MessageWaiting/{Username}` resource (callBroadcast #833) for the extension with the mailbox's number or number alias and those with the mailbox as `mwi_account`, also from another domain, where FusionPBX updates the lamp only when the phone registers; a disabled mailbox lights nothing, as for a phone that registers with a current FusionPBX (#118); VoiceML notifies phones that subscribe to `message-summary` (not tried with a phone yet). Not lit: `voicemail+<id>` busy-lamp keys. Owner constraint: use VoiceML as voicemail, no custom message store |
| Meetings (video, 5.x, `v_meetings`) | None | GAP |

## Trunks & media

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Gateways (`v_gateways`) | `map --map-gateway <name or uuid>=byoc`: a v1 ConnectionPolicy whose target is the gateway's outbound proxy, proxy or realm (with its transport), and a ByocTrunk bound to it; fusion-runtime dials `sofia/gateway/<gateway>/<number>` as `<Number byoc="…">`. Not mapped = VoiceML's carrier | PARTIAL — outbound only and opt-in. The username and password do not migrate: VoiceML neither registers nor answers a password challenge. The carrier gets the number in E.164, without a prefix it may expect in another form. A call the trunk cannot place goes out over VoiceML's carrier, before the bridge's next gateway. Inbound calls do not come in over a trunk (nothing on the platform reads its VoiceUrl or the SourceIpMappings, and IpRecords refuses every address with 403 20003): port the number, or have the carrier call the SIP domain, admitted with `--map-acl` (checked in the platform source 2026-12-26; no live call yet) |
| SIP profiles (`v_sip_profiles`, `v_sip_profile_settings`, `v_sip_profile_domains`) | Platform-managed (OpenSIPS + FreeSWITCH); customer-tunable subset → SIP Domain settings | PARTIAL — most profile tuning is not customer-facing on VoiceML |
| Transfers from a phone (REFER) | FreeSWITCH runs the transfer target through the dialplan for the **caller**, in the caller's current context and with the caller's variables (`switch_ivr_session_transfer`). `<Dial referUrl>` hands the target to `fusion-runtime`, which does the same, so ring groups, IVRs, `*99` and time conditions can be transfer targets; the platform then ignores the domain's `TransferMode` | RUNTIME for a blind transfer by a **called** phone. An attended transfer is joined by the platform without the dialplan, so its target must be reached by an ordinary call first. A transfer by the **calling** phone never reaches the runtime, because `referUrl` only covers the called party. No transfer out of a conference (405). `map` leaves `TransferMode` / `TransferCallerId` at their defaults on purpose: FusionPBX has no such per-domain setting |
| Recording — per SIP domain | `GET`/`POST /SIP/Domains/{Sid}/Recording` (`mode`, `trim`), a VoiceML extension | Not used, on purpose. It records calls that a registered device places straight to the carrier. A migrated domain has a VoiceUrl, so its calls go through TwiML and never take that path; the setting would have no effect. The runtime records these calls itself (see *Recordings — per call*) |
| Recording — Voice v2 configuration resources | `https://voice.twilio.com/v2/Configurations/Recording` | GAP — not offered on VoiceML: the router answers 404 and creates no resources (owner decision 2026-12-21, callBroadcast #758; parity divergences 41–43). The OpenAPI documents the Twilio surface for conformance only; use the SIP Domain Recording setting instead |
| Recordings — library (`v_recordings`) | Recordings resource + S3; audio files migrated | MEDIA — uploaded by `fusion-migrate media`, from the database or from a copy of the recordings directory (`--recordings`); the runtime plays the upload where a menu, conference, call flow or dialplan names the file (#62). As a destination (`streamfile.lua`) it plays from start to end; the keys to stop, pause, rewind or change volume and speed do nothing, and the report says where (#87) |
| Recordings — per call (`v_call_recordings`, `v_xml_cdr` recording links) | RUNTIME: once the dialplan starts the recording (`record_session`, `${uuid_record … start …}`, a destination's *Record*, `user_record` of an extension, ring-group or follow-me member, `queue_record_template`, `agent_record`), every following dial carries `<Dial record="record-from-answer">`, or `-dual` when `record_stereo` or `record_stereo_swap` is set, and a conference `record-from-start` | PARTIAL — prompts, menus and voicemail around the dials are not recorded, and each dial makes its own recording; the caller is always the first channel; `*5`/`*6` (mute) and `*2` (on demand) are not reproduced; files and `v_call_recordings` rows of past calls stay behind. FusionPBX's stock `user_record` dialplan records every direction even when one is chosen (each condition has `break="never"`), and so does the runtime |
| Music on hold (`v_music_on_hold`) | waitUrl playlists / `<Play>`; platform hold music | PARTIAL — MOH playlists are modeled and their files are reported as a follow-up, but fusion-runtime does not play hold music for queue/ringback (VoiceML rings callers with ringback) |
| Audio streams app (`streams`) | Media Streams `<Connect><Stream>` (websocket) | FULL |
| IVR greetings / announcements / prompt audio | Migrated to media store, referenced by runtime URLs | MEDIA — `fusion-migrate media`, from the database or from copies of the recordings and voicemail directories (#62, #64) |

## Records & history

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| CDR (`v_xml_cdr`, 5.6: `v_xml_cdr_json/flow/logs/transcripts`) | Optional import as Calls history archive/export; VoiceML keeps its own Calls/Usage/Alerts | PARTIAL (optional) |
| Email logs / queue (`v_email_logs`, `v_emails` — pre-5.6) | None | GAP |
| Notifications (`v_notifications`) | `/v1/Alerts` (new notifications only) | PARTIAL |

## Operator-facing apps

| FusionPBX | VoiceML | Status |
|---|---|---|
| Operator panel, BLF, presence (`v_presentity`/watchers are OpenSIPS-compat schema on VoiceML, not a feature) | None | GAP |
| Call recording browser | Portal recordings view | FULL |
| Active calls / active conferences views | Calls/Conferences resources | FULL |
| Fax (`v_fax`, `v_fax_files`, `v_fax_users`) | None (Twilio Fax is deprecated platform-side too) | GAP |
| Contacts (`v_contacts` family) | Mobile/desktop apps keep device contacts; no server-side contact model | GAP (optional import) |
| Emergency calls (911) | Runtime: the migrated route, as `<Number>911</Number>` over VoiceML's carrier. Without an emergency caller ID the extension's outbound one is presented; with neither, VoiceML refuses the call. 933 goes to 922, which reads back the address registered for the calling number. A gateway mapped to a BYOC trunk gets the number the route dials | RUNTIME — an emergency address has to be registered for each number; the report names the extensions without a usable one (#67) |
| Emergency logs and notifications (`v_emergency_logs` 5.6+) | None | GAP |

## Platform capabilities added after the 2026-12-08 review

Reviewed 2026-12-26 against callBroadcast `331c71d0` (OpenAPI 0.9.21) and
apps.voiceml.org `fc7635dc`:

- **Provision codes** (`POST /2010-04-01/Accounts/{AccountSid}/SIP/CredentialLists/{Sid}/Credentials/{CredentialSid}/ProvisionCodes` with `Domain=<label>`): returns a single-use code for the VoiceML apps, valid 30 days, shown once; `DELETE …/ProvisionCodes/{ProvisionCodeSid}` revokes it; the credential must be registrable on a `<label>.vml.voice.tel` domain with `SipRegistration` and an `Auth/Registrations` mapping. Implemented by `fusion-migrate codes` (#6); `503 20500` means device provisioning is disabled platform-side.
- **Per-SIP-domain recording** (`/SIP/Domains/{Sid}/Recording`): has no effect on a
  migrated domain, because its calls run through TwiML. The runtime asks for
  recordings on `<Dial>` instead, so no call is recorded twice.
- **Per-SIP-domain transfer settings** (`TransferMode`, `TransferCallerId`): left at
  their defaults; a `<Dial referUrl>` overrides them.
- **Voice v2 Recording Configurations** (`/v2/Configurations/Recording`): **not offered** on VoiceML (404, owner decision 2026-12-21, callBroadcast #758; parity divergences 41–43) — do not build on it.
- **Voice SDK client domains**: token-only clients register under `<account-sid-lower>.vml.voice.tel`; the first-created registration-enabled `*.vml.voice.tel` domain supplies the account's client domain and `client:<identity>` routing. Shipped as `map --client-domain` plus `model --domain` (#18).
- **Multi-`<Sip>`/`<Number>`/`<Client>` dialling** with `<Dial sequential="true">` (2–10 children, one at a time, each with the full timeout) or simultaneous (default). fusion-runtime keeps FusionPBX's per-member timeouts and chunks groups over 10 nouns into rounds (#11 shipped).
- **Desk-phone provisioning corpus** (apps.voiceml.org): 388 catalogue model IDs, FusionPBX-compatible `/app/provision/*` URL alias, MAC-keyed device records with lines/keys/settings, rate limit 30 requests/min/IP and 10-miss/10-min IP ban shared with the SIP edge. Imported by `fusion-migrate devices` (#1–#3 shipped; see docs/devices.md).
- **BYOC trunks carry outbound calls**: `<Number byoc="…">`, `POST /Calls Byoc=`, conference participants, `/v1/ByocTrunks`, `/v1/ConnectionPolicies` + Targets. Shipped as `map --map-gateway` (#10).

## Coverage estimate

For a typical small/medium FusionPBX install (extensions, inbound routes, IVR,
ring groups, time conditions, queues, conferencing, recording, follow-me):
~80% FULL/RUNTIME/PARTIAL by feature count, with the residual concentrated in
voicemail post-cutover retrieval/UX, presence/BLF and fax, inbound calls from
a customer's own carrier, and the not-yet-imported desk-phone inventory — all report-visible so
nothing is silently dropped.
