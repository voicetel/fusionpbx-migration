package runtime

import (
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Numbers of VoiceML's carrier. The second reads back the emergency address
// registered for the calling number, as 933 does elsewhere.
const (
	emergencyNumber       = "911"
	emergencyAddressCheck = "922"
)

// carrierServiceNumber is a normalized number as VoiceML's carrier knows it.
// A FusionPBX route can add the 1 that its own carrier wanted.
func carrierServiceNumber(n string) string {
	switch n {
	case "1911":
		return emergencyNumber
	case "933", "1933":
		return emergencyAddressCheck
	}
	return n
}

// stepCallerID is the caller ID of a dial step. VoiceML refuses a phone's
// call to a number without one, and with it the phones that ring in the same
// step. FusionPBX's 911 route sets none for an extension that has no emergency
// number, and its ring groups and follow-me present the outbound number of an
// extension that calls them: such a step presents a number of the extension.
// VoiceML treats a carrier's call to the SIP domain the same way; forwarded
// outside, it presents the number that was called.
func (e *exec) stepCallerID(job *dialJob, st dialStep) string {
	callerID := job.CallerID
	if st.CallerID != "" {
		callerID = st.CallerID
	}
	if e.call.Caller == nil && strings.HasPrefix(callerID, "+") && callerID == e.vars.normalizeNumber(e.call.CallerIDNumber) {
		// A call from outside that goes out again with the number it came from,
		// as FusionPBX's call forwarding has it. VoiceML passes that number on by
		// itself, and refuses it as a caller ID that was asked for.
		callerID = ""
	}
	if strings.HasPrefix(callerID, "+") {
		return callerID
	}
	if callerID != "" && !strings.EqualFold(callerID, "anonymous") {
		// VoiceML refuses a caller ID that is not a number of the account, for a
		// phone as well: a text such as _undef_ or Unknown, and an extension's
		// number, which FusionPBX has in effective_caller_id_number. Without
		// one a phone sees the caller's own.
		if callerID != e.call.CallerIDNumber {
			e.note("caller ID %q is not an outside number: not presented", callerID)
		}
		callerID = ""
	}
	for _, l := range st.Legs {
		// A BYOC trunk's number is still as the route wrote it.
		if n := carrierServiceNumber(l.Target); l.Kind != "number" || n != emergencyNumber && n != emergencyAddressCheck {
			continue
		}
		n := emergencyCallerID(e.vars)
		if n != "" {
			e.note("call to %s without a caller ID: presenting the extension's own number", l.Target)
			return n
		}
		e.note("call to %s: the extension has no number to present; VoiceML refuses the call", l.Target)
		return callerID
	}
	if e.private() {
		return callerID
	}
	if e.numberless(callerID) && slices.ContainsFunc(st.Legs, func(l leg) bool { return l.Kind == "number" && l.Byoc == "" }) {
		// VoiceML's carrier takes no call without a number (#102), so a forwarded
		// one presents the number that was called.
		if n := e.vars.normalizeNumber(partyNumber(e.call.To)); strings.HasPrefix(n, "+") {
			return n
		}
	}
	calledUser, _, viaSIP := splitSIPURI(e.call.To)
	if e.call.Caller == nil && !viaSIP || !slices.ContainsFunc(st.Legs, func(l leg) bool { return l.Kind == "number" }) {
		return callerID
	}
	if e.call.Caller == nil {
		// A carrier's call to the SIP domain, forwarded outside.
		if n := e.vars.normalizeNumber(calledUser); strings.HasPrefix(n, "+") {
			return n
		}
	}
	if n := firstNumber(e.vars, outboundNumberVars...); n != "" {
		return n
	}
	e.note("%s calls an outside number and has none to present; VoiceML refuses the call", e.call.CallerIDNumber)
	return callerID
}

// numberless tells whether a call from outside has no number to pass on, and
// the dialplan gives it none. One let in by disa.lua gets the DISA caller ID or
// reaches no telephone number (see sanctionedSteps).
func (e *exec) numberless(callerID string) bool {
	if e.call.Caller != nil || strings.ContainsAny(e.call.CallerIDNumber, "123456789") {
		return false
	}
	if through, _ := e.vars.Get("disa_outbound"); isTrue(through) {
		return false
	}
	return callerID == "" || strings.EqualFold(callerID, e.call.CallerIDNumber)
}

// EmergencyCallerID is the number an extension's 911 calls present, "" when
// neither it nor the site has one.
func EmergencyCallerID(cfg *model.Config, x *model.Extension) string {
	return emergencyCallerID(callerIDVars(cfg, x))
}

// OutboundCallerID is the number an extension's other outside calls present
// where the route takes it from the extension, as FusionPBX's routes do.
func OutboundCallerID(cfg *model.Config, x *model.Extension) string {
	return firstNumber(callerIDVars(cfg, x), outboundNumberVars...)
}

// outboundNumberVars hold the number an extension presents outside.
var outboundNumberVars = []string{"outbound_caller_id_number", "default_outbound_caller_id_number"}

// callerIDVars are the variables on a call from the extension that a caller
// ID can come from.
func callerIDVars(cfg *model.Config, x *model.Extension) *Vars {
	return NewVars(x.Vars, nil, cfg.Variables)
}

func emergencyCallerID(v *Vars) string {
	return firstNumber(v, "emergency_caller_id_number", "default_emergency_caller_id_number",
		"outbound_caller_id_number", "default_outbound_caller_id_number")
}

// firstNumber is the first of the variables that has an outside number. Its
// value may refer to another variable, $${main_number}.
func firstNumber(v *Vars, names ...string) string {
	for _, name := range names {
		if n := v.normalizeNumber(v.variable(name, 0)); strings.HasPrefix(n, "+") {
			return n
		}
	}
	return ""
}
