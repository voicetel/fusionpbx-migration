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

	// FreeSWITCH terminator spec: "=term" requires the terminator (a read that
	// ends without it is a failure), "+term" keeps the terminator in the
	// digits, "xterm" keeps it and reports failure, "none" collects digits
	// only, and a bare list of terminators ends the read with the digits kept
	// without them. The platform's <Gather> cannot tell a finish key from a
	// timeout — its callback carries only the digits — so:
	//   - a bare terminator list stays exact (the finish key ends the gather
	//     and is not stored, as on the switch);
	//   - "+term"/"xterm" get no finish key, so the terminator lands in the
	//     digits; the read then ends at max digits or the gather timeout
	//     instead of at the terminator (approximation, noted);
	//   - "=term" is not enforceable: a caller who stops without pressing it
	//     is indistinguishable from one who pressed it early — read_result
	//     stays success/failure by digit count (documented in
	//     docs/mapping-matrix.md).
	finish := "#"
	keepTerm, termFails := false, false
	if spec := strings.TrimSpace(arg(5)); strings.EqualFold(spec, "none") {
		// FreeSWITCH collects digits only, ending at max digits or the timeout.
		finish = ""
	} else if spec != "" {
		switch spec[0] {
		case '=', '+', 'x', 'X':
			if spec[0] == '+' {
				keepTerm = true
			}
			if spec[0] == 'x' || spec[0] == 'X' {
				keepTerm, termFails = true, true
			}
			body := strings.TrimLeft(spec[1:], "=+xX")
			if t := strings.TrimRight(body, "="); t != "" {
				// The first terminator ends the gather; the rest are
				// approximated (only one finish key exists).
				finish = t[:1]
			} else {
				finish = ""
			}
			if keepTerm {
				// The terminator must stay in the digits: no finish key.
				finish = ""
			}
			if termRequired := spec[0] == '='; termRequired {
				e.note("read %q: the required terminator is not enforceable through <Gather>; a caller who stops without it reads as success", data)
			}
			if keepTerm {
				e.note("read %q: the read ends at max digits or the timeout instead of at the terminator", data)
			}
		default:
			// The first terminator ends the gather; the rest are approximated.
			finish = spec[:1]
		}
	}

	e.vars.Unset(name)
	e.vars.Unset("read_result")
	action, seq := e.callbackURL(EndpointRead, nil)
	if action == "" {
		e.note("read %q: runtime base URL not configured; cannot collect digits", data)
		return
	}
	g := Gather().NumDigits(high).Timeout(timeout).FinishOnKey(finish).Input("dtmf").Action(action).Method("POST")
	if sound := arg(2); !strings.EqualFold(sound, "silence") {
		e.playMedia(&g.verb.Children, sound)
	}
	e.add(g.Verb())
	e.add(Redirect(action))
	e.sess.Pending = &pending{Kind: "read", Ref: name, Min: low, Seq: seq, TermFails: termFails}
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
func (e *exec) resumeRead(seq, digits string) {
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
	if p.Ref != "" && digits != "" {
		e.vars.Set(p.Ref, digits)
	}
	result := "success"
	if p.TermFails {
		// FreeSWITCH's "xterm": the terminator is kept in the digits and the
		// switch reports failure whatever was entered.
		result = "failure"
	} else if len(digits) < p.Min {
		result = "failure"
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
	forward := func(kind string) {
		destination := get("forward_" + kind + "_destination")
		if destination == "" {
			e.hangup()
			return
		}
		e.actTransfer(destination + " XML " + e.call.Context)
	}
	switch get("originate_disposition") {
	case "USER_BUSY":
		dialed := get("dialed_extension")
		if dialed == "" || dialed == get("last_busy_dialed_extension") || get("forward_busy_enabled") != "true" {
			return
		}
		e.vars.Set("last_busy_dialed_extension", dialed)
		forward("busy")
	case "NO_ANSWER":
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
