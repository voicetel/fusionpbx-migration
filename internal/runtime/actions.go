package runtime

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// runAction executes one dialplan action row (data already expanded).
// Applications without a handler are logged and noted, never silently dropped.
func (e *exec) runAction(a model.DialplanDetail) {
	app := strings.ToLower(strings.TrimSpace(a.Type))
	if handle, ok := appHandlers[app]; ok {
		handle(e, a.Data)
		return
	}
	if _, known := skippedApps[app]; known {
		e.note("action %q is switch-internal with no TwiML counterpart; skipped (data=%q)", app, a.Data)
		return
	}
	e.note("unsupported action %q (data=%q)", app, a.Data)
}

// appHandlers are the dialplan applications the runtime carries out. init
// fills it, because some handlers run other actions.
var appHandlers map[string]func(e *exec, data string)

func init() {
	// VoiceML answers with the first verb that needs it (see
	// exec.unanswered), early media is platform controlled, and the platform
	// stores recordings (mkdir).
	nothing := func(*exec, string) {}
	appHandlers = map[string]func(e *exec, data string){
		"answer":     func(e *exec, _ string) { e.sess.Answered = true },
		"pre_answer": nothing, "acknowledge_call": nothing, "ring_ready": nothing,
		"mkdir": nothing,

		"set": (*exec).actSet, "export": (*exec).actExport, "set_global": (*exec).actSetGlobal,
		"unset":      func(e *exec, data string) { e.vars.Unset(strings.TrimSpace(data)) },
		"multiset":   func(e *exec, data string) { eachVariable(data, e.actSet) },
		"multiunset": func(e *exec, data string) { eachVariable(data, e.vars.Unset) },
		"translate":  (*exec).actTranslate,
		"privacy":    (*exec).actPrivacy,
		"hash":       func(e *exec, data string) { e.hash(data) },
		"log":        func(e *exec, data string) { logf("%s: dialplan log: %s", e.sess.CallSid, data) },

		"sleep":    (*exec).actSleep,
		"playback": (*exec).actPlayback, "play_file": (*exec).actPlayback, "streamfile": (*exec).actPlayback,
		"phrase": func(e *exec, data string) { e.playMedia(&e.verbs, "phrase:"+data) },
		"say":    (*exec).actSay,
		"read":   (*exec).actRead,

		"bridge":            (*exec).actBridge,
		"transfer":          (*exec).actTransfer,
		"execute_extension": (*exec).actExecuteExtension,
		"hangup":            (*exec).hangupCause,
		"respond":           (*exec).actRespond,
		"conference":        (*exec).actConference,
		"ring_group":        (*exec).actRingGroup, // not a FreeSWITCH app; accepted for hand-edited IRs
		"callcenter":        (*exec).actCallCenter, "call_center": (*exec).actCallCenter,
		"ivr":       (*exec).actIVR,
		"voicemail": (*exec).actVoicemail,
		"lua":       (*exec).actLua,

		"record":              (*exec).actRecord,
		"record_session":      func(e *exec, data string) { e.sess.Recording = strings.TrimSpace(data) != "" },
		"stop_record_session": func(e *exec, _ string) { e.sess.Recording = false },
	}
}

// putSet parses set/export action data the way FreeSWITCH does: base_set
// splits at the first "=" or, without one, the first ","; export_function
// splits at "=" only. A missing separator or an empty value passes NULL and
// removes the channel variable; an empty name is a no-op. The name is taken
// literally: "nolocal:foo" is a variable of that name, and foo stays as it is.
func (e *exec) putSet(data string, comma bool) {
	name, value := data, ""
	if i := strings.IndexByte(data, '='); i >= 0 {
		name, value = data[:i], data[i+1:]
	} else if comma {
		if i := strings.IndexByte(data, ','); i >= 0 {
			name, value = data[:i], data[i+1:]
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	if value == "" {
		// FreeSWITCH's base_set passes NULL for an empty value and removes
		// the channel variable; "_undef_" is an ordinary value there.
		e.vars.Unset(name)
		return
	}
	e.vars.Set(name, value)
}

// actSet parses a set/multiset assignment ("name=value" or "name,value").
func (e *exec) actSet(data string) { e.putSet(data, true) }

// actSetGlobal is set_global: FreeSWITCH's set_global_function calls
// switch_core_set_variable (mod_dptools.c), which writes the switch's global
// variable table rather than a channel variable. Here it writes the
// Interpreter's process-wide core variable map, visible to every later and
// concurrent call on this process (not shared across --store=postgres
// instances). As in switch_core_set_variable, a missing "=" or an empty value
// passes NULL and removes the variable from the global table (it does not
// fall back to an earlier v_vars value).
func (e *exec) actSetGlobal(data string) {
	if data == "" {
		e.note("set_global with no variable name; ignored")
		return
	}
	name, value, _ := strings.Cut(data, "=")
	if value == "" {
		e.in.delCoreVar(name)
		return
	}
	e.in.setCoreVar(name, value)
}

const (
	originationNumber = "origination_caller_id_number"
	originationName   = "origination_caller_id_name"
	// exportedVar + one of these lists the exported variables that give the
	// called leg it. FreeSWITCH records the variable's name in its export list
	// and reads the current value when the leg is dialed, so later set/unset
	// actions take effect too.
	exportedVar = "exported:"
)

// actExport is set for a variable that the called legs get too. The ones
// that matter there are the caller ID's, which a mere set does not change.
func (e *exec) actExport(data string) {
	e.putSet(data, false)
	name, value, _ := strings.Cut(data, "=")
	name = strings.TrimSpace(name)
	called := calledLegName(name)
	if value == "" || called != originationNumber && called != originationName {
		return
	}
	list, _ := e.vars.Get(exportedVar + called)
	e.vars.Set(exportedVar+called, strings.TrimPrefix(list+","+name, ","))
}

// calledLegName is the name an exported variable has on the called leg:
// FreeSWITCH drops a "nolocal:" or "_nolocal_" prefix there, in any case.
func calledLegName(name string) string {
	for _, prefix := range []string{"nolocal:", "_nolocal_"} {
		if len(name) >= len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			return name[len(prefix):]
		}
	}
	return name
}

// exported is the value of originationNumber or originationName that the called
// leg gets from the exported variables. FreeSWITCH reads each one when it dials,
// and a later one replaces an earlier one; one without a value is passed over.
func (e *exec) exported(called string) string {
	list, _ := e.vars.Get(exportedVar + called)
	names := strings.Split(list, ",")
	for i := len(names) - 1; i >= 0; i-- {
		if n, _ := e.vars.Get(names[i]); strings.TrimSpace(n) != "" {
			if n == "_undef_" {
				return ""
			}
			return n
		}
	}
	return ""
}

// eachVariable splits the data of multiset and multiunset, which is separated
// by spaces or by the character after a leading "^^".
func eachVariable(data string, do func(string)) {
	sep := " "
	if rest, ok := strings.CutPrefix(data, "^^"); ok && rest != "" {
		sep, data = rest[:1], rest[1:]
	}
	for _, v := range strings.Split(data, sep) {
		if v = strings.TrimSpace(v); v != "" {
			do(v)
		}
	}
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

// actPlayback emits <Play> for each "!"- or comma-separated file.
func (e *exec) actPlayback(data string) {
	for _, f := range playbackFiles(data) {
		e.playMedia(&e.verbs, f)
	}
}

// ---------------------------------------------------------------------------
// bridge
// ---------------------------------------------------------------------------

// actBridge parses a FreeSWITCH bridge string into a dial job:
//
//	{var=val,…}    variables of all legs
//	[var=val,…]    variables of one leg
//	a,b            legs ringing simultaneously (also ":_:" enterprise)
//	a|b            failover: b rings only when a fails
//
// Leg forms: user/<u>@<d>, group/<call group>@<d>, sofia/<profile>/<u>@<d>,
// sofia/gateway/<gw>/<number>, loopback/<dest> (follow-me aware), a bare number or extension.
func (e *exec) actBridge(data string) {
	data = strings.TrimSpace(data)
	data, all := stripVars(data, "{")
	job := &dialJob{Kind: "bridge", CallerID: e.dialCallerID(), CallerName: e.dialCallerName()}
	e.busy = false
	for _, stepStr := range splitOutside(data, "|") {
		var st dialStep
		var numbers []string // the caller IDs that legs of the step have of their own
		name := ""           // and the first of their names
		timeout := 0
		e.followMeTimeout = 0
		for _, legStr := range splitLegs(stepStr) {
			legStr = strings.TrimSpace(legStr)
			if legStr == "" {
				continue
			}
			legStr, own := stripVars(legStr, "[{")
			vars := maps.Clone(all)
			maps.Copy(vars, own)
			ring := e.legTimeout(vars)
			if ring == 0 {
				e.note("bridge target %q never rings: its delay is not over when the ringing ends", legStr)
				continue
			}
			legs := e.legsFor(legStr)
			if q := e.confirmFor(func(name string) string { return vars[name] }); q != nil {
				ask(legs, q)
			}
			if len(legs) > 0 {
				timeout = max(timeout, ring)
				numbers = append(numbers, vars[originationNumber])
				name = cmp.Or(name, vars[originationName])
			}
			st.Legs = append(st.Legs, legs...)
		}
		if len(st.Legs) == 0 {
			continue
		}
		if e.followMeTimeout > 0 {
			// Follow-me took the place of a loopback leg; its own
			// per-destination timeouts rule (520_follow-me-destinations.xml
			// unsets call_timeout).
			timeout = e.followMeTimeout
		}
		st.Timeout = clampTimeout(timeout)
		st.CallerID, st.CallerName = e.legCallerID(numbers), name
		job.Steps = append(job.Steps, st)
	}
	if len(job.Steps) == 0 {
		e.note("bridge %q produced no dialable legs", data)
		cause := "NO_ROUTE_DESTINATION"
		if e.busy {
			cause = "USER_BUSY"
		}
		e.vars.Set("originate_disposition", cause)
		if !e.continuesAfter(cause) {
			e.hangupCause(cause)
		}
		return
	}
	e.startDial(job)
}

// legTimeout is how long a leg with these variables rings, counted from the
// start of the round and with its delay. 0 is not at all.
func (e *exec) legTimeout(vars map[string]string) int {
	limit := e.callTimeout()
	if t := atoiOr(vars["originate_timeout"], 0); t > 0 {
		limit = t
	}
	delay := max(0, atoiOr(vars["leg_delay_start"], 0), atoiOr(vars["originate_delay_start"], 0))
	if delay >= limit {
		return 0
	}
	if t := atoiOr(vars["leg_timeout"], 0); t > 0 {
		return min(delay+t, limit)
	}
	return limit
}

// legCallerID is the caller ID that the legs of a step have of their own, ""
// for none. A <Dial> has one for all its targets.
func (e *exec) legCallerID(numbers []string) string {
	number := ""
	for _, n := range numbers {
		if number == "" {
			number = n
		}
	}
	if slices.ContainsFunc(numbers, func(n string) bool { return n != number }) {
		e.note("the targets of a bridge have caller IDs of their own; all of them get %q", number)
	}
	return e.vars.normalizeNumber(number)
}

// stripVars removes the variables in front of a target or of the whole string
// and returns them. open has the brackets they can be in.
func stripVars(s, open string) (string, map[string]string) {
	vars := map[string]string{}
	for s != "" && strings.IndexByte(open, s[0]) >= 0 {
		end := strings.IndexByte(s, s[0]+2) // "]" and "}" are two after "[" and "{"
		if end < 0 {
			break
		}
		list, sep := s[1:end], ","
		if rest, ok := strings.CutPrefix(list, "^^"); ok && rest != "" {
			sep, list = rest[:1], rest[1:]
		}
		for _, kv := range splitOutside(list, sep) {
			// switch_event_create_brackets cleans the pair, then its halves.
			if n, v, ok := strings.Cut(unquote(kv, sep[0]), "="); ok {
				vars[unquote(n, '=')] = unquote(v, '=')
			}
		}
		s = strings.TrimSpace(s[end+1:])
	}
	return s, vars
}

// splitOutside splits s on sep where sep is not inside {…}, […] or quotes.
// An apostrophe that no other one follows is no quote, as in FreeSWITCH, and
// neither it nor sep has its meaning after a backslash.
func splitOutside(s, sep string) []string {
	var out []string
	depth := 0
	quote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if next := s[i+1:]; next != "" && (next[0] == '\\' || next[0] == '\'' || strings.HasPrefix(next, sep)) {
				i++
			}
		case '\'':
			quote = !quote && strings.IndexByte(s[i+1:], '\'') >= 0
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
		return e.gatewayLegs(target[len("sofia/gateway/"):])
	case strings.HasPrefix(lower, "sofia/"):
		rest := target[len("sofia/"):]
		_, addr, _ := strings.Cut(rest, "/") // drop the profile
		return e.addressLegs(addr)
	case strings.HasPrefix(lower, "loopback/"):
		// loopback/<dest>[/<context>] re-runs the dialplan for dest as a new
		// leg; FusionPBX uses it to send ring-group members to outbound
		// routes. For a local user the dialplan follows call forwarding and
		// follow-me; anything else dials out.
		dest, context, _ := strings.Cut(target[len("loopback/"):], "/")
		context, _, _ = strings.Cut(context, "/") // drop the dialplan type
		if x := e.findExtension(e.call.DomainUUID, dest); x != nil && !doNotDisturb(x) {
			dest = e.followAllForward(e.call.DomainUUID, dest, followMeForwards)
		}
		if e.findExtension(e.call.DomainUUID, dest) == nil {
			return e.dialedLegs(dest, context)
		}
		if fm := e.followMeFor(dest); fm != nil && !e.followingMe {
			e.note("bridge target %q goes to follow-me (%d destinations)", target, len(fm.Destinations))
			legs, timeout := e.followMeLegs(fm)
			e.followMeTimeout = max(e.followMeTimeout, timeout)
			return legs
		}
		return e.userLegs(dest + "@" + e.call.DomainName)
	case lower == "error/user_busy":
		e.busy = true
		return nil
	case strings.HasPrefix(lower, "group/"):
		return e.callGroupLegs(target[len("group/"):])
	case strings.HasPrefix(lower, "directory/"),
		strings.HasPrefix(lower, "error/"), strings.HasPrefix(lower, "fifo/"):
		e.note("bridge target %q has no TwiML counterpart; skipped", target)
		return nil
	case strings.HasPrefix(lower, "sip:"), strings.Contains(target, "@"):
		return e.addressLegs(target)
	default:
		if x := e.findExtension(e.call.DomainUUID, target); x != nil {
			return e.userLegs(target + "@" + e.call.DomainName)
		}
		return e.numberLeg(target)
	}
}

// addressLegs resolves "<user>@<host>": a migrated domain's user becomes a
// VoiceML SIP leg; a foreign host is dialed as a SIP URI.
func (e *exec) addressLegs(addr string) []leg {
	secure := false
	if scheme, rest, ok := strings.Cut(addr, ":"); ok && (strings.EqualFold(scheme, "sip") || strings.EqualFold(scheme, "sips")) {
		addr, secure = rest, strings.EqualFold(scheme, "sips")
	}
	user, host, found := strings.Cut(addr, "@")
	if registered, domain, ok := strings.Cut(addr, "%"); ok && !found { // the user's registered phone
		x := e.vars.directory(registered, domain)
		if x == nil {
			e.note("bridge target %q: no such extension; skipped", addr)
			return nil
		}
		return []leg{{Kind: "sip", Target: e.sipTarget(x.Extension + "@" + domain)}}
	}
	if !found {
		if x := e.findExtension(e.call.DomainUUID, user); x != nil {
			return e.userLegs(user + "@" + e.call.DomainName)
		}
		return e.numberLeg(user)
	}
	host, params, _ := strings.Cut(host, ";")
	if hostOnly, _, _ := strings.Cut(host, ":"); e.sn.domainsByName[strings.ToLower(hostOnly)] != nil {
		return e.userLegs(user + "@" + hostOnly)
	}
	params = strings.ToLower(params)
	if secure && !strings.Contains(params, "transport=") {
		addr += ";transport=tls"
		params = "transport=tls"
	}
	if slices.Contains(strings.Split(params, ";"), "transport=tls") {
		e.note("%q is a SIP address over TLS, which VoiceML cannot dial yet; the call to it fails", addr)
	}
	return []leg{{Kind: "sip", Target: "sip:" + addr}}
}

// userLegs resolves user/<u>@<d> to the user's VoiceML SIP leg. It does not
// follow follow-me, as directory.lua's dial string does not: that is the work
// of a dialplan (520_follow-me-destinations.xml), for a number that is dialed.
func (e *exec) userLegs(userAtDomain string) []leg {
	user, domain, _ := strings.Cut(userAtDomain, "@")
	if x := e.vars.directory(user, domain); x != nil && doNotDisturb(x) {
		e.busy = true // directory.lua's dial string is error/user_busy
		return nil
	}
	return []leg{{Kind: "sip", Target: e.sipTarget(userAtDomain)}}
}

// callGroupLegs resolves "<group>@<domain>": the extensions whose call_group
// names the group ring together (group_call.lua). A "+F" for ringing them in
// turn, which FusionPBX does not write, is ignored.
func (e *exec) callGroupLegs(target string) []leg {
	target, _, _ = strings.Cut(target, "+")
	group, domain, _ := strings.Cut(target, "@")
	domainUUID := e.call.DomainUUID
	if domain == "" {
		domain = e.call.DomainName
	} else if d := e.sn.domainsByName[strings.ToLower(domain)]; d != nil {
		domainUUID = d.UUID
	} else {
		e.note("call group %q is in an unknown domain", target)
		return nil
	}
	var legs []leg
	for _, x := range e.sn.cfg.Extensions {
		if !x.Enabled || x.DomainUUID != domainUUID {
			continue
		}
		for _, g := range strings.Split(x.CallGroup, ",") {
			if g = strings.TrimSpace(g); g != "" && strings.EqualFold(g, strings.TrimSpace(group)) {
				legs = append(legs, e.userLegs(x.Extension+"@"+domain)...)
				break
			}
		}
	}
	if len(legs) == 0 {
		e.note("call group %q has nobody to ring", target)
	}
	return legs
}

// gatewayLegs resolves "<gateway>/<number>": over the gateway's BYOC trunk
// when the operator mapped it, else over VoiceML's carrier.
func (e *exec) gatewayLegs(rest string) []leg {
	gw, number, _ := strings.Cut(rest, "/")
	number, _, _ = strings.Cut(number, "@")
	trunk := e.sn.trunkFor(e.call.DomainUUID, gw)
	if trunk == "" {
		e.note("gateway %q is not mapped to a BYOC trunk; dialing %s over VoiceML's carrier", gw, number)
		return e.numberLeg(number)
	}
	if number = e.dialNumber(number); number == "" {
		return nil
	}
	return []leg{{Kind: "number", Target: number, Byoc: trunk}}
}

func (e *exec) numberLeg(n string) []leg {
	n = e.dialNumber(n)
	if n == "" {
		return nil
	}
	return []leg{{Kind: "number", Target: carrierServiceNumber(n)}}
}

// dialNumber is the telephone number to dial for a target, "" when it is none:
// the digits in a feature code or a dial string of some other kind are not the
// number of anybody who is to be called.
func (e *exec) dialNumber(target string) string {
	number, _, _ := strings.Cut(strings.TrimSpace(target), ";") // ";npdi=yes"
	if number == "" {
		return ""
	}
	other := strings.Trim(strings.TrimPrefix(number, "+"), "0123456789 ().-")
	if other != "" || !strings.ContainsAny(number, "0123456789") {
		e.note("target %q is no telephone number; not dialed", target)
		return ""
	}
	return e.vars.normalizeNumber(number)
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

// clampTimeout converts a FusionPBX ring timeout N (the seconds a caller
// should ring) into the <Dial timeout> attribute VoiceML needs: VoiceML adds
// Twilio's five-second grace to the attribute (dial_executor.go:
// ringFor = timeout + 5, live-checked against Twilio in VoiceML),
// so the attribute is max(1, N-5), capped at XML 600 (605 s of ringing).
// N <= 0 is the switch's unset default: 60 s of ringing (XML 55). Ring times
// below 6 s cannot be reproduced exactly: XML 1 is the platform's floor and
// rings 6 s.
func clampTimeout(n int) int {
	if n <= 0 {
		n = 60
	}
	t := n - 5
	if t < 1 {
		t = 1
	}
	if t > 600 {
		t = 600
	}
	return t
}

// dialCallerID is the caller ID presented on outbound legs: an exported
// origination_caller_id_number, else effective_caller_id_number (outbound routes set it from the user's
// outbound_caller_id_number). VoiceML only presents owned or verified
// numbers; anything else is the platform's call to refuse.
func (e *exec) dialCallerID() string {
	if n := e.exported(originationNumber); n != "" {
		return e.vars.normalizeNumber(n)
	}
	if cid, ok := e.vars.Get("effective_caller_id_number"); ok && strings.TrimSpace(cid) != "" {
		return e.vars.normalizeNumber(cid)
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
	if leg := strings.ToLower(fields[0]); leg == "-bleg" || leg == "-both" {
		// The runtime only acts between bridges, when there is no B leg.
		// FreeSWITCH goes on then, or transfers the caller alone.
		e.note("transfer %q: no bridged leg to transfer", data)
		if fields = fields[1:]; leg == "-bleg" || len(fields) == 0 {
			return
		}
	}
	dest := fields[0]
	if len(fields) >= 2 && !strings.EqualFold(fields[1], "XML") {
		e.note("transfer to %s uses dialplan %q; only XML dialplans migrate — treating as XML", dest, fields[1])
	}
	context := e.call.Context
	if len(fields) >= 3 {
		context = fields[2]
	}
	if !e.sessionTransferAllowed() {
		e.vars.Set("hangup_cause", "EXCHANGE_ROUTING_ERROR")
		e.sess.Pending = nil
		e.note("transfer limit reached on transfer to %s; hanging up with EXCHANGE_ROUTING_ERROR", dest)
		e.hangup()
		return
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
// <Reject reason> accepts only "busy" and "rejected". FreeSWITCH refuses to send a
// code below 400 for this application ("Cannot respond" in mod_sofia.c), except
// 100 and 302, and goes on: 200 does not answer the call either.
func (e *exec) actRespond(data string) {
	fields := strings.Fields(data)
	code := ""
	if len(fields) > 0 {
		code = fields[0]
	}
	if n, _ := strtolPrefix(code); n > 0 && n < 400 && n != 302 {
		e.note("respond %q: neither ends nor answers the call; skipped", data)
		return
	}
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
//     silence monitor uses its own fixed energy threshold;
//   - playback_terminators → finishOnKey, "*" when it is not set (on_dtmf),
//     where Twilio's default is any key;
//   - the record app plays no tone: playBeep="false".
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
	attrs = append(attrs, Attr{"finishOnKey", e.recordKeys(data)}, Attr{"playBeep", "false"})
	e.note("record %q: recording storage follows platform defaults (the FreeSWITCH path does not migrate)", data)
	action, seq := e.callbackURL(EndpointDial, nil)
	if action == "" {
		e.add(Record(attrs...))
		return
	}
	attrs = append(attrs, Attr{"action", action}, Attr{"method", "POST"})
	// The record app returns to the dialplan when recording ends, also when
	// there was nothing to record and the action is not requested.
	e.add(Record(attrs...), Redirect(action))
	e.sess.Pending = &pending{Kind: "resume", Seq: seq}
	if len(f) > 0 {
		e.sess.Pending.Ref = f[0]
	}
	e.block = true
}

// recordKeys are the keys that end a recording. <Record> has no value for
// "none": an empty one means any key, so the switch's default stays.
func (e *exec) recordKeys(data string) string {
	set, _ := e.vars.Get("playback_terminators")
	switch strings.ToLower(strings.TrimSpace(set)) {
	case "any":
		return "1234567890*#"
	case "none":
		e.note("record %q: playback_terminators=none cannot be expressed; the * key ends the recording", data)
		return "*"
	}
	keys := strings.Map(func(k rune) rune {
		if strings.ContainsRune("1234567890*#", k) {
			return k
		}
		return -1
	}, set)
	if keys == "" {
		return "*"
	}
	return keys
}

// phraseText approximates the stock FreeSWITCH phrases FusionPBX scripts
// use with <Say> text; any other phrase is skipped with a note.
var phraseText = map[string]string{
	"voicemail_enter_id":                     "Please enter your ID, followed by the pound key.",
	"ivr-you_are_now_logged_in":              "You are now logged in.",
	"ivr-you_are_now_logged_out":             "You are now logged out.",
	"ivr-thank_you":                          "Thank you.",
	"voicemail_enter_pass":                   "Please enter your pin number, followed by the pound key.",
	"voicemail_fail_auth":                    "Authentication failed.",
	"goodbye":                                "Goodbye.",
	"voicemail_record_name":                  "At the tone please record your name, press any key or stop talking to end the recording.",
	"voicemail_goodbye":                      "Goodbye.",
	"pin_number_start":                       "",
	"pin_number_enter_extension":             "Please enter your extension number, followed by the pound key.",
	"voicemail_invalid_extension":            "That extension is not valid.",
	"conference_enter_pin":                   "Please enter the conference pin number, followed by the pound key.",
	"ivr-enter_destination_telephone_number": "Please enter the destination telephone number, followed by the pound key.",
	"ivr-that_was_an_invalid_entry":          "That was an invalid entry.",
	"ivr-please_try_again":                   "Please try again.",
	"ivr-thank_you_for_calling":              "Thank you for calling.",
	"ivr-hold_connect_call":                  "Please hold while I connect your call.",
	"ivr-call_cannot_be_completed_as_dialed": "Your call cannot be completed as dialed.",
	"ivr-call_being_transferred":             "Your call is being transferred.",
	"vm-no_answer_no_vm":                     "The extension you have dialed does not answer and there is no voicemail box set up for this extension.",
	"vm-goodbye":                             "Goodbye.",
	"vm-not_available_no_voicemail":          "The person you are trying to reach is not available and does not have voicemail.",
	"ivr-recording_started":                  "Recording started.",
	"ivr-please_enter_pin_followed_by_pound": "Please enter your pin number, followed by the pound key.",
	"ivr-pin_or_extension_is-invalid":        "The pin or extension you entered is not valid. I'm sorry.",
	"ivr-dnd_activated":                      "Do not disturb activated.",
	"ivr-dnd_cancelled":                      "Do not disturb cancelled.",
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

// luaScripts are the scripts the runtime carries out. The first entry with a
// part of the command line in it handles it.
var luaScripts = []struct {
	parts []string
	run   func(e *exec, data string)
}{
	{[]string{"ring_groups/resources/scripts/call_forward.lua"}, nil}, // not the one below
	{[]string{"call_forward.lua"}, (*exec).actCallForward},
	{[]string{"app.lua agent_status", "agent_status/index.lua"}, func(e *exec, _ string) { e.actAgentStatus() }},
	{[]string{"app.lua call_block", "call_block/index.lua"}, func(e *exec, _ string) { e.actCallBlock() }},
	{[]string{"disa.lua"}, func(e *exec, _ string) { e.actDISA() }},
	{[]string{"do_not_disturb.lua"}, func(e *exec, _ string) { e.actDoNotDisturb() }},
	{[]string{"call_flow.lua"}, func(e *exec, _ string) { e.actCallFlow() }},
	{[]string{"follow_me.lua"}, func(e *exec, _ string) { e.actFollowMeToggle() }},
	{[]string{"app.lua follow_me", "follow_me/index.lua"}, func(e *exec, _ string) { e.actFollowMe() }},
	{[]string{"app.lua failure_handler", "failure_handler/index.lua"}, func(e *exec, _ string) { e.actFailureHandler() }},
	{[]string{"app.lua ring_groups", "ring_groups/index.lua"}, func(e *exec, _ string) {
		uuid, _ := e.vars.Get("ring_group_uuid")
		e.actRingGroup(uuid)
	}},
	{[]string{"app.lua conference_center", "conference_center/index.lua"}, func(e *exec, _ string) { e.actConferenceCenter() }},
	{[]string{"ivr_menu.lua"}, func(e *exec, _ string) {
		uuid, _ := e.vars.Get("ivr_menu_uuid")
		e.startIVR(uuid)
	}},
	{[]string{"streamfile.lua"}, (*exec).actStreamfile},
	{[]string{"pin_number.lua"}, func(e *exec, _ string) { e.actPINNumber() }},
	{[]string{"app.lua voicemail", "voicemail/index.lua", "voicemail.lua"}, (*exec).actVoicemailApp},
}

// luaHandler returns what runs a "lua" action, nil when the runtime has
// nothing for the script.
func luaHandler(data string) func(e *exec, data string) {
	script := strings.ToLower(strings.TrimSpace(data))
	for _, l := range luaScripts {
		for _, part := range l.parts {
			if strings.Contains(script, part) {
				return l.run
			}
		}
	}
	return nil
}

// actLua dispatches a "lua" dialplan action on its script name. Unknown
// scripts are noted, never silently dropped.
func (e *exec) actLua(data string) {
	run := luaHandler(data)
	if run == nil {
		e.note("lua script %q is not interpreted by the runtime; skipped", data)
		return
	}
	run(e, data)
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
