package runtime

import (
	"hash/fnv"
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
		e.actTransfer(rg.ForwardDest + " XML " + e.call.Context)
		return
	}
	if rg.CIDNamePrefix != "" {
		name, _ := e.vars.Get("caller_id_name")
		e.vars.Set("effective_caller_id_name", rg.CIDNamePrefix+"#"+name)
		e.note("ring group %q caller-ID name prefix %q has no <Dial> counterpart (only the number is presented)", rg.Name, rg.CIDNamePrefix)
	}
	if rg.CIDNumberPrefix != "" {
		e.note("ring group %q caller-ID number prefix %q cannot be presented (VoiceML presents owned/verified numbers only)", rg.Name, rg.CIDNumberPrefix)
	}

	job := &dialJob{Kind: "ringgroup", Ref: rg.UUID}
	if rg.CallerIDNumber != "" {
		job.CallerID = normalizeNumber(rg.CallerIDNumber)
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

	// A member without its own destination_timeout rings for the group's
	// call timeout (FusionPBX's UI default is 30 seconds).
	defTimeout := atoiOr(rg.TimeoutSec, 30)
	if defTimeout <= 0 {
		defTimeout = 30
	}
	switch strategy {
	case "sequence", "random", "rollover":
		for _, d := range dests {
			legs := e.memberLegs(d.Number)
			if len(legs) == 0 {
				continue
			}
			to := atoiOr(d.TimeoutSec, defTimeout)
			job.Steps = append(job.Steps, dialStep{Legs: legs, Timeout: clampTimeout(to)})
			if d.Prompt {
				e.note("ring group %q member %q confirm prompt has no TwiML counterpart; rings normally", rg.Name, d.Number)
			}
		}
	default: // simultaneous, enterprise and anything unknown
		if strategy != "" && strategy != "simultaneous" && strategy != "enterprise" {
			e.note("ring group %q strategy %q approximated as simultaneous", rg.Name, rg.Strategy)
		}
		var st dialStep
		longest := 0
		for _, d := range dests {
			legs := e.memberLegs(d.Number)
			if len(legs) == 0 {
				continue
			}
			st.Legs = append(st.Legs, legs...)
			delay := atoiOr(d.DelaySec, 0)
			to := atoiOr(d.TimeoutSec, defTimeout)
			if delay > 0 {
				e.note("ring group %q member %q delay %ds cannot be expressed in a simultaneous <Dial>; rings immediately", rg.Name, d.Number, delay)
			}
			if d.Prompt {
				e.note("ring group %q member %q confirm prompt has no TwiML counterpart; rings normally", rg.Name, d.Number)
			}
			if delay+to > longest {
				longest = delay + to
			}
		}
		if len(st.Legs) > 0 {
			st.Timeout = clampTimeout(longest)
			job.Steps = append(job.Steps, st)
		}
	}
	e.startDial(job)
}

// ringGroupForwards is how many forwards index.lua follows for a member.
const ringGroupForwards = 3

// ringGroupMembers puts the destinations of members who forward their calls
// or have follow-me on in their place, where the group is set to. As in
// index.lua the first follow-me destination takes the member's place and the
// others go to the end, a follow-me destination is not followed further, and
// one with a timeout of 0 is left out.
func (e *exec) ringGroupMembers(rg *model.RingGroup, dests []model.RingGroupDestination) []model.RingGroupDestination {
	if !rg.FollowForwards && !rg.FollowFollowMe {
		return dests
	}
	out := make([]model.RingGroupDestination, 0, len(dests))
	var more []model.RingGroupDestination
	for _, d := range dests {
		if rg.FollowForwards {
			d.Number = e.followAllForward(rg.DomainUUID, strings.TrimSpace(e.vars.Expand(d.Number)), ringGroupForwards)
		}
		var fm *model.FollowMe
		if rg.FollowFollowMe {
			if x := e.findExtension(rg.DomainUUID, strings.TrimSpace(d.Number)); x != nil {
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
			if whole := atoiOr(d.TimeoutSec, 0); whole <= 0 || ring < whole-delay {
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
		return e.numberLeg(number)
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
// call centers (mod_callcenter "callcenter" app)
// ---------------------------------------------------------------------------

// actCallCenter approximates mod_callcenter. VoiceML has no ACD, so the
// caller is not parked in a queue with agents dequeuing; instead the
// runtime rings the queue's available agents directly: ring-all and
// ring-progressively together, every other strategy one agent at a time in
// tier order (level, position). When no agent answers the app returns to the
// dialplan, where FusionPBX places the queue's timeout action. Hold music,
// announcements and wrap-up are not modelled.
func (e *exec) actCallCenter(data string) {
	key := strings.TrimSpace(data)
	if at := strings.Index(key, "@"); at >= 0 {
		key = key[:at]
	}
	q := e.sn.findQueue(e.call.DomainUUID, key)
	if q == nil {
		e.note("call-center queue %q not found in migrated config", data)
		return
	}
	if strings.TrimSpace(q.RecordTemplate) != "" {
		e.sess.Recording = true
	}
	job := &dialJob{Kind: "callcenter", Ref: q.UUID, CallerID: e.dialCallerID()}
	strategy := strings.ToLower(q.Strategy)
	agents := append([]model.QueueAgent(nil), q.Agents...)
	if strategy == "random" {
		shuffle(agents, e.sess.CallSid)
	}
	var all dialStep
	longest := 0
	for _, ag := range agents {
		if !e.in.agentTakesCalls(&ag) {
			continue
		}
		contact := strings.TrimSpace(e.vars.Expand(ag.Contact))
		contact, legVars := stripLegVars(contact)
		legs := e.legsFor(contact)
		if len(legs) == 0 {
			continue
		}
		to := atoiOr(ag.CallTimeoutSec, 0)
		if t := atoiOr(legVars["call_timeout"], 0); t > 0 {
			to = t
		}
		if to <= 0 {
			to = 20
		}
		if strategy == "ring-all" || strategy == "ring-progressively" {
			all.Legs = append(all.Legs, legs...)
			all.Record = all.Record || ag.Record
			if to > longest {
				longest = to
			}
			continue
		}
		job.Steps = append(job.Steps, dialStep{Legs: legs, Timeout: clampTimeout(to), Record: ag.Record})
	}
	if len(all.Legs) > 0 {
		all.Timeout = clampTimeout(longest)
		job.Steps = append(job.Steps, all)
	}
	e.note("call-center queue %q (strategy %q): agents rung directly — VoiceML has no ACD; hold music, announcements and wrap-up are not reproduced", q.Name, q.Strategy)
	e.startDial(job)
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

func (in *Interpreter) setFollowMeEnabled(domainUUID, ext string, on bool) error {
	return in.toggles.change(func(t *toggleState) { t.FollowMe[domainUUID+"|"+ext] = on })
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
	fm := e.sn.findFollowMe(domainUUID, ext)
	if fm == nil || len(fm.Destinations) == 0 {
		return nil
	}
	if !e.in.followMeEnabled(domainUUID, fm.Extension, fm) {
		return nil
	}
	// directory.lua turns follow-me off for these.
	if x := e.findExtension(domainUUID, ext); x != nil && (doNotDisturb(x) || x.ForwardEnabled) {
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
	if len(legs) == 0 {
		e.note("follow-me for extension %q produced no dialable destinations", fm.Extension)
		return
	}
	e.vars.Set("hangup_after_bridge", "true")
	e.startDial(&dialJob{Kind: "followme", Ref: fm.UUID, CallerID: e.dialCallerID(),
		Steps: []dialStep{{Legs: legs, Timeout: clampTimeout(timeout)}}})
}

// followMeLegs returns one leg per destination (index.lua rings them
// simultaneously) and the largest per-destination delay+timeout. TwiML
// cannot express per-leg delay, per-leg timeout or the confirm prompt; each
// loss is noted.
func (e *exec) followMeLegs(fm *model.FollowMe) ([]leg, int) {
	var legs []leg
	longest := 0
	for _, dest := range fm.Destinations {
		num := strings.TrimSpace(e.vars.Expand(dest.DestNumber))
		if num == "" {
			continue
		}
		delay := atoiOr(dest.DelaySec, 0)
		if delay > 0 {
			e.note("follow-me destination %q delay %ds cannot be expressed in a simultaneous <Dial>; rings immediately", num, delay)
		}
		if dest.Prompt {
			e.note("follow-me destination %q confirm prompt has no TwiML counterpart; rings normally", num)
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
			legs = append(legs, leg{Kind: "sip", Target: e.sipTarget(x.Extension + "@" + domain)})
			continue
		}
		if isDigitString(strings.TrimPrefix(num, "+")) {
			legs = append(legs, e.numberLeg(num)...)
			continue
		}
		if strings.HasPrefix(num, "user/") {
			legs = append(legs, leg{Kind: "sip", Target: e.sipTarget(num)})
			continue
		}
		legs = append(legs, e.legsFor(num)...)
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
// for the CALLING user's extension, play the confirmation, hang up. The
// script keys off the authenticated caller's extension_uuid; the runtime
// only honors the toggle for a call that arrived from one of the domain's
// authenticated VoiceML SIP devices — never from a caller-ID number, which
// any PSTN caller can forge.
func (e *exec) actFollowMeToggle() {
	if e.call.Caller == nil {
		e.note("follow_me.lua (*21): caller is not an authenticated extension of this domain; refusing to toggle")
		e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
		e.hangup()
		return
	}
	fm := e.sn.findFollowMe(e.call.DomainUUID, e.call.Caller.Extension)
	if fm == nil {
		e.note("follow_me.lua (*21): no follow-me rule for extension %q; hanging up", e.call.Caller.Extension)
		e.hangup()
		return
	}
	next := !e.in.followMeEnabled(e.call.DomainUUID, fm.Extension, fm)
	if err := e.in.setFollowMeEnabled(e.call.DomainUUID, fm.Extension, next); err != nil {
		e.note("follow-me toggle for %q could not be persisted: %v", fm.Extension, err)
	}
	e.note("follow-me for extension %q toggled → %v", fm.Extension, next)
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
