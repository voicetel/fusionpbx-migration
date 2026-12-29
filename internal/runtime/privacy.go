package runtime

import (
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// withheld is the caller ID of a call whose caller hides the number. VoiceML
// sends it to phones and over a BYOC trunk without the number.
const withheld = "anonymous"

// actPrivacy is the privacy application, which can hide the name alone.
func (e *exec) actPrivacy(data string) {
	switch data = strings.ToLower(strings.TrimSpace(data)); {
	case data == "full" || data == "number" || isTrue(data):
		e.sess.Private = true
	case data == "name":
		e.sess.Nameless = true
	case data == "no" || data == "false" || data == "off" || data == "0":
		e.sess.Private, e.sess.Nameless = false, false
	}
}

// private tells whether the caller asked to hide the number: with *67, or as
// the DISA dialplan has it.
func (e *exec) private() bool {
	if e.sess.Private {
		return true
	}
	header, _ := e.vars.Get("sip_h_Privacy")
	return hidesNumber("sip_h_Privacy", header)
}

func hidesNumber(name, value string) bool {
	return strings.EqualFold(name, "sip_h_Privacy") &&
		slices.Contains(strings.Split(strings.ToLower(strings.TrimSpace(value)), ";"), "id")
}

// withhold makes the steps present no number. VoiceML's own carrier takes no
// such call (checked live, #102), and showing the number instead would break
// what the caller was promised, so numbers that would go that way are left
// out. An emergency call always presents its number.
func withhold(steps []dialStep) []dialStep {
	var out []dialStep
	for _, st := range steps {
		if !slices.ContainsFunc(st.Legs, isEmergency) {
			st.CallerID = withheld
			st.Legs = slices.DeleteFunc(slices.Clone(st.Legs), func(l leg) bool { return l.Kind == "number" && l.Byoc == "" })
			if len(st.Legs) == 0 {
				continue
			}
		}
		out = append(out, st)
	}
	return out
}

func isEmergency(l leg) bool {
	n := carrierServiceNumber(l.Target)
	return l.Kind == "number" && (n == emergencyNumber || n == emergencyAddressCheck)
}

// refusePrivate tells the caller why the call is not placed.
func (e *exec) refusePrivate() {
	e.note("the caller hides the number and VoiceML's carrier takes no such call; it is not placed")
	e.vars.Set("originate_disposition", "OUTGOING_CALL_BARRED")
	e.add(Say("Your call was not placed, because your number cannot be hidden on this line.", "", ""))
	e.hangup()
}

// WithheldCallerID lists where callers get their number hidden.
func WithheldCallerID(cfg *model.Config) (usedBy []string) {
	eachAction(cfg, func(app, data, where string) {
		hides := false
		switch app = strings.ToLower(strings.TrimSpace(app)); app {
		case "privacy":
			d := strings.ToLower(strings.TrimSpace(data))
			hides = d == "full" || d == "number" || isTrue(d)
		case "set", "export":
			name, value, _ := strings.Cut(strings.TrimSpace(data), "=")
			hides = name == "privacy" && isTrue(value) || hidesNumber(name, value)
		}
		if hides && !slices.Contains(usedBy, where) {
			usedBy = append(usedBy, where)
		}
	})
	return usedBy
}
