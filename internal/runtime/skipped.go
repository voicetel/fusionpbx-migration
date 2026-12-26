package runtime

import (
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// skippedApps are FreeSWITCH applications the runtime knows and does not
// carry out, with what is missing after the migration. An empty text means
// that nobody notices.
var skippedApps = map[string]string{
	"api": "", "bgsystem": "", "break": "", "curl": "", "db": "", "esl": "", "eval": "", "event": "",
	"expr": "", "hash": "", "info": "", "jitterbuffer": "", "presence": "", "sched_broadcast": "",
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
	"privacy":           "the caller ID is not withheld",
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

// Skipped is an application or script that dialplans use and the runtime
// does not carry out.
type Skipped struct {
	Name      string // "fifo", "lua disa.lua"
	Missing   string // what is missing after the migration
	Dialplans []string
}

// SkippedActions lists what the enabled dialplans use and the runtime skips,
// sorted by name.
func SkippedActions(dialplans []model.Dialplan) []Skipped {
	found := map[string]*Skipped{}
	for _, dp := range dialplans {
		if !dp.Enabled {
			continue
		}
		for _, d := range dp.Details {
			if !d.Enabled || d.Tag != "action" && d.Tag != "anti-action" {
				continue
			}
			name, missing, skipped := skippedAction(d)
			if !skipped {
				continue
			}
			s := found[name]
			if s == nil {
				s = &Skipped{Name: name, Missing: missing}
				found[name] = s
			}
			if !slices.Contains(s.Dialplans, dp.Name) {
				s.Dialplans = append(s.Dialplans, dp.Name)
			}
		}
	}
	out := make([]Skipped, 0, len(found))
	for _, s := range found {
		slices.Sort(s.Dialplans)
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Skipped) int { return strings.Compare(a.Name, b.Name) })
	return out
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

func skippedAction(d model.DialplanDetail) (name, missing string, skipped bool) {
	app := strings.ToLower(strings.TrimSpace(d.Type))
	switch {
	case app == "":
		return "", "", false
	case app == "lua" && luaHandler(d.Data) == nil:
		script := strings.ToLower(strings.TrimSpace(d.Data))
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
