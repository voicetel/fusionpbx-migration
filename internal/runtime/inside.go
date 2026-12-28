package runtime

import (
	"fmt"
	"strings"

	"fusionpbx-migration/internal/model"
)

// FusionPBX runs the domain's dialplan for a destination that is no extension
// (loopback/<number>), so a group can have another group, or a menu, among its
// members. A called leg of a <Dial> has no dialplan, and sent to the carrier
// the number would be somebody else's.

// InsideNumber tells which feature of the domain has the number, "" when none
// has. group is set when it is a ring group in use, whose members can ring.
func InsideNumber(cfg *model.Config, domainUUID, number string) (what string, group *model.RingGroup) {
	number = strings.TrimSpace(number)
	if number == "" {
		return "", nil
	}
	is := func(kind, domain, name string, numbers ...string) bool {
		for _, n := range numbers {
			if domain == domainUUID && strings.TrimSpace(n) == number {
				what = fmt.Sprintf("%s %q", kind, name)
				return true
			}
		}
		return false
	}
	for i := range cfg.RingGroups {
		if g := &cfg.RingGroups[i]; is("ring group", g.DomainUUID, g.Name, g.Extension) {
			if !g.Enabled {
				return "disabled " + what, nil
			}
			return what, g
		}
	}
	for _, m := range cfg.IVRMenus {
		if is("IVR menu", m.DomainUUID, m.Name, m.Extension) {
			return what, nil
		}
	}
	for _, q := range cfg.Queues {
		if is("call-center queue", q.DomainUUID, q.Name, q.Extension) {
			return what, nil
		}
	}
	for _, f := range cfg.CallFlows {
		if is("call flow", f.DomainUUID, f.Name, f.Extension, f.FeatureCode) {
			if !f.Enabled {
				return "disabled " + what, nil
			}
			return what, nil
		}
	}
	for _, c := range cfg.Conferences {
		if is("conference", c.DomainUUID, c.Name, c.Extension) {
			if !c.Enabled {
				return "disabled " + what, nil
			}
			return what, nil
		}
	}
	return "", nil
}

// dialedLegs are the legs of a number that is dialed and is no extension: the
// members of another ring group, or what the dialplans of the context make of it.
func (e *exec) dialedLegs(number, context string) []leg {
	what, rg := InsideNumber(e.sn.cfg, e.call.DomainUUID, number)
	switch {
	case what == "":
		return e.routedLegs(number, context)
	case rg == nil:
		e.note("target %q is the %s, which cannot be a target of a <Dial>; not dialed", number, what)
		return nil
	case e.ringing[rg.UUID]:
		return nil // the group is a member of itself
	}
	e.note("target %q is the %s: its members ring together; its greeting, order and timeout destination are not carried out", number, what)
	defer e.enterGroup(rg)()
	if to := strings.TrimSpace(rg.ForwardDest); rg.ForwardEnabled && to != "" {
		return e.memberLegs(to)
	}
	var legs []leg
	for _, d := range e.ringGroupMembers(rg, rg.Destinations) {
		if memberTimeout(rg, d) <= 0 {
			continue
		}
		more := e.memberLegs(d.Number)
		if d.Prompt {
			ask(more, confirmLua())
		}
		legs = append(legs, more...)
	}
	return legs
}

// enterGroup keeps the group from being its own member until leave is called.
func (e *exec) enterGroup(rg *model.RingGroup) (leave func()) {
	if e.ringing == nil {
		e.ringing = map[string]bool{}
	}
	e.ringing[rg.UUID] = true
	return func() { delete(e.ringing, rg.UUID) }
}
