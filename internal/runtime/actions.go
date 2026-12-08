package runtime

import (
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// exec carries the state for evaluating one webhook request: the interpreter
// (for config lookups), the per-call session, the resolved call, the variable
// table, and the TwiML verbs accumulated so far. Actions append verbs and may
// set stop (hangup/reject) or record notes for the migration report.
type exec struct {
	in    *Interpreter
	sess  *Session
	call  *Call
	vars  *Vars
	verbs []*Verb
	stop  bool
	notes []string
}

func (e *exec) add(v ...*Verb) { e.verbs = append(e.verbs, v...) }

func (e *exec) note(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	e.notes = append(e.notes, msg)
	log.Printf("[fusion-runtime] %s", msg)
}

// runAction executes one dialplan action row. Unknown applications are logged
// and noted, never silently dropped.
func (e *exec) runAction(a model.DialplanDetail) {
	app := strings.ToLower(strings.TrimSpace(a.Type))
	data := e.vars.Expand(a.Data)
	switch app {
	case "set", "export", "global_setvar":
		e.actSet(data)
	case "log":
		log.Printf("[fusion-runtime] dialplan log: %s", data)
	case "answer", "pre_answer", "acknowledge_call":
		// VoiceML answers implicitly when TwiML is returned; nothing to emit.
	case "ring_ready":
		e.note("ring_ready has no TwiML counterpart (platform controls early media)")
	case "sleep":
		e.actSleep(data)
	case "playback":
		e.actPlayback(data)
	case "bridge":
		e.actBridge(data)
	case "transfer":
		e.actTransfer(data)
	case "hangup":
		e.add(Hangup())
		e.stop = true
	case "respond":
		e.actRespond(data)
	case "conference":
		e.actConference(data)
	case "ring_group":
		e.actRingGroup(data)
	case "call_center", "queue", "enqueue":
		e.actQueue(data)
	case "ivr":
		e.actIVR(data)
	case "record":
		e.actRecord(data)
	case "voicemail":
		e.actVoicemail(data)
	case "lua":
		e.actLua(data)
	case "phrase":
		e.note("phrase %q: phrases migrate as media; emitting best-effort <Say>", data)
		e.add(Say(data, "", ""))
	case "delay_echo", "echo", "displace", "displace_session", "uuid_bridge", "intercept",
		"eavesdrop", "three_way", "page", "valet_park", "park", "unpark", "fifo",
		"bind_digit_action", "unbind_digit_action", "socket", "redirect_socket",
		"multicast", "system", "api", "hash", "db", "limit", "event", "info",
		"show", "expr", "curl", "esl", "presence", "record_session", "stop_record",
		"sched_api", "sched_broadcast", "sched_hangup", "sched_transfer", "undef",
		"break", "call_limit", "voicemail_check":
		e.note("action %q is switch-internal with no TwiML counterpart; skipped (data=%q)", app, data)
	default:
		e.note("unsupported action %q (data=%q)", app, data)
	}
}

// actSet parses "name=value" (value already expanded) into the variable table.
func (e *exec) actSet(data string) {
	name, value, ok := strings.Cut(data, "=")
	if !ok {
		e.note("set/export action %q is not name=value", data)
		return
	}
	e.vars.Set(strings.TrimSpace(name), value)
}

// actSleep converts milliseconds to a <Pause> in whole seconds (round up).
func (e *exec) actSleep(data string) {
	ms, err := strconv.Atoi(strings.TrimSpace(data))
	if err != nil {
		e.note("sleep with non-numeric milliseconds %q", data)
		return
	}
	sec := (ms + 999) / 1000
	if sec < 1 {
		sec = 1
	}
	e.add(Pause(sec))
}

// actPlayback emits <Play> for each comma-separated file. tone_stream:// and
// silence_stream:// are passed through (VoiceML <Play> accepts stream URLs the
// platform understands); local file paths are noted as media-migration deps.
func (e *exec) actPlayback(data string) {
	for _, f := range strings.Split(data, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if strings.Contains(f, "://") {
			e.add(Play(f))
			continue
		}
		// A bare filesystem path: the media migration (Phase 5) rewrites these
		// to hosted URLs. Emit as-is and note the dependency.
		e.note("playback references local file %q; needs media migration to a hosted URL", f)
		e.add(Play(f))
	}
}

// actBridge parses FusionPBX bridge targets and emits a <Dial>. Multiple
// comma-separated legs ring simultaneously as children of one <Dial>.
//
// Recognized leg forms:
//
//	user/1000@domain            → <Sip>sip:1000@<voiceml-domain>, or the
//	                                follow-me expansion when the user's rule
//	                                is active (500_follow-me-destinations.xml)
//	sofia/internal/1000@domain  → same as user/
//	sofia/external/<number>[@…] → <Number><number>
//	sofia/gateway/<gw>/<number> → <Number><number> (gateway = BYOC concern, noted)
//	loopback/…                  → noted, skipped
//	<plain number>              → <Number>
//
// A leading {var=val,…} channel-variable prefix is parsed into the variable
// table (hangup_after_bridge, continue_on_fail, etc.) and stripped.
func (e *exec) actBridge(data string) {
	dial := Dial()
	// Honor a ring timeout if the dialplan set one.
	if t, ok := e.vars.Get("call_timeout"); ok {
		if n, err := strconv.Atoi(t); err == nil && n > 0 {
			dial.Timeout(n)
		}
	}
	if cid, ok := e.vars.Get("effective_caller_id_number"); ok && cid != "" {
		dial.CallerID(cid)
	}
	legs := splitBridgeLegs(data)
	produced := 0
	for _, leg := range legs {
		leg = strings.TrimSpace(leg)
		if leg == "" {
			continue
		}
		// Strip and apply a {…} variable prefix.
		if strings.HasPrefix(leg, "{") {
			if end := strings.Index(leg, "}"); end >= 0 {
				for _, kv := range strings.Split(leg[1:end], ",") {
					if n, v, ok := strings.Cut(kv, "="); ok {
						e.vars.Set(strings.TrimSpace(n), v)
					}
				}
				leg = strings.TrimSpace(leg[end+1:])
			}
		}
		switch {
		case strings.HasPrefix(leg, "user/"):
			produced += e.addBridgeLeg(dial, strings.TrimPrefix(leg, "user/"))
		case strings.HasPrefix(leg, "sofia/internal/"):
			produced += e.addBridgeLeg(dial, strings.TrimPrefix(leg, "sofia/internal/"))
		case strings.HasPrefix(leg, "sofia/gateway/"):
			rest := strings.TrimPrefix(leg, "sofia/gateway/")
			gw, number, _ := strings.Cut(rest, "/")
			e.note("bridge via gateway %q → platform/BYOC routing; dialing %s as a number", gw, number)
			dial.Number(number, "")
			produced++
		case strings.HasPrefix(leg, "sofia/external/"):
			num := strings.TrimPrefix(leg, "sofia/external/")
			if at := strings.Index(num, "@"); at >= 0 {
				num = num[:at]
			}
			dial.Number(num, "")
			produced++
		case strings.HasPrefix(leg, "sofia/"):
			// sofia/<profile>/<number>[@domain]
			parts := strings.SplitN(strings.TrimPrefix(leg, "sofia/"), "/", 2)
			num := ""
			if len(parts) == 2 {
				num = parts[1]
			}
			if at := strings.Index(num, "@"); at >= 0 {
				num = num[:at]
			}
			dial.Number(num, "")
			produced++
		case strings.HasPrefix(leg, "loopback/"):
			e.note("bridge to loopback/%s has no TwiML counterpart; skipped", leg)
		case strings.HasPrefix(leg, "group/"), strings.HasPrefix(leg, "directory/"):
			e.note("bridge target %q (group/directory expansion) not supported; skipped", leg)
		default:
			// A bare number or extension.
			dial.Number(leg, "")
			produced++
		}
	}
	if produced == 0 {
		e.note("bridge %q produced no dialable legs", data)
		return
	}
	e.add(dial.Verb())
	// FusionPBX bridges then typically hang up the A-leg when the bridge ends
	// (hangup_after_bridge=true). TwiML <Dial> returns to the next verb; if the
	// dialplan set hangup_after_bridge, end the call after the dial.
	if hb, ok := e.vars.Get("hangup_after_bridge"); ok && isTrue(hb) {
		e.add(Hangup())
		e.stop = true
	}
}

// sipTarget converts "user@fusiondomain" to "sip:user@voicemldomain", applying
// the domain translation recorded by the mapping layer when present.
func (e *exec) sipTarget(userAtDomain string) string {
	userAtDomain = strings.TrimSpace(userAtDomain)
	userAtDomain = strings.TrimPrefix(userAtDomain, "user/")
	if head, rest, found := strings.Cut(userAtDomain, "/"); found && head == "sofia" {
		// sofia/<profile>/<user@domain>: neither the profile nor the sofia
		// prefix has meaning on a SIP-URI leg, keep only the address.
		if _, addr, hasProfile := strings.Cut(rest, "/"); hasProfile {
			userAtDomain = addr
		} else {
			userAtDomain = rest
		}
	}
	userAtDomain = strings.TrimPrefix(userAtDomain, "sip:")
	user, domain, _ := strings.Cut(userAtDomain, "@")
	if domain == "" {
		domain = e.call.DomainName
	}
	if mapped, ok := e.in.SIPDomains[domain]; ok {
		domain = mapped
	}
	return "sip:" + user + "@" + domain
}

// splitBridgeLegs splits bridge data on commas that separate legs. Channel-var
// prefixes {…} may contain commas, so we split only on commas outside braces.
func splitBridgeLegs(data string) []string {
	var legs []string
	depth := 0
	start := 0
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				legs = append(legs, data[start:i])
				start = i + 1
			}
		}
	}
	legs = append(legs, data[start:])
	return legs
}

// actTransfer handles "destination [dialplan] [context]". TwiML cannot loop
// back into the dialplan in the same response, so we <Redirect> to the
// runtime's own voice endpoint with the new destination; the next webhook
// re-evaluates from there.
func (e *exec) actTransfer(data string) {
	fields := strings.Fields(data)
	if len(fields) == 0 {
		e.note("transfer with empty destination")
		return
	}
	dest := fields[0]
	base := e.in.baseURL()
	if base == "" {
		e.note("transfer to %s: runtime base URL not configured; cannot <Redirect>", dest)
		return
	}
	q := url.Values{}
	q.Set("transfer_to", dest)
	if len(fields) >= 3 {
		q.Set("context", fields[2])
	}
	target := fmt.Sprintf("%s/domain/%s/voice?%s", base, e.call.DomainUUID, q.Encode())
	e.add(Redirect(target))
	e.stop = true
}

// actRespond maps a SIP response code to <Reject> (busy/declined) or <Hangup>.
func (e *exec) actRespond(data string) {
	code := strings.TrimSpace(strings.Fields(data + " ")[0])
	switch code {
	case "486", "600":
		e.add(Reject("busy"))
	case "603", "403":
		e.add(Reject("declined"))
	default:
		e.add(Hangup())
	}
	e.stop = true
}

// actConference parses "name[@profile][+flags]" → <Dial><Conference>.
func (e *exec) actConference(data string) {
	name := data
	if at := strings.Index(name, "@"); at >= 0 {
		name = name[:at]
	}
	name = strings.TrimSpace(name)
	if name == "" {
		e.note("conference with empty room name")
		return
	}
	dial := Dial()
	dial.Conference(name)
	e.add(dial.Verb())
}

// actRingGroup looks up the ring group by UUID or extension and emits a <Dial>
// with all destinations ringing per the group's strategy.
func (e *exec) actRingGroup(data string) {
	rg := e.in.findRingGroup(e.call.DomainUUID, data)
	if rg == nil {
		e.note("ring_group %q not found in migrated config", data)
		return
	}
	dial := Dial()
	if n, err := strconv.Atoi(rg.TimeoutSec); err == nil && n > 0 {
		dial.Timeout(n)
	}
	for _, dest := range rg.Destinations {
		dest = e.vars.Expand(dest)
		if strings.Contains(dest, "@") || strings.HasPrefix(dest, "user/") || strings.HasPrefix(dest, "sofia/") {
			dial.Sip(e.sipTarget(strings.TrimPrefix(strings.TrimPrefix(dest, "user/"), "sofia/internal/")), "")
		} else {
			dial.Number(dest, "")
		}
	}
	if rg.Strategy != "" && !strings.EqualFold(rg.Strategy, "simultaneous") {
		e.note("ring group %q strategy %q approximated as simultaneous <Dial>", rg.Name, rg.Strategy)
	}
	e.add(dial.Verb())
}

// actQueue maps a call-center/queue entry to <Enqueue>. VoiceML auto-creates
// the queue; agent/tier dispatch is approximated (see mapping matrix).
func (e *exec) actQueue(data string) {
	name := data
	// call_center action data may be "<queue>@<profile>" or a queue UUID.
	if at := strings.Index(name, "@"); at >= 0 {
		name = name[:at]
	}
	if q := e.in.findQueue(e.call.DomainUUID, name); q != nil {
		name = q.Name
	}
	name = strings.TrimSpace(name)
	if name == "" {
		e.note("queue entry with empty name")
		return
	}
	e.note("call-center queue %q: ACD strategy/agent tiers approximated by platform queue", name)
	e.add(Enqueue(name))
	e.stop = true
}

// actIVR emits the menu greeting inside a <Gather> whose action resumes the
// interpreter with the caller's digits.
func (e *exec) actIVR(data string) {
	menu := e.in.findIVRMenu(e.call.DomainUUID, data)
	if menu == nil {
		e.note("ivr %q not found in migrated config", data)
		e.add(Hangup())
		e.stop = true
		return
	}
	numDigits := 1
	timeout := 5
	if n, err := strconv.Atoi(menu.TimeoutMS); err == nil && n > 0 {
		timeout = (n + 999) / 1000
	}
	g := Gather().NumDigits(numDigits).Timeout(timeout).FinishOnKey("#").Input("dtmf")
	base := e.in.baseURL()
	if base != "" {
		g.Action(fmt.Sprintf("%s/domain/%s/ivr?menu=%s", base, e.call.DomainUUID, url.QueryEscape(menu.UUID))).Method("POST")
	}
	if menu.Greeting != "" {
		if strings.Contains(menu.Greeting, "://") {
			g.Add(Play(menu.Greeting))
		} else {
			e.note("ivr greeting %q is a local file; needs media migration", menu.Greeting)
			g.Add(Play(menu.Greeting))
		}
	}
	// Persist the pending menu so the digit callback can resolve the option.
	e.sess.PendingIVR = menu.UUID
	e.add(g.Verb())
	e.stop = true
}

// actRecord emits a <Record>. maxLength/timeout come from channel vars when set.
func (e *exec) actRecord(data string) {
	var attrs []Attr
	if ms, ok := e.vars.Get("record_ms"); ok {
		attrs = append(attrs, Attr{"maxLength", strconv.Itoa(atoiOr(ms, 60))})
	}
	e.add(Record(attrs...))
	e.note("record %q: recording storage/transcription follow platform defaults", data)
}

// actVoicemail is the GAP path: VoiceML has no native voicemail. We log it for
// the report and, for a play/check request, end the call gracefully rather than
// emit misleading TwiML. Message capture is a documented follow-up.
func (e *exec) actVoicemail(data string) {
	e.note("voicemail %q: no native VoiceML voicemail (GAP); call ended gracefully — see migration report", data)
	e.add(Say("The mailbox you are trying to reach is not available.", "", ""))
	e.add(Hangup())
	e.stop = true
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return def
}

func isTrue(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}
