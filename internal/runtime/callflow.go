package runtime

import (
	"net/url"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Call flows (call_flow.lua): status-based routing plus a feature code that
// toggles the status, optionally PIN-protected. The generated dialplan_xml
// sets feature_code/call_flow_uuid inline and then runs "lua call_flow.lua".
//
// Persistence: the toggle is GLOBAL across calls in FusionPBX (the script
// UPDATEs v_call_flows). The runtime keeps it in memory and writes it
// through to the --state-file, or to the shared store, when one is
// configured, so it survives a restart.

// flowStatus returns the effective call-flow status: the live toggle when the
// flow has been switched, otherwise the migrated call_flow_status
// ("true"/empty = first destination active).
func (in *Interpreter) flowStatus(f *model.CallFlow) string {
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	if s, ok := in.toggles.CallFlow[f.UUID]; ok {
		return s
	}
	if f.Status == "" {
		return "true"
	}
	return f.Status
}

func (in *Interpreter) setFlowStatus(uuid, status string) error {
	return in.toggles.change(func(t *toggleState) { t.CallFlow[uuid] = status })
}

// pinMatches reports whether the collected digits equal one of the
// comma-separated PINs (pin_number.lua's custom mode splits its list this
// way). Call-flow PINs use callFlowPINMatches instead: call_flow.lua compares
// digits == pin_number against the whole value without splitting commas.
func pinMatches(pins, digits string) bool {
	digits = strings.TrimSpace(digits)
	for _, p := range strings.Split(pins, ",") {
		if p = strings.TrimSpace(p); p != "" && p == digits {
			return true
		}
	}
	return false
}

// callFlowPINMatches reports whether the collected digits equal the flow's
// call_flow_pin_number value exactly. call_flow.lua runs
// validate_pin_number(pin_number) with digits == pin_number, so a value
// containing a comma is one literal PIN, never a list of alternatives.
func callFlowPINMatches(pin, digits string) bool {
	pin = strings.TrimSpace(pin)
	return pin != "" && strings.TrimSpace(digits) == pin
}

// callFlowPINLength is the number of digits the flow's gather requests:
// call_flow.lua derives pin_number = #pin_number and max_digits from the
// whole value, with 4 as the fallback when no PIN is configured.
func callFlowPINLength(pin string) int {
	if n := len(strings.TrimSpace(pin)); n > 0 {
		return n
	}
	return 4
}

// actCallFlow implements call_flow.lua.
func (e *exec) actCallFlow() {
	uuid, _ := e.vars.Get("call_flow_uuid")
	f := e.sn.findCallFlow(e.call.DomainUUID, uuid)
	if f == nil || !f.Enabled {
		e.note("call_flow.lua: call flow %q not found in migrated config or disabled; hanging up", uuid)
		e.hangup()
		return
	}
	// The PIN protects the feature code or, in a flow without one, the
	// destinations.
	if strings.TrimSpace(f.PinNumbers) != "" && (e.isFeatureCode() || strings.TrimSpace(f.FeatureCode) == "") {
		e.sess.Pending = &pending{Kind: "flowpin", Ref: f.UUID}
		e.gatherCallFlowPIN(f)
		return
	}
	e.runCallFlow(f)
}

func (e *exec) isFeatureCode() bool {
	v, _ := e.vars.Get("feature_code")
	return isTrue(v)
}

// runCallFlow toggles the flow for its feature code; any other call goes to
// the destination that the status selects.
func (e *exec) runCallFlow(f *model.CallFlow) {
	if e.isFeatureCode() {
		e.toggleCallFlow(f)
		return
	}
	app, data := f.FirstDestApp, f.FirstDestData
	if !isTrue(e.in.flowStatus(f)) {
		app, data = f.AltDestApp, f.AltDestData
	}
	if strings.TrimSpace(app) == "" {
		e.note("call flow %q: selected destination app is empty; hanging up", f.Name)
		e.hangup()
		return
	}
	e.runApp(strings.ToLower(app), data)
}

// callFlowPINTries is how often call_flow.lua checks a PIN, and how often it
// asks each time while the caller enters too little.
const callFlowPINTries = 3

// gatherCallFlowPIN emits the PIN prompt. call_flow.lua uses
// playAndGetDigits(len, len+1, tries, digit_timeout, "#",
// "phrase:voicemail_enter_pass:#", …); the TwiML counterpart is a <Gather>
// whose action re-enters the runtime's pin route. The digit beyond the PIN is
// how a longer number shows as a wrong one; a caller ends the PIN with # or by
// waiting.
func (e *exec) gatherCallFlowPIN(f *model.CallFlow) {
	pinLen := callFlowPINLength(f.PinNumbers)
	action, seq := e.callbackURL(EndpointPIN, url.Values{"call_flow_pin": {f.UUID}})
	if action == "" {
		e.note("call flow %q is PIN-protected but the runtime base URL is not configured; cannot gather digits", f.Name)
		e.hangup()
		return
	}
	g := Gather().NumDigits(pinLen + 1).Timeout(5).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	e.playMedia(&g.verb.Children, "phrase:voicemail_enter_pass")
	e.add(g.Verb())
	e.add(Redirect(action)) // timeout → empty PIN
	e.sess.Pending.Seq = seq
	e.block = true
}

// resumeCallFlowPIN handles the PIN <Gather> callback: a correct PIN goes on
// with the flow; after the last wrong one the auth failure plays and the call
// ends. Without its prompt pending the request is a repeated one, and
// would toggle the flow back.
func (e *exec) resumeCallFlowPIN(flowUUID, seq, digits string) {
	f := e.sn.findCallFlow(e.call.DomainUUID, flowUUID)
	if f == nil {
		e.note("call-flow PIN callback for unknown flow %q; hanging up", flowUUID)
		e.hangup()
		return
	}
	if p := e.sess.Pending; p == nil || p.Kind != "flowpin" || p.Ref != f.UUID || !e.seqOK(seq) {
		e.note("call-flow PIN callback for %q does not match the pending prompt; hanging up", flowUUID)
		e.hangup()
		return
	}
	p := e.sess.Pending
	if !callFlowPINMatches(f.PinNumbers, digits) {
		p.Timeouts++
		if len(strings.TrimSpace(digits)) >= callFlowPINLength(f.PinNumbers) || p.Timeouts >= callFlowPINTries {
			p.Tries, p.Timeouts = p.Tries+1, 0
		}
		if p.Tries < callFlowPINTries {
			e.gatherCallFlowPIN(f)
			return
		}
		e.sess.Pending = nil
		e.note("call flow %q: PIN mismatch; no status change", f.Name)
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	e.sess.Pending = nil
	e.runCallFlow(f)
	if !e.halted() {
		e.run()
	}
}

// toggleCallFlow flips the flow's status and plays the confirmation, per
// call_flow.lua: status change → presence lamp + channel display (noted, no
// TwiML counterpart) → confirmation audio (the flow's sound file when set,
// else sleep 2000 + tone_stream://%(200,0,500,600,700)) → hangup.
func (e *exec) toggleCallFlow(f *model.CallFlow) {
	current := e.in.flowStatus(f)
	next := "false"
	if !isTrue(current) {
		next = "true"
	}
	if err := e.in.setFlowStatus(f.UUID, next); err != nil {
		e.note("call flow %q toggle could not be persisted: %v", f.Name, err)
	}
	e.note("call flow %q toggled %s → %s", f.Name, current, next)
	e.note("call flow %q: presence lamp and channel-display label updates have no TwiML counterpart; skipped", f.Name)

	sound := f.AltSound
	if isTrue(next) {
		sound = f.Sound
	}
	if strings.TrimSpace(sound) != "" {
		// call_flow.lua: sleep 1000, play_file, sleep 1000.
		e.add(Pause(1))
		e.playMedia(&e.verbs, sound)
		e.add(Pause(1))
	} else {
		// call_flow.lua: sleep 2000 + the default confirmation tone.
		e.add(Pause(2))
		e.add(Play("tone_stream://%(200,0,500,600,700)"))
	}
	e.hangup()
}
