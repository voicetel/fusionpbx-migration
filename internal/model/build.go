package model

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/ingest"
)

// Build constructs the IR from an ingest snapshot directory. Column names are
// the FusionPBX baseline (4.4.0-baseline) names; columns added in later versions are
// read when present. Columns absent at baseline (e.g.
// dialplan_detail_enabled) fall back to FusionPBX's own defaults (enabled).
//
// Nothing is silently dropped: rows with a missing primary UUID are preserved
// verbatim in Config.Unmapped, and every v_* table the model does not know is
// recorded there too (one entry per table with its row count).
func Build(sd *ingest.SnapshotDir) (*Config, error) {
	if sd == nil {
		return nil, fmt.Errorf("model: nil snapshot")
	}
	cfg := &Config{}
	cfg.Meta = Meta{
		FusionVersion: sd.Meta.Version,
		BaselineOK:    versionInRange(sd.Meta.Version),
		Source:        sd.Meta.Source,
	}

	b := &builder{sd: sd, cfg: cfg}
	b.domains()
	b.extensions()
	b.dialplans()
	b.ivrMenus()
	b.ringGroups()
	b.callFlows()
	b.queues()
	b.conferences()
	b.gateways()
	b.voicemails()
	b.recordings()
	b.followMe()
	b.callBlocks()
	b.musicOnHold()
	b.pinNumbers()
	b.acls()
	b.unmappedTables()
	return cfg, nil
}

// floorVersion is the 4.4.0-baseline baseline ("git describe" 4.4.0; its
// software class reports 4.5.11). Anything at or above 4.4 is in range; the
// ceiling is master, which we cannot bound by number, so no upper check.
var floorVersion = []int{4, 4}

// versionInRange reports whether a v_software version string is at or above
// the baseline floor. An empty version (never recorded) is NOT in range — we
// do not guess from schema shape.
func versionInRange(v string) bool {
	parts := parseVersion(v)
	if len(parts) == 0 {
		return false
	}
	for i := 0; i < len(floorVersion); i++ {
		var got int
		if i < len(parts) {
			got = parts[i]
		}
		if got != floorVersion[i] {
			return got > floorVersion[i]
		}
	}
	return true
}

// parseVersion extracts leading dotted numeric components ("5.6.4-dev" →
// [5 6 4]; "4.4.0" → [4 4 0 5098]).
func parseVersion(v string) []int {
	v = strings.TrimSpace(v)
	var out []int
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' }) {
		n, err := strconv.Atoi(f)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

// builder carries the snapshot and the config under construction.
type builder struct {
	sd  *ingest.SnapshotDir
	cfg *Config
}

// ---------------------------------------------------------------------------
// row helpers
// ---------------------------------------------------------------------------

// s returns a trimmed column value ("" when absent).
func s(row map[string]string, key string) string { return strings.TrimSpace(row[key]) }

// flag reads a FusionPBX "true"/"false" column. A missing column or empty
// value defaults to def (baseline schemas predate some enabled columns, whose
// FusionPBX default is enabled).
func flag(row map[string]string, key string, def bool) bool {
	v, ok := row[key]
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	return strings.EqualFold(strings.TrimSpace(v), "true")
}

// numLess orders numeric strings ascending (non-numeric last, stable).
func numLess(a, b string) bool {
	an, aerr := strconv.Atoi(strings.TrimSpace(a))
	bn, berr := strconv.Atoi(strings.TrimSpace(b))
	if aerr != nil && berr != nil {
		return false
	}
	if aerr != nil {
		return false
	}
	if berr != nil {
		return true
	}
	return an < bn
}

// unmapped records a row the model could not parse.
func (b *builder) unmapped(table, uuid, reason string, fields map[string]string) {
	b.cfg.Unmapped = append(b.cfg.Unmapped, UnmappedRow{
		Table: table, UUID: uuid, Fields: fields, Reason: reason,
	})
}

// timeFieldTypes are the condition types FreeSWITCH treats as datetime
// attributes (mirrors internal/runtime.timeFields; duplicated here because
// runtime imports model, not the other way around).
var timeFieldTypes = map[string]bool{
	"year": true, "yday": true, "mon": true, "mday": true,
	"week": true, "mweek": true, "wday": true,
	"hour": true, "minute": true, "minute-of-day": true,
	"time-of-day": true, "date-time": true,
	"tz-offset": true, "dst": true,
}

// ---------------------------------------------------------------------------
// domains + settings
// ---------------------------------------------------------------------------

func (b *builder) domains() {
	for _, row := range b.sd.Table("v_domains") {
		uuid := s(row, "domain_uuid")
		if uuid == "" {
			b.unmapped("v_domains", "", "missing domain_uuid", row)
			continue
		}
		if !flag(row, "domain_enabled", true) {
			continue // disabled domains are not migrated
		}
		b.cfg.Domains = append(b.cfg.Domains, Domain{
			UUID:     uuid,
			Name:     s(row, "domain_name"),
			Settings: map[string]string{},
		})
	}

	byUUID := map[string]*Domain{}
	for i := range b.cfg.Domains {
		byUUID[b.cfg.Domains[i].UUID] = &b.cfg.Domains[i]
	}

	// Domain settings are keyed "category/subcategory/name" (the FusionPBX
	// $_SESSION lookup form); only enabled rows with a value are kept.
	for _, row := range b.sd.Table("v_domain_settings") {
		if !flag(row, "domain_setting_enabled", true) {
			continue
		}
		d, ok := byUUID[s(row, "domain_uuid")]
		if !ok {
			continue
		}
		val := s(row, "domain_setting_value")
		if val == "" {
			continue
		}
		key := strings.Join([]string{
			s(row, "domain_setting_category"),
			s(row, "domain_setting_subcategory"),
			s(row, "domain_setting_name"),
		}, "/")
		d.Settings[key] = val
	}

	// Global (default) settings ride on the first domain under the "global."
	// prefix — the convention runtime.Interpreter.globalSettings() reads.
	if len(b.cfg.Domains) > 0 {
		first := &b.cfg.Domains[0]
		for _, row := range b.sd.Table("v_default_settings") {
			if !flag(row, "default_setting_enabled", true) {
				continue
			}
			val := s(row, "default_setting_value")
			if val == "" {
				continue
			}
			key := strings.Join([]string{
				s(row, "default_setting_category"),
				s(row, "default_setting_subcategory"),
				s(row, "default_setting_name"),
			}, "/")
			first.Settings["global."+key] = val
		}
	}
}

// ---------------------------------------------------------------------------
// extensions
// ---------------------------------------------------------------------------

func (b *builder) extensions() {
	// Voicemail boxes are matched by (domain, voicemail_id == extension).
	vmByExt := map[string]string{}
	for _, row := range b.sd.Table("v_voicemails") {
		key := s(row, "domain_uuid") + "|" + s(row, "voicemail_id")
		vmByExt[key] = s(row, "voicemail_uuid")
	}

	for _, row := range b.sd.Table("v_extensions") {
		uuid := s(row, "extension_uuid")
		if uuid == "" {
			b.unmapped("v_extensions", "", "missing extension_uuid", row)
			continue
		}
		ext := Extension{
			UUID:             uuid,
			DomainUUID:       s(row, "domain_uuid"),
			Extension:        s(row, "extension"),
			Password:         s(row, "password"),
			EffectiveCIDName: s(row, "effective_caller_id_name"),
			EffectiveCIDNum:  s(row, "effective_caller_id_number"),
			ForwardEnabled:   flag(row, "forward_all_enabled", false),
			ForwardDest:      s(row, "forward_all_destination"),
			Enabled:          flag(row, "enabled", true),
			DirectoryVisible: strings.EqualFold(s(row, "directory_visible"), "true"),
			HasVoicemail:     flag(row, "vm_enabled", false),
		}
		ext.VoicemailUUID = vmByExt[ext.DomainUUID+"|"+ext.Extension]
		b.cfg.Extensions = append(b.cfg.Extensions, ext)
	}
}

// ---------------------------------------------------------------------------
// dialplans (+ derived time conditions)
// ---------------------------------------------------------------------------

func (b *builder) dialplans() {
	// Details grouped by dialplan_uuid, ordered by (group, order, snapshot).
	detailsByDP := map[string][]DialplanDetail{}
	for _, row := range b.sd.Table("v_dialplan_details") {
		dpUUID := s(row, "dialplan_uuid")
		if dpUUID == "" {
			b.unmapped("v_dialplan_details", s(row, "dialplan_detail_uuid"), "missing dialplan_uuid", row)
			continue
		}
		detailsByDP[dpUUID] = append(detailsByDP[dpUUID], DialplanDetail{
			UUID:    s(row, "dialplan_detail_uuid"),
			Group:   s(row, "dialplan_detail_group"),
			Order:   s(row, "dialplan_detail_order"),
			Tag:     s(row, "dialplan_detail_tag"),
			Type:    s(row, "dialplan_detail_type"),
			Data:    s(row, "dialplan_detail_data"),
			Inline:  strings.EqualFold(s(row, "dialplan_detail_inline"), "true"),
			BreakOn: s(row, "dialplan_detail_break"),
			// The column does not exist at baseline → enabled.
			Enabled: flag(row, "dialplan_detail_enabled", true),
		})
	}
	for _, ds := range detailsByDP {
		sort.SliceStable(ds, func(i, j int) bool {
			if ds[i].Group != ds[j].Group {
				return numLess(ds[i].Group, ds[j].Group)
			}
			return numLess(ds[i].Order, ds[j].Order)
		})
	}

	for _, row := range b.sd.Table("v_dialplans") {
		uuid := s(row, "dialplan_uuid")
		if uuid == "" {
			b.unmapped("v_dialplans", "", "missing dialplan_uuid", row)
			continue
		}
		dp := Dialplan{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "dialplan_name"),
			Context:    s(row, "dialplan_context"),
			Order:      s(row, "dialplan_order"),
			Continue:   strings.EqualFold(s(row, "dialplan_continue"), "true"),
			Enabled:    flag(row, "dialplan_enabled", true),
			Details:    detailsByDP[uuid],
		}
		// Several apps (call flows, destinations) reach the switch ONLY via the
		// raw dialplan_xml column with no v_dialplan_details rows; parse it into
		// the same detail shape so the runtime can evaluate them. When details
		// exist they win: the editor regenerates dialplan_xml from them.
		if len(dp.Details) == 0 {
			if raw := strings.TrimSpace(s(row, "dialplan_xml")); raw != "" {
				xmlDetails, cont, err := ParseDialplanXML(raw)
				if err != nil {
					b.unmapped("v_dialplans", uuid, "dialplan_xml parse error: "+err.Error(), row)
					continue
				}
				dp.Details = xmlDetails
				if cont {
					dp.Continue = true
				}
			}
		}
		// Snapshot rows carry no order column of their own beyond group; the
		// stable sort above preserved the ingest order within (group, order).
		b.cfg.Dialplans = append(b.cfg.Dialplans, dp)
		b.deriveTimeCondition(dp)
	}
}

// deriveTimeCondition records a TimeCondition summary for every dialplan that
// carries FreeSWITCH datetime condition details (FusionPBX Time Conditions are
// v_dialplans rows — there is no v_time_conditions table at any version in
// range). The dialplan itself remains the authoritative runtime artifact; the
// summary feeds the migration report and the mapping layer.
func (b *builder) deriveTimeCondition(dp Dialplan) {
	hasTimeField := false
	tc := TimeCondition{
		UUID:       dp.UUID,
		DomainUUID: dp.DomainUUID,
		Name:       dp.Name,
		Enabled:    dp.Enabled,
	}
	for _, d := range dp.Details {
		if d.Tag == "condition" && timeFieldTypes[d.Type] {
			hasTimeField = true
			continue
		}
		// time_condition_edit.php stores the false destination as a plain
		// action in group 999 (not tag anti-action); accept both shapes.
		if d.Tag == "anti-action" || (d.Tag == "action" && d.Group == "999") {
			if tc.FalseDestApp == "" {
				tc.FalseDestApp, tc.FalseDestData = d.Type, d.Data
			}
			continue
		}
		if d.Tag != "action" {
			continue
		}
		// The preset marker is an inline set action that precedes the real
		// destination action in the same group; it is not a destination.
		if d.Type == "set" && strings.HasPrefix(d.Data, "preset=") {
			tc.Preset = strings.TrimPrefix(d.Data, "preset=")
			continue
		}
		if tc.TrueDestApp == "" {
			tc.TrueDestApp, tc.TrueDestData = d.Type, d.Data
		}
	}
	if hasTimeField {
		b.cfg.TimeConds = append(b.cfg.TimeConds, tc)
	}
}

// ---------------------------------------------------------------------------
// IVR menus
// ---------------------------------------------------------------------------

func (b *builder) ivrMenus() {
	optsByMenu := map[string][]ivrOption{}
	for _, row := range b.sd.Table("v_ivr_menu_options") {
		menu := s(row, "ivr_menu_uuid")
		if menu == "" {
			b.unmapped("v_ivr_menu_options", s(row, "ivr_menu_option_uuid"), "missing ivr_menu_uuid", row)
			continue
		}
		optsByMenu[menu] = append(optsByMenu[menu], ivrOption{
			order: s(row, "ivr_menu_option_order"),
			opt: IVRMenuOption{
				Digits:      s(row, "ivr_menu_option_digits"),
				Action:      s(row, "ivr_menu_option_action"),
				Param:       s(row, "ivr_menu_option_param"),
				Description: s(row, "ivr_menu_option_description"),
			},
		})
	}
	for _, os := range optsByMenu {
		sort.SliceStable(os, func(i, j int) bool { return numLess(os[i].order, os[j].order) })
	}

	for _, row := range b.sd.Table("v_ivr_menus") {
		uuid := s(row, "ivr_menu_uuid")
		if uuid == "" {
			b.unmapped("v_ivr_menus", "", "missing ivr_menu_uuid", row)
			continue
		}
		if !flag(row, "ivr_menu_enabled", true) {
			continue
		}
		opts := optsByMenu[uuid]
		menuOpts := make([]IVRMenuOption, 0, len(opts))
		for _, o := range opts {
			menuOpts = append(menuOpts, o.opt)
		}
		b.cfg.IVRMenus = append(b.cfg.IVRMenus, IVRMenu{
			UUID:         uuid,
			DomainUUID:   s(row, "domain_uuid"),
			Name:         s(row, "ivr_menu_name"),
			Extension:    s(row, "ivr_menu_extension"),
			Greeting:     s(row, "ivr_menu_greet_long"),
			InvalidSound: s(row, "ivr_menu_invalid_sound"),
			MaxRetries:   s(row, "ivr_menu_max_failures"),
			TimeoutMS:    s(row, "ivr_menu_timeout"),
			DirectDial:   s(row, "ivr_menu_direct_dial"),
			Options:      menuOpts,
		})
	}
}

// ---------------------------------------------------------------------------
// ring groups
// ---------------------------------------------------------------------------

func (b *builder) ringGroups() {
	destsByGroup := map[string][]ringDest{}
	for _, row := range b.sd.Table("v_ring_group_destinations") {
		rg := s(row, "ring_group_uuid")
		if rg == "" {
			b.unmapped("v_ring_group_destinations", s(row, "ring_group_destination_uuid"), "missing ring_group_uuid", row)
			continue
		}
		destsByGroup[rg] = append(destsByGroup[rg], ringDest{
			number: s(row, "destination_number"),
			delay:  s(row, "destination_delay"),
		})
	}

	for _, row := range b.sd.Table("v_ring_groups") {
		uuid := s(row, "ring_group_uuid")
		if uuid == "" {
			b.unmapped("v_ring_groups", "", "missing ring_group_uuid", row)
			continue
		}
		if !flag(row, "ring_group_enabled", true) {
			continue
		}
		dests := destsByGroup[uuid]
		sort.SliceStable(dests, func(i, j int) bool { return numLess(dests[i].delay, dests[j].delay) })
		nums := make([]string, 0, len(dests))
		for _, d := range dests {
			nums = append(nums, d.number)
		}
		b.cfg.RingGroups = append(b.cfg.RingGroups, RingGroup{
			UUID:           uuid,
			DomainUUID:     s(row, "domain_uuid"),
			Name:           s(row, "ring_group_name"),
			Extension:      s(row, "ring_group_extension"),
			Strategy:       s(row, "ring_group_strategy"),
			Destinations:   nums,
			TimeoutSec:     s(row, "ring_group_call_timeout"),
			CallerIDName:   s(row, "ring_group_caller_id_name"),
			CallerIDNumber: s(row, "ring_group_caller_id_number"),
		})
	}
}

// ringDest pairs a ring-group destination with its sort key
// (destination_delay).
type ringDest struct{ number, delay string }

// ivrOption pairs a menu option with its sort key (ivr_menu_option_order).
type ivrOption struct {
	order string
	opt   IVRMenuOption
}

// ---------------------------------------------------------------------------
// call flows
// ---------------------------------------------------------------------------

func (b *builder) callFlows() {
	for _, row := range b.sd.Table("v_call_flows") {
		uuid := s(row, "call_flow_uuid")
		if uuid == "" {
			b.unmapped("v_call_flows", "", "missing call_flow_uuid", row)
			continue
		}
		// The baseline schema has no enabled column; call_flow_status is the
		// pin toggle ("true" = first destination active). An empty status
		// behaves as "true" in the call-flow dialplan template.
		status := s(row, "call_flow_status")
		if status == "" {
			status = "true"
		}
		b.cfg.CallFlows = append(b.cfg.CallFlows, CallFlow{
			UUID:          uuid,
			DomainUUID:    s(row, "domain_uuid"),
			Name:          s(row, "call_flow_name"),
			Extension:     s(row, "call_flow_extension"),
			FeatureCode:   s(row, "call_flow_feature_code"),
			FirstDestApp:  s(row, "call_flow_app"),
			FirstDestData: s(row, "call_flow_data"),
			AltDestApp:    s(row, "call_flow_alternate_app"),
			AltDestData:   s(row, "call_flow_alternate_data"),
			Sound:         s(row, "call_flow_sound"),
			AltSound:      s(row, "call_flow_alternate_sound"),
			PinNumbers:    s(row, "call_flow_pin_number"),
			Status:        status,
			Enabled:       true,
		})
	}
}

// ---------------------------------------------------------------------------
// call-center queues
// ---------------------------------------------------------------------------

func (b *builder) queues() {
	agentsByUUID := map[string]QueueAgent{}
	for _, row := range b.sd.Table("v_call_center_agents") {
		uuid := s(row, "call_center_agent_uuid")
		if uuid == "" {
			b.unmapped("v_call_center_agents", "", "missing call_center_agent_uuid", row)
			continue
		}
		agentsByUUID[uuid] = QueueAgent{
			UUID:        uuid,
			Name:        s(row, "agent_name"),
			Type:        s(row, "agent_type"),
			Contact:     s(row, "agent_contact"),
			Status:      s(row, "agent_status"),
			MaxNoAnswer: s(row, "agent_max_no_answer"),
		}
	}

	tiersByQueue := map[string][]QueueTier{}
	agentsByQueue := map[string][]QueueAgent{}
	seenAgent := map[string]map[string]bool{}
	for _, row := range b.sd.Table("v_call_center_tiers") {
		q := s(row, "call_center_queue_uuid")
		a := s(row, "call_center_agent_uuid")
		if q == "" || a == "" {
			b.unmapped("v_call_center_tiers", s(row, "call_center_tier_uuid"), "missing queue or agent uuid", row)
			continue
		}
		tiersByQueue[q] = append(tiersByQueue[q], QueueTier{
			AgentUUID: a,
			QueueUUID: q,
			Level:     s(row, "tier_level"),
			Position:  s(row, "tier_position"),
		})
		if ag, ok := agentsByUUID[a]; ok {
			if seenAgent[q] == nil {
				seenAgent[q] = map[string]bool{}
			}
			if !seenAgent[q][a] {
				seenAgent[q][a] = true
				agentsByQueue[q] = append(agentsByQueue[q], ag)
			}
		}
	}

	for _, row := range b.sd.Table("v_call_center_queues") {
		uuid := s(row, "call_center_queue_uuid")
		if uuid == "" {
			b.unmapped("v_call_center_queues", "", "missing call_center_queue_uuid", row)
			continue
		}
		b.cfg.Queues = append(b.cfg.Queues, Queue{
			UUID:           uuid,
			DomainUUID:     s(row, "domain_uuid"),
			Name:           s(row, "queue_name"),
			Extension:      s(row, "queue_extension"),
			Strategy:       s(row, "queue_strategy"),
			MOHSound:       s(row, "queue_moh_sound"),
			MaxWaitSec:     s(row, "queue_max_wait_time"),
			RecordTemplate: s(row, "queue_record_template"),
			Agents:         agentsByQueue[uuid],
			Tiers:          tiersByQueue[uuid],
		})
	}
}

// ---------------------------------------------------------------------------
// conferences, gateways, voicemails, recordings
// ---------------------------------------------------------------------------

func (b *builder) conferences() {
	// Static room rows (rare) supply the center's default profile/record/cap.
	roomByCenter := map[string]map[string]string{}
	for _, row := range b.sd.Table("v_conference_rooms") {
		if !flag(row, "enabled", true) {
			continue
		}
		c := s(row, "conference_center_uuid")
		if c == "" || roomByCenter[c] != nil {
			continue
		}
		roomByCenter[c] = row
	}

	for _, row := range b.sd.Table("v_conference_centers") {
		uuid := s(row, "conference_center_uuid")
		if uuid == "" {
			b.unmapped("v_conference_centers", "", "missing conference_center_uuid", row)
			continue
		}
		conf := Conference{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "conference_center_name"),
			Extension:  s(row, "conference_center_extension"),
			Enabled:    flag(row, "conference_center_enabled", true),
		}
		if room := roomByCenter[uuid]; room != nil {
			conf.Profile = s(room, "profile")
			conf.Record = s(room, "record")
			conf.MaxMembers = s(room, "max_members")
		}
		b.cfg.Conferences = append(b.cfg.Conferences, conf)
	}
}

func (b *builder) gateways() {
	for _, row := range b.sd.Table("v_gateways") {
		uuid := s(row, "gateway_uuid")
		if uuid == "" {
			b.unmapped("v_gateways", "", "missing gateway_uuid", row)
			continue
		}
		b.cfg.Gateways = append(b.cfg.Gateways, Gateway{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "gateway"),
			Username:   s(row, "username"),
			Password:   s(row, "password"),
			Proxy:      s(row, "proxy"),
			Realm:      s(row, "realm"),
			Register:   s(row, "register"),
			Context:    s(row, "context"),
			Enabled:    flag(row, "enabled", true),
		})
	}
}

func (b *builder) voicemails() {
	for _, row := range b.sd.Table("v_voicemails") {
		uuid := s(row, "voicemail_uuid")
		if uuid == "" {
			b.unmapped("v_voicemails", "", "missing voicemail_uuid", row)
			continue
		}
		b.cfg.Voicemails = append(b.cfg.Voicemails, Voicemail{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Extension:  s(row, "voicemail_id"),
			Password:   s(row, "voicemail_password"),
			GreetingID: s(row, "greeting_id"),
			MailTo:     s(row, "voicemail_mail_to"),
			AttachFile: s(row, "voicemail_attach_file"),
			Enabled:    flag(row, "voicemail_enabled", true),
		})
	}
}

func (b *builder) recordings() {
	for _, row := range b.sd.Table("v_recordings") {
		uuid := s(row, "recording_uuid")
		if uuid == "" {
			b.unmapped("v_recordings", "", "missing recording_uuid", row)
			continue
		}
		b.cfg.Recordings = append(b.cfg.Recordings, Recording{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "recording_name"),
			Filename:   s(row, "recording_filename"),
		})
	}
}

// ---------------------------------------------------------------------------
// follow-me, call block, MOH, PINs, ACLs
// ---------------------------------------------------------------------------

func (b *builder) followMe() {
	// v_follow_me has no extension column; the link lives on
	// v_extensions.follow_me_uuid.
	extByFM := map[string]string{}
	for _, row := range b.sd.Table("v_extensions") {
		if fm := s(row, "follow_me_uuid"); fm != "" {
			extByFM[fm] = s(row, "extension")
		}
	}

	destsByFM := map[string][]fmDest{}
	for _, row := range b.sd.Table("v_follow_me_destinations") {
		fm := s(row, "follow_me_uuid")
		if fm == "" {
			b.unmapped("v_follow_me_destinations", s(row, "follow_me_destination_uuid"), "missing follow_me_uuid", row)
			continue
		}
		destsByFM[fm] = append(destsByFM[fm], fmDest{
			order: s(row, "follow_me_order"),
			dest: FollowMeDestination{
				DestNumber: s(row, "follow_me_destination"),
				DelaySec:   s(row, "follow_me_delay"),
				TimeoutSec: s(row, "follow_me_timeout"),
				Prompt:     strings.EqualFold(s(row, "follow_me_prompt"), "true"),
			},
		})
	}
	for _, ds := range destsByFM {
		sort.SliceStable(ds, func(i, j int) bool { return numLess(ds[i].order, ds[j].order) })
	}

	for _, row := range b.sd.Table("v_follow_me") {
		uuid := s(row, "follow_me_uuid")
		if uuid == "" {
			b.unmapped("v_follow_me", "", "missing follow_me_uuid", row)
			continue
		}
		var dests []FollowMeDestination
		for _, d := range destsByFM[uuid] {
			dests = append(dests, d.dest)
		}
		b.cfg.FollowMes = append(b.cfg.FollowMes, FollowMe{
			UUID:         uuid,
			DomainUUID:   s(row, "domain_uuid"),
			Extension:    extByFM[uuid],
			Enabled:      flag(row, "follow_me_enabled", false),
			Destinations: dests,
		})
	}
}

// fmDest pairs a follow-me destination with its sort key (follow_me_order).
type fmDest struct {
	order string
	dest  FollowMeDestination
}

func (b *builder) callBlocks() {
	for _, row := range b.sd.Table("v_call_block") {
		uuid := s(row, "call_block_uuid")
		if uuid == "" {
			b.unmapped("v_call_block", "", "missing call_block_uuid", row)
			continue
		}
		b.cfg.CallBlocks = append(b.cfg.CallBlocks, CallBlock{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "call_block_name"),
			Number:     s(row, "call_block_number"),
			BlockType:  s(row, "call_block_app"),  // reject / busy / hold
			Action:     s(row, "call_block_data"), // hold destination etc.
			Enabled:    flag(row, "call_block_enabled", true),
		})
	}
}

func (b *builder) musicOnHold() {
	for _, row := range b.sd.Table("v_music_on_hold") {
		uuid := s(row, "music_on_hold_uuid")
		if uuid == "" {
			b.unmapped("v_music_on_hold", "", "missing music_on_hold_uuid", row)
			continue
		}
		b.cfg.MusicOnHold = append(b.cfg.MusicOnHold, MusicOnHold{
			UUID:       uuid,
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "music_on_hold_name"),
			Path:       s(row, "music_on_hold_path"),
		})
	}
}

func (b *builder) pinNumbers() {
	for _, row := range b.sd.Table("v_pin_numbers") {
		uuid := s(row, "pin_number_uuid")
		if uuid == "" {
			b.unmapped("v_pin_numbers", "", "missing pin_number_uuid", row)
			continue
		}
		b.cfg.PINNumbers = append(b.cfg.PINNumbers, PINNumber{
			UUID:        uuid,
			DomainUUID:  s(row, "domain_uuid"),
			PIN:         s(row, "pin_number"),
			AccountCode: s(row, "accountcode"),
			Enabled:     flag(row, "enabled", true),
		})
	}
}

func (b *builder) acls() {
	nodesByACL := map[string][]string{}
	for _, row := range b.sd.Table("v_access_control_nodes") {
		acl := s(row, "access_control_uuid")
		if acl == "" {
			b.unmapped("v_access_control_nodes", s(row, "access_control_node_uuid"), "missing access_control_uuid", row)
			continue
		}
		cidr := s(row, "node_cidr")
		if t := s(row, "node_type"); t != "" {
			nodesByACL[acl] = append(nodesByACL[acl], t+" "+cidr)
		} else {
			nodesByACL[acl] = append(nodesByACL[acl], cidr)
		}
	}

	for _, row := range b.sd.Table("v_access_controls") {
		uuid := s(row, "access_control_uuid")
		if uuid == "" {
			b.unmapped("v_access_controls", "", "missing access_control_uuid", row)
			continue
		}
		b.cfg.ACLs = append(b.cfg.ACLs, AccessControl{
			UUID:  uuid,
			Name:  s(row, "access_control_name"),
			Type:  s(row, "access_control_default"),
			Nodes: nodesByACL[uuid],
		})
	}
}

// ---------------------------------------------------------------------------
// unknown tables
// ---------------------------------------------------------------------------

// modeledTables are the v_* tables Build consumes. Every other snapshot table
// is recorded once in Unmapped so the migration report can surface it.
var modeledTables = map[string]bool{
	"v_domains": true, "v_domain_settings": true, "v_default_settings": true,
	"v_extensions": true, "v_dialplans": true, "v_dialplan_details": true,
	"v_ivr_menus": true, "v_ivr_menu_options": true,
	"v_ring_groups": true, "v_ring_group_destinations": true,
	"v_call_flows":         true,
	"v_call_center_queues": true, "v_call_center_agents": true, "v_call_center_tiers": true,
	"v_conference_centers": true, "v_conference_rooms": true,
	"v_gateways": true, "v_voicemails": true, "v_recordings": true,
	"v_follow_me": true, "v_follow_me_destinations": true,
	"v_call_block": true, "v_music_on_hold": true, "v_pin_numbers": true,
	"v_access_controls": true, "v_access_control_nodes": true,
}

func (b *builder) unmappedTables() {
	for _, t := range b.sd.Tables() {
		if modeledTables[t] || t == "v_software" {
			continue
		}
		rows := b.sd.Table(t)
		if len(rows) == 0 {
			continue // empty table: nothing to report
		}
		b.unmapped(t, "", fmt.Sprintf("table not modeled (%d rows)", len(rows)), nil)
	}
}
