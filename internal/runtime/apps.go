package runtime

import (
	"strconv"
	"strings"
	"time"
)

// splitArgs splits application data at spaces, where '…' holds an argument
// together (switch_separate_string).
func splitArgs(data string) []string {
	var out []string
	var arg strings.Builder
	quoted, started := false, false
	for _, r := range data {
		switch {
		case r == '\'':
			quoted, started = !quoted, true
		case r == ' ' && !quoted:
			if started {
				out = append(out, arg.String())
			}
			arg.Reset()
			started = false
		default:
			arg.WriteRune(r)
			started = true
		}
	}
	if started {
		out = append(out, arg.String())
	}
	return out
}

// readTermSpec is the parsed read application's 6th argument.
type readTermSpec struct {
	finish   string // <Gather> finishOnKey
	keep     bool   // append the pressed terminator to the digits ("+term")
	required bool   // terminator must be pressed ("=term")
	fails    bool   // pressed terminator also forces read_result=failure ("xterm")
}

// parseReadTerminators reads FreeSWITCH's read terminator argument
// (read_function / switch_ivr_read): "=term" requires the terminator,
// "+term" keeps it in the digits, "xterm" keeps it and fails on it, "none"
// has no terminator, default is "#". Like the old code only the first
// terminator key is used as the gather's finish key.
func parseReadTerminators(raw string) readTermSpec {
	spec := strings.TrimSpace(raw)
	if spec == "" {
		return readTermSpec{finish: "#"}
	}
	if strings.EqualFold(spec, "none") {
		return readTermSpec{}
	}
	r := readTermSpec{}
	switch spec[0] {
	case '=':
		r.required = true
	case '+':
		r.keep = true
	case 'x', 'X':
		r.keep, r.fails = true, true
	}
	if body := strings.TrimLeft(spec, "=+xX"); body != "" {
		r.finish = body[:1]
	}
	return r
}

// actRead is the read application, "<min> <max> <sound> <variable>
// <timeout ms> <terminators>": it collects digits into the variable.
func (e *exec) actRead(data string) {
	args := splitArgs(data)
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	low := max(atoiOr(arg(0), 0), 1)
	high := max(atoiOr(arg(1), 0), low)
	name := arg(3)
	timeout := (max(atoiOr(arg(4), 1000), 1000) + 999) / 1000
	rule := parseReadTerminators(arg(5))
	if strings.ContainsAny(arg(5), "#*") && len(strings.TrimLeft(strings.TrimSpace(arg(5)), "=+xX")) > 1 {
		e.note("read %q: only the first terminator is a <Gather> finish key; other terminators are not finish keys here", data)
	}

	e.vars.Unset(name)
	e.vars.Unset("read_result")
	action, seq := e.callbackURL(EndpointRead, nil)
	if action == "" {
		e.note("read %q: runtime base URL not configured; cannot collect digits", data)
		return
	}
	// The terminator counts when it is the only key, too.
	g := Gather().NumDigits(high).Timeout(timeout).FinishOnKey(rule.finish).ActionOnEmptyResult().Input("dtmf").Action(action).Method("POST")
	if sound := arg(2); !strings.EqualFold(sound, "silence") {
		e.playMedia(&g.verb.Children, sound)
	}
	e.add(g.Verb())
	e.add(Redirect(action))
	e.sess.Pending = &pending{Kind: "read", Ref: name, Min: low, Max: high, Seq: seq,
		KeepTerm: rule.keep, TermRequired: rule.required, TermFails: rule.fails}
	e.block = true
}

// askDigits asks for up to digits keys on behalf of the script that is
// pending; resumeRead gets them.
func (e *exec) askDigits(script string, digits, timeout int, sound string) {
	action, seq := e.callbackURL(EndpointRead, nil)
	if action == "" {
		e.note("%s: runtime base URL not configured; cannot collect digits", script)
		e.hangup()
		return
	}
	e.sess.Pending.Tries++
	e.sess.Pending.Seq = seq
	g := Gather().NumDigits(max(digits, 1)).Timeout(timeout).FinishOnKey("#").Input("dtmf").Action(action).Method("POST")
	e.playMedia(&g.verb.Children, sound)
	e.add(g.Verb())
	e.add(Redirect(action))
	e.block = true
}

// resumeRead stores the digits and goes on with the dialplan. Too few digits
// are stored as well; read_result tells.
func (e *exec) resumeRead(seq, digits, finishedOnKey string) {
	p := e.sess.Pending
	if p != nil && p.Kind == "callforward" && e.seqOK(seq) {
		e.resumeCallForward(strings.TrimSpace(digits))
		return
	}
	if p != nil && p.Kind == "disa" && e.seqOK(seq) {
		e.resumeDISA(strings.TrimSpace(digits))
		return
	}
	if p != nil && p.Kind == "agent" && e.seqOK(seq) {
		e.resumeAgent(strings.TrimSpace(digits))
		return
	}
	if p != nil && p.Kind == "ivrpin" && e.seqOK(seq) {
		e.resumeIVRPIN(strings.TrimSpace(digits))
		return
	}
	if p == nil || p.Kind != "read" || !e.seqOK(seq) {
		e.note("digits do not match the pending read; hanging up")
		e.hangup()
		return
	}
	digits = strings.TrimSpace(digits)
	termKey := strings.TrimSpace(finishedOnKey)
	termPressed := termKey != ""
	buf := digits
	if termPressed {
		e.vars.Set("read_terminator_used", termKey)
		if p.KeepTerm {
			buf = digits + termKey
		}
	}
	// switch_ivr_read empties the buffer when it asked for one key and got the
	// terminator, unless that made the read fail ("x").
	alone := p.Max == 1 && buf == termKey && !p.TermFails
	if p.Ref != "" && buf != "" && !alone {
		e.vars.Set(p.Ref, buf)
	}
	// switch_ivr_read: len < min -> TOO_SMALL -> failure; missing required
	// terminator -> failure; x-prefix with terminator pressed -> RESTART ->
	// failure; timeout with >= min digits (no terminator pressed) -> timeout.
	result := "success"
	switch {
	case len(buf) < p.Min:
		result = "failure"
	case p.TermFails && termPressed:
		result = "failure"
	case p.TermRequired && !termPressed:
		result = "failure"
	case !termPressed && len(buf) < p.Max:
		result = "timeout"
	}
	e.vars.Set("read_result", result)
	e.resume()
}

// maxStacks is FreeSWITCH's SWITCH_MAX_STACKS: how deep execute_extension
// may nest.
const maxStacks = 32

// maxNested bounds execute_extension within one request: extensions that run
// each other twice would otherwise take 2^maxStacks steps.
const maxNested = 200

// actExecuteExtension is execute_extension, "<extension> [XML] [<context>]":
// the actions of that extension run now, then the current ones go on.
func (e *exec) actExecuteExtension(data string) {
	args := splitArgs(data)
	if len(args) == 0 {
		e.note("execute_extension without an extension")
		return
	}
	if e.nested++; e.depth >= maxStacks || e.nested > maxNested {
		e.note("execute_extension %q: too many nested extensions; skipped", data)
		return
	}
	// FreeSWITCH runs the inner extension with a cloned hunt caller profile
	// until all its applications finish, so ${destination_number} and
	// ${context} (and transfer's default context) see the inner values for
	// the whole inner action list, blocking ones included.
	outer := extensionFrame{Destination: e.call.DestinationNumber, Context: e.call.Context}
	inner := *e.call
	inner.DestinationNumber = args[0]
	if len(args) > 2 {
		inner.Context = args[2]
	}
	e.call = &inner
	e.vars.Set("destination_number", inner.DestinationNumber)
	e.vars.Set("context", inner.Context)
	e.sess.Destination = inner.DestinationNumber
	e.sess.Context = inner.Context
	items := e.collect()

	if len(items) == 0 {
		e.restoreExtension(outer)
		e.note("execute_extension %q: no such extension", data)
		return
	}
	for i := range items {
		items[i].Depth = e.depth + 1
	}
	items = append(items, planItem{Restore: &outer})
	e.sess.Plan = append(items, e.sess.Plan[e.sess.Cursor:]...)
	e.sess.Cursor = 0
}

// restoreExtension puts the outer extension's destination and context back
// when an execute_extension's action list is done (or empty).
func (e *exec) restoreExtension(frame extensionFrame) {
	e.call.DestinationNumber = frame.Destination
	e.call.Context = frame.Context
	e.vars.Set("destination_number", frame.Destination)
	e.vars.Set("context", frame.Context)
	e.sess.Destination = frame.Destination
	e.sess.Context = frame.Context
}

// actSay is the say application, "<language> <type> <method> [<gender>]
// <text>", which FreeSWITCH speaks from sound files. The runtime has the
// types that make sense as text, in English.
func (e *exec) actSay(data string) {
	args := splitArgs(data)
	if len(args) < 3 {
		e.note("say %q: too few arguments", data)
		return
	}
	// ${default_language} may be empty here, which leaves its place out.
	kind, method, text := strings.ToUpper(args[len(args)-3]), strings.ToLower(args[len(args)-2]), args[len(args)-1]
	if len(args) == 5 {
		kind, method = strings.ToUpper(args[1]), strings.ToLower(args[2])
	}
	if len(args) > 3 && !strings.HasPrefix(strings.ToLower(args[0]), "en") {
		e.note("say %q: spoken in English", data)
	}

	when := e.call.Now
	if n, err := strconv.ParseInt(text, 10, 64); err == nil && n > 0 {
		when = time.Unix(n, 0)
	}
	when = when.In(e.location())

	switch kind {
	case "CURRENT_DATE_TIME":
		text = when.Format("Monday, January 2, 2006 at 3:04 PM")
	case "CURRENT_DATE":
		text = when.Format("Monday, January 2, 2006")
	case "CURRENT_TIME":
		text = when.Format("3:04 PM")
	case "NUMBER", "ITEMS", "PERSONS", "MESSAGES":
		if method == "iterated" {
			text = spaced(text)
		}
	case "TELEPHONE_NUMBER", "NAME_SPELLED":
		text = spaced(text)
	default:
		e.note("say type %q is not supported; skipped (data=%q)", kind, data)
		return
	}
	e.add(Say(text, "", ""))
}

// spaced has every character spoken by itself.
func spaced(s string) string { return strings.Join(strings.Split(s, ""), " ") }

// actFailureHandler is app.lua failure_handler, which stock dialplans run
// after an extension's bridge failed: it forwards on busy, on no answer and
// for a phone that is not registered. VoiceML reports the last as no-answer
// with SIP 480, and so it does for a phone that is registered and answers 480
// itself, which FusionPBX counts as no answer. The missed-call e-mail is not
// sent.
func (e *exec) actFailureHandler() {
	get := func(name string) string { v, _ := e.vars.Get(name); return strings.TrimSpace(v) }
	disposition := get("originate_disposition")
	forward := func(kind string) {
		destination := get("forward_" + kind + "_destination")
		if destination == "" {
			e.hangupCause(disposition)
			return
		}
		e.actTransfer(destination + " XML " + e.call.Context)
	}
	if causes := get("originate_causes"); causes != "" {
		first, _, _ := strings.Cut(causes, "|")
		if strings.Contains(first, "USER_BUSY") || get("last_bridge_proto_specific_hangup_cause") == "sip:486" {
			disposition = "USER_BUSY"
			e.vars.Set("originate_disposition", disposition)
		}
	}
	switch disposition {
	case "USER_BUSY":
		dialed := get("dialed_extension")
		if dialed == "" || dialed == get("last_busy_dialed_extension") || get("forward_busy_enabled") != "true" {
			return
		}
		e.vars.Set("last_busy_dialed_extension", dialed)
		forward("busy")
	case "NO_ANSWER", "NO_USER_RESPONSE", "ALLOTTED_TIMEOUT":
		kind := "no_answer"
		if get("last_bridge_proto_specific_hangup_cause") == "sip:480" {
			kind = "user_not_registered"
		}
		if get("forward_"+kind+"_enabled") == "true" {
			forward(kind)
		}
	case "CALL_REJECTED":
		if get("hangup_on_call_reject") == "true" {
			e.hangup()
		}
	}
}
