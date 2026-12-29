package runtime

import "strings"

// maxRouted bounds the loopback legs that lead to further loopback legs.
const maxRouted = 5

// routedLegs are the legs of an outside number that FusionPBX sends through
// loopback/<number>: a new channel that runs the dialplans, where the outbound
// route picks the gateway and rewrites the number. An empty context is that of
// the call. A number that no dialplan takes is dialed as it is.
func (e *exec) routedLegs(number, context string) []leg {
	if e.routed >= maxRouted {
		e.note("target %q: too many loopback legs in turn; not dialed", number)
		return nil
	}
	in := e.loopback(number, context)
	plan, ended := in.collectUntil()
	legs, answered := in.planLegs(plan)
	e.busy = e.busy || in.busy
	e.followMeTimeout = max(e.followMeTimeout, in.followMeTimeout)
	switch {
	case answered:
		return legs
	case ended:
		e.note("target %q is answered by a dialplan with no bridge or transfer, which cannot be a target of a <Dial>; not dialed", number)
		return nil
	case e.routed > 0:
		e.note("target %q: no dialplan takes it; not dialed", number)
		return nil
	}
	e.note("target %q: no outbound route takes it, so FusionPBX would not call it; dialing it as it is", number)
	return e.numberLeg(number)
}

// loopback is the called channel of loopback/<number>. Of the caller's
// variables it has those that FusionPBX's scripts give such a leg.
func (e *exec) loopback(number, context string) *exec {
	c := *e.call
	c.DestinationNumber, c.Caller = number, nil
	if context != "" {
		c.Context = context
	}
	vars := map[string]string{}
	for _, name := range []string{"call_direction", "toll_allow", "accountcode"} {
		vars[name], _ = e.vars.Get(name)
	}
	in := e.in.newExec(e.sn, &Session{sessionState: sessionState{CallSid: e.sess.CallSid, CallerName: e.sess.CallerName, Vars: vars}}, &c, true)
	if e.ringing == nil {
		e.ringing = map[string]bool{}
	}
	in.ringing, in.followingMe, in.routed = e.ringing, e.followingMe, e.routed+1
	return in
}

// planLegs runs a plan up to its first bridge that has somebody to ring, or its
// transfer, and returns the legs of that. answered is false when the plan has
// neither.
func (e *exec) planLegs(plan []planItem) (legs []leg, answered bool) {
	for _, it := range plan {
		data := e.expandDialString(it.Data)
		switch {
		case inlineApps[it.App]:
			e.runApp(it.App, it.Data)
		case it.App == "bridge":
			answered = true
			if legs = e.firstBridgeLegs(data); len(legs) > 0 {
				return legs, true
			}
		case it.App == "transfer":
			f := strings.Fields(data)
			if len(f) == 0 || strings.HasPrefix(f[0], "-") {
				continue
			}
			target := "loopback/" + f[0]
			if len(f) > 2 {
				target += "/" + f[2]
			}
			return e.legsFor(target), true
		case it.App == "hangup" || it.App == "respond":
			return nil, true
		}
	}
	return nil, answered
}

// firstBridgeLegs are the legs of the first failover step of a bridge that has
// any. A called leg cannot try the next one when it fails.
func (e *exec) firstBridgeLegs(data string) []leg {
	data, _ = stripVars(strings.TrimSpace(data), "{")
	for _, step := range splitOutside(data, "|") {
		var legs []leg
		for _, target := range splitLegs(step) {
			if target, _ = stripVars(strings.TrimSpace(target), "[{"); target != "" {
				legs = append(legs, e.legsFor(target)...)
			}
		}
		if len(legs) > 0 {
			return legs
		}
	}
	return nil
}
