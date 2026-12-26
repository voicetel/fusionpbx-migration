package runtime

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// runAction executes one dialplan action row (data already expanded).
// Unknown applications are logged and noted, never silently dropped.
func (e *exec) runAction(a model.DialplanDetail) {
	app := strings.ToLower(strings.TrimSpace(a.Type))
	data := a.Data
	switch app {
	case "set", "export", "set_global":
		e.actSet(data)
	case "unset":
		e.vars.Unset(strings.TrimSpace(data))
	case "log":
		logf("%s: dialplan log: %s", e.sess.CallSid, data)
	case "answer", "pre_answer", "acknowledge_call", "ring_ready":
		// VoiceML answers when TwiML is returned; early media is platform
		// controlled. Nothing to emit.
	case "sleep":
		e.actSleep(data)
	case "playback", "play_file", "streamfile":
		e.actPlayback(data)
	case "bridge":
		e.actBridge(data)
	case "transfer":
		e.actTransfer(data)
	case "hangup":
		e.hangup()
	case "respond":
		e.actRespond(data)
	case "conference":
		e.actConference(data)
	case "ring_group": // not a FreeSWITCH app; accepted for hand-edited IRs
		e.actRingGroup(data)
	case "callcenter", "call_center":
		e.actCallCenter(data)
	case "ivr":
		e.actIVR(data)
	case "record_session":
		e.sess.Recording = strings.TrimSpace(data) != ""
	case "stop_record_session":
		e.sess.Recording = false
	case "mkdir":
		// The directory of a recording; the platform stores those.
	case "record":
		e.actRecord(data)
	case "voicemail":
		e.actVoicemail(data)
	case "lua":
		e.actLua(data)
	case "phrase":
		e.playMedia(&e.verbs, "phrase:"+data)
	case "delay_echo", "echo", "displace", "displace_session", "uuid_bridge", "intercept",
		"eavesdrop", "three_way", "page", "valet_park", "park", "unpark", "fifo",
		"bind_digit_action", "unbind_digit_action", "digit_action_set_realm", "socket", "redirect_socket",
		"multicast", "system", "api", "hash", "db", "limit", "event", "info",
		"show", "expr", "curl", "esl", "presence",
		"sched_api", "sched_broadcast", "sched_hangup", "sched_transfer", "undef",
		"break", "call_limit", "voicemail_check", "tone_detect", "set_user", "eval",
		"set_profile_var", "send_display", "privacy", "set_audio_level", "start_dtmf",
		"stop_dtmf", "spandsp_start_dtmf", "rxfax", "txfax", "t38_gateway", "deflect",
		"execute_extension", "group", "callgroup", "bgsystem", "jitterbuffer", "nibblebill":
		e.note("action %q is switch-internal with no TwiML counterpart; skipped (data=%q)", app, data)
	default:
		e.note("unsupported action %q (data=%q)", app, data)
	}
}

// actSet parses "name=value" into the variable table. FreeSWITCH's
// "nolocal:" export prefix (export to the B leg only) has no effect here.
func (e *exec) actSet(data string) {
	name, value, ok := strings.Cut(data, "=")
	if !ok {
		e.note("set/export action %q is not name=value", data)
		return
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "nolocal:")
	if value == "_undef_" {
		e.vars.Unset(name)
		return
	}
	e.vars.Set(name, value)
}

// actSleep converts milliseconds to a <Pause> in whole seconds (round up).
func (e *exec) actSleep(data string) {
	ms, err := strconv.Atoi(strings.TrimSpace(data))
	if err != nil {
		e.note("sleep with non-numeric milliseconds %q", data)
		return
	}
	if ms <= 0 {
		return
	}
	e.add(Pause((ms + 999) / 1000))
}

// playMedia emits <Play> for one sound reference. Stream URLs pass through;
// FreeSWITCH-local paths and phrase: references are media-migration
// dependencies and are noted.
func (e *exec) playMedia(dst *[]*Verb, f string) {
	f = strings.TrimSpace(f)
	if f == "" {
		return
	}
	switch {
	case strings.HasPrefix(f, "phrase:"):
		name := strings.SplitN(strings.TrimPrefix(f, "phrase:"), ":", 2)[0]
		name = strings.SplitN(name, ",", 2)[0]
		if text, ok := phraseText[name]; ok {
			if text != "" {
				*dst = append(*dst, Say(text, "", ""))
			}
			return
		}
		e.note("sound %q is a FreeSWITCH phrase with no text equivalent; skipped (media migration can substitute a recording)", f)
		return
	case strings.HasPrefix(f, "say:"):
		*dst = append(*dst, Say(strings.TrimPrefix(f, "say:"), "", ""))
		return
	case !strings.Contains(f, "://"):
		e.note("sound %q is a local file; needs media migration to a hosted URL", f)
	}
	*dst = append(*dst, Play(f))
}

// actPlayback emits <Play> for each "!"- or comma-separated file.
func (e *exec) actPlayback(data string) {
	sep := ","
	if strings.HasPrefix(data, "file_string://") {
		data, sep = strings.TrimPrefix(data, "file_string://"), "!"
	}
	for _, f := range strings.Split(data, sep) {
		e.playMedia(&e.verbs, f)
	}
}

// ---------------------------------------------------------------------------
// bridge
// ---------------------------------------------------------------------------

// actBridge parses a FreeSWITCH bridge string into a dial job:
//
//	{var=val,…}    global channel variables (applied to the call)
//	[var=val,…]    per-leg variables (leg_timeout honored)
//	a,b            legs ringing simultaneously (also ":_:" enterprise)
//	a|b            failover: b rings only when a fails
//
// Leg forms: user/<u>@<d> (follow-me aware), sofia/<profile>/<u>@<d>,
// sofia/gateway/<gw>/<number>, loopback/<dest>, a bare number or extension.
func (e *exec) actBridge(data string) {
	data = strings.TrimSpace(data)
	data = e.applyVarPrefix(data, '{', '}')
	job := &dialJob{Kind: "bridge", CallerID: e.dialCallerID()}
	baseTimeout := e.callTimeout()
	for _, stepStr := range splitOutside(data, "|") {
		var st dialStep
		timeout := baseTimeout
		e.followMeTimeout = 0
		for _, legStr := range splitLegs(stepStr) {
			legStr = strings.TrimSpace(legStr)
			if legStr == "" {
				continue
			}
			legStr, legVars := stripLegVars(legStr)
			if t := atoiOr(legVars["leg_timeout"], 0); t > timeout {
				timeout = t
			}
			st.Legs = append(st.Legs, e.legsFor(legStr)...)
		}
		if len(st.Legs) == 0 {
			continue
		}
		if e.followMeTimeout > 0 {
			// The follow-me intercept replaces the user's leg; its own
			// per-destination timeouts rule (500_follow-me-destinations.xml
			// unsets call_timeout).
			timeout = e.followMeTimeout
		}
		st.Timeout = clampTimeout(timeout)
		job.Steps = append(job.Steps, st)
	}
	if len(job.Steps) == 0 {
		e.note("bridge %q produced no dialable legs", data)
		cof, _ := e.vars.Get("continue_on_fail")
		e.vars.Set("originate_disposition", "NO_ROUTE_DESTINATION")
		if !continueOnFail(cof, "NO_ROUTE_DESTINATION") {
			e.hangup()
		}
		return
	}
	e.startDial(job)
}

// applyVarPrefix strips a leading {…} (or […]) variable block, setting the
// variables on the call, and returns the rest.
func (e *exec) applyVarPrefix(s string, open, close byte) string {
	for strings.HasPrefix(s, string(open)) {
		end := strings.IndexByte(s, close)
		if end < 0 {
			return s
		}
		for _, kv := range splitOutside(s[1:end], ",") {
			if n, v, ok := strings.Cut(kv, "="); ok {
				e.vars.Set(strings.TrimSpace(n), strings.Trim(v, "'"))
			}
		}
		s = strings.TrimSpace(s[end+1:])
	}
	return s
}

// stripLegVars removes per-leg [..] / {..} prefixes and returns their vars.
func stripLegVars(s string) (string, map[string]string) {
	vars := map[string]string{}
	for len(s) > 0 && (s[0] == '[' || s[0] == '{') {
		close := byte(']')
		if s[0] == '{' {
			close = '}'
		}
		end := strings.IndexByte(s, close)
		if end < 0 {
			break
		}
		for _, kv := range splitOutside(s[1:end], ",") {
			if n, v, ok := strings.Cut(kv, "="); ok {
				vars[strings.TrimSpace(n)] = strings.Trim(v, "'")
			}
		}
		s = strings.TrimSpace(s[end+1:])
	}
	return s, vars
}

// splitOutside splits s on sep where sep is not inside {…}, […] or quotes.
func splitOutside(s, sep string) []string {
	var out []string
	depth := 0
	quote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			quote = !quote
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && !quote && strings.HasPrefix(s[i:], sep) {
				out = append(out, s[start:i])
				start = i + len(sep)
				i += len(sep) - 1
			}
		}
	}
	return append(out, s[start:])
}

// splitLegs splits one failover step into simultaneous legs (",") and
// enterprise legs (":_:").
func splitLegs(step string) []string {
	var out []string
	for _, part := range splitOutside(step, ":_:") {
		out = append(out, splitOutside(part, ",")...)
	}
	return out
}

// splitBridgeLegs is the simultaneous-leg splitter kept for callers that
// only need the comma form.
func splitBridgeLegs(data string) []string { return splitOutside(data, ",") }

// legsFor resolves one bridge leg string into dial targets.
func (e *exec) legsFor(target string) []leg {
	lower := strings.ToLower(target)
	switch {
	case strings.HasPrefix(lower, "user/"):
		return e.userLegs(target[len("user/"):])
	case strings.HasPrefix(lower, "sofia/gateway/"):
		rest := target[len("sofia/gateway/"):]
		gw, number, _ := strings.Cut(rest, "/")
		if at := strings.Index(number, "@"); at >= 0 {
			number = number[:at]
		}
		e.note("bridge via gateway %q → VoiceML carrier/BYOC routing; dialing %s as a number", gw, number)
		return e.numberLeg(number)
	case strings.HasPrefix(lower, "sofia/"):
		rest := target[len("sofia/"):]
		_, addr, _ := strings.Cut(rest, "/") // drop the profile
		return e.addressLegs(addr)
	case strings.HasPrefix(lower, "loopback/"):
		// loopback/<dest>[/<context>] re-runs the dialplan for dest as a new
		// leg; FusionPBX uses it to send ring-group members to outbound
		// routes. A local user dials the user, anything else dials out.
		dest := strings.SplitN(target[len("loopback/"):], "/", 2)[0]
		if x := e.sn.findExtension(e.call.DomainUUID, dest); x != nil {
			return e.userLegs(dest + "@" + e.call.DomainName)
		}
		return e.numberLeg(dest)
	case strings.HasPrefix(lower, "group/"), strings.HasPrefix(lower, "directory/"),
		strings.HasPrefix(lower, "error/"), strings.HasPrefix(lower, "fifo/"):
		e.note("bridge target %q has no TwiML counterpart; skipped", target)
		return nil
	case strings.HasPrefix(lower, "sip:"), strings.Contains(target, "@"):
		return e.addressLegs(target)
	default:
		if x := e.sn.findExtension(e.call.DomainUUID, target); x != nil {
			return e.userLegs(target + "@" + e.call.DomainName)
		}
		return e.numberLeg(target)
	}
}

// addressLegs resolves "<user>@<host>": a migrated domain's user becomes a
// VoiceML SIP leg (follow-me aware); a foreign host is dialed as a SIP URI.
func (e *exec) addressLegs(addr string) []leg {
	addr = strings.TrimPrefix(strings.TrimPrefix(addr, "sip:"), "SIP:")
	user, host, found := strings.Cut(addr, "@")
	if !found {
		if x := e.sn.findExtension(e.call.DomainUUID, user); x != nil {
			return e.userLegs(user + "@" + e.call.DomainName)
		}
		return e.numberLeg(user)
	}
	if hostOnly, _, _ := strings.Cut(host, ":"); e.sn.domainsByName[strings.ToLower(hostOnly)] != nil {
		return e.userLegs(user + "@" + hostOnly)
	}
	return []leg{{Kind: "sip", Target: "sip:" + addr}}
}

// userLegs resolves user/<u>@<d>: an active follow-me rule expands into its
// destinations (the static 500_follow-me-destinations.xml intercept, which
// never migrates as a DB row); otherwise it is the user's VoiceML SIP leg.
func (e *exec) userLegs(userAtDomain string) []leg {
	if fm := e.followMeFor(userAtDomain); fm != nil {
		e.note("bridge target user/%s intercepted by follow-me (%d destinations)", userAtDomain, len(fm.Destinations))
		legs, timeout := e.followMeLegs(fm)
		if timeout > e.followMeTimeout {
			e.followMeTimeout = timeout
		}
		return legs
	}
	return []leg{{Kind: "sip", Target: e.sipTarget(userAtDomain)}}
}

func (e *exec) numberLeg(n string) []leg {
	n = normalizeNumber(n)
	if n == "" {
		return nil
	}
	return []leg{{Kind: "number", Target: n}}
}

// normalizeNumber renders a dialed number in the E.164 form VoiceML's
// <Number> expects: NANP 10-digit and 1+10-digit numbers gain +1, a 011
// international prefix becomes +. Anything else (short codes, extensions)
// passes through unchanged.
func normalizeNumber(n string) string {
	n = strings.TrimSpace(n)
	if n == "" {
		return ""
	}
	plus := strings.HasPrefix(n, "+")
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, n)
	if digits == "" {
		return n
	}
	switch {
	case plus:
		return "+" + digits
	case len(digits) == 10 && digits[0] >= '2':
		return "+1" + digits
	case len(digits) == 11 && digits[0] == '1':
		return "+" + digits
	case strings.HasPrefix(digits, "011") && len(digits) > 7:
		return "+" + digits[3:]
	}
	return digits
}

// sipTarget converts "user@fusiondomain" to "sip:user@voicemldomain", applying
// the domain translation recorded by the mapping layer when present.
func (e *exec) sipTarget(userAtDomain string) string {
	userAtDomain = strings.TrimSpace(userAtDomain)
	userAtDomain = strings.TrimPrefix(userAtDomain, "user/")
	userAtDomain = strings.TrimPrefix(userAtDomain, "sip:")
	user, domain, _ := strings.Cut(userAtDomain, "@")
	if domain == "" {
		domain = e.call.DomainName
	}
	if mapped, ok := e.sn.sipDomains[strings.ToLower(domain)]; ok {
		domain = mapped
	}
	return "sip:" + user + "@" + domain
}

// callTimeout is the ring timeout for a bridge: call_timeout when set, else
// FreeSWITCH's 60-second originate default.
func (e *exec) callTimeout() int {
	if t, ok := e.vars.Get("call_timeout"); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil && n > 0 {
			return n
		}
	}
	return 60
}

// clampTimeout bounds a <Dial timeout> to Twilio's 5..600 seconds.
func clampTimeout(n int) int {
	switch {
	case n <= 0:
		return 60
	case n < 5:
		return 5
	case n > 600:
		return 600
	}
	return n
}

// dialCallerID is the caller ID presented on outbound legs:
// effective_caller_id_number (outbound routes set it from the user's
// outbound_caller_id_number). VoiceML only presents owned or verified
// numbers; anything else is the platform's call to refuse.
func (e *exec) dialCallerID() string {
	if cid, ok := e.vars.Get("effective_caller_id_number"); ok && strings.TrimSpace(cid) != "" {
		return normalizeNumber(cid)
	}
	return ""
}

// ---------------------------------------------------------------------------
// transfer, respond, conference, record, voicemail
// ---------------------------------------------------------------------------

// actTransfer handles "destination [dialplan] [context]". TwiML cannot loop
// back into the dialplan within one response, so the call is <Redirect>ed to
// the runtime's own voice endpoint, which hunts again for the new
// destination. Without a context the current one is kept (FreeSWITCH).
func (e *exec) actTransfer(data string) {
	fields := strings.Fields(data)
	if len(fields) == 0 {
		e.note("transfer with empty destination")
		return
	}
	dest := fields[0]
	if len(fields) >= 2 && !strings.EqualFold(fields[1], "XML") {
		e.note("transfer to %s uses dialplan %q; only XML dialplans migrate — treating as XML", dest, fields[1])
	}
	context := e.call.Context
	if len(fields) >= 3 {
		context = fields[2]
	}
	base := e.in.baseURL()
	if base == "" {
		e.note("transfer to %s: runtime base URL not configured; cannot <Redirect>", dest)
		e.hangup()
		return
	}
	q := url.Values{}
	q.Set("transfer_to", dest)
	q.Set("context", context)
	e.add(Redirect(fmt.Sprintf("%s/domain/%s/voice?%s", base, e.call.DomainUUID, q.Encode())))
	e.sess.Pending = nil
	e.block = true
}

// actRespond maps a SIP response code to <Reject> or <Hangup>. TwiML's
// <Reject reason> accepts only "busy" and "rejected".
func (e *exec) actRespond(data string) {
	code := strings.Fields(data + " ")[0]
	switch code {
	case "486", "600":
		e.add(Reject("busy"))
	case "403", "404", "480", "503", "603":
		e.add(Reject("rejected"))
	default:
		e.add(Hangup())
	}
	e.stop = true
}

// actConference parses "name[@profile][+flags{a|b}][+pin]" →
// <Dial><Conference>. The room name is domain-scoped: VoiceML conference
// names are account-wide.
func (e *exec) actConference(data string) {
	name := data
	flags := ""
	if i := strings.Index(name, "+flags{"); i >= 0 {
		end := strings.Index(name[i:], "}")
		if end > 0 {
			flags = name[i+len("+flags{") : i+end]
		}
		name = name[:i]
	}
	if at := strings.Index(name, "@"); at >= 0 {
		name = name[:at]
	}
	if plus := strings.Index(name, "+"); plus >= 0 {
		e.note("conference %q: inline PIN has no <Conference> counterpart; not enforced", name)
		name = name[:plus]
	}
	name = strings.TrimSpace(name)
	if name == "" {
		e.note("conference with empty room name")
		return
	}
	var attrs []Attr
	for _, f := range strings.Split(flags, "|") {
		switch strings.TrimSpace(f) {
		case "mute":
			attrs = append(attrs, Attr{"muted", "true"})
		case "moderator":
			attrs = append(attrs, Attr{"startConferenceOnEnter", "true"})
		case "wait-mod":
			attrs = append(attrs, Attr{"startConferenceOnEnter", "false"})
		case "endconf":
			attrs = append(attrs, Attr{"endConferenceOnExit", "true"})
		case "":
		default:
			e.note("conference flag %q has no <Conference> counterpart; ignored", f)
		}
	}
	e.startDial(&dialJob{
		Kind:      "conference",
		Room:      model.ScopedName(e.call.DomainName, name),
		RoomAttrs: attrs,
	})
}

// actRecord emits a <Record>. FreeSWITCH's record app takes
// "<path> [+<time_limit_secs>] [<silence_thresh>] [<silence_hits>]"
// (mod_dptools record_function: argv[1] limit, argv[2] thresh, argv[3]
// silence_hits). The faithful Twilio mapping:
//
//   - limit → maxLength;
//   - FreeSWITCH arms its trailing-silence stop only when thresh > 0
//     (switch_ivr_play_say.c: the counter is samplerate*silence_hits/
//     samples_per_packet 20 ms frames — exactly silence_hits seconds, with
//     a 3-second default when silence_hits is omitted or 0), and Twilio's
//     <Record timeout> is the same "seconds of silence" semantic with
//     timeout="0" disabling it (docs/voice/twiml/record, fetched
//     2026-12-26): thresh armed → timeout = silence_hits (or 3), no
//     threshold → timeout="0", because Twilio's 5-second default would
//     cut a recording FreeSWITCH would have kept running;
//   - the threshold value itself has no Twilio counterpart: the platform's
//     silence monitor uses its own fixed energy threshold.
func (e *exec) actRecord(data string) {
	var attrs []Attr
	f := strings.Fields(data)
	if len(f) >= 2 {
		if n, err := strconv.Atoi(strings.TrimPrefix(f[1], "+")); err == nil && n > 0 {
			attrs = append(attrs, Attr{"maxLength", strconv.Itoa(n)})
		}
	}
	timeout := 0 // FreeSWITCH without a threshold never stops on silence
	if len(f) >= 3 {
		if thresh, err := strconv.Atoi(f[2]); err == nil && thresh > 0 {
			timeout = 3 // FreeSWITCH's default when silence_hits is omitted or 0
			if len(f) >= 4 {
				if n, err := strconv.Atoi(f[3]); err == nil && n > 0 {
					timeout = n
				}
			}
			e.note("record %q: silence threshold %q has no Twilio counterpart; the platform silence monitor uses its own fixed energy threshold", data, f[2])
		}
	}
	if timeout >= 0 {
		attrs = append(attrs, Attr{"timeout", strconv.Itoa(timeout)})
	}
	e.note("record %q: recording storage follows platform defaults (the FreeSWITCH path does not migrate)", data)
	action, seq := e.callbackURL(EndpointDial, nil)
	if action == "" {
		e.add(Record(attrs...))
		return
	}
	attrs = append(attrs, Attr{"action", action}, Attr{"method", "POST"})
	e.add(Record(attrs...))
	// The record app returns to the dialplan when recording ends.
	e.sess.Pending = &pending{Kind: "resume", Seq: seq}
	e.block = true
}

// phraseText approximates the stock FreeSWITCH phrases FusionPBX scripts
// use with <Say> text; any other phrase is skipped with a note.
var phraseText = map[string]string{
	"voicemail_enter_pass":                   "Please enter your pin number, followed by the pound key.",
	"voicemail_fail_auth":                    "Authentication failed.",
	"goodbye":                                "Goodbye.",
	"pin_number_start":                       "",
	"pin_number_enter_extension":             "Please enter your extension number, followed by the pound key.",
	"voicemail_invalid_extension":            "That extension is not valid.",
	"conference_enter_pin":                   "Please enter the conference pin number, followed by the pound key.",
	"ivr-call_forwarding_has_been_set":       "Call forwarding has been set.",
	"ivr-call_forwarding_has_been_cancelled": "Call forwarding has been cancelled.",
}

// actVoicemail emits Twilio's voicemail composition (the runtime has no
// native mailbox — that would break parity): a greeting then <Record>. The
// recording lands in the platform's recording storage exactly as a Twilio
// <Record> does. FusionPBX's `voicemail <profile> <domain> <extension>`
// names the mailbox in the last field.
func (e *exec) actVoicemail(data string) {
	fields := strings.Fields(data)
	var ext string
	if len(fields) > 0 {
		ext = fields[len(fields)-1]
	}
	e.voicemailDeposit(e.enabledVoicemail(ext))
}

// voicemailDeposit takes a message for box (nil: for no mailbox).
func (e *exec) voicemailDeposit(box *model.Voicemail) {
	// Greeting: the mailbox's recorded greeting when its audio has been
	// uploaded to the media store; otherwise the default prompt.
	if box != nil {
		if g := e.sn.findVoicemailGreeting(e.call.DomainUUID, box.GreetingID); g != nil && g.MigratedURL != "" {
			e.add(Play(g.MigratedURL))
			e.emitVoicemailRecord(box)
			return
		}
	}
	e.add(Say("Please leave a message at the beep. Press the pound key when finished.", "", ""))
	e.emitVoicemailRecord(box)
}

// emitVoicemailRecord emits the <Record> for a voicemail: FusionPBX's
// message_max_length (300s) and message_silence_seconds (3s), a beep, and
// transcription when the mailbox enables it. The recording callback resumes
// the dialplan (the action after `voicemail`, usually hangup) and files the
// platform recording into the mailbox's *97 index; a transcription arrives
// separately on the transcribeCallback request.
func (e *exec) emitVoicemailRecord(box *model.Voicemail) {
	attrs := []Attr{
		{"maxLength", "300"},
		{"timeout", "3"},
		{"playBeep", "true"},
	}
	transcribe := box != nil && box.Transcription
	if transcribe {
		attrs = append(attrs, Attr{"transcribe", "true"})
	}
	e.note("voicemail: greeting + <Record> (recording stored by the platform)")
	action, seq := e.callbackURL(EndpointDial, nil)
	if action == "" {
		e.add(Record(attrs...))
		return
	}
	attrs = append(attrs, Attr{"action", action}, Attr{"method", "POST"})
	if transcribe {
		// The transcription result is POSTed to its own runtime endpoint
		// (signature-verified like every other route) and filed into the
		// mailbox index by RecordingSid.
		if tURL, _ := e.callbackURL(EndpointVMTrans, nil); tURL != "" {
			attrs = append(attrs, Attr{"transcribeCallback", tURL}, Attr{"transcribeCallbackMethod", "POST"})
		}
	}
	var boxUUID string
	if box != nil {
		boxUUID = box.UUID
	}
	e.add(Record(attrs...))
	e.sess.Pending = &pending{Kind: "resume", Seq: seq, RecordBox: boxUUID}
	e.block = true
}

// actLua dispatches a "lua" dialplan action on its script name. Unknown
// scripts are noted, never silently dropped.
func (e *exec) actLua(data string) {
	script := strings.ToLower(strings.TrimSpace(data))
	switch {
	case strings.Contains(script, "call_flow.lua"):
		e.actCallFlow()
	case strings.Contains(script, "follow_me.lua"):
		e.actFollowMeToggle()
	case strings.Contains(script, "app.lua follow_me"), strings.Contains(script, "follow_me/index.lua"):
		e.actFollowMe()
	case strings.Contains(script, "app.lua ring_groups"), strings.Contains(script, "ring_groups/index.lua"):
		uuid, _ := e.vars.Get("ring_group_uuid")
		e.actRingGroup(uuid)
	case strings.Contains(script, "app.lua conference_center"), strings.Contains(script, "conference_center/index.lua"):
		e.actConferenceCenter()
	case strings.Contains(script, "ivr_menu.lua"):
		uuid, _ := e.vars.Get("ivr_menu_uuid")
		e.actIVR(uuid)
	case strings.Contains(script, "pin_number.lua"):
		e.actPINNumber()
	case strings.Contains(script, "app.lua voicemail"), strings.Contains(script, "voicemail/index.lua"),
		strings.Contains(script, "voicemail.lua"):
		e.actVoicemailApp(data)
	default:
		e.note("lua script %q is not interpreted by the runtime; skipped", data)
	}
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
