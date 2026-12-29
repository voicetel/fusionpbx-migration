package runtime

import (
	"fmt"
	"net/textproto"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// skippedApps are FreeSWITCH applications the runtime knows and does not
// carry out, with what is missing after the migration. An empty text means
// that nobody notices.
var skippedApps = map[string]string{
	"api": "", "bgsystem": "", "break": "", "curl": "", "db": "", "esl": "", "eval": "", "event": "",
	"expr": "", "info": "", "jitterbuffer": "", "presence": "", "sched_broadcast": "",
	"send_display": "", "set_audio_level": "", "set_profile_var": "", "set_user": "", "show": "",
	"start_dtmf": "", "stop_dtmf": "", "spandsp_start_dtmf": "", "system": "", "undef": "",
	"unbind_digit_action": "", "digit_action_set_realm": "", "unbind_meta_app": "",

	"att_xfer":          "attended transfer by a feature code: transfer from the phone instead",
	"bind_digit_action": "feature codes dialled during a call (transfer, recording on demand): <Dial> does not report keys pressed while it is connected",
	"bind_meta_app":     "feature codes dialled during a call: <Dial> does not report keys pressed while it is connected",
	"call_limit":        "limits on simultaneous calls are not enforced",
	"limit":             "limits on simultaneous calls are not enforced",
	"callgroup":         "no counterpart",
	"group":             "no counterpart",
	"deflect":           "the call is not handed back to the carrier",
	"delay_echo":        "echo test",
	"echo":              "echo test",
	"displace":          "no sound is mixed into a call",
	"displace_session":  "no sound is mixed into a call",
	"eavesdrop":         "listening in on a call",
	"three_way":         "listening in on a call",
	"fifo":              "FIFO queues and call parking",
	"park":              "call parking",
	"unpark":            "call parking",
	"valet_park":        "call parking",
	"intercept":         "picking up another phone's call",
	"uuid_bridge":       "picking up another phone's call",
	"multicast":         "paging",
	"page":              "paging",
	"nibblebill":        "prepaid billing",
	"redirect_socket":   "an external program controls the call",
	"socket":            "an external program controls the call",
	"rxfax":             "fax",
	"t38_gateway":       "fax",
	"txfax":             "fax",
	"sched_api":         "timed actions during a call",
	"sched_hangup":      "timed actions during a call",
	"sched_transfer":    "timed actions during a call",
	"tone_detect":       "tone detection",
	"voicemail_check":   "FreeSWITCH's own voicemail; FusionPBX's app.lua voicemail works",
}

// skippedScripts say the same of FusionPBX's Lua scripts, by a part of the
// command line. The first match counts.
var skippedScripts = []struct{ part, missing string }{
	{"app.lua caller_id", "caller ID names from the contacts"},
	{"app.lua emergency", "the e-mail and the log entry of an emergency call; the call itself goes out"},
	{"app.lua is_local", "calls to a number of another domain leave over the carrier"},
	{"app.lua provision", "assigning a desk phone by feature code; use VoiceML Apps"},
	{"app.lua speed_dial", "speed dial codes of the contacts"},
	{"app.lua valet_park", "call parking"},
	{"ring_groups/resources/scripts/call_forward.lua", "ring groups cannot be forwarded by phone"},
	{"directory.lua", "the dial-by-name directory"},
	{"eavesdrop.lua", "listening in on a call"},
	{"emergency_calls.lua", "the list of recent emergency calls"},
	{"extension_queue.lua", "FIFO queues and call parking"},
	{"intercept", "picking up another phone's call"},
	{"page.lua", "paging"},
	{"recordings.lua", "recording a prompt by phone"},
	{"transfer2.lua", "feature codes dialled during a call"},
	{"wakeup.lua", "wake-up calls"},
}

// Skipped is an application or script that the configuration uses and the
// runtime does not carry out.
type Skipped struct {
	Name    string // "fifo", "lua disa.lua"
	Missing string // what is missing after the migration
	UsedBy  []string
}

// skippedList collects what is skipped, by name.
type skippedList []Skipped

func (l *skippedList) add(name, missing, usedBy string) {
	i := slices.IndexFunc(*l, func(s Skipped) bool { return s.Name == name })
	if i < 0 {
		i, *l = len(*l), append(*l, Skipped{Name: name, Missing: missing})
	}
	if !slices.Contains((*l)[i].UsedBy, usedBy) {
		(*l)[i].UsedBy = append((*l)[i].UsedBy, usedBy)
	}
}

func (l skippedList) sorted() []Skipped {
	for _, s := range l {
		slices.Sort(s.UsedBy)
	}
	slices.SortFunc(l, func(a, b Skipped) int { return strings.Compare(a.Name, b.Name) })
	return l
}

// eachAction visits the actions of enabled dialplans and enabled call flows,
// and of IVR options, enabled mailboxes' options and ring groups. A disabled call flow never runs (its
// dialplan is disabled and actCallFlow refuses it), so its destinations are
// left out as disabled dialplans' are. An IVR option whose action is unknown
// has app "".
func eachAction(cfg *model.Config, visit func(app, data, usedBy string)) {
	for _, dp := range cfg.Dialplans {
		for _, d := range dp.Details {
			if dp.Enabled && d.Enabled && (d.Tag == "action" || d.Tag == "anti-action") {
				visit(d.Type, d.Data, fmt.Sprintf("dialplan %q", dp.Name))
			}
		}
	}
	for _, m := range cfg.IVRMenus {
		for _, opt := range m.Options {
			app, data := resolveIVROption(opt)
			if app == "" {
				data = opt.Action
			}
			visit(app, data, fmt.Sprintf("IVR menu %q option %q", m.Name, opt.Digits))
		}
	}
	for _, box := range cfg.Voicemails {
		if !box.Enabled {
			continue // takes no message
		}
		for _, o := range box.Options {
			if app, data := vmOptionAction(o); app != "" {
				visit(app, data, mailboxOption(box, o))
			}
		}
	}
	for _, f := range cfg.CallFlows {
		if !f.Enabled {
			continue
		}
		usedBy := fmt.Sprintf("call flow %q destination", f.Name)
		visit(f.FirstDestApp, f.FirstDestData, usedBy)
		visit(f.AltDestApp, f.AltDestData, usedBy)
	}
	for _, g := range cfg.RingGroups {
		visit(g.TimeoutApp, g.TimeoutData, fmt.Sprintf("ring group %q timeout destination", g.Name))
	}
}

// mailboxOption names a mailbox's option in the report.
func mailboxOption(box model.Voicemail, o model.VoicemailOption) string {
	return fmt.Sprintf("voicemail %q option %q", box.Extension, o.Digits)
}

// SkippedActions lists what the places eachAction visits use and the runtime
// skips, sorted by name.
func SkippedActions(cfg *model.Config) []Skipped {
	var out skippedList
	eachAction(cfg, func(app, data, usedBy string) {
		switch app {
		case "menu-top", "menu-exit", "menu-sub", "menu-play-sound": // of an IVR option
		case "":
			if data = strings.TrimSpace(data); strings.HasPrefix(usedBy, "IVR menu") && data != "" {
				out.add(data, "an IVR action the runtime does not know", usedBy)
			}
		default:
			if name, missing, skipped := skippedAction(app, data); skipped {
				out.add(name, missing, usedBy)
			}
		}
	})
	return out.sorted()
}

// sipHeader is what FreeSWITCH calls the variables that become headers of the
// INVITE to the called party.
const sipHeader = "sip_h_"

// lostHeaders say what a phone does with a header. An empty text
// means that nothing is lost: the runtime carries the header out, VoiceML
// writes its own, or it only serves FusionPBX's billing.
var lostHeaders = map[string]string{
	"Alert-Info":          "the distinctive ring: phones ring as for any other call",
	"Call-Info":           "phones do not answer by themselves (intercom)",
	"Privacy":             "",
	"P-Asserted-Identity": "",
	"Accountcode":         "",
	"X-Accountcode":       "",
}

// LostHeaders lists the SIP headers that the same places set for the called
// party and the runtime does not send, sorted by name. VoiceML takes no
// Alert-Info or Call-Info in a <Sip>.
func LostHeaders(cfg *model.Config) []Skipped {
	var out skippedList
	eachAction(cfg, func(app, data, usedBy string) {
		if app = strings.ToLower(strings.TrimSpace(app)); app != "set" && app != "export" {
			return
		}
		name, value, _ := strings.Cut(strings.TrimSpace(data), "=")
		name = calledLegName(strings.TrimSpace(name))
		if len(name) <= len(sipHeader) || !strings.EqualFold(name[:len(sipHeader)], sipHeader) || strings.TrimSpace(value) == "" {
			return // an empty value removes the header
		}
		header := textproto.CanonicalMIMEHeaderKey(name[len(sipHeader):]) // one row for all spellings
		missing, known := lostHeaders[header]
		if !known {
			missing = "whatever reads the header at the phone does not get it"
		}
		if missing != "" {
			out.add(header, missing, usedBy)
		}
	})
	return out.sorted()
}

// StreamedRecordings lists where streamfile.lua plays a recording to a caller,
// whom FusionPBX lets rewind, pause and stop it by phone.
func StreamedRecordings(cfg *model.Config) (usedBy []string) {
	eachAction(cfg, func(app, data, where string) {
		if _, ok := streamedFile(data); ok && strings.EqualFold(strings.TrimSpace(app), "lua") && !slices.Contains(usedBy, where) {
			usedBy = append(usedBy, where)
		}
	})
	return usedBy
}

// UnresolvedCalls lists the API calls, ${name(…)} or ${name …}, that the same
// places and the dialplans' conditions use and the runtime leaves as they
// are, sorted by name. Those of skipped actions are not in it.
func UnresolvedCalls(cfg *model.Config) []Skipped {
	var out skippedList
	// The runtime does not know who is registered: what it makes of
	// sofia_contact and group_call is good for a bridge only.
	check := func(s, missing, usedBy string, condition bool) {
		for _, name := range apiCalls(s) {
			if !evaluatedAPIs[name] || condition && (name == "sofia_contact" || name == "group_call") {
				out.add(name, missing, usedBy)
			}
		}
	}
	for _, dp := range cfg.Dialplans {
		for _, d := range dp.Details {
			if dp.Enabled && d.Enabled && d.Tag == "condition" {
				check(d.Type+"\n"+d.Data, "a condition on it does not match", fmt.Sprintf("dialplan %q", dp.Name), true)
			}
		}
	}
	eachAction(cfg, func(app, data, usedBy string) {
		if _, _, skipped := skippedAction(app, data); !skipped && appHandlers[strings.ToLower(strings.TrimSpace(app))] != nil {
			check(data, "an action gets the text instead of its result", usedBy, false)
		}
	})
	return out.sorted()
}

// apiCalls returns the names of the API calls in s, nested ones included.
func apiCalls(s string) (names []string) {
	for {
		start := strings.Index(s, "${")
		if start < 0 {
			return names
		}
		end := closingBrace(s, start+2)
		if end < 0 {
			return names
		}
		inner := s[start+2 : end]
		if sep := strings.IndexAny(inner, " ("); sep > 0 {
			names = append(names, inner[:sep])
		}
		names = append(names, apiCalls(inner)...)
		s = s[end+1:]
	}
}

// RunsCallBlock reports whether an enabled dialplan runs the call block script.
func RunsCallBlock(dialplans []model.Dialplan) bool {
	for _, dp := range dialplans {
		for _, d := range dp.Details {
			if dp.Enabled && d.Enabled && strings.EqualFold(strings.TrimSpace(d.Type), "lua") &&
				(d.Tag == "action" || d.Tag == "anti-action") && strings.Contains(strings.ToLower(d.Data), "call_block") {
				return true
			}
		}
	}
	return false
}

func skippedAction(app, data string) (name, missing string, skipped bool) {
	app = strings.ToLower(strings.TrimSpace(app))
	switch {
	case app == "":
		return "", "", false
	case app == "lua" && luaHandler(data) == nil:
		script := strings.ToLower(strings.TrimSpace(data))
		for _, s := range skippedScripts {
			if strings.Contains(script, s.part) {
				return "lua " + strings.Replace(s.part, "/resources/scripts/", "/", 1), s.missing, s.missing != ""
			}
		}
		words := strings.Fields(script)
		if len(words) > 1 && words[0] == "app.lua" { // runs the script of that name
			return "lua " + words[0] + " " + words[1], "a script the runtime does not know", true
		}
		script, _, _ = strings.Cut(script, " ")
		return "lua " + script, "a script the runtime does not know", true
	case appHandlers[app] != nil:
		return "", "", false
	}
	missing, known := skippedApps[app]
	if !known {
		missing = "an application the runtime does not know"
	}
	return app, missing, missing != ""
}
