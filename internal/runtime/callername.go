package runtime

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
)

// The name that called phones show: <Dial callerDisplayName>. Without it
// VoiceML passes the caller's own name on.

// callerName is the name of the caller profile. mod_sofia takes the user of the
// From address, the number, for a caller who sends no name.
func (c *Call) callerName() string { return cmp.Or(c.CallerIDName, c.CallerIDNumber) }

// dialCallerName is the name a dialplan, a menu, a group or the caller's
// directory entry sets for the called legs, in FreeSWITCH's order: an exported
// origination_caller_id_name, else effective_caller_id_name.
func (e *exec) dialCallerName() string {
	if name := e.exported(originationName); name != "" {
		return name
	}
	name, _ := e.vars.Get("effective_caller_id_name")
	return name
}

// stepCallerName is the name a dial step presents beside callerID, "" for none. A <Dial> has
// one for all its targets. The scripts of ring groups and follow-me send a
// telephone number the outbound name of an extension that calls, not the one
// its colleagues see, so a step that rings such a number presents that.
// VoiceML drops the name of a caller from outside when it gets a caller ID, so
// that call brings its own name.
func (e *exec) stepCallerName(job *dialJob, st dialStep, callerID string) string {
	if e.private() || e.sess.Nameless {
		return ""
	}
	name := cmp.Or(st.CallerName, job.CallerName)
	if job.Kind != "bridge" && slices.ContainsFunc(st.Legs, func(l leg) bool { return l.Kind == "number" }) {
		switch {
		case job.OutsideName != "":
			name = job.OutsideName
		case e.call.Caller != nil:
			name, _ = e.vars.Get("outbound_caller_id_name")
		}
	}
	if name == "" && e.call.Caller == nil && callerID != "" {
		name = e.call.CallerIDName
	}
	return presentableName(name)
}

// presentableName is name as VoiceML takes it, "" for one that it would refuse
// with the warning 13259 and for FreeSWITCH's _undef_, which is none.
func presentableName(name string) string {
	name = strings.TrimSpace(xmlText(name))
	if n := len(utf16.Encode([]rune(name))); n < 2 || n > 255 || name == "_undef_" || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return name
}
