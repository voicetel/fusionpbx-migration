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
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/devices"
	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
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

// Build compiles the report from the IR and, when the caller has it, the map
// phase's ledger (nil otherwise). now is injectable for tests.
func Build(cfg *model.Config, ledger *mapping.State, now time.Time) *Report {
	if ledger == nil {
		ledger = &mapping.State{}
	}
	if !cfg.Meta.SecretsStripped {
		withPasswords := *cfg
		withPasswords.Extensions = slices.Clone(cfg.Extensions)
		ledger.ApplyPasswords(&withPasswords)
		cfg = &withPasswords
	}
	b := &builder{cfg: cfg, ledger: ledger, executed: cfg.Provisioned.AccountSid != ""}
	b.domains()
	b.extensions()
	b.outsideCalls()
	b.emergencyCalls()
	b.codes(now)
	b.devices()
	b.destinations()
	b.siteCountry()
	b.dialplans()
	b.simpleFeatures()
	b.callRecording()
	b.queues()
	b.accessControls()
	b.phoneNumbers()
	b.mediaFeatures()
	b.warnings()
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
		out.WriteString("WARNING: source version is outside the supported range, 4.5.11 to master\n")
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
	ledger   *mapping.State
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
	problems := b.unlabelledDomains()
	names := make([]string, 0, len(b.cfg.Domains))
	for _, d := range b.cfg.Domains {
		if problems[d.UUID] != "" {
			continue
		}
		name := d.Name
		if sip := b.cfg.Provisioned.SIPDomains[d.Name]; sip != "" {
			name += " → " + sip
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 0 {
		b.add("domains", "", StatusMigrated,
			fmt.Sprintf("%d FusionPBX domain(s) → SIP domains: %s%s",
				len(names), strings.Join(names, ", "), b.planNote()))
	}
	for _, d := range b.cfg.Domains {
		if why := problems[d.UUID]; why != "" {
			b.add("domains", d.Name, StatusManualFollowUp, "no SIP domain, so none of its extensions can register: "+why)
		}
	}
}

func (b *builder) extensions() {
	if len(b.cfg.Extensions) == 0 {
		return
	}
	checks := mapping.CheckCredentials(b.cfg)
	noDomain := b.unlabelledDomains()
	var withCred, refused, disabled, virtual int
	for _, e := range b.cfg.Extensions {
		switch {
		case !e.Enabled:
			disabled++
		case e.Virtual:
			virtual++
		case checks[e.UUID].Refused != "" || noDomain[e.DomainUUID] != "":
			refused++
		default:
			withCred++
		}
	}
	b.add("extensions", "", StatusMigrated,
		fmt.Sprintf("%d extension(s): %d migrate as SIP credentials%s, %d disabled (not migrated), %d get no credential (see follow-ups)",
			len(b.cfg.Extensions), withCred, b.planNote(), disabled, refused))
	if virtual > 0 {
		b.add("extensions", "", StatusMigrated,
			fmt.Sprintf("%d virtual extension(s), which no phone may register as, get no credential, password or app code; calls to them follow the dialplan (forwarding, follow-me, voicemail)", virtual))
	}
	b.add("extensions", "", StatusApproximated,
		"the calling user's directory variables (outbound_caller_id_*, toll_allow, call_timeout, enabled v_extension_settings variable rows, …) are applied by fusion-runtime for calls from authenticated VoiceML SIP devices; VoiceML presents only owned or verified caller IDs")
	for _, e := range b.cfg.Extensions {
		if !e.Enabled {
			continue // disabled extensions are not migrated
		}
		if speech := extensionSpeech(e); speech != "" {
			b.add("extensions", e.Extension, StatusManualFollowUp,
				"uses the extension language/voice "+speech+" (extension_language/dialect/voice); fusion-runtime speaks its Say prompts in English and plays the stock prompt files, so review what callers hear")
		}
		if e.AuthACL != "" || e.CIDR != "" {
			restriction := e.AuthACL
			if e.CIDR != "" {
				restriction = strings.TrimSpace(restriction + " cidr " + e.CIDR)
			}
			b.add("extensions", e.Extension, StatusManualFollowUp,
				"restricts registration/authentication by network ("+strings.TrimSpace(restriction)+"); VoiceML has no per-extension network restriction (only domain IP ACLs with --map-acl or provisioning CIDRs), so enforce it at the network edge")
		}
		if len(e.ParamNames) > 0 {
			b.add("extensions", e.Extension, StatusManualFollowUp,
				"per-extension param setting(s) from v_extension_settings are not applied by fusion-runtime (review SIP registration / voicemail parameters on the endpoint or platform): "+
					strings.Join(e.ParamNames, ", "))
		}
		if strings.EqualFold(extensionVar(&e, "missed_call_app"), "email") {
			if to := strings.TrimSpace(extensionVar(&e, "missed_call_data")); to != "" {
				b.add("extensions", e.Extension, StatusManualFollowUp,
					fmt.Sprintf("sends missed-call e-mail to %q on FusionPBX; fusion-runtime does not send mail, so wire an alert from the recording or call-status callback instead", to))
			}
		}
		switch c := checks[e.UUID]; {
		case e.Virtual: // counted above
		case c.Refused != "":
			b.add("extensions", e.Extension, StatusManualFollowUp, "no credential: "+c.Refused)
		case c.AppProblem != "" && noDomain[e.DomainUUID] == "":
			b.add("extensions", e.Extension, StatusManualFollowUp,
				"works on a SIP phone, but cannot be activated in a VoiceML app: "+c.AppProblem)
		}
		if _, ok := b.ledger.Passwords[e.UUID]; ok && e.Enabled && checks[e.UUID].Refused == "" && noDomain[e.DomainUUID] == "" {
			b.add("extensions", e.Extension, StatusManualFollowUp,
				"has a generated SIP password (in the state ledger): devices that VoiceML provisions pick it up by themselves; "+
					"one configured by hand (an ATA, a third-party softphone) stops registering until it is entered there")
		}
	}
}

// enabledCount counts the entries a predicate reports enabled.
func enabledCount[T any](items []T, enabled func(T) bool) int {
	n := 0
	for _, item := range items {
		if enabled(item) {
			n++
		}
	}
	return n
}

// extensionSpeech is the effective language/dialect voice an extension asks
// for when it differs from the defaults (en/us callie); "" when it does not.
func extensionSpeech(e model.Extension) string {
	return speechSetting(e.Language, e.Dialect, e.Voice)
}

// speechSetting describes a non-default language/dialect and voice, "" for
// the stock en/us callie defaults.
func speechSetting(language, dialect, voice string) string {
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	language, dialect, voice = or(language, "en"), or(dialect, "us"), or(voice, "callie")
	if language == "en" && dialect == "us" && voice == "callie" {
		return ""
	}
	return language + "/" + dialect + " " + voice
}

// codes summarizes the app provision codes; the codes themselves are only in
// the hand-over list.
func (b *builder) codes(now time.Time) {
	list := b.ledger.Handovers(b.cfg, now)
	enabled := map[string]bool{}
	for _, x := range b.cfg.Extensions {
		enabled[x.UUID] = x.Enabled
	}
	expired, current, disabled := 0, 0, 0
	for uuid, c := range b.ledger.Codes {
		switch over := !c.ExpiresAt.After(now); {
		case enabled[uuid] && over:
			expired++
		case enabled[uuid]:
			current++
		case !over && c.CredentialSid == b.ledger.Created["credential:"+uuid].Sid:
			disabled++ // the login is on VoiceML until it is pruned
		}
	}
	if len(list) > 0 {
		first := slices.MinFunc(list, func(x, y mapping.Handover) int { return x.ExpiresAt.Compare(y.ExpiresAt) }).ExpiresAt
		b.add("softphone activation", "", StatusManualFollowUp,
			fmt.Sprintf("%d app provision code(s) to hand out (written by fusion-migrate codes); the first expires on %s", len(list), first.Format(time.DateOnly)))
	}
	if expired > 0 {
		b.add("softphone activation", "", StatusManualFollowUp,
			fmt.Sprintf("%d app provision code(s) have expired; run fusion-migrate codes again for the apps that were not signed in", expired))
	}
	if unusable := current - len(list); unusable > 0 {
		b.add("softphone activation", "", StatusManualFollowUp,
			fmt.Sprintf("%d app provision code(s) no longer work, because the login or the SIP domain was replaced; run fusion-migrate codes --execute again for them", unusable))
	}
	if disabled > 0 {
		b.add("softphone activation", "", StatusManualFollowUp,
			fmt.Sprintf("%d app provision code(s) of extensions that are disabled or gone may still sign an app in; map --prune --execute removes such logins with their codes", disabled))
	}
}

// devices reports the desk phones: how many can be imported, what is lost on
// the way and which stay behind.
func (b *builder) devices() {
	if len(b.cfg.Devices) == 0 {
		return
	}
	if b.cfg.Meta.SecretsStripped {
		// The translation needs the settings that StripSecrets removes.
		b.add("devices", "", StatusManualFollowUp,
			fmt.Sprintf("%d desk phone(s); %d imported according to the state ledger. Run the report on the IR for the details", len(b.cfg.Devices), len(b.ledger.Devices)))
		return
	}
	doc, err := devices.Translate(b.cfg, devices.Options{})
	if err != nil {
		b.add("devices", "", StatusManualFollowUp, "the desk phones could not be translated: "+err.Error())
		return
	}
	b.add("devices", "", StatusMigrated,
		fmt.Sprintf("%d of %d desk phone(s) can be imported into VoiceML Apps with their lines, keys and settings (fusion-migrate devices); %d imported so far",
			len(doc.Devices), len(b.cfg.Devices), len(b.ledger.Devices)))
	for _, f := range doc.Findings {
		if f.Level != devices.LevelInfo {
			b.add("devices", f.MAC, StatusManualFollowUp, f.Message)
		}
	}
}

// unlabelledDomains returns the domains that get no SIP domain, with the
// reason. A domain map already named (possibly with --domain-label) is fine.
func (b *builder) unlabelledDomains() map[string]string {
	_, problems := mapping.DomainLabels(b.cfg, nil)
	for _, d := range b.cfg.Domains {
		if b.cfg.Provisioned.SIPDomains[d.Name] != "" {
			delete(problems, d.UUID)
		}
	}
	return problems
}

func (b *builder) destinations() {
	type unprefixedDest struct{ id, detail string }
	var dids, patterns []string
	var noCountry, badContext []unprefixedDest
	shared := map[string]bool{}
	owners := mapping.DestinationDomains(b.cfg)
	for _, d := range b.cfg.Destinations {
		if !d.Enabled || (d.Type != "" && !strings.EqualFold(d.Type, "inbound")) {
			continue
		}
		if ctx := strings.TrimSpace(d.Context); !mapping.PublicContext(ctx) {
			id := strings.TrimSpace(d.Number)
			if id == "" {
				id = d.UUID
			}
			badContext = append(badContext, unprefixedDest{id, fmt.Sprintf("inbound destination uses context %q; fusion-runtime starts calls from outside in context \"public\", so its dialplan in %q does not run: move the route to the public context or route the number into %q before cutover", ctx, ctx, ctx)})
			continue
		}
		e164, problem := d.ResolveE164()
		if e164 != "" {
			if (len(owners[e164]) > 1 || d.DomainUUID == "") && b.cfg.Provisioned.PhoneNumbers[e164] == "" {
				shared[e164] = true
			} else if !slices.Contains(dids, e164) {
				dids = append(dids, e164)
			}
			continue
		}
		if problem == "" {
			patterns = append(patterns, d.Number)
			continue
		}
		// The digits as FusionPBX has them, without a "+": they are not an
		// international number.
		label := strings.TrimSpace(d.Number)
		if !strings.HasPrefix(label, "+") {
			label = strings.TrimPrefix(strings.TrimSpace(d.Prefix), "+") + strings.TrimSpace(d.AreaCode) + label
		}
		detail := "numeric inbound destination has no valid E.164 form: " + problem
		if d.TrunkPrefix != "" {
			detail += fmt.Sprintf(" (destination_trunk_prefix %q is a national dialing prefix from FusionPBX's national match form, not a country code)", d.TrunkPrefix)
		}
		detail += "; assign its real E.164 DID explicitly with map --assign-phone"
		noCountry = append(noCountry, unprefixedDest{id: label, detail: detail})
	}
	sort.Slice(noCountry, func(i, j int) bool { return noCountry[i].id < noCountry[j].id })
	if len(dids)+len(shared)+len(patterns)+len(noCountry)+len(badContext) == 0 {
		return
	}
	sort.Strings(dids)
	if len(dids) > 0 {
		b.add("destinations", "", StatusManualFollowUp,
			fmt.Sprintf("%d inbound number(s) route through their migrated dialplans once the DID is on the VoiceML tenant and pointed at fusion-runtime (map --assign-destinations): %s",
				len(dids), strings.Join(dids, ", ")))
	}
	for _, number := range slices.Sorted(maps.Keys(shared)) {
		var names []string
		for _, d := range b.cfg.Domains {
			if slices.Contains(owners[number], d.UUID) {
				names = append(names, d.Name)
			}
		}
		whose := "all domains (Global)"
		if len(owners[number]) > 1 {
			if slices.Contains(owners[number], "") {
				names = append(names, "Global")
			}
			whose = fmt.Sprintf("several domains (%s)", strings.Join(names, ", "))
		}
		b.add("destinations", number, StatusManualFollowUp,
			fmt.Sprintf("the number is an inbound destination of %s, so map --assign-destinations leaves it out; choose the one that gets its calls with map --assign-phone %s=<domain>", whose, number))
	}
	for _, p := range patterns {
		b.add("destinations", p, StatusManualFollowUp,
			"inbound route matches a pattern, not a single number; assign each real DID with map --assign-phone")
	}
	for _, u := range noCountry {
		b.add("destinations", u.id, StatusManualFollowUp, u.detail)
	}
	sort.Slice(badContext, func(i, j int) bool { return badContext[i].id < badContext[j].id })
	for _, u := range badContext {
		b.add("destinations", u.id, StatusManualFollowUp, u.detail)
	}
}

// siteCountry says how fusion-runtime reads outside numbers without a country
// code where that is not plainly North America, and warns when the configured
// country does not match the site's inbound numbers.
func (b *builder) siteCountry() {
	country := runtime.CountryCode(b.cfg.Variables[runtime.CountryCodeVar])
	if country != "1" {
		b.add("dialplans", "", StatusApproximated,
			fmt.Sprintf("fusion-runtime reads numbers without a country code as numbers of country %s (%s in the switch variables), for dialing and for caller IDs; check a national and an international call before cutover", country, runtime.CountryCodeVar))
	}
	foreign := map[string]bool{}
	for _, d := range b.cfg.Destinations {
		if !d.Enabled || (d.Type != "" && !strings.EqualFold(d.Type, "inbound")) {
			continue
		}
		if where := foreignNumber(d, country); where != "" {
			foreign[where] = true
		}
	}
	if len(foreign) == 0 {
		return
	}
	places := strings.Join(slices.Sorted(maps.Keys(foreign)), ", ")
	if country == "1" {
		b.add("dialplans", "", StatusManualFollowUp,
			fmt.Sprintf("the site has inbound numbers %s, but its switch variable %s is 1 or missing, so fusion-runtime takes ten dialed digits for a North American number; if users dial national numbers of another country, set the variable to its country code and run ingest, model, media and map again",
				places, runtime.CountryCodeVar))
		return
	}
	b.add("dialplans", "", StatusManualFollowUp,
		fmt.Sprintf("the site has inbound numbers %s, but its switch variable %s is %s, so fusion-runtime reads numbers without a country code as numbers of country %s; if users dial numbers of another country, set the variable to that country's code and run ingest, model, media and map again",
			places, runtime.CountryCodeVar, country, country))
}

// foreignNumber says where an inbound number is from when it does not match
// the site's configured country code, "" when it matches or where that does
// not show.
func foreignNumber(d model.Destination, country string) string {
	number, _ := d.ResolveE164()
	number = strings.TrimPrefix(number, "+")
	prefix, area := strings.TrimPrefix(strings.TrimSpace(d.Prefix), "+"), strings.TrimSpace(d.AreaCode)
	switch {
	case number != "":
		code := number[:callingCodeLen(number)]
		if code == country {
			return ""
		}
		return "of country " + code
	case prefix != "": // a pattern
		code := runtime.CountryCode(prefix)
		if code == country {
			return ""
		}
		return "of country " + prefix
	case area != "" && !strings.HasPrefix(strings.TrimSpace(d.Number), "+") && !model.IsNANPArea(area):
		return "with the area code " + area + " and no country code"
	}
	return ""
}

// callingCodeLen is how many digits of an international number are its country
// code (ITU-T E.164).
func callingCodeLen(number string) int {
	switch number[0] {
	case '1', '7':
		return 1
	}
	switch number[:2] {
	case "20", "27", "30", "31", "32", "33", "34", "36", "39", "40", "41", "43", "44", "45", "46", "47", "48", "49",
		"51", "52", "53", "54", "55", "56", "57", "58", "60", "61", "62", "63", "64", "65", "66",
		"81", "82", "84", "86", "90", "91", "92", "93", "94", "95", "98":
		return 2
	}
	return 3
}

func (b *builder) dialplans() {
	enabled, byContext := 0, map[string]int{}
	seen := map[string]bool{}
	for i, dp := range b.cfg.Dialplans {
		if !dp.Enabled {
			continue
		}
		// A dialplan_xml with several <extension> elements becomes several
		// entries of one FusionPBX dialplan sharing its UUID.
		key := dp.UUID
		if key == "" {
			key = fmt.Sprintf("\x00%d", i)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		enabled++
		byContext[dp.Context]++
	}
	if enabled > 0 {
		contexts := make([]string, 0, len(byContext))
		for c := range byContext {
			contexts = append(contexts, fmt.Sprintf("%s=%d", c, byContext[c]))
		}
		sort.Strings(contexts)
		b.add("dialplans", "", StatusApproximated,
			fmt.Sprintf("%d dialplan(s) interpreted per call by fusion-runtime (hunting with regex captures and inline actions, then resumable execution; switch-internal applications are skipped and logged): %s",
				enabled, strings.Join(contexts, ", ")))
	}
	for _, skipped := range runtime.SkippedActions(b.cfg) {
		b.add("dialplans", skipped.Name, StatusNotMigratable,
			fmt.Sprintf("not carried out by fusion-runtime: %s (used in %s)", skipped.Missing, strings.Join(skipped.UsedBy, ", ")))
	}
	for _, h := range runtime.LostHeaders(b.cfg) {
		b.add("dialplans", "SIP header "+h.Name, StatusNotMigratable,
			fmt.Sprintf("not sent by fusion-runtime: %s (used in %s)", h.Missing, strings.Join(h.UsedBy, ", ")))
	}
	if places := runtime.WithheldCallerID(b.cfg); len(places) > 0 {
		b.add("dialplans", "privacy", StatusApproximated,
			fmt.Sprintf("a call with a hidden number goes to phones of the site and over a gateway mapped with --map-gateway <name>=byoc; VoiceML's own carrier takes no such call, so the caller hears that it was not placed and the number is not shown; an emergency call always shows it (used in %s)", strings.Join(places, ", ")))
	}
	for _, call := range runtime.UnresolvedCalls(b.cfg) {
		b.add("dialplans", "${"+call.Name+"}", StatusManualFollowUp,
			fmt.Sprintf("the runtime does not evaluate this call: %s; rewrite what depends on it (used in %s)", call.Missing, strings.Join(call.UsedBy, ", ")))
	}
	timeConds := 0
	for _, tc := range b.cfg.TimeConds {
		if tc.Enabled {
			timeConds++
		}
	}
	if timeConds > 0 {
		b.add("time_conditions", "", StatusApproximated,
			fmt.Sprintf("%d time condition(s) evaluated server-side per call with FreeSWITCH datetime semantics in the zone that the dialplan sets (timezone), else the old server's (--default-tz)", timeConds))
	}
	if names := runtime.ServerZoneDialplans(b.cfg); len(names) > 0 {
		b.add("time_conditions", "", StatusManualFollowUp,
			fmt.Sprintf("FreeSWITCH reads these time conditions in its server's time zone (date-time, dst and strftime always, the others because no dialplan sets timezone); fusion-runtime uses each call's zone or the time zone setting, which is UTC unless changed, unless it is started with --default-tz <IANA zone of the old server, such as America/New_York, from timedatectl on it>; opening hours and holidays can run at the wrong hour without it (dialplan(s): %s)", strings.Join(names, ", ")))
	}
}

// accountCodeCenters names the enabled conference centers whose moderators
// FusionPBX asks for an account code: the domain's setting, else the default.
func (b *builder) accountCodeCenters() []string {
	const key = "conference_center/account_code_enabled/boolean"
	fallback, set := "", map[string]string{}
	for _, d := range b.cfg.Domains {
		if v, ok := d.Settings["global."+key]; ok {
			fallback = v
		}
		set[d.UUID] = d.Settings[key]
	}
	var names []string
	for _, c := range b.cfg.Conferences {
		if c.Enabled && strings.EqualFold(strings.TrimSpace(cmp.Or(set[c.DomainUUID], fallback)), "true") {
			names = append(names, c.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// callRecording reports what is recorded, since it needs consent and storage.
func (b *builder) callRecording() {
	var exts, directional, queues, agents int
	for _, x := range b.cfg.Extensions {
		if !x.Enabled {
			continue
		}
		switch x.Vars["user_record"] {
		case "":
		case "all":
			exts++
		default:
			exts++
			directional++
		}
	}
	for _, q := range b.cfg.Queues {
		if q.RecordTemplate != "" {
			queues++
		}
		for _, a := range q.Agents {
			if a.Record {
				agents++
			}
		}
	}
	if exts+queues+agents == 0 {
		return
	}
	detail := fmt.Sprintf("%d extension(s), %d queue(s) and %d queue agent(s) have their calls recorded. The runtime asks for a recording on each <Dial> and <Conference>, "+
		"so prompts, menus and voicemail around them are not in it and a call dialed twice has two. Recordings go to the account's recording storage: set retention and the caller's consent notice there; "+
		"muting a recording with *5/*6 and starting one with *2 are not reproduced", exts, queues, agents)
	if directional > 0 {
		detail += fmt.Sprintf("; %d extension(s) ask for one direction only, but FusionPBX's stock user_record dialplan records every direction for them, and so does the runtime", directional)
	}
	b.add("call_recording", "", StatusApproximated, detail)
}

// ringGroupForwardHops is how many call forwards the runtime follows for a
// ring-group member (runtime ringGroupForwards).
const ringGroupForwardHops = 3

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return def
}

func isTrue(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

func digitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// extensionByKey resolves a ring-group member the way runtime.findExtension
// does: an enabled extension number, then an enabled number alias, then an
// enabled extension uuid.
func (b *builder) extensionByKey(domainUUID, key string) *model.Extension {
	if key == "" {
		return nil
	}
	for i := range b.cfg.Extensions {
		x := &b.cfg.Extensions[i]
		if x.Enabled && x.DomainUUID == domainUUID && x.Extension == key {
			return x
		}
	}
	for i := range b.cfg.Extensions {
		x := &b.cfg.Extensions[i]
		if x.Enabled && x.DomainUUID == domainUUID && x.NumberAlias == key {
			return x
		}
	}
	for i := range b.cfg.Extensions {
		x := &b.cfg.Extensions[i]
		if x.Enabled && x.DomainUUID == domainUUID && x.UUID == key {
			return x
		}
	}
	return nil
}

func extensionVar(x *model.Extension, name string) string {
	for k, v := range x.Vars {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func doNotDisturb(x *model.Extension) bool {
	return isTrue(extensionVar(x, "do_not_disturb"))
}

// followMemberForwards follows a member's call-forward-all chain the way the
// runtime's followAllForward does for groups that follow member forwarding.
func (b *builder) followMemberForwards(domainUUID, number string) string {
	for range ringGroupForwardHops {
		x := b.extensionByKey(domainUUID, number)
		if x == nil || !x.ForwardEnabled || strings.TrimSpace(x.ForwardDest) == "" {
			return number
		}
		number = strings.TrimSpace(x.ForwardDest)
	}
	return number
}

// activeFollowMe is the static follow-me rule in effect for an extension:
// none when the rule is disabled or empty, the extension is in DND or
// forwards all its calls (runtime activeFollowMe without live toggles).
func (b *builder) activeFollowMe(x *model.Extension) *model.FollowMe {
	if x == nil || doNotDisturb(x) || x.ForwardEnabled {
		return nil
	}
	for i := range b.cfg.FollowMes {
		fm := &b.cfg.FollowMes[i]
		if fm.DomainUUID == x.DomainUUID && (fm.UUID == x.Extension || fm.Extension == x.Extension) {
			if len(fm.Destinations) == 0 || !fm.Enabled {
				return nil
			}
			return fm
		}
	}
	return nil
}

// ringGroupMember is a destination after runtime ringGroupMembers has
// resolved forwarding, DND and follow-me, with the group member's original
// number for the warning text.
type ringGroupMember struct {
	dest  model.RingGroupDestination
	label string
}

// ringGroupMembersReport mirrors runtime ringGroupMembers for the static
// configuration.
func (b *builder) ringGroupMembersReport(g model.RingGroup) []ringGroupMember {
	var out, more []ringGroupMember
	for _, d := range g.Destinations {
		label := strings.TrimSpace(d.Number)
		if g.FollowForwards {
			d.Number = b.followMemberForwards(g.DomainUUID, strings.TrimSpace(d.Number))
		}
		var fm *model.FollowMe
		if x := b.extensionByKey(g.DomainUUID, strings.TrimSpace(d.Number)); x != nil {
			if doNotDisturb(x) {
				continue
			}
			if g.FollowFollowMe {
				fm = b.activeFollowMe(x)
			}
		}
		if fm == nil {
			out = append(out, ringGroupMember{dest: d, label: label})
			continue
		}
		var members []model.RingGroupDestination
		for _, f := range fm.Destinations {
			delay, ring := atoiOr(f.DelaySec, 0), atoiOr(f.TimeoutSec, 30)
			if ring <= 0 {
				continue
			}
			to := d.TimeoutSec
			if strings.TrimSpace(d.TimeoutSec) == "" || ring < atoiOr(d.TimeoutSec, 0)-delay {
				to = strconv.Itoa(ring)
			}
			members = append(members, model.RingGroupDestination{
				Number: f.DestNumber, DelaySec: strconv.Itoa(delay + atoiOr(d.DelaySec, 0)), TimeoutSec: to, Prompt: f.Prompt,
			})
		}
		if len(members) > 0 {
			out = append(out, ringGroupMember{dest: members[0], label: label})
			for _, m := range members[1:] {
				more = append(more, ringGroupMember{dest: m, label: label})
			}
		}
	}
	return append(out, more...)
}

// callTimeout, memberTimeout and ringGroupLimit mirror the runtime helpers:
// how long a round rings and whether a member rings at all.
func ringGroupCallTimeout(g model.RingGroup) int {
	if strings.TrimSpace(g.TimeoutSec) == "" {
		return 300
	}
	if n := atoiOr(g.TimeoutSec, 0); n > 0 {
		return n
	}
	return 60
}

func ringGroupMemberTimeout(g model.RingGroup, d model.RingGroupDestination) int {
	def := atoiOr(g.TimeoutSec, 30)
	if def <= 0 {
		def = 30
	}
	return atoiOr(d.TimeoutSec, def)
}

func ringGroupLimit(g model.RingGroup, dests []ringGroupMember) int {
	if len(dests) == 1 {
		return ringGroupMemberTimeout(g, dests[0].dest)
	}
	return ringGroupCallTimeout(g)
}

// memberLegCount is how many dial legs the runtime's memberLegs builds for
// one ring-group destination (0 for nothing to dial, such as an extension in
// DND or a target the runtime skips).
func (b *builder) memberLegCount(domainUUID, number string) int {
	number = strings.TrimSpace(number)
	if number == "" {
		return 0
	}
	if x := b.extensionByKey(domainUUID, number); x != nil {
		if doNotDisturb(x) {
			return 0
		}
		return 1
	}
	if digitsOnly(strings.TrimPrefix(number, "+")) {
		switch what, g := runtime.InsideNumber(b.cfg, domainUUID, number); {
		case g != nil:
			return len(g.Destinations)
		case what != "":
			return 0
		}
		return 1
	}
	lower := strings.ToLower(number)
	switch {
	case lower == "error/user_busy", strings.HasPrefix(lower, "error/"),
		strings.HasPrefix(lower, "directory/"), strings.HasPrefix(lower, "fifo/"):
		return 0
	case strings.HasPrefix(lower, "user/"):
		user, _, _ := strings.Cut(number[len("user/"):], "@")
		if x := b.extensionByKey(domainUUID, user); x != nil && doNotDisturb(x) {
			return 0
		}
		return 1
	case strings.HasPrefix(lower, "group/"):
		rest := number[len("group/"):]
		rest, _, _ = strings.Cut(rest, "+")
		group, domain, _ := strings.Cut(rest, "@")
		targetDomain := domainUUID
		if domain != "" {
			targetDomain = ""
			for i := range b.cfg.Domains {
				if strings.EqualFold(b.cfg.Domains[i].Name, domain) {
					targetDomain = b.cfg.Domains[i].UUID
					break
				}
			}
			if targetDomain == "" {
				return 0
			}
		}
		n := 0
		for i := range b.cfg.Extensions {
			x := &b.cfg.Extensions[i]
			if !x.Enabled || x.DomainUUID != targetDomain || doNotDisturb(x) {
				continue
			}
			for _, cg := range strings.Split(x.CallGroup, ",") {
				if cg = strings.TrimSpace(cg); cg != "" && strings.EqualFold(cg, strings.TrimSpace(group)) {
					n++
					break
				}
			}
		}
		return n
	case strings.HasPrefix(lower, "loopback/"):
		dest := strings.SplitN(number[len("loopback/"):], "/", 2)[0]
		if x := b.extensionByKey(domainUUID, dest); x != nil && !doNotDisturb(x) {
			dest = b.followMemberForwards(domainUUID, dest)
		}
		if x := b.extensionByKey(domainUUID, dest); x != nil {
			if fm := b.activeFollowMe(x); fm != nil {
				n := 0
				for _, f := range fm.Destinations {
					if atoiOr(f.TimeoutSec, 30) > 0 {
						n += b.memberLegCount(domainUUID, f.DestNumber)
					}
				}
				return n
			}
			if doNotDisturb(x) {
				return 0
			}
			return 1
		}
		if strings.TrimSpace(dest) == "" {
			return 0
		}
		return 1
	default:
		return 1
	}
}

// offlineForwardFor is where the runtime sends a resolved ring-group member
// whose phone is not registered, "" when the member has no such destination
// the runtime can dial: enabled extension, offline forwarding set, forwarding
// followed when the group does, and at least one dialable leg after DND.
func (b *builder) offlineForwardFor(g model.RingGroup, member string) string {
	x := b.extensionByKey(g.DomainUUID, strings.TrimSpace(member))
	if x == nil {
		return ""
	}
	to := x.OfflineForward()
	if to == "" {
		return ""
	}
	if g.FollowForwards {
		to = b.followMemberForwards(g.DomainUUID, to)
	}
	if b.memberLegCount(g.DomainUUID, to) == 0 {
		return ""
	}
	return to
}

// offlineMembers names the members of groups that ring together whose calls
// FusionPBX sends elsewhere while their phone is not registered, where the
// runtime's simultaneous Dial has more than one leg and drops the offline
// leg set (runtime actRingGroup).
func (b *builder) offlineMembers() {
	for _, g := range b.cfg.RingGroups {
		switch strings.ToLower(strings.TrimSpace(g.Strategy)) {
		case "sequence", "random", "rollover":
			continue
		}
		if g.ForwardEnabled && strings.TrimSpace(g.ForwardDest) != "" {
			continue // whole group forwards (actRingGroup); its members never ring
		}
		dests := b.ringGroupMembersReport(g)
		limit := ringGroupLimit(g, dests)
		legs := 0
		var members []string
		for _, dm := range dests {
			d := dm.dest
			to := ringGroupMemberTimeout(g, d)
			delay := atoiOr(d.DelaySec, 0)
			if to <= 0 || delay >= limit {
				continue
			}
			n := b.memberLegCount(g.DomainUUID, d.Number)
			if n == 0 {
				continue
			}
			legs += n
			if off := b.offlineForwardFor(g, d.Number); off != "" {
				members = append(members, dm.label+" → "+off)
			}
		}
		if len(members) > 0 && legs > 1 {
			b.add("ring_groups", g.Extension+"-"+g.Name, StatusNotMigratable,
				"the group rings its members together, so the \"not registered\" destination of a member whose phone is offline does not ring: "+strings.Join(members, ", ")+"; add those numbers to the group, or have it ring one member after another")
		}
	}
}

// insideMembers names the destinations of ring groups and follow-me rules that
// are numbers of the domain's other features. FusionPBX runs the dialplan for
// them; the runtime rings the members of a ring group and leaves out the rest.
func (b *builder) insideMembers() {
	check := func(feature, id, domainUUID string, numbers []string) {
		var groups, others []string
		for _, n := range numbers {
			if b.extensionByKey(domainUUID, strings.TrimSpace(n)) != nil {
				continue
			}
			what, g := runtime.InsideNumber(b.cfg, domainUUID, n)
			switch {
			case g != nil:
				groups = append(groups, n+" ("+what+")")
			case what != "":
				others = append(others, n+" ("+what+")")
			}
		}
		if len(groups) > 0 {
			b.add(feature, id, StatusApproximated,
				"a destination is another ring group, whose members ring together as part of this one; its greeting, order, ring times and timeout destination are not carried out: "+strings.Join(groups, ", "))
		}
		if len(others) > 0 {
			b.add(feature, id, StatusNotMigratable,
				"a destination is a number of the domain that only its dialplan can answer, and does not ring: "+strings.Join(others, ", ")+"; send the callers there with the timeout destination instead")
		}
	}
	for _, g := range b.cfg.RingGroups {
		if g.ForwardEnabled && strings.TrimSpace(g.ForwardDest) != "" {
			continue
		}
		var numbers []string
		for _, d := range g.Destinations {
			numbers = append(numbers, d.Number)
		}
		check("ring_groups", g.Extension+"-"+g.Name, g.DomainUUID, numbers)
	}
	for _, f := range b.cfg.FollowMes {
		if !f.Enabled {
			continue
		}
		var numbers []string
		for _, d := range f.Destinations {
			numbers = append(numbers, d.DestNumber)
		}
		check("follow_me", f.Extension, f.DomainUUID, numbers)
	}
}

// simpleFeatures are the RUNTIME-mapped features with one report line each.
func (b *builder) simpleFeatures() {
	if n := len(b.cfg.IVRMenus); n > 0 {
		b.add("ivr_menus", "", StatusApproximated,
			fmt.Sprintf("%d IVR menu(s) follow what their dialplan runs, the ivr application or ivr_menu.lua: long/short greetings, digit length, timeouts and failures, regex options with $1, direct dial, exit action, and with the ivr application the PIN and sub-menus; confirm macros, the separate inter-digit timeout, TTS and ringback are not reproduced", n))
		for _, m := range b.cfg.IVRMenus {
			if speech := speechSetting(m.Language, m.Dialect, m.Voice); speech != "" {
				id := m.Name
				if id == "" {
					id = m.UUID
				}
				b.add("ivr_menus", id, StatusManualFollowUp,
					"uses language/voice "+speech+" (ivr_menu_language/dialect/voice); fusion-runtime speaks its Say prompts in English and plays the configured menu sounds, so review what callers hear")
			}
		}
	}
	if n := len(b.cfg.RingGroups); n > 0 {
		b.add("ring_groups", "", StatusApproximated,
			fmt.Sprintf("%d ring group(s): simultaneous/enterprise ring together, sequence/random/rollover ring one member at a time, then the timeout action runs; a member set to confirm is asked to press 1 (in a group that rings together, the first to pick up ends the ringing of the others, whatever they press); per-member delay, ringback, distinctive ring, caller-ID number prefixes and leaving the group with a key are not reproduced; TwiML caps a <Dial> at 10 targets, so a larger group rings in rounds of 10", n))
	}
	for _, g := range b.cfg.RingGroups {
		if len(g.NotCarriedOut) > 0 {
			b.add("ring_groups", g.Extension+"-"+g.Name, StatusNotMigratable,
				"the group uses, and fusion-runtime does not carry out: "+strings.Join(g.NotCarriedOut, ", "))
		}
	}
	b.offlineMembers()
	b.insideMembers()
	if n := enabledCount(b.cfg.CallFlows, func(f model.CallFlow) bool { return f.Enabled }); n > 0 {
		b.add("call_flows", "", StatusApproximated,
			fmt.Sprintf("%d call flow(s) with live status toggles and PINs; the toggle state persists in the runtime's --state-file, or in PostgreSQL with --store=postgres (shared across instances), presence lamps are not reproduced", n))
	}
	if n := enabledCount(b.cfg.FollowMes, func(f model.FollowMe) bool { return f.Enabled }); n > 0 {
		b.add("follow_me", "", StatusApproximated,
			fmt.Sprintf("%d follow-me rule(s) ring their destinations simultaneously (a destination set to confirm is asked to press 1, but the first to pick up ends the ringing of the others; per-destination delay is not reproduced; destinations beyond Twilio's 10-target <Dial> cap ring in rounds of 10); *21 is honored only from the user's authenticated VoiceML device", n))
	}
	if n := enabledCount(b.cfg.CallBlocks, func(c model.CallBlock) bool { return c.Enabled }); n > 0 {
		detail := fmt.Sprintf("%d call block rule(s) applied where the call_block dialplan runs them; hold rejects the call instead of playing music, and blocked calls are not counted", n)
		if !runtime.RunsCallBlock(b.cfg.Dialplans) {
			detail = fmt.Sprintf("%d call block rule(s), but no enabled dialplan runs them (call_block is disabled, as FusionPBX ships it): nothing is blocked, on FusionPBX or after the migration", n)
		}
		b.add("call_block", "", StatusApproximated, detail)
	}
	if n := enabledCount(b.cfg.Conferences, func(c model.Conference) bool { return c.Enabled }); n > 0 {
		b.add("conferences", "", StatusApproximated,
			fmt.Sprintf("%d conference center(s): PIN entry selects the room and member type (moderator starts the room and ends it if set to, wait-mod, mute, max members, sounds, recording and its announcement) via <Dial><Conference> with domain-scoped room names; the callers' names and the number of members are not announced, profiles and conference controls are not reproduced, and with several moderators the first to leave ends the room, not the last", n))
		if names := runtime.ServerZoneConferences(b.cfg); len(names) > 0 {
			b.add("conferences", "", StatusManualFollowUp,
				fmt.Sprintf("rooms with a start or stop time open and close by the FusionPBX server's clock; start fusion-runtime with --default-tz <IANA zone of the old server, such as America/New_York, from timedatectl on it>, or they can do so at the wrong hour (conference center(s): %s)", strings.Join(names, ", ")))
		}
	}
	if names := b.accountCodeCenters(); len(names) > 0 {
		b.add("conferences", "", StatusManualFollowUp,
			fmt.Sprintf("the setting conference_center/account_code_enabled asks a moderator for an account code after the PIN and stores it with the center's rooms; fusion-runtime does not ask, and the moderator joins at once (conference center(s): %s)", strings.Join(names, ", ")))
	}
	if n := len(b.cfg.MusicOnHold); n > 0 {
		b.add("music_on_hold", "", StatusManualFollowUp,
			fmt.Sprintf("%d MOH playlist(s): fusion-runtime does not play hold music (VoiceML rings callers with ringback); audio files need media migration if a flow plays them", n))
	}
	if n := enabledCount(b.cfg.PINNumbers, func(p model.PINNumber) bool { return p.Enabled }); n > 0 {
		b.add("pin_numbers", "", StatusApproximated,
			fmt.Sprintf("%d PIN number(s) checked by the runtime's pin_number.lua equivalent (database, list and voicemail-password modes)", n))
	}
	boxes, greetings := b.voicemails()
	if n := len(boxes); n > 0 {
		var msgs, withEmail, withSMS, withTutorial int
		for _, v := range boxes {
			msgs += len(v.Messages)
			if strings.TrimSpace(v.MailTo) != "" {
				withEmail++
			}
			if strings.TrimSpace(v.SMSTo) != "" {
				withSMS++
			}
			if v.Tutorial {
				withTutorial++
			}
		}
		greets := len(greetings)
		detail := fmt.Sprintf("%d voicemail box(es), %d existing message(s) and %d greeting(s). Going-forward voicemail is Twilio's TwiML composition (greeting + <Record> + the account's recording storage)", n, msgs, greets)
		if greets == 0 {
			detail += "; no greeting audio found — a default <Say> greeting is used until one is recorded"
		}
		total, pending := voicemailAudio(boxes, greetings)
		switch {
		case total == 0:
			detail += "; no voicemail audio files to upload"
		case pending == 0:
			detail += fmt.Sprintf("; all %d audio file(s) uploaded by `fusion-migrate media` (migrated_url present)", total)
		default:
			detail += fmt.Sprintf("; %d of %d audio file(s) still need upload by `fusion-migrate media` (migrated_url missing)", pending, total)
			b.add("voicemail", "", StatusManualFollowUp,
				fmt.Sprintf("%d of %d voicemail audio file(s) (greetings, messages, mailbox names) are not uploaded yet; run `fusion-migrate media` before cutover, with --voicemail for the ones FusionPBX keeps in files — callers get the default greeting, and a message without audio only its transcription", pending, total))
		}
		b.add("voicemail", "", StatusMigrated, detail)
		b.add("voicemail", "", StatusApproximated,
			"greetings, recording limits, option keys, copies to other mailboxes and the *97 keys follow FusionPBX. A greeting recorded or chosen and a PIN changed in the advanced menu are kept in the runtime's state, not in runtime.json. Not available by phone: recording a name (nothing plays it), emailing a message, a new introduction when forwarding, the first-login tutorial and the deletion queue. A deleted message leaves the mailbox, but its recording stays in the account until it is deleted there")
		if withEmail > 0 {
			b.add("voicemail", "", StatusManualFollowUp,
				fmt.Sprintf("%d mailbox(es) have a voicemail_mail_to address: email delivery is the customer's own recording-callback wiring (as on Twilio, the migration does not send mail)", withEmail))
		}
		if withSMS > 0 {
			b.add("voicemail", "", StatusManualFollowUp,
				fmt.Sprintf("%d mailbox(es) have a voicemail_sms_to address: FusionPBX can text a new-message notice when voicemail/voicemail_to_sms is on (send_sms.lua); the migration does not send SMS, so wire a notification into the recording callback or forwarding", withSMS))
		}
		if withTutorial > 0 {
			b.add("voicemail", "", StatusManualFollowUp,
				fmt.Sprintf("%d mailbox(es) have voicemail_tutorial enabled: FusionPBX plays its setup tutorial on the next login (record a name, change the PIN, record a greeting); fusion-runtime opens the main menu instead", withTutorial))
		}
	}
	b.gateways()
	b.numberTranslations()
}

func (b *builder) numberTranslations() {
	enabled := 0
	for _, t := range b.cfg.NumberTranslations {
		if t.Enabled {
			enabled++
		}
	}
	if enabled > 0 {
		b.add("number_translations", "", StatusMigrated,
			fmt.Sprintf("%d number translation(s): applied by fusion-runtime where a dialplan uses the translate application or ${translate(...)}", enabled))
	}
}

func (b *builder) gateways() {
	unmapped := 0
	for _, g := range b.cfg.Gateways {
		if !g.Enabled {
			continue // FusionPBX does not load it
		}
		sid := b.cfg.Provisioned.ByocTrunks[g.UUID]
		if sid == "" {
			unmapped++
			continue
		}
		b.add("gateways", g.Name, StatusApproximated,
			"mapped by operator choice (map --map-gateway): outbound calls through it go over the BYOC trunk "+sid+". The carrier has to admit VoiceML's addresses, because VoiceML neither registers nor answers a password challenge; "+
				"it receives the number in E.164; and a call the trunk cannot place (unreachable, 5xx, 401, 403, …) goes out over VoiceML's carrier, before any other gateway of the bridge")
		b.add("gateways", g.Name, StatusManualFollowUp,
			"calls from the carrier do not come in over the trunk: port the numbers to VoiceML, or have the carrier send them to the domain's SIP address and admit its addresses with map --map-acl")
	}
	if unmapped > 0 {
		b.add("gateways", "", StatusManualFollowUp,
			fmt.Sprintf("%d SIP gateway(s): site decision required — calls through them go over VoiceML's carrier; map --map-gateway <name>=byoc keeps a carrier instead", unmapped))
	}
}

func (b *builder) queues() {
	for _, q := range b.cfg.Queues {
		name := q.Name
		if q.Extension != "" {
			name = q.Extension + "-" + q.Name
		}
		b.add("queues", name, StatusApproximated,
			fmt.Sprintf("call-center queue (strategy %q, %d agent(s)): VoiceML has no ACD, so fusion-runtime rings the available agents directly in tier order (ring-all together), round after round, until the queue's maximum wait is over, and then runs the timeout action; callers are not kept in order, and hold music, announcements, exit keys, wrap-up and the agents' delays and maximum of unanswered calls are not reproduced", q.Strategy, len(q.Agents)))
		b.queueAgents(name, q)
	}
}

// queueAgents names the agents a queue does not ring after the cutover.
// v_call_center_agents.agent_status is the choice in the agent's edit form:
// logging in and out changes mod_callcenter's own database, which no export
// has.
func (b *builder) queueAgents(name string, q model.Queue) {
	var away, noPIN []string
	for _, a := range q.Agents {
		switch strings.ToLower(strings.TrimSpace(a.Status)) {
		case "", "available", "available (on demand)": // as fusion-runtime takes them
			continue
		}
		away = append(away, fmt.Sprintf("%s (%s)", a.Name, strings.TrimSpace(a.Status)))
		if a.PIN == "" {
			noPIN = append(noPIN, a.Name)
		}
	}
	if len(away) == 0 {
		return
	}
	detail := "not available at the start, so the queue does not ring them: " + strings.Join(away, ", ")
	if len(away) == len(q.Agents) {
		detail = "nobody is available at the start, so callers reach no agent: " + strings.Join(away, ", ")
	}
	detail += ". This is the status of the agent's edit form in FusionPBX; the database does not have who is logged in today. " +
		"Each logs in by phone after the cutover (*22, or *23 to enter the agent's id; there is no web page for it), or set the status in the form before the export"
	if len(noPIN) > 0 {
		detail += "; without a PIN an agent cannot log in by phone, unless the dialplan sets agent_authorized=true: " + strings.Join(noPIN, ", ")
	}
	b.add("queues", name, StatusManualFollowUp, detail)
}

func (b *builder) accessControls() {
	for _, acl := range b.cfg.ACLs {
		sid := b.cfg.Provisioned.ACLs[acl.UUID]
		if sid != "" {
			b.add("access_controls", acl.Name, StatusMigrated,
				"mapped by operator choice (map --map-acl) to SIP-domain IP authentication as "+sid+"; listed addresses place calls without credentials, and as any extension they name as the caller")
			continue
		}
		b.add("access_controls", acl.Name, StatusManualFollowUp,
			fmt.Sprintf("switch-level ACL (default %q, %d node(s)) not mapped: VoiceML IP ACLs grant credential-free calling, so only map an ACL that lists trusted SIP peers (map --map-acl %s=<domain>); enforce the rest at the network edge",
				acl.Default, len(acl.Nodes)+len(acl.NodeDomains), acl.Name))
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

// voicemails returns the enabled mailboxes and the greetings, without those of
// disabled mailboxes, which neither FusionPBX nor fusion-runtime uses.
func (b *builder) voicemails() (boxes []model.Voicemail, greetings []model.VoicemailGreeting) {
	disabled := map[string]bool{} // domain|voicemail_id
	for _, box := range b.cfg.Voicemails {
		if box.Enabled {
			boxes = append(boxes, box)
		} else {
			disabled[box.DomainUUID+"|"+box.Extension] = true
		}
	}
	for _, g := range b.cfg.VoicemailGreetings {
		if g.Mailbox == "" || !disabled[g.DomainUUID+"|"+g.Mailbox] {
			greetings = append(greetings, g)
		}
	}
	return boxes, greetings
}

// voicemailAudio counts the voicemail audio (greetings, messages, and the
// introductions and mailbox names that exist) and how much of it lacks a
// media-store URL. FusionPBX may keep the audio in files, of which the
// database does not tell.
func voicemailAudio(boxes []model.Voicemail, greetings []model.VoicemailGreeting) (total, pending int) {
	count := func(url string) {
		total++
		if url == "" {
			pending++
		}
	}
	for _, g := range greetings {
		count(g.MigratedURL)
	}
	for _, box := range boxes {
		if box.NameFile != "" || box.NameURL != "" {
			count(box.NameURL)
		}
		for _, m := range box.Messages {
			count(m.MigratedURL)
			if m.IntroFile != "" || m.IntroURL != "" {
				count(m.IntroURL)
			}
		}
	}
	return total, pending
}

func (b *builder) mediaFeatures() {
	for _, m := range runtime.MissingSounds(b.cfg) {
		b.add("sounds", m.Sound, StatusManualFollowUp,
			fmt.Sprintf("callers will not hear it, or not all of it: it %s (used by %s)", m.Problem, strings.Join(m.UsedBy, ", ")))
	}
	if n := len(b.cfg.Phrases); n > 0 {
		b.add("phrases", "", StatusApproximated,
			fmt.Sprintf("%d phrase(s): recordings, FreeSWITCH prompts, spoken text and pauses play in order, pauses in whole seconds", n))
	}
	if usedBy := runtime.StreamedRecordings(b.cfg); len(usedBy) > 0 {
		b.add("recordings", "", StatusApproximated,
			fmt.Sprintf("a recording chosen as a destination plays from start to end: the keys to stop (*), restart (0), pause (5), rewind and skip (4, 6) and change volume or speed (1, 3, 7, 9) do nothing, because <Play> takes none (used in %s)", strings.Join(usedBy, ", ")))
	}
	n, uploaded := len(b.cfg.Recordings), 0
	for _, r := range b.cfg.Recordings {
		if r.MigratedURL != "" {
			uploaded++
		}
	}
	if uploaded < n {
		b.add("recordings", "", StatusManualFollowUp,
			fmt.Sprintf("%d of %d recording(s) in the library are not uploaded and will not play: run `fusion-migrate media`, with --recordings for the ones FusionPBX keeps in files", n-uploaded, n))
	}
	if uploaded > 0 {
		b.add("recordings", "", StatusMigrated,
			fmt.Sprintf("%d of %d recording(s) in the library uploaded (migrated_url in the IR)", uploaded, n))
	}
}

// gapDescriptions give known unmodeled tables a matrix-accurate reason
// instead of the generic "not modeled" line.
var gapDescriptions = map[string]string{
	"v_users":                      "portal user accounts: VoiceML has no per-extension user model",
	"v_extension_users":            "which portal users are assigned to an extension: VoiceML has no per-extension user model; calls are not affected",
	"v_ring_group_users":           "which portal users manage a ring group: VoiceML has no per-extension user model; calls are not affected",
	"v_conference_users":           "which portal users see a conference: VoiceML has no per-extension user model; calls are not affected",
	"v_conference_room_users":      "which portal users manage a conference room: VoiceML has no per-extension user model; calls are not affected",
	"v_conference_profiles":        "conference profiles (audio rate, energy level, the profile's own sounds): VoiceML runs every conference with its own settings",
	"v_conference_profile_params":  "conference profiles (audio rate, energy level, the profile's own sounds): VoiceML runs every conference with its own settings",
	"v_conference_controls":        "keys that callers press during a conference (mute, volume, …): no VoiceML counterpart",
	"v_conference_control_details": "keys that callers press during a conference (mute, volume, …): no VoiceML counterpart",
	"v_user_settings":              "portal user accounts: VoiceML has no per-extension user model",
	"v_user_groups":                "user groups: no VoiceML counterpart",
	"v_user_group_settings":        "user groups: no VoiceML counterpart",
	"v_device_vendors":             "vendor and function lists of the device editor: VoiceML Apps brings its own",
	"v_fax":                        "fax: no VoiceML counterpart (Twilio Fax is deprecated platform-side too)",
	"v_fax_files":                  "fax: no VoiceML counterpart",
	"v_fax_users":                  "fax: no VoiceML counterpart",
	"v_fax_logs":                   "fax: no VoiceML counterpart",
	"v_meetings":                   "video meetings (5.x): no VoiceML counterpart",
	"v_presentity":                 "presence state: not migrated; BLF of extension calls is served by VoiceML's SIP servers (Event: dialog, also between phones on different SIP servers; tested with test phones, not yet with a migrated phone), so check each migrated BLF key after cutover; online/offline presence, the operator panel and feature lamps (call flow, DND, parking, agent status) have no counterpart",
	"v_watchers":                   "presence state: not migrated; BLF of extension calls is served by VoiceML's SIP servers (Event: dialog, also between phones on different SIP servers; tested with test phones, not yet with a migrated phone), so check each migrated BLF key after cutover; online/offline presence, the operator panel and feature lamps (call flow, DND, parking, agent status) have no counterpart",
	"v_contacts":                   "contacts: not imported, the VoiceML apps use those of the device and desk phones lose them from their phone book; keep an export if they are needed",
	"v_contact_users":              "contacts: not imported, the VoiceML apps use those of the device and desk phones lose them from their phone book; keep an export if they are needed",
	"v_contact_groups":             "contacts: not imported, the VoiceML apps use those of the device and desk phones lose them from their phone book; keep an export if they are needed",
	"v_email_logs":                 "email logs/queue: no VoiceML counterpart",
	"v_emails":                     "email logs/queue: no VoiceML counterpart",
	"v_emergency_logs":             "emergency/911 logs (5.6+): no VoiceML counterpart",
	"v_sip_profiles":               "SIP profile tuning is platform-managed on VoiceML; customer-tunable subset lives on the SIP Domain",
	"v_sip_profile_settings":       "SIP profile tuning is platform-managed on VoiceML",
	"v_sip_profile_domains":        "SIP profile tuning is platform-managed on VoiceML",
	"v_streams":                    "internet radio offered as hold music and ringback: fusion-runtime does not play it",
	"v_xml_cdr":                    "call history: not imported, VoiceML starts its own; keep an export if it is needed",
	"v_xml_cdr_json":               "call history: not imported, VoiceML starts its own; keep an export if it is needed",
	"v_notifications":              "legacy notifications: VoiceML /v1/Alerts covers new notifications only",
	"v_call_broadcasts":            "call broadcast campaigns: not migrated; re-create them with POST /Calls + <Play>/<Say>",
	"v_registrations":              "live registration state, not configuration; devices re-REGISTER against their VoiceML credentials",
	"v_fifo":                       "FIFO queues: not carried out, a caller to one is answered and then the call ends; make each a ring group or a call-center queue before the export",
	"v_fifo_members":               "FIFO queues: not carried out; make their members those of a ring group or a call-center queue before the export",
	"v_call_recordings":            "call recording index: media follow-up (copy the files if history is needed)",
	"v_api_keys":                   "portal API keys: not migrated (credentials)",
	"v_database_transactions":      "audit trail: not migrated",
	"v_messages":                   "text messages: history not imported; keep an export if it is needed",
	"v_message_media":              "text messages: history not imported; keep an export if it is needed",
	"v_paging_groups":              "paging groups (5.7): not carried out, VoiceML does not make several phones answer by themselves",
	"v_paging_group_destinations":  "paging groups (5.7): not carried out, VoiceML does not make several phones answer by themselves",
	"v_bridges":                    "list of dial strings to choose from as a destination: whatever uses one has a copy of it, which is migrated there",
	"v_sofia_global_settings":      "SIP stack settings: platform-managed on VoiceML",
	"v_settings":                   "how the FusionPBX server reaches FreeSWITCH: not needed on VoiceML",

	"v_device_vendor_functions":       "vendor and function lists of the device editor: VoiceML Apps brings its own",
	"v_device_vendor_function_groups": "vendor and function lists of the device editor: VoiceML Apps brings its own",

	"v_apps":                    fusionPortal,
	"v_countries":               fusionPortal,
	"v_dashboard":               fusionPortal,
	"v_dashboard_groups":        fusionPortal,
	"v_dashboards":              fusionPortal,
	"v_dashboard_widgets":       fusionPortal,
	"v_dashboard_widget_groups": fusionPortal,
	"v_databases":               fusionPortal,
	"v_groups":                  fusionPortal,
	"v_group_permissions":       fusionPortal,
	"v_permissions":             fusionPortal,
	"v_languages":               fusionPortal,
	"v_menus":                   fusionPortal,
	"v_menu_items":              fusionPortal,
	"v_menu_item_groups":        fusionPortal,
	"v_menu_languages":          fusionPortal,
	"v_modules":                 fusionPortal,
	"v_services":                fusionPortal,
	"v_themes":                  fusionPortal,
	"v_theme_settings":          fusionPortal,
}

// fusionPortal is for the tables behind FusionPBX's own web pages and server.
const fusionPortal = "FusionPBX's own web portal and server: not needed on VoiceML; calls are not affected"

// warnings lists the model-time findings (e.g. dialplan regexes neither
// engine can compile) as follow-ups: each changes runtime behavior.
func (b *builder) warnings() {
	for _, w := range b.cfg.Warnings {
		b.add(w.Feature, w.ObjectID, StatusManualFollowUp, w.Detail)
	}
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
	// PARTIAL tables of docs/mapping-matrix.md are approximated, per the
	// package status contract. They have no migrated output of their own,
	// but VoiceML carries the same function with documented differences.
	partialTables := map[string]bool{
		"v_notifications":        true,
		"v_sip_profiles":         true,
		"v_sip_profile_settings": true,
		"v_sip_profile_domains":  true,
	}
	for _, u := range tables {
		table := u.Table
		status := StatusNotMigratable
		reason := u.Reason
		if desc, ok := gapDescriptions[table]; ok {
			reason = desc + " — " + reason
			// Approximated/partial tables are follow-ups, not dead ends;
			// those the matrix calls PARTIAL are approximated.
			switch {
			case partialTables[table]:
				status = StatusApproximated
			case strings.Contains(desc, "approximated") || strings.Contains(desc, "keep an export") ||
				strings.Contains(desc, "re-create") || strings.Contains(desc, "re-express") ||
				strings.Contains(desc, "media follow-up") || strings.Contains(desc, "re-REGISTER"):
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
