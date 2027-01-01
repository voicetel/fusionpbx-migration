package model

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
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

	b := &builder{sd: sd, cfg: cfg, disabledDomains: map[string]bool{}}
	b.domains()
	b.extensions()
	b.deviceInventory()
	b.destinations()
	b.dialplans()
	b.globalDestinations()
	b.variables()
	b.ivrMenus()
	b.ringGroups()
	b.callFlows()
	b.queues()
	b.conferences()
	b.gateways()
	b.voicemails()
	b.voicemailGreetings()
	b.recordings()
	b.phrases()
	b.followMe()
	b.callBlocks()
	b.musicOnHold()
	b.pinNumbers()
	b.numberTranslations()
	b.acls()
	b.unmappedTables()
	b.mediaColumns()
	b.validateRegexes()
	return cfg, nil
}

// floorVersion is what the software class of the 4.4.0-baseline reports, which
// is what v_software has. The releases 4.4.0 and 4.4.1 are two years older and
// have another schema. The ceiling is master, which we cannot bound by number,
// so no upper check.
var floorVersion = []int{4, 5, 11}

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
// [5 6 4]; "4.4.0" → [4 4 0]).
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
	// disabledDomains holds the uuids of v_domains rows with
	// domain_enabled=false: none of their children migrate.
	disabledDomains map[string]bool
}

// rows returns a table's rows minus those belonging to a disabled domain.
func (b *builder) rows(table string) []map[string]string {
	all := b.sd.Table(table)
	if len(b.disabledDomains) == 0 {
		return all
	}
	out := make([]map[string]string, 0, len(all))
	for _, row := range all {
		if b.disabledDomains[s(row, "domain_uuid")] {
			continue
		}
		out = append(out, row)
	}
	return out
}

// ---------------------------------------------------------------------------
// row helpers
// ---------------------------------------------------------------------------

// s returns a trimmed column value ("" when absent).
func s(row map[string]string, key string) string { return strings.TrimSpace(row[key]) }

// flag reads a FusionPBX "true"/"false" column. A missing column or empty
// value defaults to def (baseline schemas predate some enabled columns, whose
// FusionPBX default is enabled). FusionPBX master declares the flag columns
// boolean, whose pg_dump COPY values are t/f; data-only dumps carry no
// column types (the t survives ingestion), and SQLite stores 0/1 — so the
// truthy spellings are accepted here as well.
func flag(row map[string]string, key string, def bool) bool {
	v, ok := row[key]
	if !ok || strings.TrimSpace(v) == "" {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "t", "1", "yes", "on":
		return true
	}
	return false
}

// switchText is a switch column that the IR keeps as text, "true" or "false"
// in every spelling flag knows; "" stays "", which means the default.
func switchText(row map[string]string, key string) string {
	if s(row, key) == "" {
		return ""
	}
	return strconv.FormatBool(flag(row, key, false))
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

// sortedByNumber returns a copy of rows, ascending by a numeric column.
func sortedByNumber(rows []map[string]string, column string) []map[string]string {
	rows = slices.Clone(rows)
	sort.SliceStable(rows, func(i, j int) bool { return numLess(s(rows[i], column), s(rows[j], column)) })
	return rows
}

// variables reads v_vars the way FusionPBX writes vars.xml from it
// (resources/switch.php save_var_xml: global rows plus the host's rows,
// ordered by var_category and var_order, applied as successive set commands
// where switch_core_set_variable makes the later set win).
//
// When the snapshot holds v_vars rows for more than one hostname (a shared
// database across cluster servers), the single Variables map cannot be
// per-host, so this deterministically selects the lexicographically smallest
// hostname's rows alongside global rows and records a Warning naming the
// hosts used and left out.
func (b *builder) variables() {
	rows := slices.Clone(b.rows("v_vars"))
	slices.SortStableFunc(rows, func(x, y map[string]string) int {
		if c := cmp.Compare(s(x, "var_category"), s(y, "var_category")); c != 0 {
			return c
		}
		switch {
		case numLess(s(x, "var_order"), s(y, "var_order")):
			return -1
		case numLess(s(y, "var_order"), s(x, "var_order")):
			return 1
		}
		return 0
	})

	hostSet := map[string]bool{}
	for _, row := range rows {
		if h := s(row, "var_hostname"); h != "" {
			hostSet[h] = true
		}
	}
	chosenHost := ""
	if len(hostSet) > 0 {
		hosts := slices.Sorted(maps.Keys(hostSet))
		chosenHost = hosts[0]
		if len(hosts) > 1 {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{
				Feature: "variables", ObjectID: "",
				Detail: fmt.Sprintf("v_vars has rows for %d hostnames (%s); applied global rows and %s, left out %s — if fusion-runtime serves another host's site, review host-specific switch variables",
					len(hosts), strings.Join(hosts, ", "), chosenHost, strings.Join(hosts[1:], ", ")),
			})
		}
	}

	vars := map[string]string{}
	for _, row := range rows {
		name, category := s(row, "var_name"), s(row, "var_category")
		if name == "" || category == "Provision" || !flag(row, "var_enabled", false) {
			continue
		}
		if h := s(row, "var_hostname"); h != "" && h != chosenHost {
			continue
		}
		if cmd := s(row, "var_command"); category == "Exec-Set" || cmd != "" && cmd != "set" {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "variables", ObjectID: s(row, "var_uuid"),
				Detail: fmt.Sprintf("the switch computes the variable %q when it starts; it is empty in fusion-runtime — if a dialplan uses it, set it there", name)})
			continue
		}
		vars[name] = s(row, "var_value")
	}
	if len(vars) > 0 {
		b.cfg.Variables = vars
	}
}

// unmapped records a row the model could not parse.
func (b *builder) unmapped(table, uuid, reason string, fields map[string]string) {
	b.cfg.Unmapped = append(b.cfg.Unmapped, UnmappedRow{
		Table: table, UUID: uuid, Fields: ScrubFields(fields), Reason: reason,
	})
}

// secretColumn reports whether a FusionPBX column holds a credential or
// bulk media that must never be copied into the IR verbatim.
func secretColumn(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "password") || strings.Contains(n, "secret") ||
		strings.Contains(n, "api_key") || strings.HasSuffix(n, "_pin") ||
		strings.HasSuffix(n, "_base64") || n == "salt" || strings.HasSuffix(n, "_token")
}

// ScrubFields returns a copy of a raw row with secret columns replaced by
// "[redacted]" (non-empty) so unparsed rows can be reported safely.
func ScrubFields(fields map[string]string) map[string]string {
	if fields == nil {
		return nil
	}
	out := make(map[string]string, len(fields))
	for k, v := range fields {
		if secretColumn(k) && v != "" {
			v = "[redacted]"
		}
		out[k] = v
	}
	return out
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
			b.disabledDomains[uuid] = true
			continue // disabled domains (and everything in them) are not migrated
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
	// FusionPBX reads them ordered by domain_setting_order: a later scalar
	// row wins, and of an array, whose rows it appends, it reads element [0]
	// (e.g. provision.php's http_auth_password[0]).
	for _, row := range sortedByNumber(b.rows("v_domain_settings"), "domain_setting_order") {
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
		name := s(row, "domain_setting_name")
		key := strings.Join([]string{
			s(row, "domain_setting_category"),
			s(row, "domain_setting_subcategory"),
			name,
		}, "/")
		if name == "array" {
			if _, set := d.Settings[key]; set {
				continue
			}
		}
		d.Settings[key] = val
	}

	// Global (default) settings ride on the first domain under the "global."
	// prefix — the convention runtime.Interpreter.globalSettings() reads.
	// They are ordered by default_setting_order in the same way.
	if len(b.cfg.Domains) > 0 {
		first := &b.cfg.Domains[0]
		for _, row := range sortedByNumber(b.sd.Table("v_default_settings"), "default_setting_order") {
			if !flag(row, "default_setting_enabled", true) {
				continue
			}
			val := s(row, "default_setting_value")
			if val == "" {
				continue
			}
			name := s(row, "default_setting_name")
			key := "global." + strings.Join([]string{
				s(row, "default_setting_category"),
				s(row, "default_setting_subcategory"),
				name,
			}, "/")
			if name == "array" {
				if _, set := first.Settings[key]; set {
					continue
				}
			}
			first.Settings[key] = val
		}
	}
	b.checkDialStrings()
}

// shippedDialString is what FusionPBX comes with for the setting
// domain/dial_string: ring the phones registered as the extension.
const shippedDialString = "{sip_invite_domain=${domain_name},leg_timeout=${call_timeout},presence_id=${dialed_user}@${dialed_domain}}${sofia_contact(*/${dialed_user}@${dialed_domain})}"

// checkDialStrings warns of a domain with another dial string than that, which
// FusionPBX dials for every extension without one of its own. The value is not
// repeated: it can hold a password.
func (b *builder) checkDialStrings() {
	const key = "domain/dial_string/text"
	for _, d := range b.cfg.Domains {
		value := cmp.Or(d.Settings[key], b.cfg.Domains[0].Settings["global."+key])
		// In 2017 the asterisk came with a backslash.
		if value == "" || strings.ReplaceAll(value, `\*`, "*") == shippedDialString {
			continue
		}
		b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "domains", ObjectID: d.UUID,
			Detail: fmt.Sprintf("the setting domain/dial_string, with which FusionPBX calls the extensions, is not the one it ships with in %s; fusion-runtime always rings the phones registered as the extension — if the setting sent calls elsewhere too, or added headers or a time limit, set that up again", d.Name)})
	}
}

// ---------------------------------------------------------------------------
// extensions
// ---------------------------------------------------------------------------

func (b *builder) extensions() {
	// A mailbox belongs to the extension whose number alias or, without one,
	// whose name is its voicemail_id (extension_edit.php). v_extensions says
	// nothing about it.
	type mailbox struct {
		uuid    string
		enabled bool
	}
	mailboxes := map[string]mailbox{}
	for _, row := range b.rows("v_voicemails") {
		key := s(row, "domain_uuid") + "|" + s(row, "voicemail_id")
		mailboxes[key] = mailbox{s(row, "voicemail_uuid"), flag(row, "voicemail_enabled", true)}
	}

	// Enabled v_extension_settings rows by extension, sorted deterministically
	// by name (then uuid) so repeated variable names resolve predictably.
	settingRows := map[string][]map[string]string{}
	for _, row := range b.rows("v_extension_settings") {
		if !flag(row, "extension_setting_enabled", true) {
			continue
		}
		extID := s(row, "extension_uuid")
		if extID == "" {
			continue
		}
		settingRows[extID] = append(settingRows[extID], row)
	}
	for extID := range settingRows {
		rows := settingRows[extID]
		sort.SliceStable(rows, func(i, j int) bool {
			if a, b := s(rows[i], "extension_setting_name"), s(rows[j], "extension_setting_name"); a != b {
				return a < b
			}
			return s(rows[i], "extension_setting_uuid") < s(rows[j], "extension_setting_uuid")
		})
	}

	domainNames := map[string]string{}
	for _, d := range b.cfg.Domains {
		domainNames[d.UUID] = d.Name
	}
	for _, row := range b.rows("v_extensions") {
		uuid := s(row, "extension_uuid")
		if uuid == "" {
			b.unmapped("v_extensions", "", "missing extension_uuid", row)
			continue
		}
		ext := Extension{
			UUID:             uuid,
			DomainUUID:       s(row, "domain_uuid"),
			Extension:        s(row, "extension"),
			NumberAlias:      s(row, "number_alias"),
			Password:         s(row, "password"),
			EffectiveCIDName: s(row, "effective_caller_id_name"),
			EffectiveCIDNum:  s(row, "effective_caller_id_number"),
			ForwardEnabled:   flag(row, "forward_all_enabled", false),
			ForwardDest:      s(row, "forward_all_destination"),
			Enabled:          flag(row, "enabled", true),
			DirectoryVisible: flag(row, "directory_visible", false),
			Language:         s(row, "extension_language"),
			Dialect:          s(row, "extension_dialect"),
			Voice:            s(row, "extension_voice"),
			AuthACL:          s(row, "auth_acl"),
			CIDR:             s(row, "cidr"),
			Virtual:          strings.EqualFold(s(row, "extension_type"), "virtual"),
			MWIAccount:       s(row, "mwi_account"),
			UserContext:      s(row, "user_context"),
			CallGroup:        s(row, "call_group"),
			Vars:             extensionVars(row),
		}
		// directory.lua always emits these variables from the directory row
		// (caller_id_name = extension, caller_id_number = number alias or
		// extension) before the extension-setting variables below.
		if ext.Vars == nil {
			ext.Vars = map[string]string{}
		}
		if ext.DomainUUID != "" {
			ext.Vars["domain_uuid"] = ext.DomainUUID
			if name := domainNames[ext.DomainUUID]; name != "" {
				ext.Vars["domain_name"] = name
			}
		}
		ext.Vars["extension_uuid"] = ext.UUID
		if ext.Extension != "" {
			ext.Vars["caller_id_name"] = ext.Extension
			number := ext.Extension
			if ext.NumberAlias != "" {
				number = ext.NumberAlias
			}
			ext.Vars["caller_id_number"] = number
		}
		for name, value := range map[string]string{
			"default_language": ext.Language,
			"default_dialect":  ext.Dialect,
			"default_voice":    ext.Voice,
		} {
			if value != "" {
				ext.Vars[name] = value
			}
		}
		// directory.lua always emits these on an extension's channel before
		// the extension-setting variables; v_extension_settings may override
		// them below. record_stereo makes FusionPBX record phone calls in
		// stereo even when the dialplan starts the recording itself.
		ext.Vars["record_stereo"] = "true"
		ext.Vars["transfer_fallback_extension"] = "operator"
		ext.Vars["export_vars"] = "domain_name,domain_uuid"
		if ext.Vars["limit_max"] == "" {
			ext.Vars["limit_max"] = "5"
		}
		// directory.lua derives directory_full_name from the first and last name
		// and emits the visibility variables only when the flags are true.
		// The desk-phone phone book uses the directory name, falling back to
		// effective_caller_id_name when directory_first_name is empty.
		first, last := strings.TrimSpace(s(row, "directory_first_name")), strings.TrimSpace(s(row, "directory_last_name"))
		if first != "" {
			ext.Vars["directory_full_name"] = first
			ext.DirectoryName = first
			if last != "" {
				ext.Vars["directory_full_name"] = first + " " + last
				ext.DirectoryName = first + " " + last
			}
		} else {
			ext.DirectoryName = strings.Join(strings.Fields(ext.EffectiveCIDName), " ")
		}
		if ext.DirectoryVisible {
			ext.Vars["directory-visible"] = "true"
		}
		if flag(row, "directory_exten_visible", false) {
			ext.Vars["directory-exten-visible"] = "true"
		}
		// directory.lua appends extension settings after the column-based
		// variables, so a same-named variable setting wins over the column.
		// Password-bearing names are never kept (runtime.json has no secrets).
		var params []string
		paramSeen := map[string]bool{}
		for _, sr := range settingRows[uuid] {
			switch strings.ToLower(s(sr, "extension_setting_type")) {
			case "variable":
				name := s(sr, "extension_setting_name")
				if name == "" || secretSetting(name) {
					continue
				}
				if ext.Vars == nil {
					ext.Vars = map[string]string{}
				}
				ext.Vars[name] = s(sr, "extension_setting_value")
			case "param":
				if name := s(sr, "extension_setting_name"); name != "" && !paramSeen[name] {
					paramSeen[name] = true
					params = append(params, name)
				}
			}
		}
		if len(params) > 0 {
			sort.Strings(params)
			ext.ParamNames = params
		}
		box, ok := mailboxes[ext.DomainUUID+"|"+ext.NumberAlias]
		if !ok || ext.NumberAlias == "" {
			box = mailboxes[ext.DomainUUID+"|"+ext.Extension]
		}
		ext.VoicemailUUID, ext.HasVoicemail = box.uuid, box.enabled
		b.cfg.Extensions = append(b.cfg.Extensions, ext)
		if extra := unmodeledExtensionFields(row); ext.Enabled && len(extra) > 0 {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "extensions", ObjectID: uuid,
				Detail: fmt.Sprintf("extension %s sets %s, which VoiceML does not carry (no per-extension registration cap, media path, codec or NAT tuning of its own); review the phone's registration and media requirements before cutover",
					ext.Extension, strings.Join(extra, ", "))})
		}
		// mod_nibblebill charges the call to this account.
		if s(row, "nibble_account") != "" && ext.Enabled {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "extensions", ObjectID: uuid,
				Detail: fmt.Sprintf("extension %s has a nibble_account, which FreeSWITCH's nibblebill module charges calls to; nothing charges it on VoiceML, so bill from the call records instead", ext.Extension)})
		}
		// Do not disturb writes error/user_busy, and is migrated itself. The
		// value is not repeated: it can hold a password.
		if ds := s(row, "dial_string"); ds != "" && ext.Enabled &&
			(ds != "error/user_busy" || ext.Vars["do_not_disturb"] != "true") {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "extensions", ObjectID: uuid,
				Detail: fmt.Sprintf("extension %s has a dial string of its own, which FusionPBX calls instead of the registered phone; fusion-runtime always rings the phones registered as the extension — if calls went elsewhere, use call forwarding or follow-me", ext.Extension)})
		}
	}
}

// extensionDirectoryVars are the v_extensions columns FusionPBX writes into
// the user's directory entry as <variable> elements (and therefore what
// ${user_data(<user>@<domain> var <name>)} returns). Passwords and
// provisioning internals are deliberately absent.
var extensionDirectoryVars = []string{
	"accountcode", "call_timeout", "call_screen_enabled", "do_not_disturb",
	"effective_caller_id_name", "effective_caller_id_number",
	"emergency_caller_id_name", "emergency_caller_id_number",
	"outbound_caller_id_name", "outbound_caller_id_number",
	"forward_all_enabled", "forward_all_destination",
	"forward_busy_enabled", "forward_busy_destination",
	"forward_no_answer_enabled", "forward_no_answer_destination",
	"forward_user_not_registered_enabled", "forward_user_not_registered_destination",
	"follow_me_enabled", "hold_music", "limit_destination", "limit_max",
	"missed_call_app", "missed_call_data", "toll_allow", "user_context",
	"user_record", "number_alias", "call_group",
}

func extensionVars(row map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range extensionDirectoryVars {
		v := s(row, k)
		if k == "do_not_disturb" || strings.HasSuffix(k, "_enabled") {
			v = switchText(row, k)
		}
		if v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// unmodeledExtensionFields lists per-extension settings that change how the
// phone registers or carries media and are not represented in Extension.
func unmodeledExtensionFields(row map[string]string) []string {
	want := []string{
		"max_registrations", "sip_force_contact", "sip_force_expires", "force_ping",
		"sip_bypass_media", "absolute_codec_string",
	}
	var out []string
	for _, k := range want {
		switch strings.ToLower(s(row, k)) {
		case "", "false", "f", "0", "none", "off":
		default:
			out = append(out, k)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// destinations (inbound routes)
// ---------------------------------------------------------------------------

// globalDestinations gives a destination saved as "Global", which has no
// domain, the one its calls run in: the dialplan FusionPBX writes for it sets
// domain_uuid. Without such a dialplan it stays without a domain.
func (b *builder) globalDestinations() {
	domainOf := map[string]string{} // by dialplan
	for _, dp := range b.cfg.Dialplans {
		for _, a := range dp.Details {
			uuid, ok := strings.CutPrefix(a.Data, "domain_uuid=")
			if !ok || a.Tag != "action" || a.Type != "set" {
				continue
			}
			for _, d := range b.cfg.Domains {
				if strings.EqualFold(d.UUID, strings.TrimSpace(uuid)) {
					domainOf[dp.UUID] = d.UUID
				}
			}
		}
	}
	for i := range b.cfg.Destinations {
		if d := &b.cfg.Destinations[i]; d.DomainUUID == "" {
			d.DomainUUID = domainOf[d.DialplanUUID]
		}
	}
}

func (b *builder) destinations() {
	for _, row := range b.rows("v_destinations") {
		uuid := s(row, "destination_uuid")
		if uuid == "" {
			b.unmapped("v_destinations", "", "missing destination_uuid", row)
			continue
		}
		b.cfg.Destinations = append(b.cfg.Destinations, Destination{
			UUID:         uuid,
			DomainUUID:   s(row, "domain_uuid"),
			Number:       s(row, "destination_number"),
			Prefix:       s(row, "destination_prefix"),
			TrunkPrefix:  s(row, "destination_trunk_prefix"),
			AreaCode:     s(row, "destination_area_code"),
			Context:      s(row, "destination_context"),
			Type:         s(row, "destination_type"),
			DialplanUUID: s(row, "dialplan_uuid"),
			Enabled:      flag(row, "destination_enabled", true),
		})
	}
}

// ---------------------------------------------------------------------------
// dialplans (+ derived time conditions)
// ---------------------------------------------------------------------------

func (b *builder) dialplans() {
	// Details grouped by dialplan_uuid, ordered by (group, order, snapshot).
	detailsByDP := map[string][]DialplanDetail{}
	for _, row := range b.rows("v_dialplan_details") {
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
			Inline:  flag(row, "dialplan_detail_inline", false),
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
		normalizeEditorRegexRows(ds)
	}

	for _, row := range b.rows("v_dialplans") {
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
			Continue:   flag(row, "dialplan_continue", false),
			Enabled:    flag(row, "dialplan_enabled", true),
			Details:    detailsByDP[uuid],
		}
		// The switch runs dialplan_xml. FusionPBX writes it from the detail
		// rows on every save of the form, but its XML editor changes the
		// column alone, so the rows can be out of date. They serve where the
		// column is empty or broken.
		var more []parsedExtension
		if raw := strings.TrimSpace(s(row, "dialplan_xml")); raw != "" {
			extensions, err := parseExtensions(raw)
			switch {
			case err == nil:
				dp.Details, dp.Continue = extensions[0].details, extensions[0].goesOn
				more = extensions[1:]
			case len(dp.Details) == 0:
				b.unmapped("v_dialplans", uuid, "dialplan_xml parse error: "+err.Error(), row)
				continue
			default:
				b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "dialplans", ObjectID: uuid,
					Detail: fmt.Sprintf("dialplan %q: its dialplan_xml, which FreeSWITCH runs, cannot be parsed (%v); the rows of the dialplan editor are used instead, compare the two", dp.Name, err)})
			}
		}
		// Snapshot rows carry no order column of their own beyond group; the
		// stable sort above preserved the ingest order within (group, order).
		b.cfg.Dialplans = append(b.cfg.Dialplans, dp)
		// Each further <extension> is hunted next, as a dialplan of its own.
		all := slices.Clone(dp.Details)
		for _, x := range more {
			next := dp
			next.Details, next.Continue = x.details, x.goesOn
			b.cfg.Dialplans = append(b.cfg.Dialplans, next)
			all = append(all, x.details...)
		}
		if host := s(row, "hostname"); host != "" && dp.Enabled {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "dialplans", ObjectID: uuid,
				Detail: fmt.Sprintf("dialplan %q ran on the server %q only; fusion-runtime runs it for every call — disable it if another dialplan did this work on the server being migrated", dp.Name, host)})
		}
		// The time-condition summary relies on the editor's group numbers.
		dp.Details = all
		if rows := detailsByDP[uuid]; len(rows) > 0 {
			dp.Details = rows
		}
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
	for _, row := range b.rows("v_ivr_menu_options") {
		menu := s(row, "ivr_menu_uuid")
		if menu == "" {
			b.unmapped("v_ivr_menu_options", s(row, "ivr_menu_option_uuid"), "missing ivr_menu_uuid", row)
			continue
		}
		if !flag(row, "ivr_menu_option_enabled", true) {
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

	for _, row := range b.rows("v_ivr_menus") {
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
			Language:     s(row, "ivr_menu_language"),
			Dialect:      s(row, "ivr_menu_dialect"),
			Voice:        s(row, "ivr_menu_voice"),
			Greeting:     s(row, "ivr_menu_greet_long"),
			GreetShort:   s(row, "ivr_menu_greet_short"),
			InvalidSound: s(row, "ivr_menu_invalid_sound"),
			ExitSound:    s(row, "ivr_menu_exit_sound"),
			ConfirmKey:   s(row, "ivr_menu_confirm_key"),
			MaxRetries:   s(row, "ivr_menu_max_failures"),
			MaxTimeouts:  s(row, "ivr_menu_max_timeouts"),
			TimeoutMS:    s(row, "ivr_menu_timeout"),
			InterDigitMS: s(row, "ivr_menu_inter_digit_timeout"),
			DigitLen:     s(row, "ivr_menu_digit_len"),
			DirectDial:   switchText(row, "ivr_menu_direct_dial"),
			ExitApp:      s(row, "ivr_menu_exit_app"),
			ExitData:     s(row, "ivr_menu_exit_data"),
			CIDPrefix:    s(row, "ivr_menu_cid_prefix"),
			PIN:          s(row, "ivr_menu_pin_number"),
			Options:      menuOpts,
		})
	}
}

// ---------------------------------------------------------------------------
// ring groups
// ---------------------------------------------------------------------------

func (b *builder) ringGroups() {
	destsByGroup := map[string][]RingGroupDestination{}
	for _, row := range b.rows("v_ring_group_destinations") {
		rg := s(row, "ring_group_uuid")
		if rg == "" {
			b.unmapped("v_ring_group_destinations", s(row, "ring_group_destination_uuid"), "missing ring_group_uuid", row)
			continue
		}
		if !flag(row, "destination_enabled", true) {
			continue
		}
		destsByGroup[rg] = append(destsByGroup[rg], RingGroupDestination{
			Number:     s(row, "destination_number"),
			DelaySec:   s(row, "destination_delay"),
			TimeoutSec: s(row, "destination_timeout"),
			// destination_prompt "1"/"2" asks the callee to confirm.
			Prompt: s(row, "destination_prompt") == "1" || s(row, "destination_prompt") == "2",
		})
	}

	for _, row := range b.rows("v_ring_groups") {
		uuid := s(row, "ring_group_uuid")
		if uuid == "" {
			b.unmapped("v_ring_groups", "", "missing ring_group_uuid", row)
			continue
		}
		if !flag(row, "ring_group_enabled", true) {
			continue
		}
		dests := destsByGroup[uuid]
		// index.lua orders by destination_delay, then destination_number.
		sort.SliceStable(dests, func(i, j int) bool {
			if dests[i].DelaySec != dests[j].DelaySec {
				return numLess(dests[i].DelaySec, dests[j].DelaySec)
			}
			return dests[i].Number < dests[j].Number
		})
		b.cfg.RingGroups = append(b.cfg.RingGroups, RingGroup{
			UUID:             uuid,
			DomainUUID:       s(row, "domain_uuid"),
			Name:             s(row, "ring_group_name"),
			Extension:        s(row, "ring_group_extension"),
			Strategy:         s(row, "ring_group_strategy"),
			Destinations:     dests,
			TimeoutSec:       s(row, "ring_group_call_timeout"),
			TimeoutApp:       s(row, "ring_group_timeout_app"),
			TimeoutData:      s(row, "ring_group_timeout_data"),
			ForwardEnabled:   flag(row, "ring_group_forward_enabled", false),
			ForwardDest:      s(row, "ring_group_forward_destination"),
			ForwardTollAllow: s(row, "ring_group_forward_toll_allow"),
			FollowForwards:   flag(row, "ring_group_call_forward_enabled", false),
			FollowFollowMe:   flag(row, "ring_group_follow_me_enabled", false),
			CallerIDName:     s(row, "ring_group_caller_id_name"),
			CallerIDNumber:   s(row, "ring_group_caller_id_number"),
			CIDNamePrefix:    s(row, "ring_group_cid_name_prefix"),
			CIDNumberPrefix:  s(row, "ring_group_cid_number_prefix"),
			Greeting:         s(row, "ring_group_greeting"),
			NotCarriedOut:    ringGroupLeftOut(row),
			Enabled:          true,
		})
	}
}

// ringGroupLeftOut names the settings of a ring group that TwiML cannot do.
func ringGroupLeftOut(row map[string]string) []string {
	var out []string
	if key := s(row, "ring_group_exit_key"); key != "" {
		out = append(out, "exit key "+key)
	}
	if s(row, "ring_group_missed_call_app") == "email" && s(row, "ring_group_missed_call_data") != "" {
		out = append(out, "missed-call email")
	}
	if flag(row, "ring_group_call_screen_enabled", false) {
		out = append(out, "call screening")
	}
	if s(row, "ring_group_wait_announcement") != "" {
		out = append(out, "wait announcement")
	}
	return out
}

// ivrOption pairs a menu option with its sort key (ivr_menu_option_order).
type ivrOption struct {
	order string
	opt   IVRMenuOption
}

// ---------------------------------------------------------------------------
// call flows
// ---------------------------------------------------------------------------

func (b *builder) callFlows() {
	for _, row := range b.rows("v_call_flows") {
		uuid := s(row, "call_flow_uuid")
		if uuid == "" {
			b.unmapped("v_call_flows", "", "missing call_flow_uuid", row)
			continue
		}
		// FusionPBX of 2020 has no enabled column. call_flow_status is the
		// feature code's toggle ("true" = first destination active). An empty status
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
			Enabled:       flag(row, "call_flow_enabled", true),
		})
	}
}

// ---------------------------------------------------------------------------
// call-center queues
// ---------------------------------------------------------------------------

func (b *builder) queues() {
	agentsByUUID := map[string]QueueAgent{}
	for _, row := range b.rows("v_call_center_agents") {
		uuid := s(row, "call_center_agent_uuid")
		if uuid == "" {
			b.unmapped("v_call_center_agents", "", "missing call_center_agent_uuid", row)
			continue
		}
		agentsByUUID[uuid] = QueueAgent{
			UUID:           uuid,
			Name:           s(row, "agent_name"),
			AgentID:        s(row, "agent_id"),
			PIN:            s(row, "agent_password"),
			Type:           s(row, "agent_type"),
			Contact:        s(row, "agent_contact"),
			Status:         s(row, "agent_status"),
			MaxNoAnswer:    s(row, "agent_max_no_answer"),
			CallTimeoutSec: s(row, "agent_call_timeout"),
			Record:         flag(row, "agent_record", false),
		}
	}

	tiersByQueue := map[string][]QueueTier{}
	for _, row := range b.rows("v_call_center_tiers") {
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
	}

	for _, row := range b.rows("v_call_center_queues") {
		uuid := s(row, "call_center_queue_uuid")
		if uuid == "" {
			b.unmapped("v_call_center_queues", "", "missing call_center_queue_uuid", row)
			continue
		}
		// Agents in mod_callcenter tier order: level, then position.
		tiers := tiersByQueue[uuid]
		sort.SliceStable(tiers, func(i, j int) bool {
			if tiers[i].Level != tiers[j].Level {
				return numLess(tiers[i].Level, tiers[j].Level)
			}
			return numLess(tiers[i].Position, tiers[j].Position)
		})
		var agents []QueueAgent
		seen := map[string]bool{}
		for _, t := range tiers {
			if ag, ok := agentsByUUID[t.AgentUUID]; ok && !seen[t.AgentUUID] {
				seen[t.AgentUUID] = true
				agents = append(agents, ag)
			}
		}
		b.cfg.Queues = append(b.cfg.Queues, Queue{
			UUID:            uuid,
			DomainUUID:      s(row, "domain_uuid"),
			Name:            s(row, "queue_name"),
			Extension:       s(row, "queue_extension"),
			Strategy:        s(row, "queue_strategy"),
			MOHSound:        s(row, "queue_moh_sound"),
			MaxWaitSec:      s(row, "queue_max_wait_time"),
			NoAgentWaitSec:  cmp.Or(s(row, "queue_max_wait_time_with_no_agent"), "0"),
			NoAgentGraceSec: s(row, "queue_max_wait_time_with_no_agent_time_reached"),
			RecordTemplate:  s(row, "queue_record_template"),
			TimeoutAction:   s(row, "queue_timeout_action"),
			Agents:          agents,
			Tiers:           tiers,
		})
	}
}

// ---------------------------------------------------------------------------
// conferences, gateways, voicemails, recordings
// ---------------------------------------------------------------------------

func (b *builder) conferences() {
	// Installs at the 4.4.0-baseline keep room PINs on v_meetings
	// (joined via meeting_uuid); later versions carry them on the room row.
	meetings := map[string]map[string]string{}
	for _, row := range b.rows("v_meetings") {
		if id := s(row, "meeting_uuid"); id != "" {
			meetings[id] = row
		}
	}
	roomsByCenter := map[string][]ConferenceRoom{}
	for _, row := range b.rows("v_conference_rooms") {
		c := s(row, "conference_center_uuid")
		if c == "" {
			continue
		}
		pick := func(key string) string {
			if v := s(row, key); v != "" {
				return v
			}
			if m := meetings[s(row, "meeting_uuid")]; m != nil {
				return s(m, key)
			}
			return ""
		}
		enabled := flag(row, "enabled", true)
		if m := meetings[s(row, "meeting_uuid")]; m != nil && !flag(m, "enabled", true) {
			enabled = false
		}
		// Before FusionPBX had these columns, a recorded room always said so,
		// and one without sounds of its own had those of its profile.
		announceName, announceRecording, silent := "announce", true, false
		if _, ok := row["announce_name"]; ok {
			announceName = "announce_name"
		}
		if _, ok := row["announce_recording"]; ok {
			announceRecording = flag(row, "announce_recording", false)
			silent = !flag(row, "sounds", false)
		}
		roomsByCenter[c] = append(roomsByCenter[c], ConferenceRoom{
			UUID:           s(row, "conference_room_uuid"),
			Name:           s(row, "conference_room_name"),
			MeetingUUID:    s(row, "meeting_uuid"),
			ModeratorPIN:   pick("moderator_pin"),
			ParticipantPIN: pick("participant_pin"),
			Profile:        s(row, "profile"),
			Record:         flag(row, "record", false),
			MaxMembers:     s(row, "max_members"),
			WaitMod:        flag(row, "wait_mod", false),
			Mute:           flag(row, "mute", false),
			Announce:       flag(row, announceName, false),

			AnnounceRecording: announceRecording && flag(row, "record", false),
			ModeratorEnds:     flag(row, "moderator_endconf", false),
			Silent:            silent,

			StartDateTime: s(row, "start_datetime"),
			StopDateTime:  s(row, "stop_datetime"),
			Enabled:       enabled,
		})
	}

	for _, row := range b.rows("v_conference_centers") {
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
			Greeting:   s(row, "conference_center_greeting"),
			PinLength:  s(row, "conference_center_pin_length"),
			Rooms:      roomsByCenter[uuid],
			Enabled:    flag(row, "conference_center_enabled", true),
		}
		for _, r := range conf.Rooms {
			if r.Enabled {
				conf.Profile = r.Profile
				if r.Record {
					conf.Record = "true"
				}
				conf.MaxMembers = r.MaxMembers
				break
			}
		}
		b.cfg.Conferences = append(b.cfg.Conferences, conf)
	}
}

func (b *builder) gateways() {
	for _, row := range b.rows("v_gateways") {
		uuid := s(row, "gateway_uuid")
		if uuid == "" {
			b.unmapped("v_gateways", "", "missing gateway_uuid", row)
			continue
		}
		b.cfg.Gateways = append(b.cfg.Gateways, Gateway{
			UUID:          uuid,
			DomainUUID:    s(row, "domain_uuid"),
			Name:          s(row, "gateway"),
			Username:      s(row, "username"),
			Password:      s(row, "password"),
			Proxy:         s(row, "proxy"),
			Realm:         s(row, "realm"),
			OutboundProxy: s(row, "outbound_proxy"),
			Transport:     s(row, "register_transport"),
			Register:      switchText(row, "register"),
			Context:       s(row, "context"),
			Enabled:       flag(row, "enabled", true),
		})
		if host := s(row, "hostname"); host != "" && flag(row, "enabled", true) {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "gateways", ObjectID: uuid,
				Detail: fmt.Sprintf("FusionPBX loads gateway %q on the server %q only; if that is not the server being migrated, its calls failed there and the bridge's next target was used", s(row, "gateway"), host)})
		}
		if extra := unmodeledGatewayFields(row); len(extra) > 0 && flag(row, "enabled", true) {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{
				Feature: "gateways", ObjectID: uuid,
				Detail: fmt.Sprintf("gateway %q sets %s, which VoiceML's carrier/BYOC trunk does not carry (no SIP registration, From/auth user, codec or channel setting of its own); check the carrier's requirements before cutover",
					s(row, "gateway"), strings.Join(extra, ", ")),
			})
		}
	}
}

// unmodeledGatewayFields lists the gateway settings that change outbound
// signaling or registration and are not represented in model.Gateway. Switches
// that are off and 0 channels are what FusionPBX's form saves by itself; so are
// expire_seconds and retry_seconds, which only time the registration.
func unmodeledGatewayFields(row map[string]string) []string {
	want := []string{
		"auth_username", "from_user", "from_domain", "distinct_to", "caller_id_in_from",
		"sip_cid_type", "codec_prefs", "channels", "register_proxy", "contact_params",
		"extension", "ping", "ping_min", "ping_max",
		"contact_in_ping", "supress_cng", "extension_in_contact",
	}
	var out []string
	for _, k := range want {
		switch strings.ToLower(s(row, k)) {
		case "", "false", "f", "0":
		default:
			out = append(out, k)
		}
	}
	return out
}

func (b *builder) voicemails() {
	for _, row := range b.rows("v_voicemails") {
		uuid := s(row, "voicemail_uuid")
		if uuid == "" {
			b.unmapped("v_voicemails", "", "missing voicemail_uuid", row)
			continue
		}
		alternate := ""
		if flag(row, "alternate_voicemail_enabled", false) {
			alternate = s(row, "alternate_voicemail_destination")
		}
		b.cfg.Voicemails = append(b.cfg.Voicemails, Voicemail{
			UUID:                 uuid,
			DomainUUID:           s(row, "domain_uuid"),
			Extension:            s(row, "voicemail_id"),
			Password:             s(row, "voicemail_password"),
			GreetingID:           s(row, "greeting_id"),
			AltGreetingID:        s(row, "voicemail_alternate_greet_id"),
			MailTo:               s(row, "voicemail_mail_to"),
			SMSTo:                s(row, "voicemail_sms_to"),
			Transcription:        flag(row, "voicemail_transcription_enabled", false),
			AttachFile:           s(row, "voicemail_attach_file"),
			LocalAfterEmail:      switchText(row, "voicemail_local_after_email"),
			DropAfterForward:     !flag(row, "voicemail_local_after_forward", true),
			SkipInstructions:     !flag(row, "voicemail_recording_instructions", true),
			SkipOptions:          !flag(row, "voicemail_recording_options", true),
			Tutorial:             flag(row, "voicemail_tutorial", false),
			AlternateDestination: alternate,
			Enabled:              flag(row, "voicemail_enabled", true),
			NameFile:             s(row, "voicemail_name_base64"), // replaced with the extracted path
		})
	}
	b.voicemailMessages()
	b.voicemailOptions()
	b.voicemailDestinations()
}

// voicemailMessages attaches each v_voicemail_messages row to its mailbox.
// The audio was extracted to media_file during ingest (message_base64), so
// the message carries a file path, never the bytes.
func (b *builder) voicemailMessages() {
	byMailbox := map[string]int{}
	for i := range b.cfg.Voicemails {
		byMailbox[b.cfg.Voicemails[i].UUID] = i
	}
	for _, row := range b.rows("v_voicemail_messages") {
		box := s(row, "voicemail_uuid")
		i, ok := byMailbox[box]
		if !ok {
			b.unmapped("v_voicemail_messages", "", "message for unknown mailbox", row)
			continue
		}
		b.cfg.Voicemails[i].Messages = append(b.cfg.Voicemails[i].Messages, VoicemailMessage{
			UUID:          s(row, "voicemail_message_uuid"),
			CreatedEpoch:  s(row, "created_epoch"),
			ReadEpoch:     s(row, "read_epoch"),
			CallerName:    s(row, "caller_id_name"),
			CallerNumber:  s(row, "caller_id_number"),
			Length:        s(row, "message_length"),
			Status:        s(row, "message_status"),
			Priority:      s(row, "message_priority"),
			Transcription: s(row, "message_transcription"),
			MediaFile:     s(row, "message_base64"), // replaced with the extracted path
			IntroFile:     s(row, "message_intro_base64"),
		})
	}
}

// voicemailOptions attaches each mailbox's DTMF options.
func (b *builder) voicemailOptions() {
	byMailbox := map[string]int{}
	for i := range b.cfg.Voicemails {
		byMailbox[b.cfg.Voicemails[i].UUID] = i
	}
	for _, row := range b.rows("v_voicemail_options") {
		box := s(row, "voicemail_uuid")
		i, ok := byMailbox[box]
		if !ok {
			b.unmapped("v_voicemail_options", "", "option for unknown mailbox", row)
			continue
		}
		b.cfg.Voicemails[i].Options = append(b.cfg.Voicemails[i].Options, VoicemailOption{
			Digits:      s(row, "voicemail_option_digits"),
			Action:      s(row, "voicemail_option_action"),
			Param:       s(row, "voicemail_option_param"),
			Order:       s(row, "voicemail_option_order"),
			Description: s(row, "voicemail_option_description"),
		})
	}
	// record_message.lua selects the mailbox's options ORDER BY
	// voicemail_option_order asc and runs matching ones in that order.
	for i := range b.cfg.Voicemails {
		opts := b.cfg.Voicemails[i].Options
		sort.SliceStable(opts, func(x, y int) bool { return numLess(opts[x].Order, opts[y].Order) })
	}
}

// voicemailDestinations resolves distribution lists (copy-to mailboxes).
func (b *builder) voicemailDestinations() {
	byMailbox := map[string]int{}
	for i := range b.cfg.Voicemails {
		byMailbox[b.cfg.Voicemails[i].UUID] = i
	}
	for _, row := range b.rows("v_voicemail_destinations") {
		box := s(row, "voicemail_uuid")
		i, ok := byMailbox[box]
		if !ok {
			continue // a copy target without a source mailbox is inert
		}
		if copy := s(row, "voicemail_uuid_copy"); copy != "" {
			b.cfg.Voicemails[i].Copies = append(b.cfg.Voicemails[i].Copies, copy)
		}
	}
}

// voicemailGreetings captures each greeting audio file (v_voicemail_greetings).
func (b *builder) voicemailGreetings() {
	for _, row := range b.rows("v_voicemail_greetings") {
		id := s(row, "greeting_id")
		if id == "" {
			b.unmapped("v_voicemail_greetings", "", "missing greeting_id", row)
			continue
		}
		uuid := s(row, "voicemail_greeting_uuid")
		if uuid == "" {
			uuid = id
		}
		b.cfg.VoicemailGreetings = append(b.cfg.VoicemailGreetings, VoicemailGreeting{
			UUID:       uuid,
			GreetingID: id,
			Mailbox:    s(row, "voicemail_id"),
			DomainUUID: s(row, "domain_uuid"),
			Name:       s(row, "greeting_name"),
			Filename:   s(row, "greeting_filename"),
			MediaFile:  s(row, "greeting_base64"), // replaced with the extracted path
		})
	}
}

func (b *builder) phrases() {
	details := map[string][]map[string]string{}
	for _, row := range b.rows("v_phrase_details") {
		details[s(row, "phrase_uuid")] = append(details[s(row, "phrase_uuid")], row)
	}
	for _, row := range b.rows("v_phrases") {
		uuid := s(row, "phrase_uuid")
		if uuid == "" {
			b.unmapped("v_phrases", "", "missing phrase_uuid", row)
			continue
		}
		if !flag(row, "phrase_enabled", true) {
			continue
		}
		rows := details[uuid]
		sort.SliceStable(rows, func(i, j int) bool {
			return numLess(rows[i]["phrase_detail_order"], rows[j]["phrase_detail_order"])
		})
		// languages.lua finds a phrase by the domain of its steps, which stay in
		// theirs when phrase_edit.php changes the phrase's.
		own := s(row, "domain_uuid")
		first := len(b.cfg.Phrases)
		for _, d := range rows {
			function := s(d, "phrase_detail_function")
			if function == "" {
				continue
			}
			domain := cmp.Or(s(d, "domain_uuid"), own)
			i := slices.IndexFunc(b.cfg.Phrases[first:], func(p Phrase) bool { return p.DomainUUID == domain })
			if i < 0 {
				i = len(b.cfg.Phrases) - first
				b.cfg.Phrases = append(b.cfg.Phrases, Phrase{UUID: uuid, DomainUUID: domain, Name: s(row, "phrase_name")})
			}
			p := &b.cfg.Phrases[first+i]
			p.Actions = append(p.Actions, PhraseAction{Function: function, Data: s(d, "phrase_detail_data")})
		}
		if len(b.cfg.Phrases) == first {
			b.cfg.Phrases = append(b.cfg.Phrases, Phrase{UUID: uuid, DomainUUID: own, Name: s(row, "phrase_name")})
		}
	}
}

func (b *builder) recordings() {
	for _, row := range b.rows("v_recordings") {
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
			MediaFile:  s(row, "recording_base64"), // replaced with the extracted path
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
	for _, row := range b.rows("v_extensions") {
		if fm := s(row, "follow_me_uuid"); fm != "" {
			extByFM[fm] = s(row, "extension")
		}
	}

	destsByFM := map[string][]fmDest{}
	for _, row := range b.rows("v_follow_me_destinations") {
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
				Prompt:     flag(row, "follow_me_prompt", false),
			},
		})
	}
	for _, ds := range destsByFM {
		sort.SliceStable(ds, func(i, j int) bool { return numLess(ds[i].order, ds[j].order) })
	}

	for _, row := range b.rows("v_follow_me") {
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
	for _, row := range b.rows("v_call_block") {
		uuid := s(row, "call_block_uuid")
		if uuid == "" {
			b.unmapped("v_call_block", "", "missing call_block_uuid", row)
			continue
		}
		b.cfg.CallBlocks = append(b.cfg.CallBlocks, CallBlock{
			UUID:          uuid,
			DomainUUID:    s(row, "domain_uuid"),
			ExtensionUUID: s(row, "extension_uuid"),
			Direction:     s(row, "call_block_direction"),
			Name:          s(row, "call_block_name"),
			CountryCode:   s(row, "call_block_country_code"),
			Number:        s(row, "call_block_number"),
			BlockType:     s(row, "call_block_app"),
			Action:        s(row, "call_block_data"),
			Enabled:       flag(row, "call_block_enabled", true),
		})
	}
}

func (b *builder) musicOnHold() {
	for _, row := range b.rows("v_music_on_hold") {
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
	for _, row := range b.rows("v_pin_numbers") {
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

// numberTranslations builds the profiles as translate.conf.lua does.
func (b *builder) numberTranslations() {
	details := map[string][]map[string]string{}
	for _, row := range b.sd.Table("v_number_translation_details") {
		parent := s(row, "number_translation_uuid")
		if parent == "" {
			b.unmapped("v_number_translation_details", s(row, "number_translation_detail_uuid"), "missing number_translation_uuid", row)
			continue
		}
		details[parent] = append(details[parent], row)
	}
	for _, row := range b.sd.Table("v_number_translations") {
		t := NumberTranslation{
			UUID:    s(row, "number_translation_uuid"),
			Name:    s(row, "number_translation_name"),
			Enabled: flag(row, "number_translation_enabled", false),
		}
		if t.UUID == "" {
			b.unmapped("v_number_translations", "", "missing number_translation_uuid", row)
			continue
		}
		rules := details[t.UUID]
		sort.SliceStable(rules, func(i, j int) bool {
			return numLess(s(rules[i], "number_translation_detail_order"), s(rules[j], "number_translation_detail_order"))
		})
		for _, r := range rules {
			regex := s(r, "number_translation_detail_regex")
			if regex == "" {
				continue
			}
			t.Rules = append(t.Rules, TranslationRule{Regex: regex, Replace: s(r, "number_translation_detail_replace")})
			if _, err := CompileExpression(regex); err != nil && t.Enabled {
				b.cfg.Warnings = append(b.cfg.Warnings, Warning{
					Feature:  "number_translations",
					ObjectID: t.UUID,
					Detail:   fmt.Sprintf("number translation %q rule %q is not a valid regular expression (%v); the runtime skips it — rewrite it before cutover", t.Name, regex, err),
				})
			}
		}
		b.cfg.NumberTranslations = append(b.cfg.NumberTranslations, t)
	}
}

func (b *builder) acls() {
	nodesByACL := map[string][]string{}
	domainsByACL := map[string][]string{}
	for _, row := range b.sd.Table("v_access_control_nodes") {
		acl := s(row, "access_control_uuid")
		if acl == "" {
			b.unmapped("v_access_control_nodes", s(row, "access_control_node_uuid"), "missing access_control_uuid", row)
			continue
		}
		if d := s(row, "node_domain"); d != "" && s(row, "node_cidr") == "" {
			domainsByACL[acl] = append(domainsByACL[acl], d)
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
			UUID:        uuid,
			Name:        s(row, "access_control_name"),
			Default:     strings.ToLower(s(row, "access_control_default")),
			Nodes:       nodesByACL[uuid],
			NodeDomains: domainsByACL[uuid],
		})
	}
}

// ---------------------------------------------------------------------------
// unknown tables
// ---------------------------------------------------------------------------

// modeledTables are the v_* tables Build consumes. Every other snapshot table
// is recorded once in Unmapped so the migration report can surface it.
// v_conferences only feeds the editor: its calls run from the dialplan that
// FusionPBX writes for each conference.
var modeledTables = map[string]bool{
	"v_domains": true, "v_domain_settings": true, "v_default_settings": true,
	"v_extensions": true, "v_extension_settings": true,
	"v_dialplans": true, "v_dialplan_details": true,
	"v_devices": true, "v_device_lines": true, "v_device_keys": true,
	"v_device_settings": true, "v_device_profiles": true,
	"v_device_profile_keys": true, "v_device_profile_settings": true,
	"v_ivr_menus": true, "v_ivr_menu_options": true,
	"v_ring_groups": true, "v_ring_group_destinations": true,
	"v_call_flows":         true,
	"v_call_center_queues": true, "v_call_center_agents": true, "v_call_center_tiers": true,
	"v_conference_centers": true, "v_conference_rooms": true, "v_conferences": true,
	"v_gateways": true, "v_voicemails": true, "v_recordings": true,
	"v_voicemail_messages": true, "v_voicemail_options": true,
	"v_voicemail_destinations": true, "v_voicemail_greetings": true,
	"v_follow_me": true, "v_follow_me_destinations": true,
	"v_call_block": true, "v_music_on_hold": true, "v_pin_numbers": true,
	"v_number_translations": true, "v_number_translation_details": true,
	"v_access_controls": true, "v_access_control_nodes": true,
	"v_destinations": true, "v_meetings": true,
	"v_phrases": true, "v_phrase_details": true, "v_vars": true,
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
	skipped, counts := b.sd.SkippedTables()
	for _, t := range skipped {
		if counts[t] == 0 {
			continue
		}
		b.unmapped(t, "", fmt.Sprintf("not snapshotted by the ingest capture policy (%d rows; history/media/credentials)", counts[t]), nil)
	}
}

// mediaColumns warns of audio that ingest may have missed, because this
// FusionPBX does not have the columns the capture policy knows.
func (b *builder) mediaColumns() {
	if dropped := b.sd.Meta.DroppedMedia; len(dropped) > 0 {
		b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "media",
			Detail: fmt.Sprintf("ingest left out the content of %s, columns this version does not know; if they hold recordings, greetings or messages, copy that audio from the old server before it is switched off", strings.Join(dropped, ", "))})
	}
	if missing := b.sd.Meta.MissingMedia; len(missing) > 0 {
		b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "media",
			Detail: fmt.Sprintf("the database has no %s, where FusionPBX keeps audio unless it is in files; if this site keeps it in the database, another column has it and it was not migrated", strings.Join(missing, ", "))})
	}
}

// normalizeEditorRegexRows rewrites v_dialplan_details rows for
// <condition regex="all|any|xor"> into the same DialplanDetail shape that
// ParseDialplanXML produces. FusionPBX's editor stores the <condition
// regex=...> element as tag="condition", type="regex", data="<mode>" and each
// <regex field=... expression=.../> test as tag="regex" (FusionPBX
// dialplan.php xml(), lines 903-906); without this groupDetails treats the
// marker row as a field named "regex" and ignores every tag="regex" test.
func normalizeEditorRegexRows(ds []DialplanDetail) {
	modes := map[string]string{}
	for _, d := range ds {
		if d.Tag == "condition" && d.Type == "regex" {
			modes[d.Group] = strings.ToLower(strings.TrimSpace(d.Data))
		}
	}
	for i := range ds {
		d := &ds[i]
		switch {
		case d.Tag == "condition" && d.Type == "regex":
			d.Regex = strings.ToLower(strings.TrimSpace(d.Data))
			d.Type = ""
			d.Data = ""
		case d.Tag == "regex":
			mode := modes[d.Group]
			if mode == "" {
				continue // <regex> outside a <condition regex=...> group
			}
			if strings.TrimSpace(d.Type) == "" {
				d.Type = blankField
			}
			d.Tag = "condition"
			d.Regex = mode
			d.BreakOn = ""
		}
	}
}

// validateRegexes compiles every dialplan condition expression with the same
// fallback as the runtime (RE2 first, then a PCRE-compatible engine).
// FreeSWITCH uses PCRE; an expression neither engine can compile would silently
// never match at runtime, so each one becomes a model warning the report
// surfaces.
func (b *builder) validateRegexes() {
	for _, dp := range b.cfg.Dialplans {
		if !dp.Enabled {
			continue
		}
		if slices.ContainsFunc(dp.Details, func(d DialplanDetail) bool { return d.Regex == FieldOrTime }) {
			b.cfg.Warnings = append(b.cfg.Warnings, Warning{Feature: "dialplans", ObjectID: dp.UUID,
				Detail: fmt.Sprintf("dialplan %q has a condition with both a field and a time; FreeSWITCH, and so the runtime, runs its actions when either of them matches — if both should have to match, make two conditions of it", dp.Name)})
		}
		for _, d := range dp.Details {
			if !d.Enabled || d.Tag != "condition" || d.Data == "" || timeFieldTypes[d.Type] {
				continue
			}
			if _, err := CompileExpression(d.Data); err != nil {
				b.cfg.Warnings = append(b.cfg.Warnings, Warning{
					Feature:  "dialplans",
					ObjectID: dp.UUID,
					Detail: fmt.Sprintf("dialplan %q condition %s=%q is not a valid regular expression (%v); it will never match at runtime — rewrite it before cutover",
						dp.Name, d.Type, d.Data, err),
				})
			}
		}
	}
	for _, m := range b.cfg.IVRMenus {
		for _, o := range m.Options {
			if o.Digits == "" || isDigits(o.Digits) {
				continue
			}
			if _, err := CompileExpression(o.Digits); err != nil {
				b.cfg.Warnings = append(b.cfg.Warnings, Warning{
					Feature:  "ivr_menus",
					ObjectID: m.UUID,
					Detail:   fmt.Sprintf("IVR %q option digits %q are not a valid regular expression (%v); the option can never be selected", m.Name, o.Digits, err),
				})
			}
		}
	}
	for _, box := range b.cfg.Voicemails {
		if !box.Enabled {
			continue // takes no message
		}
		for _, o := range box.Options {
			if o.Digits == "" || isDigits(o.Digits) {
				continue
			}
			if _, err := CompileExpression(o.Digits); err != nil {
				b.cfg.Warnings = append(b.cfg.Warnings, Warning{
					Feature:  "voicemail",
					ObjectID: box.UUID,
					Detail:   fmt.Sprintf("voicemail %q option digits %q are not a valid regular expression (%v); the option can never be selected", box.Extension, o.Digits, err),
				})
			}
		}
	}
}

func isDigits(v string) bool {
	if v == "" {
		return false
	}
	for _, r := range v {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
