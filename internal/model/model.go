// Package model defines the normalized intermediate representation (IR) of a
// FusionPBX installation. The IR is built from ingest snapshots and consumed
// by the mapping layer (VoiceML provisioning), the fusion-runtime (dialplan
// interpretation) and the migration report.
//
// Conventions:
//   - Every entity keeps its original FusionPBX UUID so runtime state,
//     idempotent re-runs and reports can round-trip.
//   - Everything is domain-scoped; FusionPBX is multi-domain and a VoiceML
//     tenant may host several migrated domains, so every platform-visible
//     name derived from the IR (queues, conference rooms) is domain-scoped
//     too (see ScopedName).
//   - Unrecognized dialplan conditions/actions are preserved verbatim; the
//     interpreter decides at call time what it can honor. Nothing is silently
//     dropped at model time.
//   - Secrets (SIP, gateway and device passwords, settings that hold one)
//     live in the IR because the map phase needs them; StripSecrets removes
//     them before the document is handed to fusion-runtime. The PINs callers
//     enter stay in it, so both documents are confidential.
package model

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Config is the root IR document (runtime.json / ir.json).
type Config struct {
	Meta               Meta                `json:"meta"`
	Domains            []Domain            `json:"domains"`
	Extensions         []Extension         `json:"extensions"`
	Devices            []Device            `json:"devices,omitempty"`
	DeviceProfiles     []DeviceProfile     `json:"device_profiles,omitempty"`
	Destinations       []Destination       `json:"destinations,omitempty"`
	Dialplans          []Dialplan          `json:"dialplans"`
	IVRMenus           []IVRMenu           `json:"ivr_menus"`
	RingGroups         []RingGroup         `json:"ring_groups"`
	CallFlows          []CallFlow          `json:"call_flows"`
	TimeConds          []TimeCondition     `json:"time_conditions"`
	Queues             []Queue             `json:"queues"`
	Conferences        []Conference        `json:"conferences"`
	Gateways           []Gateway           `json:"gateways"`
	Voicemails         []Voicemail         `json:"voicemails"`
	VoicemailGreetings []VoicemailGreeting `json:"voicemail_greetings,omitempty"`
	Recordings         []Recording         `json:"recordings"`
	Phrases            []Phrase            `json:"phrases,omitempty"`
	FollowMes          []FollowMe          `json:"follow_me"`
	CallBlocks         []CallBlock         `json:"call_blocks"`
	MusicOnHold        []MusicOnHold       `json:"music_on_hold"`
	PINNumbers         []PINNumber         `json:"pin_numbers"`
	NumberTranslations []NumberTranslation `json:"number_translations,omitempty"`
	ACLs               []AccessControl     `json:"access_controls"`
	// Variables are the switch's global variables (v_vars), which ${name}
	// falls back to in a dialplan.
	Variables map[string]string `json:"variables,omitempty"`
	Unmapped  []UnmappedRow     `json:"unmapped,omitempty"`
	// Warnings are model-time findings that change runtime behavior, e.g.
	// a dialplan expression that neither RE2 nor the PCRE fallback can
	// compile. The report lists every one.
	Warnings []Warning `json:"warnings,omitempty"`

	// Provisioned is filled by the map phase (Phase 3): the VoiceML side of
	// the migration. fusion-runtime reads SIPDomains from it to translate
	// bridge targets; the report reads the rest. It lives inside the IR so
	// runtime.json is a single self-contained document.
	Provisioned Provisioned `json:"provisioned,omitempty"`
}

// Warning is one model-time finding.
type Warning struct {
	Feature  string `json:"feature"`             // e.g. "dialplans"
	ObjectID string `json:"object_id,omitempty"` // FusionPBX uuid
	Detail   string `json:"detail"`
}

// Provisioned records the VoiceML resources the map phase created (or
// planned, in a dry run). Keys are FusionPBX UUIDs (or E.164 numbers for
// phone assignments); values are VoiceML sids or names.
type Provisioned struct {
	AccountSid      string            `json:"account_sid,omitempty"`
	APIBaseURL      string            `json:"api_base_url,omitempty"`     // the account's REST API; fusion-runtime reports waiting messages there
	RuntimeBaseURL  string            `json:"runtime_base_url,omitempty"` // public URL of fusion-runtime
	SIPDomains      map[string]string `json:"sip_domains,omitempty"`      // FusionPBX domain name → VoiceML SIP domain name
	SIPDomainSids   map[string]string `json:"sip_domain_sids,omitempty"`  // domain uuid → SIP Domain sid
	Applications    map[string]string `json:"applications,omitempty"`     // domain uuid → Application sid
	CredentialLists map[string]string `json:"credential_lists,omitempty"` // domain uuid → CredentialList sid
	Extensions      map[string]string `json:"extensions,omitempty"`       // extension uuid → credential username
	ACLs            map[string]string `json:"access_controls,omitempty"`  // access-control uuid → IpAccessControlList sid
	PhoneNumbers    map[string]string `json:"phone_numbers,omitempty"`    // E.164 → IncomingPhoneNumber sid
	ByocTrunks      map[string]string `json:"byoc_trunks,omitempty"`      // gateway uuid → ByocTrunk sid
}

// Meta records provenance from the ingest snapshot.
type Meta struct {
	FusionVersion string `json:"fusion_version"`
	BaselineOK    bool   `json:"baseline_ok"` // within 4.4.0-baseline (4.5.11)..master
	Source        string `json:"source"`
	// SecretsStripped is true on a runtime document produced by
	// StripSecrets: it can no longer drive the map phase.
	SecretsStripped bool `json:"secrets_stripped,omitempty"`
}

// Domain is a FusionPBX domain (v_domains).
type Domain struct {
	UUID     string            `json:"uuid"`
	Name     string            `json:"name"`
	Settings map[string]string `json:"settings,omitempty"` // v_domain_settings
}

// Extension is a SIP user (v_extensions).
type Extension struct {
	UUID             string `json:"uuid"`
	DomainUUID       string `json:"domain_uuid"`
	Extension        string `json:"extension"`
	NumberAlias      string `json:"number_alias,omitempty"`
	Password         string `json:"password,omitempty"` // migrated into a VoiceML credential
	EffectiveCIDName string `json:"effective_caller_id_name,omitempty"`
	EffectiveCIDNum  string `json:"effective_caller_id_number,omitempty"`
	ForwardEnabled   bool   `json:"forward_enabled,omitempty"`
	ForwardDest      string `json:"forward_destination,omitempty"`
	Enabled          bool   `json:"enabled"`
	DirectoryVisible bool   `json:"directory_visible,omitempty"`
	// DirectoryName is the name FusionPBX's desk-phone phone book shows for
	// the extension: directory_first_name plus directory_last_name, or
	// effective_caller_id_name when the directory name is empty.
	DirectoryName string `json:"directory_name,omitempty"`
	// Language, Dialect and Voice are the per-extension prompt language and
	// voice (v_extensions.extension_language/dialect/voice); directory.lua
	// exposes them as default_language, default_dialect and default_voice.
	Language string `json:"language,omitempty"`
	Dialect  string `json:"dialect,omitempty"`
	Voice    string `json:"voice,omitempty"`
	// AuthACL and CIDR restrict which networks may register or authenticate
	// as this extension (directory.lua emits auth-acl and cidr).
	AuthACL string `json:"auth_acl,omitempty"`
	CIDR    string `json:"cidr,omitempty"`
	// Virtual extensions (extension_type) exist in the dialplan and have a
	// mailbox, but no device may register as them.
	Virtual       bool   `json:"virtual,omitempty"`
	HasVoicemail  bool   `json:"has_voicemail,omitempty"` // it has an enabled mailbox
	VoicemailUUID string `json:"voicemail_uuid,omitempty"`
	// MWIAccount (mwi_account, "id" or "id@domain") is the mailbox whose
	// messages light the phone's waiting lamp instead of its own.
	MWIAccount string `json:"mwi_account,omitempty"`
	// UserContext is the dialplan context calls FROM this extension are
	// evaluated in (v_extensions.user_context; FusionPBX defaults it to the
	// domain name).
	UserContext string `json:"user_context,omitempty"`
	// CallGroup names the call groups the extension is in, separated by commas.
	CallGroup string `json:"call_group,omitempty"`
	// Vars are the directory variables FusionPBX exposes for the user
	// (outbound_caller_id_*, forward_*, do_not_disturb, toll_allow,
	// call_timeout, user_record, enabled v_extension_settings variable rows, …):
	// what ${user_data(<ext>@<domain> var <name>)} returns and what the switch
	// sets on calls the user places. Never contains passwords.
	Vars map[string]string `json:"vars,omitempty"`
	// ParamNames are the names of enabled v_extension_settings rows of type
	// "param" (registration/voicemail parameters). Their values are not
	// applied by fusion-runtime; the report names them for manual follow-up.
	ParamNames []string `json:"param_names,omitempty"`
}

// OfflineForward is where the extension's calls go while its phone is not
// registered, or "" when that is off.
func (x *Extension) OfflineForward() string {
	if !flag(x.Vars, "forward_user_not_registered_enabled", false) {
		return ""
	}
	return s(x.Vars, "forward_user_not_registered_destination")
}

// Device is a FusionPBX provisioning device (v_devices). Lines, keys and
// settings are attached from their child tables; ProfileUUID refers to a
// DeviceProfile when the installation uses profiles.
type Device struct {
	UUID        string `json:"uuid"`
	MAC         string `json:"mac"`
	Template    string `json:"template,omitempty"`
	Vendor      string `json:"vendor,omitempty"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
	Location    string `json:"location,omitempty"`
	Firmware    string `json:"firmware_version,omitempty"`
	Enabled     bool   `json:"enabled"`
	ProfileUUID string `json:"profile_uuid,omitempty"`
	// AlternateUUID is the device whose lines, keys and settings this phone
	// gets instead of its own (device_uuid_alternate: hot desking).
	AlternateUUID string          `json:"alternate_uuid,omitempty"`
	DomainUUID    string          `json:"domain_uuid"`
	UserUUID      string          `json:"user_uuid,omitempty"`
	Username      string          `json:"username,omitempty"`
	Password      string          `json:"password,omitempty"` // stripped from runtime documents
	Lines         []DeviceLine    `json:"lines,omitempty"`
	Keys          []DeviceKey     `json:"keys,omitempty"`
	Settings      []DeviceSetting `json:"settings,omitempty"`
}

// DeviceLine is one line on a provisioning device (v_device_lines).
// ExtensionUUID and Extension are resolved from UserID during Build; UserID
// remains verbatim for the mapping phase.
type DeviceLine struct {
	UUID          string `json:"uuid"`
	LineNumber    string `json:"line_number"`
	ServerAddress string `json:"server_address,omitempty"`
	// DomainUUID is the domain that ServerAddress names, where the line
	// registers; "" when it names none, which stands for the device's.
	DomainUUID             string     `json:"domain_uuid,omitempty"`
	ServerAddressPrimary   string     `json:"server_address_primary,omitempty"`
	ServerAddressSecondary string     `json:"server_address_secondary,omitempty"`
	OutboundProxyPrimary   string     `json:"outbound_proxy_primary,omitempty"`
	OutboundProxySecondary string     `json:"outbound_proxy_secondary,omitempty"`
	Label                  string     `json:"label,omitempty"`
	DisplayName            string     `json:"display_name,omitempty"`
	UserID                 string     `json:"user_id,omitempty"`
	AuthID                 string     `json:"auth_id,omitempty"`
	Password               string     `json:"password,omitempty"` // stripped from runtime documents
	SIPPort                string     `json:"sip_port,omitempty"`
	SIPTransport           string     `json:"sip_transport,omitempty"`
	RegisterExpires        string     `json:"register_expires,omitempty"`
	SharedLine             SharedLine `json:"shared_line,omitempty"`
	Enabled                bool       `json:"enabled"`
	ExtensionUUID          string     `json:"extension_uuid,omitempty"`
	Extension              string     `json:"extension,omitempty"`
}

// DeviceKey is one programmable key on a device or device profile. ID, Line
// and the other numeric FusionPBX values remain strings because snapshots
// represent every database column as text.
type DeviceKey struct {
	UUID      string `json:"uuid"`
	ID        string `json:"id"`
	Category  string `json:"category,omitempty"`
	Vendor    string `json:"vendor,omitempty"`
	Type      string `json:"type,omitempty"`
	Subtype   string `json:"subtype,omitempty"`
	Line      string `json:"line,omitempty"`
	Value     string `json:"value,omitempty"`
	Extension string `json:"extension,omitempty"`
	Protected bool   `json:"protected,omitempty"`
	Label     string `json:"label,omitempty"`
	Icon      string `json:"icon,omitempty"`
}

// DeviceSetting is one device or profile setting. Category and Subcategory
// are kept separately because older v_device_settings rows use all three
// while profile settings only carry a name.
type DeviceSetting struct {
	UUID        string `json:"uuid"`
	Category    string `json:"category,omitempty"`
	Subcategory string `json:"subcategory,omitempty"`
	Name        string `json:"name"`
	Value       string `json:"value,omitempty"`
	Enabled     bool   `json:"enabled"`
	Description string `json:"description,omitempty"`
}

// DeviceProfile is a reusable set of device keys and settings
// (v_device_profiles, v_device_profile_keys and v_device_profile_settings).
type DeviceProfile struct {
	UUID        string          `json:"uuid"`
	DomainUUID  string          `json:"domain_uuid,omitempty"`
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Enabled     bool            `json:"enabled"`
	Keys        []DeviceKey     `json:"keys,omitempty"`
	Settings    []DeviceSetting `json:"settings,omitempty"`
}

// Destination is an inbound route (v_destinations). The route's behaviour
// lives in its generated dialplan (DialplanUUID); this record carries the
// DID itself so the map phase can point the number at the runtime.
type Destination struct {
	UUID         string `json:"uuid"`
	DomainUUID   string `json:"domain_uuid"`
	Number       string `json:"number"`                 // destination_number as entered
	Prefix       string `json:"prefix,omitempty"`       // destination_prefix (country code)
	TrunkPrefix  string `json:"trunk_prefix,omitempty"` // destination_trunk_prefix (national dialing prefix, not an E.164 country code)
	AreaCode     string `json:"area_code,omitempty"`    // destination_area_code (5.x separate area code)
	Context      string `json:"context,omitempty"`
	Type         string `json:"type,omitempty"` // inbound / outbound / local
	DialplanUUID string `json:"dialplan_uuid,omitempty"`
	Enabled      bool   `json:"enabled"`
}

// E164 renders the destination's canonical E.164 number: prefix (country
// code) + area code + number, as FusionPBX joins them (to_regex primary form,
// dialplan.lua). A number entered in full, with "+" or by its length, is
// taken as it is; that a local number begins with the digits of its area code
// does not make it one. destination_trunk_prefix is FusionPBX's national
// dialing prefix (the to_regex trunk_prefix+area+number alternative), never a
// country code, so it is never prepended here. When a separate area code is
// present without a "+" number or destination_prefix, only a NANP area code
// (three digits starting 2-9) forms E.164 (+1 national form); any other area
// code needs destination_prefix and returns "" so neither a "+1..." nor a
// "+<area>..." number is fabricated. Returns "" when no sensible E.164 form exists.
func (d Destination) E164() string {
	number, _ := d.ResolveE164()
	return number
}

// ResolveE164 is E164 with the reason why there is none, which is empty for a
// pattern that stands for no single number.
func (d Destination) ResolveE164() (number, problem string) {
	num, international := strings.CutPrefix(strings.TrimSpace(d.Number), "+")
	prefix := strings.TrimPrefix(strings.TrimSpace(d.Prefix), "+")
	area := strings.TrimPrefix(strings.TrimSpace(d.AreaCode), "+")
	if num == "" || !allDigits(num) || !allDigits(prefix) || !allDigits(area) {
		return "", "" // a pattern route, not a single number
	}
	if area != "" && !international && prefix == "" && !IsNANPArea(area) {
		// non-NANP national form
		return "", fmt.Sprintf("destination_prefix (country code) is empty and the area code %s is not a NANP area code", area)
	}
	switch {
	case international:
	case area != "":
		num = joinArea(prefix, area, num)
	case prefix == "" && len(num) == 10:
		num = "1" + num // NANP national form
	case prefix != "" && (!strings.HasPrefix(num, prefix) || prefix == "7" && len(num) == 10):
		// +7 has national numbers that begin with 7 themselves.
		num = prefix + num
	}
	switch {
	case num[0] == '0' && strings.HasPrefix(prefix, "0") && !international:
		return "", fmt.Sprintf("destination_prefix %s is not a country code", prefix)
	case num[0] == '0':
		return "", "it begins with 0, as no country code does"
	case len(num) < 8:
		return "", fmt.Sprintf("%s is too short: a number with its country code has 8 to 15 digits", num)
	case len(num) > 15:
		return "", fmt.Sprintf("%s is too long: a number with its country code has 8 to 15 digits", num)
	}
	return "+" + num, ""
}

// IsNANPArea reports whether the digits can be a North American area code.
func IsNANPArea(area string) bool {
	return len(area) == 3 && area[0] >= '2' && area[0] <= '9'
}

// joinArea puts the country and area code before num, unless num has them.
func joinArea(prefix, area, num string) string {
	nanp := prefix == "1" || (prefix == "" && IsNANPArea(area))
	switch {
	case nanp && len(num) == 11 && strings.HasPrefix(num, "1"+area):
		return num
	case nanp && len(num) == 10 && strings.HasPrefix(num, area):
		return "1" + num
	case !nanp && prefix != "" && len(num) >= 10 && strings.HasPrefix(num, prefix+area):
		return num
	case prefix == "":
		// Reached only for a NANP area code with no prefix.
		return "1" + area + num // NANP national form
	}
	return prefix + area + num
}

func allDigits(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}

// Dialplan is one v_dialplans row with its ordered details.
type Dialplan struct {
	UUID       string           `json:"uuid"`
	DomainUUID string           `json:"domain_uuid,omitempty"` // empty = global
	Name       string           `json:"name"`
	Context    string           `json:"context"` // public, <domain name>, global, …
	Order      string           `json:"order,omitempty"`
	Continue   bool             `json:"continue,omitempty"` // keep evaluating after a match
	Enabled    bool             `json:"enabled"`
	Details    []DialplanDetail `json:"details"`
}

// DialplanDetail is one condition/action/anti-action row (v_dialplan_details),
// grouped by tag and ordered. Group is the condition group number that ties
// conditions to their actions.
type DialplanDetail struct {
	UUID    string `json:"uuid"`
	Group   string `json:"group,omitempty"`
	Order   string `json:"order,omitempty"` // dialplan_detail_order within the group
	Tag     string `json:"tag"`             // condition, action, anti-action
	Type    string `json:"type"`
	Data    string `json:"data"`
	Inline  bool   `json:"inline,omitempty"`
	BreakOn string `json:"break_on,omitempty"` // on-true, on-false, always, never
	// Regex is a <condition regex="all|any|xor"> group mode; the group's
	// condition rows are then its <regex> children. Empty = AND (the plain
	// field/expression form). FieldOrTime marks the rows of a condition that
	// has a field and datetime attributes.
	Regex   string `json:"regex,omitempty"`
	Enabled bool   `json:"enabled"`
}

// FieldOrTime is the DialplanDetail.Regex of a <condition> with a field and
// datetime attributes: it matches when the field does or all the times do.
const FieldOrTime = "field-or-time"

// IVRMenu (v_ivr_menus) with its options (v_ivr_menu_options).
type IVRMenu struct {
	UUID         string          `json:"uuid"`
	DomainUUID   string          `json:"domain_uuid"`
	Name         string          `json:"name"`
	Extension    string          `json:"extension"`
	Language     string          `json:"language,omitempty"`          // ivr_menu_language
	Dialect      string          `json:"dialect,omitempty"`           // ivr_menu_dialect
	Voice        string          `json:"voice,omitempty"`             // ivr_menu_voice
	Greeting     string          `json:"greet_sound,omitempty"`       // ivr_menu_greet_long (first pass)
	GreetShort   string          `json:"greet_short_sound,omitempty"` // ivr_menu_greet_short (re-prompts)
	InvalidSound string          `json:"invalid_sound,omitempty"`
	ExitSound    string          `json:"exit_sound,omitempty"`
	ConfirmKey   string          `json:"confirm_key,omitempty"` // Gather finishOnKey
	MaxRetries   string          `json:"max_retries,omitempty"` // ivr_menu_max_failures
	MaxTimeouts  string          `json:"max_timeouts,omitempty"`
	TimeoutMS    string          `json:"timeout_ms,omitempty"`
	InterDigitMS string          `json:"inter_digit_timeout_ms,omitempty"`
	DigitLen     string          `json:"digit_len,omitempty"` // max digits collected
	DirectDial   string          `json:"direct_dial,omitempty"`
	ExitApp      string          `json:"exit_app,omitempty"` // runs in the dialplan after the menu gives up
	ExitData     string          `json:"exit_data,omitempty"`
	CIDPrefix    string          `json:"cid_prefix,omitempty"`
	PIN          string          `json:"pin,omitempty"` // asked for by the ivr application, not by ivr_menu.lua
	Options      []IVRMenuOption `json:"options"`
}

// IVRMenuOption is one key mapping. Digits is a literal key sequence or a
// regex (ivr_menu.lua anchors purely numeric digits as ^d$); Action is the
// option action (menu-exec-app, menu-sub, phrase, …) and Param its data
// ("transfer 1000 XML pbx.example.com" for menu-exec-app).
type IVRMenuOption struct {
	Digits      string `json:"digits"`
	Action      string `json:"action"`
	Param       string `json:"param"`
	Description string `json:"description,omitempty"`
}

// RingGroup (v_ring_groups + destinations).
type RingGroup struct {
	UUID             string                 `json:"uuid"`
	DomainUUID       string                 `json:"domain_uuid"`
	Name             string                 `json:"name"`
	Extension        string                 `json:"extension"`
	Strategy         string                 `json:"strategy,omitempty"` // simultaneous, sequence, enterprise, rollover, random
	Destinations     []RingGroupDestination `json:"destinations"`
	TimeoutSec       string                 `json:"timeout_seconds,omitempty"` // ring_group_call_timeout
	TimeoutApp       string                 `json:"timeout_app,omitempty"`     // runs when nobody answers
	TimeoutData      string                 `json:"timeout_data,omitempty"`
	ForwardEnabled   bool                   `json:"forward_enabled,omitempty"`
	ForwardDest      string                 `json:"forward_destination,omitempty"`
	ForwardTollAllow string                 `json:"forward_toll_allow,omitempty"` // ring_group_forward_toll_allow
	FollowForwards   bool                   `json:"follow_forwards,omitempty"`    // ring_group_call_forward_enabled: members' call forwarding
	FollowFollowMe   bool                   `json:"follow_follow_me,omitempty"`   // ring_group_follow_me_enabled: members' follow-me
	CallerIDName     string                 `json:"caller_id_name,omitempty"`
	CallerIDNumber   string                 `json:"caller_id_number,omitempty"`
	CIDNamePrefix    string                 `json:"cid_name_prefix,omitempty"`
	CIDNumberPrefix  string                 `json:"cid_number_prefix,omitempty"`
	Greeting         string                 `json:"greeting,omitempty"` // played before the members ring
	// NotCarriedOut names settings of the group that have no counterpart, for
	// the report.
	NotCarriedOut []string `json:"not_carried_out,omitempty"`
	Enabled       bool     `json:"enabled"`
}

// RingGroupDestination is one ring-group member (v_ring_group_destinations).
type RingGroupDestination struct {
	Number     string `json:"number"`
	DelaySec   string `json:"delay_seconds,omitempty"`
	TimeoutSec string `json:"timeout_seconds,omitempty"`
	Prompt     bool   `json:"prompt,omitempty"`
}

// UnmarshalJSON accepts the legacy bare-string member form ("1001") as well
// as the object form.
func (d *RingGroupDestination) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*d = RingGroupDestination{Number: s}
		return nil
	}
	type plain RingGroupDestination
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*d = RingGroupDestination(p)
	return nil
}

// CallFlow (v_call_flows): keyed flow with a position and pinned/unpinned
// destinations. Status is the call_flow_status pin toggle ("true" routes to
// the first destination, "false" to the alternate; dialing the feature code
// flips it). The baseline schema has no enabled column — a call flow row is
// always active, so Enabled defaults true.
type CallFlow struct {
	UUID          string `json:"uuid"`
	DomainUUID    string `json:"domain_uuid"`
	Name          string `json:"name"`
	Extension     string `json:"extension,omitempty"`
	FeatureCode   string `json:"feature_code,omitempty"`
	FirstDestApp  string `json:"first_destination_app,omitempty"`
	FirstDestData string `json:"first_destination_data,omitempty"`
	AltDestApp    string `json:"alternate_destination_app,omitempty"`
	AltDestData   string `json:"alternate_destination_data,omitempty"`
	Sound         string `json:"sound,omitempty"`           // call_flow_sound: confirmation audio when toggled active
	AltSound      string `json:"alternate_sound,omitempty"` // call_flow_alternate_sound: confirmation when toggled alternate
	PinNumbers    string `json:"pin_numbers,omitempty"`
	Status        string `json:"status,omitempty"` // call_flow_status: "true"/"false"
	Enabled       bool   `json:"enabled"`
}

// TimeCondition is a summary derived from a v_dialplans row whose condition
// details carry FreeSWITCH datetime fields (year, mon, mday, wday, hour,
// minute, minute-of-day, date-time, yday, week, mweek). There is no
// v_time_conditions table in any version in range: FusionPBX's Time Conditions
// app writes dialplan rows (time_condition_edit.php). UUID and Name are the
// dialplan's. The schedule itself lives in the dialplan's Details (kept
// verbatim and evaluated by the runtime); this summary carries only the
// preset label and the true/false destinations for the map and report layers.
type TimeCondition struct {
	UUID          string `json:"uuid"` // = dialplan_uuid
	DomainUUID    string `json:"domain_uuid"`
	Name          string `json:"name"`
	Preset        string `json:"preset,omitempty"` // from a "set preset=<name>" action detail
	TrueDestApp   string `json:"true_destination_app,omitempty"`
	TrueDestData  string `json:"true_destination_data,omitempty"`
	FalseDestApp  string `json:"false_destination_app,omitempty"` // group-999 action (or anti-action tag)
	FalseDestData string `json:"false_destination_data,omitempty"`
	Enabled       bool   `json:"enabled"`
}

// Queue is a call-center queue (v_call_center_queues) with agents and tiers.
type Queue struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid"`
	Name       string `json:"name"`
	Extension  string `json:"extension,omitempty"`
	Strategy   string `json:"strategy,omitempty"`
	MOHSound   string `json:"moh_sound,omitempty"`
	MaxWaitSec string `json:"max_wait_seconds,omitempty"`
	// NoAgentWaitSec and NoAgentGraceSec end the wait when no agent is
	// available ("0" = never; the grace period counts from the call's arrival).
	NoAgentWaitSec  string       `json:"no_agent_wait_seconds,omitempty"`
	NoAgentGraceSec string       `json:"no_agent_grace_seconds,omitempty"`
	RecordTemplate  string       `json:"record_template,omitempty"`
	TimeoutAction   string       `json:"timeout_action,omitempty"` // queue_timeout_action ("app:data")
	Agents          []QueueAgent `json:"agents,omitempty"`         // tier order (level, position)
	Tiers           []QueueTier  `json:"tiers,omitempty"`
}

// QueueAgent (v_call_center_agents) and QueueTier (v_call_center_tiers).
type QueueAgent struct {
	UUID           string `json:"uuid"`
	Name           string `json:"name"`
	AgentID        string `json:"agent_id,omitempty"`
	PIN            string `json:"pin,omitempty"`  // agent_password, for logging in by phone
	Type           string `json:"type,omitempty"` // callback or uuid-standby
	Contact        string `json:"contact,omitempty"`
	Status         string `json:"status,omitempty"`
	MaxNoAnswer    string `json:"max_no_answer,omitempty"`
	CallTimeoutSec string `json:"call_timeout_seconds,omitempty"`
	Record         bool   `json:"record,omitempty"` // agent_record
}

type QueueTier struct {
	AgentUUID  string `json:"agent_uuid"`
	QueueUUID  string `json:"queue_uuid"`
	Level      string `json:"tier_level,omitempty"`
	Position   string `json:"tier_position,omitempty"`
	NoAnswerMs string `json:"tier_rule_no_answer,omitempty"`
}

// Conference is a conference center (v_conference_centers) with its rooms.
type Conference struct {
	UUID       string           `json:"uuid"`
	DomainUUID string           `json:"domain_uuid"`
	Name       string           `json:"name"`
	Extension  string           `json:"extension,omitempty"`
	Greeting   string           `json:"greeting,omitempty"`
	PinLength  string           `json:"pin_length,omitempty"`
	Profile    string           `json:"profile,omitempty"`
	Record     string           `json:"record,omitempty"`
	MaxMembers string           `json:"max_members,omitempty"`
	Rooms      []ConferenceRoom `json:"rooms,omitempty"`
	Enabled    bool             `json:"enabled"`
}

// ConferenceRoom (v_conference_rooms, PINs from v_meetings on installs that
// still have that table). A caller's PIN selects the room and the member
// type (moderator or participant).
type ConferenceRoom struct {
	UUID           string `json:"uuid"`
	Name           string `json:"name,omitempty"`
	MeetingUUID    string `json:"meeting_uuid,omitempty"`
	ModeratorPIN   string `json:"moderator_pin,omitempty"`
	ParticipantPIN string `json:"participant_pin,omitempty"`
	Profile        string `json:"profile,omitempty"`
	Record         bool   `json:"record,omitempty"`
	MaxMembers     string `json:"max_members,omitempty"`
	WaitMod        bool   `json:"wait_mod,omitempty"`
	Mute           bool   `json:"mute,omitempty"`
	Announce       bool   `json:"announce,omitempty"` // the caller's name, on entry
	// AnnounceRecording tells each caller that the room is recorded.
	AnnounceRecording bool `json:"announce_recording,omitempty"`
	// ModeratorEnds ends the conference when the moderator leaves.
	ModeratorEnds bool `json:"moderator_endconf,omitempty"`
	// Silent rooms play no sound when somebody enters or leaves.
	Silent        bool   `json:"silent,omitempty"`
	StartDateTime string `json:"start_datetime,omitempty"`
	StopDateTime  string `json:"stop_datetime,omitempty"`
	Enabled       bool   `json:"enabled"`
}

// Gateway (v_gateways) — a SIP trunk. Calls through it go over a VoiceML BYOC
// trunk when the operator maps it (map --map-gateway), else over VoiceML's
// carrier.
type Gateway struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid,omitempty"`
	Name       string `json:"gateway"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"password,omitempty"` // stripped from runtime documents
	Proxy      string `json:"proxy,omitempty"`
	Realm      string `json:"realm,omitempty"`
	// OutboundProxy is where FreeSWITCH sends the calls when it is not Proxy.
	OutboundProxy string `json:"outbound_proxy,omitempty"`
	// Transport is register_transport, which FreeSWITCH uses for calls too.
	Transport string `json:"transport,omitempty"`
	Register  string `json:"register,omitempty"`
	Context   string `json:"context,omitempty"`
	Enabled   bool   `json:"enabled"`
}

// Voicemail box (v_voicemails). Going-forward voicemail is Twilio's TwiML
// composition (greeting + <Record> + recording storage), not a native
// VoiceML feature, so the migration copies the mailbox config, greetings and
// existing messages as data and the runtime emits the TwiML.
type Voicemail struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid"`
	Extension  string `json:"extension"`
	Password   string `json:"password,omitempty"` // stripped from runtime documents
	GreetingID string `json:"greeting_id,omitempty"`
	// AltGreetingID (voicemail_alternate_greet_id) is the number the default
	// greeting says instead of the mailbox's own, not a recorded greeting.
	AltGreetingID   string `json:"alternate_greeting_id,omitempty"`
	MailTo          string `json:"mail_to,omitempty"`
	SMSTo           string `json:"sms_to,omitempty"`
	Transcription   bool   `json:"transcription_enabled,omitempty"`
	AttachFile      string `json:"attach_file,omitempty"`
	LocalAfterEmail string `json:"local_after_email,omitempty"`
	// DropAfterForward: voicemail_local_after_forward is false, so a message
	// copied to other mailboxes is not kept in this one.
	DropAfterForward bool `json:"drop_after_forward,omitempty"`
	// SkipInstructions and SkipOptions: the mailbox turned off the "record
	// your message at the tone" prompt (voicemail_recording_instructions) or
	// the menu after a recording (voicemail_recording_options).
	SkipInstructions bool `json:"skip_instructions,omitempty"`
	SkipOptions      bool `json:"skip_options,omitempty"`
	// Tutorial (voicemail_tutorial) asks FusionPBX to play its setup tutorial
	// on the next login; the runtime goes straight to the main menu.
	Tutorial bool `json:"tutorial,omitempty"`
	// AlternateDestination takes the call instead of a message
	// (alternate_voicemail_destination, when enabled).
	AlternateDestination string `json:"alternate_destination,omitempty"`
	Enabled              bool   `json:"enabled"`
	// NameFile is the mailbox owner's recorded name (voicemail_name_base64),
	// extracted to a file during ingest.
	NameFile string             `json:"name_file,omitempty"`
	NameURL  string             `json:"name_url,omitempty"` // media-store URL after upload
	Messages []VoicemailMessage `json:"messages,omitempty"`
	Options  []VoicemailOption  `json:"options,omitempty"`
	// Copies are the voicemail_uuid values this box forwards messages to
	// (v_voicemail_destinations), for distribution lists.
	Copies []string `json:"copies,omitempty"`
}

// VoicemailMessage is one recorded message (v_voicemail_messages). The audio
// is copied out of the database to MediaFile during ingest; the IR never
// holds the bytes.
type VoicemailMessage struct {
	UUID          string `json:"uuid"`
	CreatedEpoch  string `json:"created_epoch,omitempty"`
	ReadEpoch     string `json:"read_epoch,omitempty"`
	CallerName    string `json:"caller_id_name,omitempty"`
	CallerNumber  string `json:"caller_id_number,omitempty"`
	Length        string `json:"message_length,omitempty"`
	Status        string `json:"message_status,omitempty"` // saved / new / deleted
	Priority      string `json:"message_priority,omitempty"`
	Transcription string `json:"message_transcription,omitempty"`
	MediaFile     string `json:"media_file,omitempty"`   // relative path to extracted audio
	IntroFile     string `json:"intro_file,omitempty"`   // introduction added when the message was forwarded
	IntroURL      string `json:"intro_url,omitempty"`    // its media-store URL
	MigratedURL   string `json:"migrated_url,omitempty"` // media-store URL after upload (Phase 5)
}

// VoicemailOption is a mailbox DTMF option (v_voicemail_options).
type VoicemailOption struct {
	Digits      string `json:"digits"`
	Action      string `json:"action"`
	Param       string `json:"param,omitempty"`
	Order       string `json:"order,omitempty"`
	Description string `json:"description,omitempty"`
}

// VoicemailGreeting is one greeting audio file (v_voicemail_greetings).
type VoicemailGreeting struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid"`
	// GreetingID is the greeting's number (1 to 9) in its mailbox; Mailbox is
	// that mailbox's voicemail_id.
	GreetingID  string `json:"greeting_id,omitempty"`
	Mailbox     string `json:"mailbox,omitempty"`
	Name        string `json:"name,omitempty"`
	Filename    string `json:"filename,omitempty"`
	MediaFile   string `json:"media_file,omitempty"`   // relative path to extracted audio
	MigratedURL string `json:"migrated_url,omitempty"` // media-store URL after upload (Phase 5)
}

// Recording library entry (v_recordings). The audio (recording_base64) is
// copied out of the database to MediaFile during ingest; the IR never holds
// the bytes.
type Recording struct {
	UUID        string `json:"uuid"`
	DomainUUID  string `json:"domain_uuid,omitempty"`
	Name        string `json:"name"`
	Filename    string `json:"filename"`
	MediaFile   string `json:"media_file,omitempty"`   // relative path to extracted audio
	MigratedURL string `json:"migrated_url,omitempty"` // media-store URL after upload
}

// Phrase (v_phrases + v_phrase_details) is a list of sounds and pauses made by
// the user, which menus and dialplans play as "phrase:<uuid>". One whose steps
// belong to several domains is there once for each, with that domain's steps.
type Phrase struct {
	UUID       string         `json:"uuid"`
	DomainUUID string         `json:"domain_uuid,omitempty"`
	Name       string         `json:"name"`
	Actions    []PhraseAction `json:"actions,omitempty"` // in order
}

// PhraseAction is one step: play-file with a file, execute with sleep(<ms>).
type PhraseAction struct {
	Function string `json:"function"`
	Data     string `json:"data,omitempty"`
}

// FollowMe (v_follow_me + v_follow_me_destinations).
type FollowMe struct {
	UUID         string                `json:"uuid"`
	DomainUUID   string                `json:"domain_uuid"`
	Extension    string                `json:"extension"`
	Enabled      bool                  `json:"enabled"`
	Destinations []FollowMeDestination `json:"destinations"`
}

type FollowMeDestination struct {
	DestNumber string `json:"destination_number"`
	DelaySec   string `json:"delay_seconds,omitempty"`
	TimeoutSec string `json:"timeout_seconds,omitempty"`
	Prompt     bool   `json:"prompt,omitempty"`
}

// CallBlock (v_call_block). BlockType is call_block_app: reject, busy, hold,
// or extension, ivr, ring_group, voicemail with the number in Action
// (call_block_data). A rule without a domain is for all of them, one with an
// extension only for that extension's calls. Direction is inbound (also when
// empty: older versions have no such column) or outbound.
type CallBlock struct {
	UUID          string `json:"uuid"`
	DomainUUID    string `json:"domain_uuid"`
	ExtensionUUID string `json:"extension_uuid,omitempty"`
	Direction     string `json:"direction,omitempty"`
	Name          string `json:"name"`
	CountryCode   string `json:"country_code,omitempty"`
	Number        string `json:"number,omitempty"`
	BlockType     string `json:"block_type,omitempty"`
	Action        string `json:"action,omitempty"`
	Enabled       bool   `json:"enabled"`
}

// MusicOnHold playlist (v_music_on_hold); files migrate as media.
type MusicOnHold struct {
	UUID        string `json:"uuid"`
	DomainUUID  string `json:"domain_uuid,omitempty"`
	Name        string `json:"name"`
	Path        string `json:"path,omitempty"`
	MigratedURL string `json:"migrated_url,omitempty"`
}

// NumberTranslation (v_number_translations) is a mod_translate profile, which
// all domains share. Dialplans name it in the translate application and the
// ${translate(number profile)} API call.
type NumberTranslation struct {
	UUID    string            `json:"uuid"`
	Name    string            `json:"name"`
	Rules   []TranslationRule `json:"rules,omitempty"` // in order; the first match wins
	Enabled bool              `json:"enabled"`
}

// TranslationRule (v_number_translation_details).
type TranslationRule struct {
	Regex   string `json:"regex"`
	Replace string `json:"replace"`
}

// PINNumber (v_pin_numbers), checked by pin_number.lua (pin_number=database).
type PINNumber struct {
	UUID        string `json:"uuid"`
	DomainUUID  string `json:"domain_uuid"`
	PIN         string `json:"pin_number"`
	AccountCode string `json:"account_code,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// AccessControl (v_access_controls + nodes). These are FreeSWITCH
// switch-level ACLs (lan, domains, providers, …), not per-domain SIP
// authentication: the map phase never applies them to a VoiceML SIP domain
// unless the operator names the domain explicitly.
type AccessControl struct {
	UUID    string   `json:"uuid"`
	Name    string   `json:"name"`
	Default string   `json:"default,omitempty"` // access_control_default: allow / deny
	Nodes   []string `json:"nodes"`             // "<type> <cidr>" entries
	// NodeDomains are node_domain values (domain-name nodes, the
	// "domains" ACL); they have no IP form.
	NodeDomains []string `json:"node_domains,omitempty"`
}

// UnmappedRow preserves any recognized-table row the model could not parse,
// and is surfaced in the migration report. Secret-looking columns are
// scrubbed (see ScrubFields).
type UnmappedRow struct {
	Table  string            `json:"table"`
	UUID   string            `json:"uuid,omitempty"`
	Fields map[string]string `json:"fields"`
	Reason string            `json:"reason"`
}

// ScopedName derives a platform-visible name for a domain-scoped object
// (queue, conference room). VoiceML queue and conference names are
// account-wide, so two FusionPBX domains migrated into one tenant must never
// share a name. The result is lowercase, [a-z0-9-] only, and at most 64
// characters (Twilio's FriendlyName bound).
func ScopedName(domainName, name string) string {
	clean := func(s string) string {
		var b strings.Builder
		dash := false
		for _, r := range strings.ToLower(s) {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				b.WriteRune(r)
				dash = false
			} else if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		return strings.Trim(b.String(), "-")
	}
	d, n := clean(domainName), clean(name)
	out := d + "--" + n
	if d == "" {
		out = n
	}
	if len(out) > 64 {
		out = strings.Trim(out[:64], "-")
	}
	return out
}
