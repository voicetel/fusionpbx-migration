// Package report generates the migration report: per-feature status
// (migrated / approximated / not-migratable with reasons) plus manual
// follow-up lists.
//
// The report is built from the IR alone (model.Config, including the
// Provisioned section the map phase writes back), so it can be regenerated
// at any time without contacting the tenant. Statuses follow
// docs/mapping-matrix.md: FULL → migrated, RUNTIME/PARTIAL → approximated,
// GAP → not-migratable, MEDIA and site decisions → manual-follow-up.
package report

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

// Status is the per-feature migration outcome.
type Status string

const (
	StatusMigrated       Status = "migrated"
	StatusApproximated   Status = "approximated"   // RUNTIME/PARTIAL in the matrix
	StatusNotMigratable  Status = "not-migratable" // GAP in the matrix
	StatusManualFollowUp Status = "manual-follow-up"
)

// Entry is one report line.
type Entry struct {
	Feature  string `json:"feature"` // FusionPBX app/table, e.g. "ivr_menus"
	ObjectID string `json:"object_id,omitempty"`
	Status   Status `json:"status"`
	Detail   string `json:"detail"`
}

// Report is the whole migration report.
type Report struct {
	GeneratedAt time.Time      `json:"generated_at"`
	Meta        model.Meta     `json:"meta"`
	Summary     map[Status]int `json:"summary"`
	Entries     []Entry        `json:"entries"`
}

// Build compiles the report from the IR. now is injectable for tests.
func Build(cfg *model.Config, now time.Time) *Report {
	b := &builder{cfg: cfg, executed: cfg.Provisioned.AccountSid != ""}
	b.domains()
	b.extensions()
	b.dialplans()
	b.simpleFeatures()
	b.queues()
	b.accessControls()
	b.phoneNumbers()
	b.mediaFeatures()
	b.unmapped()
	return b.report(now)
}

// Text renders the report for humans: a summary header followed by entries
// grouped by status.
func (r *Report) Text() string {
	var out strings.Builder
	fmt.Fprintf(&out, "FusionPBX %s → VoiceML migration report (%s)\n",
		r.Meta.FusionVersion, r.GeneratedAt.Format(time.RFC3339))
	if !r.Meta.BaselineOK {
		out.WriteString("WARNING: source version is outside the supported range 4.4.0-baseline..master\n")
	}
	fmt.Fprintf(&out, "  migrated=%d approximated=%d not-migratable=%d manual-follow-up=%d\n",
		r.Summary[StatusMigrated], r.Summary[StatusApproximated],
		r.Summary[StatusNotMigratable], r.Summary[StatusManualFollowUp])

	order := []Status{StatusMigrated, StatusApproximated, StatusNotMigratable, StatusManualFollowUp}
	for _, st := range order {
		var lines []Entry
		for _, e := range r.Entries {
			if e.Status == st {
				lines = append(lines, e)
			}
		}
		if len(lines) == 0 {
			continue
		}
		fmt.Fprintf(&out, "\n%s:\n", strings.ToUpper(string(st)))
		for _, e := range lines {
			id := ""
			if e.ObjectID != "" {
				id = " [" + e.ObjectID + "]"
			}
			fmt.Fprintf(&out, "  - %s%s: %s\n", e.Feature, id, e.Detail)
		}
	}
	return out.String()
}

// ---------------------------------------------------------------------------

type builder struct {
	cfg      *model.Config
	executed bool // map ran with --execute (Provisioned carries sids)
	entries  []Entry
	summary  map[Status]int
}

func (b *builder) add(feature, objectID string, st Status, detail string) {
	b.entries = append(b.entries, Entry{Feature: feature, ObjectID: objectID, Status: st, Detail: detail})
	if b.summary == nil {
		b.summary = map[Status]int{}
	}
	b.summary[st]++
}

// planNote qualifies provisioning-dependent features: before an --execute
// run there are no sids, only the plan.
func (b *builder) planNote() string {
	if b.executed {
		return ""
	}
	return " (planned — run map --execute to provision)"
}

func (b *builder) domains() {
	if len(b.cfg.Domains) == 0 {
		return
	}
	names := make([]string, 0, len(b.cfg.Domains))
	for _, d := range b.cfg.Domains {
		name := d.Name
		if sip := b.cfg.Provisioned.SIPDomains[d.Name]; sip != "" {
			name += " → " + sip
		}
		names = append(names, name)
	}
	sort.Strings(names)
	b.add("domains", "", StatusMigrated,
		fmt.Sprintf("%d FusionPBX domain(s) → SIP domains: %s%s",
			len(names), strings.Join(names, ", "), b.planNote()))
}

func (b *builder) extensions() {
	if len(b.cfg.Extensions) == 0 {
		return
	}
	var withCred, noPassword, disabled int
	for _, e := range b.cfg.Extensions {
		switch {
		case !e.Enabled:
			disabled++
		case e.Password == "":
			noPassword++
		default:
			withCred++
		}
	}
	b.add("extensions", "", StatusMigrated,
		fmt.Sprintf("%d extension(s): %d migrate as SIP credentials%s, %d disabled (not migrated), %d without a password (no credential — see follow-up)",
			len(b.cfg.Extensions), withCred, b.planNote(), disabled, noPassword))
	b.add("extensions", "", StatusApproximated,
		"per-extension outbound caller ID is not a VoiceML credential property; fusion-runtime presents it via <Dial callerId> (owned ∪ verified numbers only)")
	for _, e := range b.cfg.Extensions {
		if e.Enabled && e.Password == "" {
			b.add("extensions", e.Extension, StatusManualFollowUp,
				"extension has no password in the source; set one to register a device against its VoiceML credential")
		}
	}
}

func (b *builder) dialplans() {
	if len(b.cfg.Dialplans) == 0 && len(b.cfg.TimeConds) == 0 {
		return
	}
	byContext := map[string]int{}
	for _, dp := range b.cfg.Dialplans {
		byContext[dp.Context]++
	}
	contexts := make([]string, 0, len(byContext))
	for c := range byContext {
		contexts = append(contexts, fmt.Sprintf("%s=%d", c, byContext[c]))
	}
	sort.Strings(contexts)
	b.add("dialplans", "", StatusApproximated,
		fmt.Sprintf("%d dialplan(s) interpreted per call by fusion-runtime (conditions/actions kept as data, nothing compiled away): %s",
			len(b.cfg.Dialplans), strings.Join(contexts, ", ")))
	if len(b.cfg.TimeConds) > 0 {
		b.add("time_conditions", "", StatusApproximated,
			fmt.Sprintf("%d time condition(s) evaluated server-side per call (FreeSWITCH time-match semantics)", len(b.cfg.TimeConds)))
	}
}

// simpleFeatures are the RUNTIME-mapped features with one report line each.
func (b *builder) simpleFeatures() {
	if n := len(b.cfg.IVRMenus); n > 0 {
		b.add("ivr_menus", "", StatusApproximated,
			fmt.Sprintf("%d IVR menu(s) rendered per call as <Gather>/<Play>/<Say>/<Dial>", n))
	}
	if n := len(b.cfg.RingGroups); n > 0 {
		b.add("ring_groups", "", StatusApproximated,
			fmt.Sprintf("%d ring group(s) rendered per call as <Dial> (delay/timeout/prompt order preserved)", n))
	}
	if n := len(b.cfg.CallFlows); n > 0 {
		b.add("call_flows", "", StatusApproximated,
			fmt.Sprintf("%d call flow(s) with runtime-tracked flow position and PIN toggle", n))
	}
	if n := len(b.cfg.FollowMes); n > 0 {
		b.add("follow_me", "", StatusApproximated,
			fmt.Sprintf("%d follow-me rule(s) rendered per call as sequential/simultaneous <Dial>", n))
	}
	if n := len(b.cfg.CallBlocks); n > 0 {
		b.add("call_block", "", StatusApproximated,
			fmt.Sprintf("%d call block rule(s) enforced at runtime via <Reject> (busy/declined)", n))
	}
	if n := len(b.cfg.Conferences); n > 0 {
		b.add("conferences", "", StatusApproximated,
			fmt.Sprintf("%d enabled conference room(s) via <Dial><Conference> (muted/beep/start-endConferenceOnEnter/Exit, maxParticipants; profile/controls subset)", n))
	}
	if n := len(b.cfg.MusicOnHold); n > 0 {
		b.add("music_on_hold", "", StatusApproximated,
			fmt.Sprintf("%d MOH playlist(s) served through runtime waitUrl/<Play>; audio files need media migration", n))
	}
	if n := len(b.cfg.PINNumbers); n > 0 {
		b.add("pin_numbers", "", StatusApproximated,
			fmt.Sprintf("%d PIN number(s) validated by runtime <Gather> digit matching", n))
	}
	if n := len(b.cfg.Voicemails); n > 0 {
		b.add("voicemail", "", StatusNotMigratable,
			fmt.Sprintf("%d voicemail box(es): VoiceML has no native voicemail; runtime <Record> + app-hosted message store + email delivery is the fallback. Greetings and message history are media follow-ups. Top candidate for a VoiceML feature request", n))
	}
	if n := len(b.cfg.Gateways); n > 0 {
		b.add("gateways", "", StatusManualFollowUp,
			fmt.Sprintf("%d SIP gateway(s): site decision required — route through VoiceML's carrier (default) or model as v1 ByocTrunks + ConnectionPolicies (enforcement incomplete upstream, callBroadcast #337/#363)", n))
	}
}

func (b *builder) queues() {
	if len(b.cfg.Queues) == 0 {
		return
	}
	migrated := 0
	for _, q := range b.cfg.Queues {
		sid := b.cfg.Provisioned.Queues[q.UUID]
		if sid == "" && b.executed {
			continue // creation failed; the map output is the authority
		}
		migrated++
		name := q.Name
		if q.Extension != "" {
			name = q.Extension + "-" + q.Name
		}
		detail := "VoiceML Queue"
		if sid != "" {
			detail += " " + sid
		}
		if q.Strategy != "" {
			detail += fmt.Sprintf(" (ACD strategy %q approximated at runtime — VoiceML has no native strategies)", q.Strategy)
		}
		b.add("queues", name, StatusMigrated, detail+b.planNote())
	}
	if migrated < len(b.cfg.Queues) {
		b.add("queues", "", StatusManualFollowUp,
			fmt.Sprintf("%d of %d queue(s) have no VoiceML sid after --execute; check the map run output and state ledger",
				len(b.cfg.Queues)-migrated, len(b.cfg.Queues)))
	}
}

func (b *builder) accessControls() {
	if len(b.cfg.ACLs) == 0 {
		return
	}
	for _, acl := range b.cfg.ACLs {
		allow, deny := 0, 0
		for _, n := range acl.Nodes {
			if strings.HasPrefix(n, "deny ") || n == "deny" {
				deny++
			} else {
				allow++
			}
		}
		sid := b.cfg.Provisioned.ACLs[acl.UUID]
		detail := fmt.Sprintf("%d allow node(s) → IpAddresses", allow)
		if sid != "" {
			detail += " on " + sid
		}
		b.add("access_controls", acl.Name, StatusMigrated, detail+b.planNote())
		if deny > 0 {
			b.add("access_controls", acl.Name, StatusManualFollowUp,
				fmt.Sprintf("%d deny node(s) skipped: VoiceML IP ACLs are allow-lists with no deny entries; a default-deny posture is the platform's own edge behavior", deny))
		}
	}
}

func (b *builder) phoneNumbers() {
	nums := make([]string, 0, len(b.cfg.Provisioned.PhoneNumbers))
	for n := range b.cfg.Provisioned.PhoneNumbers {
		nums = append(nums, n)
	}
	if len(nums) == 0 {
		return
	}
	sort.Strings(nums)
	for _, n := range nums {
		b.add("phone_numbers", n, StatusMigrated,
			"voice routing → fusion-runtime, IncomingPhoneNumber "+b.cfg.Provisioned.PhoneNumbers[n])
	}
}

func (b *builder) mediaFeatures() {
	if n := len(b.cfg.Recordings); n > 0 {
		b.add("recordings", "", StatusManualFollowUp,
			fmt.Sprintf("%d recording(s) in the library: audio files must be copied to the tenant's S3/media store and referenced by runtime URLs (MEDIA migration is a separate file-level step)", n))
	}
}

// gapDescriptions give known unmodeled tables a matrix-accurate reason
// instead of the generic "not modeled" line.
var gapDescriptions = map[string]string{
	"v_users":                "portal user accounts: VoiceML has no per-extension user model",
	"v_user_settings":        "portal user accounts: VoiceML has no per-extension user model",
	"v_user_groups":          "user groups: no VoiceML counterpart",
	"v_user_group_settings":  "user groups: no VoiceML counterpart",
	"v_devices":              "device inventory/provisioning: re-provision via VoiceML activation codes + own apps; third-party hardware brands unsupported",
	"v_device_lines":         "device provisioning: re-provision via VoiceML activation codes",
	"v_device_keys":          "device key layout: no VoiceML counterpart",
	"v_device_settings":      "device settings: no VoiceML counterpart",
	"v_device_vendors":       "vendor provisioning templates: no VoiceML counterpart",
	"v_fax":                  "fax: no VoiceML counterpart (Twilio Fax is deprecated platform-side too)",
	"v_fax_files":            "fax: no VoiceML counterpart",
	"v_fax_users":            "fax: no VoiceML counterpart",
	"v_fax_logs":             "fax: no VoiceML counterpart",
	"v_meetings":             "video meetings (5.x): no VoiceML counterpart",
	"v_presentity":           "presence/BLF: no VoiceML counterpart",
	"v_watchers":             "presence/BLF: no VoiceML counterpart",
	"v_contacts":             "server-side contacts: apps keep device contacts; optional import only",
	"v_contact_users":        "server-side contacts: apps keep device contacts; optional import only",
	"v_contact_groups":       "server-side contacts: apps keep device contacts; optional import only",
	"v_email_logs":           "email logs/queue: no VoiceML counterpart",
	"v_emails":               "email logs/queue: no VoiceML counterpart",
	"v_emergency_logs":       "emergency/911 logs (5.6+): no VoiceML counterpart",
	"v_number_translations":  "number translation: folded into runtime outbound normalization where present",
	"v_sip_profiles":         "SIP profile tuning is platform-managed on VoiceML (OpenSIPS + FreeSWITCH); customer-tunable subset lives on the SIP Domain",
	"v_sip_profile_settings": "SIP profile tuning is platform-managed on VoiceML",
	"v_sip_profile_domains":  "SIP profile tuning is platform-managed on VoiceML",
	"v_xml_cdr":              "CDR history: optional archive import; VoiceML keeps its own Calls/Usage/Alerts",
	"v_xml_cdr_json":         "CDR history (5.6): optional archive import",
	"v_notifications":        "legacy notifications: VoiceML /v1/Alerts covers new notifications only",
	"v_call_broadcasts":      "call broadcast campaigns: drive via POST /Calls + <Play>/<Say> from the migration tooling",
	"v_phrases":              "phrases: runtime <Say>/<Play> equivalents (approximated)",
	"v_phrase_details":       "phrases: runtime <Say>/<Play> equivalents (approximated)",
	"v_registrations":        "live registration state, not configuration; devices re-REGISTER against their VoiceML credentials",
	"v_voicemail_greetings":  "voicemail greetings: media follow-up under the voicemail fallback",
	"v_voicemail_messages":   "voicemail message history: media follow-up under the voicemail fallback",
	"v_voicemail_options":    "voicemail options: no native voicemail on VoiceML (see the voicemail entry)",
	"v_fifo":                 "legacy FIFO queues: covered by the call-center queue mapping",
	"v_fifo_nodes":           "legacy FIFO queues: covered by the call-center queue mapping",
}

func (b *builder) unmapped() {
	// Row-level failures first (parsed tables, individual bad rows), then
	// whole unmodeled tables.
	var rows, tables []model.UnmappedRow
	for _, u := range b.cfg.Unmapped {
		if u.Fields == nil {
			tables = append(tables, u)
		} else {
			rows = append(rows, u)
		}
	}
	for _, u := range rows {
		b.add(u.Table, u.UUID, StatusManualFollowUp,
			fmt.Sprintf("row not parsed: %s (preserved verbatim in the IR)", u.Reason))
	}
	for _, u := range tables {
		table := u.Table
		status := StatusNotMigratable
		reason := u.Reason
		if desc, ok := gapDescriptions[table]; ok {
			reason = desc + " — " + reason
			// Approximated/partial tables are follow-ups, not dead ends.
			if strings.Contains(desc, "approximated") || strings.Contains(desc, "optional") ||
				strings.Contains(desc, "drive via") || strings.Contains(desc, "folded into") ||
				strings.Contains(desc, "media follow-up") || strings.Contains(desc, "re-REGISTER") {
				status = StatusManualFollowUp
			}
		}
		b.add(table, "", status, reason)
	}
}

func (b *builder) report(now time.Time) *Report {
	if b.summary == nil {
		b.summary = map[Status]int{}
	}
	return &Report{
		GeneratedAt: now,
		Meta:        b.cfg.Meta,
		Summary:     b.summary,
		Entries:     b.entries,
	}
}
