// Package model defines the normalized intermediate representation (IR) of a
// FusionPBX installation. The IR is built from ingest snapshots and consumed
// by the mapping layer (VoiceML provisioning), the fusion-runtime (dialplan
// interpretation) and the migration report.
//
// Conventions:
//   - Every entity keeps its original FusionPBX UUID so runtime state,
//     idempotent re-runs and reports can round-trip.
//   - Everything is domain-scoped; FusionPBX is multi-domain and a VoiceML
//     tenant corresponds to one domain.
//   - Unrecognized dialplan conditions/actions are preserved verbatim in Raw;
//     the interpreter decides at call time what it can honor. Nothing is
//     silently dropped at model time.
package model

// Config is the root IR document (runtime.json / ir.json).
type Config struct {
	Meta        Meta            `json:"meta"`
	Domains     []Domain        `json:"domains"`
	Extensions  []Extension     `json:"extensions"`
	Dialplans   []Dialplan      `json:"dialplans"`
	IVRMenus    []IVRMenu       `json:"ivr_menus"`
	RingGroups  []RingGroup     `json:"ring_groups"`
	CallFlows   []CallFlow      `json:"call_flows"`
	TimeConds   []TimeCondition `json:"time_conditions"`
	Queues      []Queue         `json:"queues"`
	Conferences []Conference    `json:"conferences"`
	Gateways    []Gateway       `json:"gateways"`
	Voicemails  []Voicemail     `json:"voicemails"`
	Recordings  []Recording     `json:"recordings"`
	FollowMes   []FollowMe      `json:"follow_me"`
	CallBlocks  []CallBlock     `json:"call_blocks"`
	MusicOnHold []MusicOnHold   `json:"music_on_hold"`
	PINNumbers  []PINNumber     `json:"pin_numbers"`
	ACLs        []AccessControl `json:"access_controls"`
	Unmapped    []UnmappedRow   `json:"unmapped,omitempty"`

	// Provisioned is filled by the map phase (Phase 3): the VoiceML side of
	// the migration. fusion-runtime reads SIPDomains from it to translate
	// bridge targets; the report reads the rest. It lives inside the IR so
	// runtime.json is a single self-contained document.
	Provisioned Provisioned `json:"provisioned,omitempty"`
}

// Provisioned records the VoiceML resources the map phase created (or
// planned, in a dry run). Keys are FusionPBX UUIDs (or E.164 numbers for
// phone assignments); values are VoiceML sids or names.
type Provisioned struct {
	AccountSid      string            `json:"account_sid,omitempty"`
	RuntimeBaseURL  string            `json:"runtime_base_url,omitempty"` // public URL of fusion-runtime
	SIPDomains      map[string]string `json:"sip_domains,omitempty"`      // FusionPBX domain name → VoiceML SIP domain name
	Applications    map[string]string `json:"applications,omitempty"`     // domain uuid → Application sid
	CredentialLists map[string]string `json:"credential_lists,omitempty"` // domain uuid → CredentialList sid
	Extensions      map[string]string `json:"extensions,omitempty"`       // extension uuid → credential username
	Queues          map[string]string `json:"queues,omitempty"`           // queue uuid → Queue sid
	ACLs            map[string]string `json:"access_controls,omitempty"`  // access-control uuid → IpAccessControlList sid
	PhoneNumbers    map[string]string `json:"phone_numbers,omitempty"`    // E.164 → IncomingPhoneNumber sid
}

// Meta records provenance from the ingest snapshot.
type Meta struct {
	FusionVersion string `json:"fusion_version"`
	BaselineOK    bool   `json:"baseline_ok"` // within 4.4.0-baseline..master
	Source        string `json:"source"`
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
	Password         string `json:"password,omitempty"` // migrated into a VoiceML credential
	EffectiveCIDName string `json:"effective_caller_id_name,omitempty"`
	EffectiveCIDNum  string `json:"effective_caller_id_number,omitempty"`
	ForwardEnabled   bool   `json:"forward_enabled,omitempty"`
	ForwardDest      string `json:"forward_destination,omitempty"`
	Enabled          bool   `json:"enabled"`
	DirectoryVisible bool   `json:"directory_visible,omitempty"`
	HasVoicemail     bool   `json:"has_voicemail,omitempty"`
	VoicemailUUID    string `json:"voicemail_uuid,omitempty"`
}

// Dialplan is one v_dialplans row with its ordered details.
type Dialplan struct {
	UUID       string           `json:"uuid"`
	DomainUUID string           `json:"domain_uuid,omitempty"` // empty = global
	Name       string           `json:"name"`
	Context    string           `json:"context"` // public, default, outbound, …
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
	Enabled bool   `json:"enabled"`
}

// IVRMenu (v_ivr_menus) with its options (v_ivr_menu_options).
type IVRMenu struct {
	UUID         string          `json:"uuid"`
	DomainUUID   string          `json:"domain_uuid"`
	Name         string          `json:"name"`
	Extension    string          `json:"extension"`
	Greeting     string          `json:"greet_sound,omitempty"`
	InvalidSound string          `json:"invalid_sound,omitempty"`
	MaxRetries   string          `json:"max_retries,omitempty"`
	TimeoutMS    string          `json:"timeout_ms,omitempty"`
	DirectDial   string          `json:"direct_dial,omitempty"`
	Options      []IVRMenuOption `json:"options"`
}

// IVRMenuOption is one key mapping; Action is the FusionPBX action string
// (bridge, transfer, voicemail, menu-<uuid>, hangup, …) interpreted at
// runtime.
type IVRMenuOption struct {
	Digits      string `json:"digits"`
	Action      string `json:"action"`
	Param       string `json:"param"`
	Description string `json:"description,omitempty"`
}

// RingGroup (v_ring_groups + destinations + users).
type RingGroup struct {
	UUID           string   `json:"uuid"`
	DomainUUID     string   `json:"domain_uuid"`
	Name           string   `json:"name"`
	Extension      string   `json:"extension"`
	Strategy       string   `json:"strategy,omitempty"` // simultaneous, sequential…
	Destinations   []string `json:"destinations"`
	TimeoutSec     string   `json:"timeout_seconds,omitempty"`
	CallerIDName   string   `json:"caller_id_name,omitempty"`
	CallerIDNumber string   `json:"caller_id_number,omitempty"`
	FollowMeRules  string   `json:"follow_me_rules,omitempty"`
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
	UUID           string       `json:"uuid"`
	DomainUUID     string       `json:"domain_uuid"`
	Name           string       `json:"name"`
	Extension      string       `json:"extension,omitempty"`
	Strategy       string       `json:"strategy,omitempty"`
	MOHSound       string       `json:"moh_sound,omitempty"`
	MaxWaitSec     string       `json:"max_wait_seconds,omitempty"`
	RecordTemplate string       `json:"record_template,omitempty"`
	Agents         []QueueAgent `json:"agents,omitempty"`
	Tiers          []QueueTier  `json:"tiers,omitempty"`
}

// QueueAgent (v_call_center_agents) and QueueTier (v_call_center_tiers).
type QueueAgent struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"` // callback or extension
	Contact     string `json:"contact,omitempty"`
	Status      string `json:"status,omitempty"`
	MaxNoAnswer string `json:"max_no_answer,omitempty"`
}

type QueueTier struct {
	AgentUUID  string `json:"agent_uuid"`
	QueueUUID  string `json:"queue_uuid"`
	Level      string `json:"tier_level,omitempty"`
	Position   string `json:"tier_position,omitempty"`
	NoAnswerMs string `json:"tier_rule_no_answer,omitempty"`
}

// Conference center + rooms (v_conference_centers, v_conference_rooms).
type Conference struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid"`
	Name       string `json:"name"`
	Extension  string `json:"extension,omitempty"`
	Profile    string `json:"profile,omitempty"`
	Record     string `json:"record,omitempty"`
	MaxMembers string `json:"max_members,omitempty"`
	Enabled    bool   `json:"enabled"`
}

// Gateway (v_gateways) — a SIP trunk. On VoiceML this maps to BYOC (partial)
// or the platform carrier; kept verbatim for the report and runtime routing.
type Gateway struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid,omitempty"`
	Name       string `json:"gateway"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"password,omitempty"` // redact in reports
	Proxy      string `json:"proxy,omitempty"`
	Realm      string `json:"realm,omitempty"`
	Register   string `json:"register,omitempty"`
	Context    string `json:"context,omitempty"`
	Enabled    bool   `json:"enabled"`
}

// Voicemail box (v_voicemails). GAP feature on VoiceML: the runtime provides
// a record+store+email fallback; greetings migrate as media.
type Voicemail struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid"`
	Extension  string `json:"extension"`
	Password   string `json:"password,omitempty"`
	GreetingID string `json:"greeting_id,omitempty"`
	MailTo     string `json:"mail_to,omitempty"`
	AttachFile string `json:"attach_file,omitempty"`
	Enabled    bool   `json:"enabled"`
}

// Recording library entry (v_recordings); audio migrates in Phase 5.
type Recording struct {
	UUID        string `json:"uuid"`
	DomainUUID  string `json:"domain_uuid,omitempty"`
	Name        string `json:"name"`
	Filename    string `json:"filename"`
	MigratedURL string `json:"migrated_url,omitempty"`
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

// CallBlock (v_call_block). BlockType is call_block_app, whose baseline UI
// values are "reject", "busy" and "hold" (call_block_edit.php splits the
// posted "app:data" select value into call_block_app/call_block_data).
type CallBlock struct {
	UUID       string `json:"uuid"`
	DomainUUID string `json:"domain_uuid"`
	Name       string `json:"name"`
	Number     string `json:"number,omitempty"`
	BlockType  string `json:"block_type,omitempty"` // reject / busy / hold
	Action     string `json:"action,omitempty"`     // call_block_data (hold destination etc.)
	Enabled    bool   `json:"enabled"`
}

// MusicOnHold playlist (v_music_on_hold); files migrate as media.
type MusicOnHold struct {
	UUID        string `json:"uuid"`
	DomainUUID  string `json:"domain_uuid,omitempty"`
	Name        string `json:"name"`
	Path        string `json:"path,omitempty"`
	MigratedURL string `json:"migrated_url,omitempty"`
}

// PINNumber (v_pin_numbers).
type PINNumber struct {
	UUID        string `json:"uuid"`
	DomainUUID  string `json:"domain_uuid"`
	PIN         string `json:"pin_number"`
	AccountCode string `json:"account_code,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// AccessControl (v_access_controls + nodes) → VoiceML SIP IpAccessControlLists.
type AccessControl struct {
	UUID   string   `json:"uuid"`
	Name   string   `json:"name"`
	Type   string   `json:"control_type,omitempty"` // allow / deny
	Domain string   `json:"domain,omitempty"`
	Nodes  []string `json:"nodes"` // cidr entries
}

// UnmappedRow preserves any recognized-table row the model could not parse,
// and is surfaced verbatim in the migration report.
type UnmappedRow struct {
	Table  string            `json:"table"`
	UUID   string            `json:"uuid,omitempty"`
	Fields map[string]string `json:"fields"`
	Reason string            `json:"reason"`
}
