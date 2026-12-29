package runtime

import (
	"hash/fnv"
	"maps"
	"math/rand/v2"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// ---------------------------------------------------------------------------
// ring groups (app/ring_groups/index.lua)
// ---------------------------------------------------------------------------

// actRingGroup implements "lua app.lua ring_groups": the dialplan sets
// ring_group_uuid and runs the script, which
//   - forwards the whole group when ring_group_forward_enabled,
//   - rings members per strategy: simultaneous and enterprise together;
//     sequence, random and rollover one after another,
//   - follows the members' call forwarding and follow-me when the group is
//     set to (ringGroupMembers),
//   - classifies each member like the script: a local user (user_exists)
//     rings the user, a non-numeric member is a dial string, a number goes
//     out through the outbound routes (loopback),
//   - runs ring_group_timeout_app/data when nobody answers, then returns to
//     the dialplan. hangup_after_bridge=true: an answered call ends there.
func (e *exec) actRingGroup(key string) {
	rg := e.sn.findRingGroup(e.call.DomainUUID, strings.TrimSpace(key))
	if rg == nil {
		e.note("ring group %q not found in migrated config", key)
		return
	}
	e.vars.Set("hangup_after_bridge", "true")
	e.vars.Set("continue_on_fail", "true")
	if strings.TrimSpace(rg.Greeting) != "" {
		e.add(Pause(1))
		e.playMedia(&e.verbs, rg.Greeting)
		e.add(Pause(1))
	}
	if rg.ForwardEnabled && strings.TrimSpace(rg.ForwardDest) != "" {
		e.ringGroupForward(rg)
		return
	}
	if rg.CIDNamePrefix != "" {
		name, _ := e.vars.Get("effective_caller_id_name")
		if name == "" {
			name, _ = e.vars.Get("caller_id_name")
		}
		e.vars.Set("effective_caller_id_name", rg.CIDNamePrefix+"#"+name)
	}
	if rg.CIDNumberPrefix != "" {
		e.note("ring group %q caller-ID number prefix %q cannot be presented (VoiceML presents owned/verified numbers only)", rg.Name, rg.CIDNumberPrefix)
	}

	defer e.enterGroup(rg)()
	job := &dialJob{Kind: "ringgroup", Ref: rg.UUID, CallerID: e.dialCallerID(), CallerName: e.dialCallerName(), OutsideName: rg.CallerIDName}
	if rg.CallerIDNumber != "" {
		job.CallerID = e.vars.normalizeNumber(rg.CallerIDNumber)
	}
	strategy := strings.ToLower(strings.TrimSpace(rg.Strategy))
	dests := append([]model.RingGroupDestination(nil), rg.Destinations...)
	if strategy == "random" {
		shuffle(dests, e.sess.CallSid)
	}
	dests = e.ringGroupMembers(rg, dests)
	for _, d := range dests { // expanding the dial string starts the recording, whoever answers
		if e.recordsUser(e.findExtension(e.call.DomainUUID, strings.TrimSpace(d.Number))) {
			e.vars.Set("record_stereo", "true")
			e.sess.Recording = true
		}
	}

	limit := ringGroupLimit(rg, dests)
	switch strategy {
	case "sequence", "random", "rollover":
		var last int // the last member's timeout, which the script's rollover loop gives every member
		for _, d := range dests {
			if to := memberTimeout(rg, d); to > 0 {
				last = to
			}
		}
		for _, d := range dests {
			to, delay := memberTimeout(rg, d), atoiOr(d.DelaySec, 0)
			if strategy == "rollover" {
				to, delay = last, 0
			}
			legs := e.ringGroupLegs(rg, d, to, delay, limit)
			if len(legs) == 0 {
				continue
			}
			job.Steps = append(job.Steps, dialStep{Legs: legs, Offline: e.offlineLegs(rg, d), Timeout: clampTimeout(min(to, limit-delay))})
		}
		if strategy == "rollover" {
			job.Each, job.Limit = last, callTimeout(rg)
		}
	default: // simultaneous, enterprise and anything unknown
		if strategy != "" && strategy != "simultaneous" && strategy != "enterprise" {
			e.note("ring group %q strategy %q approximated as simultaneous", rg.Name, rg.Strategy)
		}
		var st dialStep
		longest := 0
		for _, d := range dests {
			to, delay := memberTimeout(rg, d), atoiOr(d.DelaySec, 0)
			legs := e.ringGroupLegs(rg, d, to, delay, limit)
			if len(legs) == 0 {
				continue
			}
			st.Legs = append(st.Legs, legs...)
			if delay > 0 {
				e.note("ring group %q member %q delay %ds cannot be expressed in a simultaneous <Dial>; rings immediately", rg.Name, d.Number, delay)
			}
			longest = max(longest, delay+to)
			st.Offline = append(st.Offline, e.offlineLegs(rg, d)...)
		}
		if len(st.Offline) > 0 && len(st.Legs) > 1 {
			e.note("ring group %q rings its members together: the \"not registered\" destinations of members whose phone is offline do not ring", rg.Name)
			st.Offline = nil
		}
		if len(st.Legs) > 0 {
			st.Timeout = clampTimeout(min(longest, limit))
			job.Steps = append(job.Steps, st)
		}
	}
	e.startDial(job)
}

// callTimeout is ring_group_call_timeout in seconds: 300 when it is empty, as
// in index.lua, and FreeSWITCH's 60 when it is no number.
func callTimeout(rg *model.RingGroup) int {
	if strings.TrimSpace(rg.TimeoutSec) == "" {
		return 300
	}
	if n := atoiOr(rg.TimeoutSec, 0); n > 0 {
		return n
	}
	return 60
}

// memberTimeout is how long a member rings. One without a timeout of its own
// has the group's, or FusionPBX's default of 30 seconds.
func memberTimeout(rg *model.RingGroup, d model.RingGroupDestination) int {
	def := atoiOr(rg.TimeoutSec, 30)
	if def <= 0 {
		def = 30
	}
	return atoiOr(d.TimeoutSec, def)
}

// ringGroupLimit is how long one round of the group may ring: index.lua sets
// call_timeout to the group's call timeout, or to the timeout of the only
// destination.
func ringGroupLimit(rg *model.RingGroup, dests []model.RingGroupDestination) int {
	if len(dests) == 1 {
		return memberTimeout(rg, dests[0])
	}
	return callTimeout(rg)
}

// ringGroupLegs are the legs of a member. One set to 0 seconds is left out,
// and one whose delay is not over when the round ends never rings.
func (e *exec) ringGroupLegs(rg *model.RingGroup, d model.RingGroupDestination, to, delay, limit int) []leg {
	if to <= 0 {
		return nil
	}
	if delay >= limit {
		e.note("ring group %q member %q never rings: its delay of %ds is not shorter than the %ds the group rings", rg.Name, d.Number, delay, limit)
		return nil
	}
	legs := e.memberLegs(d.Number)
	if d.Prompt {
		ask(legs, confirmLua())
	}
	return legs
}

// offlineLegs are the legs index.lua rings instead of a member whose phone is
// not registered. The script looks that up before it dials; here it shows once
// the phone was dialed.
func (e *exec) offlineLegs(rg *model.RingGroup, d model.RingGroupDestination) []leg {
	x := e.findExtension(rg.DomainUUID, strings.TrimSpace(e.vars.Expand(d.Number)))
	if x == nil {
		return nil
	}
	to := x.OfflineForward()
	if to == "" {
		return nil
	}
	if rg.FollowForwards {
		to = e.followAllForward(rg.DomainUUID, to, ringGroupForwards)
	}
	legs := e.memberLegs(to)
	if d.Prompt {
		ask(legs, confirmLua())
	}
	return legs
}

// ringGroupForward forwards the group as index.lua's forward branch does
// before its "transfer <dest> XML <context>": sets toll_allow from
// ring_group_forward_toll_allow and sets effective_ and outbound_ caller ID
// (local caller's outbound values, overridden by the group's own
// ring_group_caller_id_* when set).
func (e *exec) ringGroupForward(rg *model.RingGroup) {
	if strings.TrimSpace(rg.ForwardTollAllow) != "" {
		e.vars.Set("toll_allow", strings.TrimSpace(rg.ForwardTollAllow))
	}

	name, nameOK := e.vars.Get("caller_id_name")
	if v, ok := e.vars.Get("effective_caller_id_name"); ok {
		name, nameOK = v, true
	}
	number, numOK := e.vars.Get("caller_id_number")
	if v, ok := e.vars.Get("effective_caller_id_number"); ok {
		number, numOK = v, true
	}
	if e.call.Caller != nil && e.call.Caller.DomainUUID == rg.DomainUUID {
		if x := e.findExtension(e.call.Caller.DomainUUID, e.call.Caller.Extension); x != nil {
			if v := x.Vars["outbound_caller_id_name"]; v != "" {
				name, nameOK = v, true
			}
			if v := x.Vars["outbound_caller_id_number"]; v != "" {
				number, numOK = v, true
			}
		}
	}
	if rg.CallerIDName != "" {
		name, nameOK = rg.CallerIDName, true
	}
	if rg.CallerIDNumber != "" {
		number, numOK = rg.CallerIDNumber, true
	}
	if nameOK && name != "" {
		e.vars.Set("effective_caller_id_name", name)
		e.vars.Set("outbound_caller_id_name", name)
	}
	if numOK && number != "" {
		e.vars.Set("effective_caller_id_number", number)
		e.vars.Set("outbound_caller_id_number", number)
	}
	e.actTransfer(rg.ForwardDest + " XML " + e.call.Context)
}

// ringGroupForwards is how many forwards index.lua follows for a member.
const ringGroupForwards = 3

// ringGroupMembers leaves out members in do not disturb, who do not count for
// the ring times either, and puts the destinations of members who forward their
// calls or have follow-me on in their place, where the group is set to. As in
// index.lua the first follow-me destination takes the member's place and the
// others go to the end, a follow-me destination is not followed further, and
// one with a timeout of 0 is left out.
func (e *exec) ringGroupMembers(rg *model.RingGroup, dests []model.RingGroupDestination) []model.RingGroupDestination {
	out := make([]model.RingGroupDestination, 0, len(dests))
	var more []model.RingGroupDestination
	for _, d := range dests {
		if rg.FollowForwards {
			d.Number = e.followAllForward(rg.DomainUUID, strings.TrimSpace(e.vars.Expand(d.Number)), ringGroupForwards)
		}
		var fm *model.FollowMe
		if x := e.findExtension(rg.DomainUUID, strings.TrimSpace(e.vars.Expand(d.Number))); x != nil {
			if doNotDisturb(x) {
				continue
			}
			if rg.FollowFollowMe {
				fm = e.followMeFor(x.Extension)
			}
		}
		if fm == nil {
			out = append(out, d)
			continue
		}
		var members []model.RingGroupDestination
		for _, f := range fm.Destinations {
			delay, ring := atoiOr(f.DelaySec, 0), atoiOr(f.TimeoutSec, 30)
			if ring <= 0 {
				continue
			}
			to := d.TimeoutSec
			if strings.TrimSpace(d.TimeoutSec) == "" || ring < atoiOr(d.TimeoutSec, 0)-delay {
				to = strconv.Itoa(ring)
			}
			members = append(members, model.RingGroupDestination{
				Number: f.DestNumber, DelaySec: strconv.Itoa(delay + atoiOr(d.DelaySec, 0)), TimeoutSec: to, Prompt: f.Prompt,
			})
		}
		if len(members) > 0 {
			out, more = append(out, members[0]), append(more, members[1:]...)
		}
	}
	return append(out, more...)
}

// memberLegs classifies a ring-group / follow-me member the way the lua
// scripts do.
func (e *exec) memberLegs(number string) []leg {
	number = strings.TrimSpace(e.vars.Expand(number))
	if number == "" {
		return nil
	}
	if x := e.findExtension(e.call.DomainUUID, number); x != nil {
		if doNotDisturb(x) {
			return nil
		}
		return []leg{{Kind: "sip", Target: e.sipTarget(x.Extension + "@" + e.call.DomainName)}}
	}
	if isDigitString(strings.TrimPrefix(number, "+")) {
		return e.dialedLegs(number, "")
	}
	return e.legsFor(number) // a dial string (user/…, sofia/…, sip URI)
}

func isDigitString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// shuffle orders members randomly but reproducibly per call (the script
// uses SQL random(); seeding from the CallSid keeps callbacks consistent).
func shuffle[T any](s []T, seed string) {
	h := fnv.New64a()
	_, _ = h.Write([]byte(seed))
	r := rand.New(rand.NewPCG(h.Sum64(), 0x9e3779b97f4a7c15)) // #nosec G404 -- ordering, not security
	r.Shuffle(len(s), func(i, j int) { s[i], s[j] = s[j], s[i] })
}

// ---------------------------------------------------------------------------
// follow-me (500_follow-me-destinations.xml + app/follow_me/index.lua, and
// follow_me.lua for *21)
// ---------------------------------------------------------------------------

func (sn *snapshot) findFollowMe(domainUUID, extension string) *model.FollowMe {
	if extension == "" {
		return nil
	}
	for i := range sn.cfg.FollowMes {
		fm := &sn.cfg.FollowMes[i]
		if fm.DomainUUID == domainUUID && (fm.UUID == extension || fm.Extension == extension) {
			return fm
		}
	}
	return nil
}

// followMeEnabled resolves the effective follow-me state for an extension:
// the live *21 toggle wins over the migrated follow_me_enabled flag.
func (in *Interpreter) followMeEnabled(domainUUID, ext string, fm *model.FollowMe) bool {
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	if on, ok := in.toggles.FollowMe[domainUUID+"|"+ext]; ok {
		return on
	}
	return fm.Enabled
}

func (in *Interpreter) setFollowMeToggle(domainUUID, ext, extUUID string, on bool, forwardDest string) error {
	return in.toggles.change(func(t *toggleState) {
		t.FollowMe[domainUUID+"|"+ext] = on
		set := maps.Clone(t.Extensions[extUUID])
		if set == nil {
			set = map[string]string{}
		}
		set["do_not_disturb"] = "false"
		set["forward_all_enabled"] = "false"
		set["forward_all_destination"] = forwardDest
		t.Extensions[extUUID] = set
	})
}

// followMeFor resolves a "user@domain" target to an ACTIVE follow-me rule.
func (e *exec) followMeFor(userAtDomain string) *model.FollowMe {
	ext, domain, _ := strings.Cut(userAtDomain, "@")
	domainUUID := e.call.DomainUUID
	if domain != "" && !strings.EqualFold(domain, e.call.DomainName) {
		d := e.sn.domainsByName[strings.ToLower(domain)]
		if d == nil {
			return nil
		}
		domainUUID = d.UUID
	}
	if x := e.findExtension(domainUUID, ext); x != nil {
		return e.in.activeFollowMe(e.sn, x)
	}
	return nil
}

// activeFollowMe is the follow-me rule in effect for an extension, nil for
// none. directory.lua turns follow-me off for an extension in do not disturb
// and for one that forwards all its calls.
func (in *Interpreter) activeFollowMe(sn *snapshot, x *model.Extension) *model.FollowMe {
	fm := sn.findFollowMe(x.DomainUUID, x.Extension)
	if fm == nil || len(fm.Destinations) == 0 || doNotDisturb(x) || x.ForwardEnabled ||
		!in.followMeEnabled(x.DomainUUID, fm.Extension, fm) {
		return nil
	}
	return fm
}

// actFollowMe implements "lua app.lua follow_me" (the 500 dialplan's action).
// The intercepted user is the call's destination_number. When the rule is
// inactive the call falls through to later dialplan actions — mirroring the
// ${follow_me_enabled}=^true$ condition gate.
func (e *exec) actFollowMe() {
	dest, _ := e.vars.Get("destination_number")
	fm := e.followMeFor(dest)
	if fm == nil {
		e.note("follow_me for destination %q not active; continuing", dest)
		return
	}
	// 500_follow-me-destinations.xml runs "unset call_timeout": the
	// per-destination timeouts rule.
	legs, timeout := e.followMeLegs(fm)
	if len(legs) == 0 { // do not disturb everywhere: index.lua dials nobody and ends
		e.note("follow-me for extension %q produced no dialable destinations", fm.Extension)
		return
	}
	e.vars.Set("hangup_after_bridge", "true")
	e.startDial(&dialJob{Kind: "followme", Ref: fm.UUID, CallerID: e.dialCallerID(), CallerName: e.dialCallerName(),
		Steps: []dialStep{{Legs: legs, Timeout: clampTimeout(timeout)}}})
}

// followMeUnanswered is the end of index.lua: a call nobody took goes to the
// user's no-answer destination or, without one, to voicemail (*99). A call
// that was declined returns to the dialplan.
func (e *exec) followMeUnanswered() {
	switch cause, _ := e.vars.Get("originate_disposition"); cause {
	case "ALLOTTED_TIMEOUT", "NO_ANSWER", "NO_USER_RESPONSE", "USER_NOT_REGISTERED",
		"NORMAL_TEMPORARY_FAILURE", "NO_ROUTE_DESTINATION", "USER_BUSY", "RECOVERY_ON_TIMER_EXPIRE":
	default:
		e.run()
		return
	}
	dest, _ := e.vars.Get("destination_number")
	to, context := "*99"+dest, e.call.Context
	if x := e.findExtension(e.call.DomainUUID, dest); x != nil {
		if forward := strings.TrimSpace(x.Vars["forward_no_answer_destination"]); forward != "" && isTrue(x.Vars["forward_no_answer_enabled"]) {
			to = forward
		}
		if x.UserContext != "" {
			context = x.UserContext
		}
	}
	e.actTransfer(to + " XML " + context)
}

// followMeLegs returns one leg per destination (index.lua rings them
// simultaneously) and the largest per-destination delay+timeout. TwiML
// cannot express per-leg delay or per-leg timeout; each loss is noted.
func (e *exec) followMeLegs(fm *model.FollowMe) ([]leg, int) {
	e.followingMe = true
	defer func() { e.followingMe = false }()
	var legs []leg
	longest := 0
	for _, dest := range fm.Destinations {
		add := func(more ...leg) {
			if dest.Prompt {
				ask(more, confirmLua())
			}
			legs = append(legs, more...)
		}
		num := strings.TrimSpace(e.vars.Expand(dest.DestNumber))
		if num == "" {
			continue
		}
		delay := atoiOr(dest.DelaySec, 0)
		if delay > 0 {
			e.note("follow-me destination %q delay %ds cannot be expressed in a simultaneous <Dial>; rings immediately", num, delay)
		}
		if to := atoiOr(dest.TimeoutSec, 30); delay+to > longest {
			longest = delay + to
		}
		num = e.followAllForward(fm.DomainUUID, num, followMeForwards)
		// user_exists id <num> <domain>: a migrated extension on the rule's
		// domain is a local user (no recursive follow-me); anything else is
		// an external number or dial string.
		if x := e.findExtension(fm.DomainUUID, num); x != nil {
			if doNotDisturb(x) {
				continue
			}
			e.sess.Recording = e.sess.Recording || e.recordsUser(x)
			domain := e.in.DomainName(fm.DomainUUID)
			add(leg{Kind: "sip", Target: e.sipTarget(x.Extension + "@" + domain)})
			continue
		}
		if isDigitString(strings.TrimPrefix(num, "+")) {
			add(e.dialedLegs(num, "")...)
			continue
		}
		if strings.HasPrefix(num, "user/") {
			add(leg{Kind: "sip", Target: e.sipTarget(num)})
			continue
		}
		add(e.legsFor(num)...)
	}
	return legs, longest
}

// followMeForwards breaks a forwarding cycle (follow_me's lua has no bound
// and would recurse until the stack dies).
const followMeForwards = 8

// followAllForward applies index.lua's get_forward_all: when a LOCAL user
// destination has forward_all_enabled, the destination is replaced by its
// forward_all_destination, up to hops times.
func (e *exec) followAllForward(domainUUID, num string, hops int) string {
	for range hops {
		x := e.findExtension(domainUUID, num)
		if x == nil || !x.ForwardEnabled || strings.TrimSpace(x.ForwardDest) == "" {
			return num
		}
		e.note("destination %q has call-forward-all → %q; following the forward", num, x.ForwardDest)
		num = strings.TrimSpace(e.vars.Expand(x.ForwardDest))
	}
	e.note("destination %q: stopping after %d call forwards", num, hops)
	return num
}

// actFollowMeToggle implements follow_me.lua (*21): toggle follow_me_enabled
// for the CALLING user's extension, clear its do-not-disturb and forward-all,
// play the confirmation, hang up. The script keys off the authenticated
// caller's extension_uuid and does not ask for a rule; the runtime only honors
// the toggle for a call that arrived from one of the domain's authenticated
// VoiceML SIP devices — never from a caller-ID number, which any PSTN caller
// can forge.
func (e *exec) actFollowMeToggle() {
	if e.call.Caller == nil {
		e.note("follow_me.lua (*21): caller is not an authenticated extension of this domain; refusing to toggle")
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	x := e.in.directoryEntry(e.call.Caller)
	next := !isTrue(x.Vars["follow_me_enabled"])
	if fm := e.sn.findFollowMe(e.call.DomainUUID, x.Extension); fm != nil {
		next = !e.in.followMeEnabled(e.call.DomainUUID, x.Extension, fm)
	} else {
		e.note("follow_me.lua (*21): extension %q has no follow-me rule", x.Extension)
	}
	if err := e.in.setFollowMeToggle(e.call.DomainUUID, x.Extension, x.UUID, next, x.ForwardDest); err != nil {
		e.note("follow-me toggle for %q could not be persisted: %v", x.Extension, err)
	}
	e.note("follow-me for extension %q toggled → %v", x.Extension, next)
	// follow_me.lua: sleep 2000 → streamFile(ivr-call_forwarding_has_been_{set,cancelled}) → sleep 1000 → hangup.
	e.add(Pause(2))
	if next {
		e.add(Say("Call forwarding has been set.", "", ""))
	} else {
		e.add(Say("Call forwarding has been cancelled.", "", ""))
	}
	e.add(Pause(1))
	e.hangup()
}
