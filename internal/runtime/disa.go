package runtime

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"
)

// disaPinMatches compares the entered digits with the configured PIN in
// constant time: the SHA-256 digests are equal-length, so probing the prompt
// leaks neither the PIN nor how long a matched prefix is.
func disaPinMatches(digits, pin string) bool {
	d := sha256.Sum256([]byte(digits))
	p := sha256.Sum256([]byte(pin))
	return subtle.ConstantTimeCompare(d[:], p[:]) == 1
}

// disa.lua: a caller enters a PIN and a number, and the call goes on as if
// it had been dialled inside. Its options are channel variables.

// disaVar returns an option, or def when the dialplan does not set it.
func (e *exec) disaVar(name, def string) string {
	if v, _ := e.vars.Get(name); strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (e *exec) actDISA() {
	e.add(Pause(2))
	if greeting := e.disaVar("sound_greeting", ""); greeting != "" {
		e.playMedia(&e.verbs, greeting)
	}
	if e.disaVar("pin_number", "") != "" {
		e.sess.Pending = &pending{Kind: "disa", Ref: "pin"}
		e.disaPrompt()
		return
	}
	if e.call.Caller == nil && e.disaVar("predefined_destination", "") == "" {
		// FusionPBX lets anyone who calls dial out here.
		e.note("disa.lua: no pin_number is set; a call from outside is not let through")
		e.hangup()
		return
	}
	e.disaDestination()
}

// disaDestination goes on to the number: a set one, or one asked for.
func (e *exec) disaDestination() {
	e.sess.Pending = nil
	if to := e.disaVar("predefined_destination", ""); to != "" {
		e.disaDial(to)
		return
	}
	e.sess.Pending = &pending{Kind: "disa", Ref: "destination"}
	e.disaPrompt()
}

// disaPrompt asks for the PIN or the number.
func (e *exec) disaPrompt() {
	digits, sound := atoiOr(e.disaVar("digit_max_length", ""), 11), e.disaVar("sound_extension", "phrase:ivr-enter_destination_telephone_number")
	if e.sess.Pending.Ref == "pin" {
		digits, sound = len(e.disaVar("pin_number", ""))+1, e.disaVar("sound_pin", "phrase:ivr-please_enter_pin_followed_by_pound")
	}
	timeout := (max(atoiOr(e.disaVar("digit_timeout", ""), 5000), 1000) + 999) / 1000
	e.askDigits("disa.lua", digits, timeout, sound)
}

// resumeDISA handles the digits. Too few of them are asked for again; a
// wrong PIN ends the call at once, as in the script.
func (e *exec) resumeDISA(digits string) {
	p := e.sess.Pending
	pin := e.disaVar("pin_number", "")
	least, tries := atoiOr(e.disaVar("digit_min_length", ""), 7), "extension_tries"
	if p.Ref == "pin" {
		least, tries = len(pin), "pin_tries"
	}
	complete := isDigitString(digits) && len(digits) >= least
	if !complete && p.Tries < atoiOr(e.disaVar(tries, e.disaVar("max_tries", "")), 3) {
		e.disaPrompt()
		return
	}
	switch {
	case p.Ref == "pin" && complete && disaPinMatches(digits, pin):
		e.add(Pause(1))
		e.disaDestination()
	case p.Ref == "pin":
		e.note("disa.lua: wrong PIN from %q", e.call.CallerIDNumber)
		e.playMedia(&e.verbs, "phrase:ivr-pin_or_extension_is-invalid")
		e.playMedia(&e.verbs, "phrase:voicemail_goodbye")
		e.hangup()
	case complete:
		e.disaDial(digits)
	default:
		e.disaDial(e.disaVar("fallback_destination", ""))
	}
}

// disaCallerID resolves the caller ID the authenticated caller presents: the
// DISA dialplan's outbound caller ID, else the caller ID of the extension
// behind the DISA number (a *3472 feature code belongs to extension 3472
// when one exists).
func (e *exec) disaCallerID() (name, number string) {
	// Only what the dialplan or the extension sets is read: the channel's
	// caller_id_number and caller_id_name are the caller's own identity,
	// and reading them would present a number the site never sanctioned.
	name = e.disaVar("outbound_caller_id_name", "")
	number = e.disaVar("outbound_caller_id_number", "")
	if number != "" {
		return name, number
	}
	x := e.findExtension(e.call.DomainUUID, strings.TrimPrefix(e.call.DestinationNumber, "*"))
	if x == nil {
		return name, ""
	}
	if name == "" {
		name = x.Vars["outbound_caller_id_name"]
	}
	if n := x.Vars["outbound_caller_id_number"]; n != "" {
		return name, n
	}
	if x.EffectiveCIDNum != "" {
		if name == "" {
			name = x.EffectiveCIDName
		}
		return name, x.EffectiveCIDNum
	}
	return name, x.Extension
}

func (e *exec) disaDial(to string) {
	e.sess.Pending = nil
	if to == "" {
		e.hangup()
		return
	}
	logf("%s: disa.lua: %q dials %q", e.call.CallSid, e.call.CallerIDNumber, to)
	if isTrue(e.disaVar("privacy", "")) {
		e.note("disa.lua: the caller ID cannot be withheld")
	}
	// The authenticated caller goes on as the DISA caller ID — the site's,
	// never their own number — on inside and outside destinations alike.
	cidName, cidNumber := e.disaCallerID()
	if cidName != "" {
		e.vars.Set("outbound_caller_id_name", cidName)
		e.vars.Set("effective_caller_id_name", cidName)
	}
	if cidNumber != "" {
		e.vars.Set("outbound_caller_id_number", cidNumber)
		e.vars.Set("effective_caller_id_number", cidNumber)
	}
	if cidNumber == "" && e.findExtension(e.call.DomainUUID, to) == nil {
		// An outside call with no caller ID to carry would present the
		// caller's own number, which the site has not sanctioned (and the
		// platform refuses). The secure default is to hang up.
		e.note("disa.lua: no caller ID for the DISA caller; the outside call is refused (set outbound_caller_id_number or give extension %s one)", strings.TrimPrefix(e.call.DestinationNumber, "*"))
		e.hangup()
		return
	}
	e.vars.Set("disa_outbound", "true")
	e.actTransfer(to + " XML " + e.disaVar("context", e.call.Context))
}
