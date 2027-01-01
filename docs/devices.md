# Desk-phone device translation (`internal/devices`)

`internal/devices` translates the IR's FusionPBX device inventory (`model.Config.Devices` and `DeviceProfiles`) into:

1. a deterministic offline **import document** (`Document`, sorted devices/lines/keys, phone book extension entries and domain switches, findings, canonical JSON) plus structured **per-device findings**, and
2. an exact **import API request body** (`ImportPayload`) via `BuildImportPayload(doc, resolve)` once VoiceML domain and credential SIDs are known from the `map` state ledger.

The phone book entries carry each enabled non-virtual extension's directory name (`directory_first_name` plus `directory_last_name`, or `effective_caller_id_name` when the directory first name is empty) and hidden flag (`directory_visible=false`). Each domain's switch comes from `provision/contact_extensions` (on unless turned off by the domain or global setting).

Translation is **pure and offline**: no network calls, no mutation of the input `model.Config`.

## Catalogue decision: vendored derived catalogue with pinned hash

The catalogue is **vendored** as `internal/devices/catalogue.json` (embedded via `go:embed`), **not** fetched over the network at translation time.

Why vendored:
- `Translate` and golden tests must be deterministic and runnable offline/CI without credentials or a reachable dashboard.
- The packages of VoiceML Apps cannot be imported across module boundaries because of Go's `internal/` package visibility rule.

What `catalogue.json` pins, and provenance recorded inside it:
- `source_repo`: `VoiceML Apps`
- `source_commit`: `a0ec5b685e243d45520e863a9ad6998e9f3cf3ab`
- `manifest_path`: `internal/deskprovision/fusionpbx/manifest.json`
- `manifest_sha256`: SHA-256 of that exact manifest file
- `models`: all 388 case-sensitive stock `vendor/family` model IDs (the same set `catalog.IDs()` returns)
- `disabled_models`: the 7 `ModelUnsupported` IDs → upstream refusal reasons (models that exist in the manifest but **never render**)
- `allowed_settings`: the exact 1,811 names accepted by target `ValidSettingName` (global allowlist ∪ vendor-prefixed, daylight saving, `ldap_` and `vlan_` `$name` occurrences in the stock templates)
- `legacy_targets`: retired manufacturer format IDs → target's documented model-specific fallback IDs

To refresh the vendored catalogue when the upstream template corpus changes, extract those fields from the target commit's `manifest.json`, `catalog.go` (`ModelUnsupported`), `values.go` (`globalSettingNames`, `settingPrefixes`, and `$name` matches under `fusionpbx/provision`) and `legacy_models.go` (`LegacyTemplateFallbacks`), update `source_commit` and `manifest_sha256`, and review the golden diff.

Translation and import use the vendored catalogue only; the tool does not perform a live template-availability check before sending (that cross-check is not implemented).

## Template ID and substitution rules

Resolution order for each device's `device_template` (`Device.Template`, trimmed):

1. **Explicit `Options.Substitutions[source]`** (operator override, `devices --model-override source=target`):
   - Non-empty value → candidate `template_id`, reported as `template_substituted` (`info`) with `"operator override"`.
   - Explicit `""` value → **blocks** substitution for that source (falls through to validating the source itself).
2. **Built-in default substitution** (unless `Options.DisableDefaultSubstitutions`, `devices --no-default-models`):
   - Non-empty default → candidate `template_id`, reported as `template_substituted` (`info`) with `"built-in default substitution"`.
   - Empty default → left unmapped and reported with an explicit "override required" reason.
3. Otherwise the source itself is the candidate.

The candidate is then validated against the vendored catalogue:

- Must be in `models` **and not** in `disabled_models` — a `template_id` that renders nothing on the target is never emitted.
- Candidate not in `models` → omitted from `Devices` with `template_unmapped` (or `template_substitution_invalid` if it came from a substitution). Retired legacy IDs such as `yealink-cfg` get an extra hint naming their documented model fallback (`yealink/t54w`).
- Candidate in `disabled_models` → omitted from `Devices` with `template_disabled` (or `template_substitution_invalid` if an operator override pointed at a disabled model).

### Built-in default substitutions (all overridable, all reported)

| Source `device_template` | Default `template_id` | Rationale |
|---|---|---|
| `atcom/ag198` | *(none — override required)* | Only ATCOM model in stock corpus and it is disabled; never map cross-vendor silently |
| `grandstream/gxv3380` | `grandstream/gxv3370` | Disabled GXV3380 XML → sibling GXV model |
| `cisco/spa192` | `cisco/spa191` | Disabled SPA192 XML → SPA191 |
| `grandstream/ht814` | `grandstream/ht8x1` | Disabled HT814 ATA template → HT8x1 ATA family |
| `panasonic/utg200b` | `panasonic/ut136` | Disabled UTG template → UT series |
| `panasonic/utg300b` | `panasonic/ut136` | Disabled UTG template → UT series |
| `polycom/4.x` | `polycom/vvx450` | Disabled Polycom 4.x template → target's documented Polycom fallback model |
| `yealink/t29p` | `yealink/t29g` | Dangling alias → T29G family |
| `yealink/t41g` | `yealink/t41s` | Dangling alias → T41S family |
| `snom/370` | `snom/3xx` | Dangling alias → 3xx series template |
| `cisco/spa302d` | `cisco/spa303` | Dangling alias → SPA30x family |
| `konftel/kt300ip` | *(none — override required)* | No Konftel model in stock corpus; never map cross-vendor silently |

These defaults are substitution tables for operator visibility, **not** byte-equivalence claims about templates: the report/finding names both source and target model so an operator can confirm or override every mapping.

## Lent phones (hot desking)

A phone with `device_uuid_alternate` is translated as FusionPBX serves it (`provision.php` alternate-device block): only an **enabled** phone borrows at all — a disabled phone keeps its own lines, keys, settings, label and profile, and produces no `alternate_applied` or `alternate_missing` finding. An enabled phone borrows the alternate device's lines, device keys and settings; if that alternate device is enabled it also takes its label, profile and user, and **when the two vendors match** (`device_vendor`, compared case-insensitively) its `device_template` as well — so a Yealink T54W lent to a Yealink T46S alternate is imported as `yealink/t46s` with the T46S's lines and keys, matching the template FusionPBX renders. When the alternate is disabled or of a different vendor, the phone keeps its own template. VoiceML has no hot desking, so a borrowed phone stays with the alternate's lines after the import: `alternate_applied` (`warning`) names it; log its guest out before the export if it should have its own lines. An alternate of an enabled phone that is not in the IR is reported as `alternate_missing`, and the phone gets its own lines.

A device with the MAC `000000000000` is no phone but only lent to others; it is omitted with `placeholder_mac` (`warning`).

## MAC, line 1 and additional lines

- **MAC**: normalized like target `NormalizeMAC` (lowercase 12 hex; colons, hyphens, dots and spaces removed). Invalid MACs are omitted with `invalid_mac`. Devices sharing a canonical MAC after normalization are refused after the first emitted device with `duplicate_mac` naming the device that owns the MAC in this document.
- **Line 1 credential binding**: target synthesizes line 1 from the device's domain and credential. The translator records line 1's `extension_uuid` by:
  1. line 1's resolved `ExtensionUUID` (checked to belong to the line's domain, see below), else
  2. line 1's `user_id` matched in the domain as extension UUID, extension number or number alias (of an enabled extension), else
  3. device `user_uuid` (same domain) or device `username` (extension number in domain).
  Without a line 1 row only the third applies. If line 1 resolves to no extension in its domain, the device cannot be bound to a credential and is omitted with `missing_extension`.
  - If the device has **no line 1 row** at all, fallback resolution still runs and a `line1_missing_row` warning is recorded.
- **The domain of a line** is the one that its `server_address` names, as in FusionPBX, where a phone can have lines of several domains; when it names no domain of the configuration (an IP address, say), it is the phone's domain. The user is looked up in that domain only, never as the same number of the phone's own. When `model --domain` left the domain of a line out, the line is not imported. A phone whose **line 1** is of another domain belongs to that domain in VoiceML and needs its provisioning username and password; `line1_other_domain` (`warning`) names it.
- **Line 1 overrides reported, never applied**: the target's line 1 uses tcp, port 7060, register_expires 120, private, display name = username. A `line1_override` warning is emitted for every device whose source line 1 sets a non-default `display_name` (other than username), `sip_transport` (other than tcp), `sip_port` (other than 5060, FusionPBX's default, or 7060, the target's port), `shared_line` (other than private) or outbound proxy. Source `enabled=false` on line 1 is also flagged (target always provisions line 1 enabled). VoiceML's SIP edge listens on 7060 (UDP/TCP) and 7061 (TLS), not 5060. A VoiceML Apps release from before v0.22.4 (2026-12-29) writes 5060 for line 1, and its phones cannot register — the cutover runbook says how to check.
- **Additional lines (2+)**:
  - Emitted sorted by numeric `number` (unique; duplicates/invalid numbers are reported and skipped).
  - Each must resolve to an extension in the line's domain (`extension_uuid` or `user_id` fallback); unresolved lines are skipped with `line_missing_extension`.
  - Carry `extension_uuid` for the later ledger SID lookup, plus `user_id` = SIP username/extension number, `display_name`, `label`, `register_expires` (**seconds** — target converts Grandstream minutes itself), `shared_line` (the text FusionPBX has, because each vendor's template wants another one: `shared` for Polycom and Cisco, `on` for Snom, a number for Yealink; omitted when empty, which makes the line private; VoiceML Apps up to v0.22.4 puts the word `private` there, see the cutover runbook) and `enabled`.
  - A **disabled line** is not sent and is named in `line_disabled` (`info`): FusionPBX leaves it out of the phone's configuration, and VoiceML Apps up to v0.22.4 writes it there. With two rows for one line number, line 1 included, the enabled one counts.
  - `server_address` and outbound proxies are **never copied** — phones must register against the migrated domain. Source `transport` and `port` are also **not copied**; unless `Options.Transport` / `Options.Port` (or `--line-transport` / `--line-port`) override them, they are tcp and 7060 (the TLS default is 7061). Non-default source values not used are noted in `line_transport_defaulted` / `line_port_defaulted` / `line_proxy_dropped` findings.
  - Adding a line that would push the marshaled `additional_lines` payload above **256 KiB** is skipped with `line_payload_too_large`.

  - `auth_id` is not copied: a VoiceML credential authenticates as its username. `line_keys` comes from a Polycom `line` key, as in FusionPBX; line 1 has no such setting.

## Profile flattening and keys/settings precedence

Profiles do not exist on the target, so a profile is flattened into each referencing device (device rows win):

- A missing profile is reported (`profile_missing`) and not applied.
- A profile of another domain is applied, because FusionPBX looks a phone's profile up by its uuid alone; `profile_domain_mismatch` (`info`) names it. `model --domain` keeps such a profile when a phone of the selected domains uses it.
- A disabled profile is applied, because FusionPBX does not look at that switch when it serves a phone; `profile_disabled` (`info`) names it.
- **Keys**: merged by `(category, id)`, device key replacing profile key of the same category and ID. Before that, keys are validated and filtered:
  - Category must be one of target's 10 categories (`line`, `memory`, `programmable`, `expansion`, `expansion-1`…`expansion-6`); `id` non-empty and no control characters (`key_dropped` otherwise — never let one bad key fail the device's whole `keys` object on target).
  - **Foreign-vendor keys are filtered here** (`foreign_vendor_key`, `info`), as `provision.php` does in its query: a profile can have keys for several vendors with the same IDs. The filter is target's exact `fusionKeyAllowed` rule against the **resolved `template_id`'s vendor prefix**: vendor empty or equal-fold to device vendor (Escene also accepts `"escene programmable"`). Nothing vanishes silently.
  - `${caller_id_name}`, `${extension}` and `${user}` in a label are filled in from the extension the key points at, because the target does not know them.
  - Keys that do less after the migration are imported and named, once per phone (`warning`): `park_keys` for parking lots (`park+…`, `*5900` to `*5999`), which do not work, and `dark_lamp_keys` for those whose lamp FusionPBX switches itself (`flow+`, `agent+`, `dnd+`, `forward+`, `voicemail+`). Whether such a key still dials something depends on the dialplan.
  - `protected` emitted as `"true"`/`"false"` strings.
- **Settings**:
  - Merged as FusionPBX's `provision.php` does, each level overriding the one before: enabled settings of category `provision` (installation default, then domain), profile, device. In `v_device_settings` the name is the **subcategory** (`device_setting_name` holds the type); profile settings only have a name. A **disabled row does not count at all**: it does not hide the same setting of a lower level.
  - Of the inherited settings only those for the template's vendor are taken; names without a counterpart are listed once per phone (`inherited_settings_dropped`).
  - **Clock**: with `daylight_savings_auto` on (FusionPBX 5.4 and later, on by default) `provision.php` works out `polycom_gmt_offset` and `daylight_savings_start_*`/`_stop_*` from `domain/time_zone` on every fetch, over the values of the profile and the device, and `yealink_time_zone_start_time`/`_end_time` when they are not set. `devices` does the same for the year in which it runs. The target up to v0.22.4 refuses a whole phone for `daylight_savings_start_time`, `_start_weekday` or a `_stop_*` name; see *Older targets* below. A time zone that is not known gives `clock_zone_unknown` (`warning`) and leaves the stored values. In the southern hemisphere FusionPBX has January 1 as the start of daylight saving; `devices` sends the real date.
  - **Company directory, headset and port VLAN**: `ldap_*`, `headset_mode`, `analog_headset_option`, `vlan_port_id` and `vlan_pc_port_id` go to the phone as they are. The phone itself connects to `ldap_host`: after the cutover it still has to reach that server.
  - **Older targets**: a target refuses a whole phone for one setting name it does not know, and does not say which. The importer sends a refused phone again without the newest names it has (directory, headset, port VLAN; accepted since commit `a0ec5b6`), and if it is refused once more without the daylight saving names as well (since `3963a1a`; both after v0.22.4). The phone's result names what was left out.
  - Settings that describe the old server or belong to the line (`server_address`, `outbound_proxy*`, `sip_*`, `http_auth_*`, `contact_*`, …) are never taken over as phone settings; see `serverOwnedSettings`. `contact_extensions` is handled separately as the domain phone book switch described above.
  - `Device.Label` populates `settings["device_label"]` only when no explicit `device_label` setting exists.
  - The device's location and firmware version become the settings `device_location` and `firmware_version` in the same way. Grandstream templates name a firmware server only when both `grandstream_firmware_path` and the version are there; the path is taken over as it is, so check it when it points at the old server.
  - `device_description` has no target setting home: never placed in settings, always reported via `description_dropped` when non-blank so nothing is lost silently.
  - Each setting name must be ≤ 160 characters and in target's exact `allowed_settings` set (`line1_display_name` and `device_description` are **not** accepted by target); string values containing `{` or `}` and values deeper than JSON depth 8 are dropped and listed per device.
  - Settings are accumulated in sorted name order under the **64 KiB** marshaled target limit: any setting that would exceed the budget is dropped with a size-specific `setting_dropped` finding while smaller settings remain.
  - `additional_lines`, `keys` and `settings` are **always non-null** (`[]` / `{}` when empty) in both `Document` and `ImportPayload` so re-imports **replace** stale rows on the target (convergent updates, never duplicated or stale leftovers). `enabled` on each device is emitted explicitly.

## Import (`fusion-migrate devices`)

`Importer` sends the translated phones to `POST /api/provisioning/desk-phones/import` of VoiceML Apps (`docs/DESK_PHONE_API.md` there), in batches of 200, with the account's SID and API key.

- Extensions are resolved through the `map` ledger. A phone whose extension got no credential is skipped with that reason.
- Extension phone book entries (`extensions`: name and hidden flag) and domain switches (`phone_books`: on or off) are sent with the first phone batch, in chunks of at most 1000 each, through the same import endpoint; a domain without phones still sends them on its own. Names over the target's 64-character limit are sent whole and the target's refusal is reported, never cut silently. Saved and unchanged phone book rows stay quiet; refused rows are reported as `failed`. A VoiceML Apps version that ignores the lists, or refuses their fields (before #417), still imports the phones and gets a `warning` to run `devices` again after its update. Phones see a phone book change only when they fetch their configuration again.
- Every SIP domain that gets phones is given a provisioning credential **before** the first phone, because the configuration files hold SIP passwords. `--provisioning-access=auto` takes over FusionPBX's `http_auth_username`/`http_auth_password` when VoiceML accepts them (12 or more characters with a digit, an upper- and a lower-case letter), so that phones only need the new address, and generates one otherwise. When FusionPBX does not ask phones for it (`http_auth_enabled` is off), or it is a generated one, it has to be entered on the phones, and the command says so. If it cannot be set, no phone is imported. A domain that already served phones before the migration keeps the credential it has, in every run, also when the migration updates those phones. A later run leaves the credential alone, unless the SIP domain was made again in VoiceML since: the new one has none, and gets the username and password in the ledger.
- Phones and credentials are recorded in `state.json` (`devices`, `provisioning_access`); re-runs update. `teardown --apps-url` deletes the phones, except those that were on the account before.
- `--allowed-cidr` sets every imported phone's allowed networks; without the flag the field is omitted on re-runs, so restrictions set on an earlier run or in VoiceML Apps stay.
- Setting values are never printed.
