package runtime

import (
	"cmp"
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
// call to a number without one, and FusionPBX's 911 route sets none for an
// extension that has no emergency number: such a call presents another number
// of the extension instead.
func (e *exec) stepCallerID(job *dialJob, st dialStep) string {
	if strings.HasPrefix(job.CallerID, "+") {
		return job.CallerID
	}
	for _, l := range st.Legs {
		// A BYOC trunk's number is still as the route wrote it.
		if n := carrierServiceNumber(l.Target); l.Kind != "number" || n != emergencyNumber && n != emergencyAddressCheck {
			continue
		}
		n := emergencyCallerID(func(name string) string { v, _ := e.vars.Get(name); return v })
		if n != "" {
			e.note("call to %s without a caller ID: presenting the extension's own number", l.Target)
			return n
		}
		e.note("call to %s: the extension has no number to present; VoiceML refuses the call", l.Target)
	}
	return job.CallerID
}

// EmergencyCallerID is the number an extension's 911 calls present, "" when
// neither it nor the site has one.
func EmergencyCallerID(cfg *model.Config, x *model.Extension) string {
	return emergencyCallerID(func(name string) string { return cmp.Or(x.Vars[name], cfg.Variables[name]) })
}

// OutboundCallerID is the number an extension's other outside calls present
// where the route takes it from the extension, as FusionPBX's routes do.
func OutboundCallerID(cfg *model.Config, x *model.Extension) string {
	return firstNumber(func(name string) string { return cmp.Or(x.Vars[name], cfg.Variables[name]) },
		"outbound_caller_id_number", "default_outbound_caller_id_number")
}

func emergencyCallerID(get func(string) string) string {
	return firstNumber(get, "emergency_caller_id_number", "default_emergency_caller_id_number",
		"outbound_caller_id_number", "default_outbound_caller_id_number")
}

func firstNumber(get func(string) string, names ...string) string {
	for _, name := range names {
		if n := normalizeNumber(get(name)); strings.HasPrefix(n, "+") {
			return n
		}
	}
	return ""
}
