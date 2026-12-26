package runtime

import (
	"strings"

	"fusionpbx-migration/internal/model"
)

// app/agent_status/index.lua (*22 log in or out, *23 the same with the id
// asked for, *24 break). Its options are channel variables:
//
//	agent_id, agent_name  the agent; asked for without either
//	agent_password        their PIN; asked for unless agent_authorized is true
//	agent_action          login, logout or break; without one, the status toggles
//
// Busy-lamp fields, the phone's display and the user's status in the web
// interface are not updated.

const (
	agentAvailable = "Available"
	agentLoggedOut = "Logged Out"
	agentOnBreak   = "On Break"

	agentTries = 3
)

// agentStatus is the status set by phone, or else the migrated one.
func (in *Interpreter) agentStatus(a *model.QueueAgent) string {
	in.toggles.mu.Lock()
	defer in.toggles.mu.Unlock()
	if s, ok := in.toggles.Agents[a.UUID]; ok {
		return s
	}
	return strings.TrimSpace(a.Status)
}

// agentTakesCalls tells whether a queue rings the agent. mod_callcenter
// offers calls in these two states only; a document without a status is
// taken to mean available.
func (in *Interpreter) agentTakesCalls(a *model.QueueAgent) bool {
	switch strings.ToLower(in.agentStatus(a)) {
	case "", "available", "available (on demand)":
		return true
	}
	return false
}

func (e *exec) actAgentStatus() {
	e.add(Pause(1))
	pin, _ := e.vars.Get("agent_password")
	e.changeAgentStatus(strings.TrimSpace(pin))
}

// changeAgentStatus asks for what is missing, or sets the status. The PIN
// entered is passed along and kept nowhere.
func (e *exec) changeAgentStatus(pin string) {
	id, _ := e.vars.Get("agent_id")
	name, _ := e.vars.Get("agent_name")
	id, name = strings.TrimSpace(id), strings.TrimSpace(name)
	if id == "" && name == "" {
		e.sess.Pending = &pending{Kind: "agent", Ref: "id"}
		e.agentPrompt()
		return
	}
	// Without the PIN the agent is whoever the caller claims to be, which
	// only a phone of this domain can prove.
	authorized, _ := e.vars.Get("agent_authorized")
	trusted := authorized == "true" && e.call.Caller != nil
	if !trusted && pin == "" {
		e.sess.Pending = &pending{Kind: "agent", Ref: "pin"}
		e.agentPrompt()
		return
	}
	a := e.findAgent(id, name, pin, trusted)
	if a == nil {
		e.agentRefused()
		return
	}
	now := e.in.agentStatus(a)
	want, sound := agentAvailable, "ivr-you_are_now_logged_in"
	action, _ := e.vars.Get("agent_action")
	switch {
	case action == "logout", action == "" && now == agentAvailable:
		want, sound = agentLoggedOut, "ivr-you_are_now_logged_out"
	case action == "break" && now != agentOnBreak:
		want, sound = agentOnBreak, "ivr-thank_you"
	case action != "" && action != "login" && action != "break":
		e.note("app.lua agent_status: agent_action=%q is not login, logout or break; nothing changed", action)
		return
	}
	if err := e.in.toggles.change(func(t *toggleState) { t.Agents[a.UUID] = want }); err != nil {
		e.note("status of agent %q could not be stored: %v", a.Name, err)
		e.hangup()
		return
	}
	e.note("agent %q is now %q by phone", a.Name, want)
	e.playMedia(&e.verbs, "phrase:"+sound)
	e.add(Pause(2))
}

func (e *exec) agentRefused() {
	e.note("app.lua agent_status: unknown agent or wrong PIN from %q", e.call.CallerIDNumber)
	e.playMedia(&e.verbs, "phrase:voicemail_fail_auth")
	e.add(Pause(2))
}

// findAgent looks an agent up in the domain's queues.
func (e *exec) findAgent(id, name, pin string, trusted bool) *model.QueueAgent {
	for i := range e.sn.cfg.Queues {
		q := &e.sn.cfg.Queues[i]
		if q.DomainUUID != e.call.DomainUUID {
			continue
		}
		for j := range q.Agents {
			a := &q.Agents[j]
			known := a.Name == name
			if id != "" {
				known = a.AgentID == id || a.Name == id
			}
			if known && (trusted || (pin != "" && a.PIN == pin)) {
				return a
			}
		}
	}
	return nil
}

func (e *exec) agentPrompt() {
	sound := "phrase:voicemail_enter_id"
	if e.sess.Pending.Ref == "pin" {
		sound = "phrase:voicemail_enter_pass"
	}
	e.askDigits("app.lua agent_status", 20, 5, sound)
}

// resumeAgent takes the id or the PIN, and goes on with the dialplan once
// the script is through.
func (e *exec) resumeAgent(digits string) {
	p := e.sess.Pending
	least := 2
	if p.Ref == "pin" {
		least = 3
	}
	complete := isDigitString(digits) && len(digits) >= least
	if !complete && p.Tries < agentTries {
		e.agentPrompt()
		return
	}
	e.sess.Pending = nil
	switch {
	case !complete:
		e.agentRefused()
	case p.Ref == "id":
		e.vars.Set("agent_id", digits)
		pin, _ := e.vars.Get("agent_password")
		e.changeAgentStatus(strings.TrimSpace(pin))
	default:
		e.changeAgentStatus(digits)
	}
	if !e.block {
		e.resume()
	}
}
