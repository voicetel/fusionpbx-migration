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

VoiceML side verified against callBroadcast HEAD (2026-12-08):
route registration in `internal/httpapi/handler.go`, TwiML dispatch in
`internal/twiml/twiml.go`. FusionPBX side verified against the reference
baseline `4.4.0-baseline` (2020-02-10, the install at pbx.example.com) and
tags 5.0.1/5.6.5/master of `~/Sync/fusionpbx` (table drift baseline→master:
6 removed, 7 added; core call-handling tables unchanged).

## Identity & endpoints

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Domains (`v_domains`, `v_domain_settings`) | SIP Domain (`<label>.vml.voice.tel`) + tenant account; domain settings → runtime config | FULL |
| Extensions (`v_extensions`, `v_extension_settings`, `v_extension_users`) | SIP Credential List + Credentials; devices REGISTER via OpenSIPS (digest auth, Auth/Registrations mapping) | PARTIAL — VoiceML caller-ID identity is per credential-list (`friendly_name` E.164 → From rewrite + number-only RPID), not per extension; per-extension outbound CID handled at runtime via `<Dial callerId>` (enforced owned ∪ verified, 21210) |
| Users (`v_users`, `v_user_settings`, `v_user_groups`) | Portal user accounts (no per-extension user model) | GAP — user/group semantics reported, not migrated |
| Devices & provisioning (`v_devices`, `v_device_lines`, `v_device_keys`, vendor apps: yealink/polycom/grandstream/…) | VoiceML activation codes (`POST /v1/provision`) + own apps (browser/mobile/desktop); third-party hardware brands unsupported | GAP — re-provision plan per site; device inventory in report |
| Access controls (`v_access_controls`, `v_access_control_nodes`) | SIP IpAccessControlLists + IpAddresses | FULL |
| Registrations (`v_registrations` — runtime state) | SIP Registrations resource (live view) | FULL (state, not config) |
| PIN numbers (`v_pin_numbers`) | Runtime `<Gather>` digit validation | RUNTIME |

## Inbound routing & call handling

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Destinations / inbound routes (`v_destinations`) | IncomingPhoneNumbers VoiceUrl → fusion-runtime | RUNTIME |
| Dialplans — public/default/custom (`v_dialplans`, `v_dialplan_details`) | fusion-runtime interpreter (conditions/actions → TwiML); the core of the project | RUNTIME |
| Dialplan — outbound rules (`v_dialplans` context outbound, `v_number_translations` where present) | fusion-runtime normalization + platform carrier routing; gateway selection limited by BYOC state | PARTIAL |
| IVR menus (`v_ivr_menus`, `v_ivr_menu_options`) | Runtime → `<Gather>`/`<Play>`/`<Say>`/`<Dial>`/`<Redirect>` | RUNTIME |
| Ring groups (`v_ring_groups`, `v_ring_group_destinations`, `v_ring_group_users`) | Runtime → `<Dial>` with Number/Sip children | RUNTIME |
| Call flows (`v_call_flows`) | Runtime (stateful flow position) | RUNTIME |
| Time conditions (`v_time_conditions`) | Runtime server-side schedule evaluation → branch | RUNTIME |
| Follow me (`v_follow_me`, `v_follow_me_destinations`) | Runtime → sequential/simultaneous `<Dial>` | RUNTIME |
| Call forwarding (`v_extensions.forward_*` columns) | Runtime setting, admin-editable via runtime API | RUNTIME |
| Call block (`v_call_block`) | Runtime → `<Reject>` | RUNTIME |
| Feature codes (`*96 voicemail, `*87` etc., from dialplan + apps) | Runtime interpretation | RUNTIME |
| Click to call | `POST /Calls` with `<Dial>` TwiML | FULL |
| Call broadcast app (`v_call_broadcasts`) | Migration tool drives `POST /Calls` campaigns + `<Play>`/`<Say>` | PARTIAL |
| Phrases (`v_phrases`, `v_phrase_details`) | Runtime `<Say>`/`<Play>` equivalents | PARTIAL |
| Tones (`tones` app) | Runtime tone URLs / `<Play>` | PARTIAL |

## Queues, conferences, voicemail

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Call center queues (`v_call_center_queues`, `v_call_center_agents`, `v_call_center_tiers`) | VoiceML Queues (`<Enqueue>` + waitUrl, `<Dial><Queue>` dequeue); tier/agent strategy approximated by runtime | PARTIAL — no native ACD strategies (longest-idle-agent etc.); runtime dispatches to agents |
| FIFO (`v_fifo*`, legacy) | Same as queues | PARTIAL |
| Conference centers (`v_conference_centers`, `v_conference_rooms`, `v_conference_room_users`) | VoiceML Conferences + `<Dial><Conference>` (muted/beep/start-endConferenceOnEnter/Exit, waitUrl, record, maxParticipants) | PARTIAL — profiles/controls subset |
| Conference profiles/controls (`v_conference_profiles`, `v_conference_controls`) | Conference attributes where Twilio models them | PARTIAL |
| Voicemail (`v_voicemails`, `v_voicemail_greetings`, `v_voicemail_messages`, `v_voicemail_options`, `v_voicemail_destinations`) | **No native voicemail.** Runtime `<Record>` + app-hosted message store + email delivery is the fallback; message history migrates as MEDIA | GAP — top candidate for a new VoiceML feature |
| Meetings (video, 5.x, `v_meetings`) | None | GAP |

## Trunks & media

| FusionPBX (tables) | VoiceML mechanism | Status |
|---|---|---|
| Gateways (`v_gateways`) | v1 ByocTrunks + ConnectionPolicies modeled; enforcement incomplete upstream (callBroadcast #337/#363); default path = VoiceML's own carrier | PARTIAL — site decision: VoiceML carrier vs BYOC |
| SIP profiles (`v_sip_profiles`, `v_sip_profile_settings`, `v_sip_profile_domains`) | Platform-managed (OpenSIPS + FreeSWITCH); customer-tunable subset → SIP Domain settings | PARTIAL — most profile tuning is not customer-facing on VoiceML |
| Recordings — library (`v_recordings`) | Recordings resource + S3; audio files migrated | MEDIA |
| Recordings — per call (`v_call_recordings`, `v_xml_cdr` recording links) | `<Dial record=…>` / `<Record>` / StartCallRecording REST | FULL |
| Music on hold (`v_music_on_hold`) | waitUrl playlists / `<Play>`; platform hold music | PARTIAL — per-domain MOH playlists via runtime |
| Audio streams app (`streams`) | Media Streams `<Connect><Stream>` (websocket) | FULL |
| IVR greetings / announcements / prompt audio | Migrated to media store, referenced by runtime URLs | MEDIA |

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
| Emergency/911 (`v_emergency_logs` 5.6+) | None | GAP |

## Coverage estimate

For a typical small/medium FusionPBX install (extensions, inbound routes, IVR,
ring groups, time conditions, queues, conferencing, recording, follow-me):
~80% FULL/RUNTIME/PARTIAL by feature count, with the residual concentrated in
voicemail UX, hardware-phone provisioning, fax, and presence/BLF — all
report-visible so nothing is silently dropped.
