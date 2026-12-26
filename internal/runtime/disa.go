package runtime

import "strings"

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
	action, seq := e.callbackURL(EndpointRead, nil)
	if action == "" {
		e.note("disa.lua: runtime base URL not configured; cannot collect digits")
		e.hangup()
		return
	}
	p := e.sess.Pending
	p.Tries++
	p.Seq = seq
	digits, sound := atoiOr(e.disaVar("digit_max_length", ""), 11), e.disaVar("sound_extension", "phrase:ivr-enter_destination_telephone_number")
	if p.Ref == "pin" {
		digits, sound = len(e.disaVar("pin_number", ""))+1, e.disaVar("sound_pin", "phrase:ivr-please_enter_pin_followed_by_pound")
	}
	timeout := (max(atoiOr(e.disaVar("digit_timeout", ""), 5000), 1000) + 999) / 1000
	g := Gather().NumDigits(max(digits, 1)).Timeout(timeout).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	e.playMedia(&g.verb.Children, sound)
	e.add(g.Verb())
	e.add(Redirect(action))
	e.block = true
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
	case p.Ref == "pin" && complete && digits == pin:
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
	if e.findExtension(e.call.DomainUUID, to) == nil {
		for _, kind := range []string{"name", "number"} {
			if v := e.disaVar("outbound_caller_id_"+kind, e.disaVar("caller_id_"+kind, "")); v != "" {
				e.vars.Set("outbound_caller_id_"+kind, v)
				e.vars.Set("effective_caller_id_"+kind, v)
			}
		}
	}
	e.vars.Set("disa_outbound", "true")
	e.actTransfer(to + " XML " + e.disaVar("context", e.call.Context))
}
