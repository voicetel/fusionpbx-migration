package runtime

// Call centers (mod_callcenter's "callcenter" application).

import (
	"strings"

	"fusionpbx-migration/internal/model"
)

const (
	// queueRinging is what a caller hears between two rounds: 12 seconds of
	// the ringing that <Dial> plays too.
	queueRinging = "tone_stream://%(2000,4000,440,480);loops=2"
	// queueWaitBound ends the wait in a queue without a limit of its own.
	queueWaitBound = 4 * 60 * 60
)

// actCallCenter approximates mod_callcenter. VoiceML has no ACD, so nothing
// hands callers out to agents; instead every caller rings the queue's
// available agents: ring-all and ring-progressively together, every other
// strategy one agent at a time in tier order (level, position). When none
// answers, the next round follows after a pause, until the queue's maximum
// wait is over and the application returns to the dialplan, where FusionPBX
// places the queue's timeout action.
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
	e.note("call-center queue %q (strategy %q): agents rung directly — VoiceML has no ACD; the order of callers, hold music, announcements and wrap-up are not reproduced", q.Name, q.Strategy)
	e.offerToAgents(q, &dialJob{Kind: "callcenter", Ref: q.UUID, CallerID: e.dialCallerID(), CallerName: e.dialCallerName(), Since: e.call.Now.Unix()})
}

// offerToAgents starts a round with the agents available now.
func (e *exec) offerToAgents(q *model.Queue, job *dialJob) {
	steps, available := e.queueSteps(q)
	if available {
		job.AgentSeen = e.call.Now.Unix()
	}
	job.Steps, job.Step = steps, 0
	switch {
	case e.leaveQueue(q, job):
	case len(steps) == 0:
		e.holdInQueue(job)
	default:
		e.startDial(job)
	}
}

// queueSteps lists whom a round rings, and whether an agent is available at
// all (one on do not disturb is, but does not ring).
func (e *exec) queueSteps(q *model.Queue) (steps []dialStep, available bool) {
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
		available = true
		contact := strings.TrimSpace(e.expandDialString(ag.Contact))
		contact, legVars := stripVars(contact, "[{")
		legs := e.legsFor(contact)
		if len(legs) == 0 {
			continue
		}
		legs = e.confirmAgent(contact, legVars, legs)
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
		steps = append(steps, dialStep{Legs: legs, Timeout: clampTimeout(to), Record: ag.Record})
	}
	if len(all.Legs) > 0 {
		all.Timeout = clampTimeout(longest)
		steps = append(steps, all)
	}
	return steps, available
}

// confirmAgent adds the press-1 question to an agent's legs when FusionPBX
// does: callcenter.conf.lua gives a contact that goes through sofia/gateway
// group_confirm_file=ivr/ivr-accept_reject_voicemail.wav and
// group_confirm_key=1, so a mobile's voicemail cannot take the caller. A
// contact with its own group_confirm_key is asked too; a site phone
// (user/…, loopback/…) is not.
func (e *exec) confirmAgent(contact string, legVars map[string]string, legs []leg) []leg {
	if strings.Contains(strings.ToLower(contact), "sofia/gateway") {
		if legVars["group_confirm_key"] == "" {
			legVars["group_confirm_key"] = "1"
		}
		if legVars["group_confirm_file"] == "" {
			legVars["group_confirm_file"] = "ivr/ivr-accept_reject_voicemail.wav"
		}
	}
	if q := e.confirmFor(func(name string) string { return legVars[name] }); q != nil {
		return ask(legs, q)
	}
	return legs
}

// queueRoundOver runs when no agent answered.
func (e *exec) queueRoundOver(job *dialJob) {
	q := e.sn.findQueue(e.call.DomainUUID, job.Ref)
	if q == nil { // removed by a reload
		e.run()
		return
	}
	if !e.leaveQueue(q, job) {
		e.holdInQueue(job)
	}
}

// resumeQueue offers the call again after the pause.
func (e *exec) resumeQueue(job *dialJob) {
	e.sess.Pending = nil
	q := e.sn.findQueue(e.call.DomainUUID, job.Ref)
	if q == nil {
		e.run()
		return
	}
	e.offerToAgents(q, job)
}

// leaveQueue goes on with the dialplan when the caller has waited long
// enough. Agents who ring are left to ring first, as mod_callcenter does.
func (e *exec) leaveQueue(q *model.Queue, job *dialJob) bool {
	reason := waitOver(q, job, e.call.Now.Unix())
	if reason == "" {
		return false
	}
	e.vars.Set("cc_cause", "cancel")
	e.vars.Set("cc_cancel_reason", reason)
	e.run()
	return true
}

// waitOver is the reason to leave the queue, "" to stay. Agents none of whom
// was available since the call came in are taken to be away for long.
func waitOver(q *model.Queue, job *dialJob, now int64) string {
	waited := now - job.Since
	limit := int64(atoiOr(q.MaxWaitSec, 0))
	if limit <= 0 {
		limit = queueWaitBound
	}
	if waited >= limit {
		return "TIMEOUT"
	}
	if now == job.AgentSeen {
		return ""
	}
	if q.NoAgentWaitSec == "" { // runtime.json without the setting
		if job.AgentSeen == 0 {
			return "NO_AGENT_TIMEOUT"
		}
		return ""
	}
	without := int64(atoiOr(q.NoAgentWaitSec, 0))
	if without <= 0 || job.AgentSeen > 0 && now-job.AgentSeen < without {
		return ""
	}
	if grace := int64(atoiOr(q.NoAgentGraceSec, 0)); grace > 0 && waited < grace+without {
		return ""
	}
	return "NO_AGENT_TIMEOUT"
}

// holdInQueue lets the caller hear ringing until the next round.
func (e *exec) holdInQueue(job *dialJob) {
	action, seq := e.callbackURL(EndpointDial, nil)
	if action == "" { // only tests run without a base URL
		e.run()
		return
	}
	job.Steps, job.Step = nil, 0
	e.add(Play(queueRinging))
	e.add(Redirect(action))
	e.sess.Pending = &pending{Kind: "queue", Seq: seq, Job: job}
	e.block = true
}
