package runtime

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// planItem is one collected dialplan action: the application and its data
// with regex captures already substituted (variables expand at execution,
// as in FreeSWITCH).
type planItem struct {
	App  string `json:"app"`
	Data string `json:"data"`
	// Depth counts the execute_extension actions the item came through.
	Depth int `json:"depth,omitempty"`
	// Restore ends an execute_extension: when the action list of the inner
	// extension is exhausted, the outer destination and context come back.
	Restore *extensionFrame `json:"restore,omitempty"`
}

// extensionFrame is the destination/context of an extension level of an
// execute_extension stack.
type extensionFrame struct {
	Destination string `json:"destination"`
	Context     string `json:"context"`
}

// pending is what a parked plan waits for.
type pending struct {
	Kind string // ivr, ivrpin, dial, flowpin, confpin, conference, pinnumber, read, queue
	Ref  string // menu / call-flow / conference-center uuid; the conference application's data
	Seq  int

	// IVR prompt state (ivr_menu.lua's tries/timeouts counters).
	Tries    int
	Timeouts int
	// Native marks a menu of the ivr application; its state is the last of
	// the session's Menus.
	Native bool

	// PINUser is the extension entered for pin_number.lua's voicemail mode.
	PINUser string

	// Min/Max are the least and most digits the read application takes; Ref
	// is its variable, and the file of the record application.
	Min int
	Max int

	// Read terminator rules from FreeSWITCH's terminator argument:
	// KeepTerm ("+term") appends the pressed terminator to the digits,
	// TermRequired ("=term") fails when no terminator was pressed, and
	// TermFails ("xterm") fails when the terminator was pressed.
	KeepTerm     bool
	TermRequired bool
	TermFails    bool

	// Dial job state.
	Job *dialJob
	// Rejected is set when the called party pressed the key to reject.
	Rejected bool

	// RecordBox is the mailbox uuid when the parked <Record> is a voicemail
	// deposit: its action callback files the platform recording into that
	// mailbox's *97 index. Empty for the FreeSWITCH record app (a plain
	// recording, no mailbox).
	RecordBox string
	// KeySeq is Seq for the keys pressed before the tone: that prompt and
	// the <Record> after it have a callback each.
	KeySeq int

	// Voicemail retrieval state (*97 / voicemail.lua).
	VMStage string   // id, pin, menu, message, forward, forwarded, recorded; those of advanced.go
	VMList  []string // message uuids of the current list (new/saved); a new recording's sid or greeting number, and its URL
	VMIndex int
	VMTries int
	VMKind  string // "" = the new messages are listed, "saved"
}

// exec carries the state for evaluating one webhook request.
type exec struct {
	in    *Interpreter
	sn    *snapshot
	sess  *Session
	call  *Call
	vars  *Vars
	verbs []*Verb
	// stop: the call ends in this response (Hangup/Reject emitted).
	stop bool
	// block: a verb that continues through a callback (Gather, Dial with
	// action, Redirect) was emitted; nothing may follow it.
	block bool
	// linger keeps the state of a call that ends here for endedTTL, because
	// a transfer may follow.
	linger bool
	notes  []string
	// followMeTimeout is the longest follow-me timeout among the legs of
	// the bridge step being built (0 = nobody's follow-me rings).
	followMeTimeout int
	// followingMe is on while follow-me destinations are resolved: one that is
	// a loopback/ target does not follow its extension's follow-me in turn.
	followingMe bool
	// ringing has the ring groups whose legs are being collected, by uuid.
	ringing map[string]bool
	// routed counts the loopback legs the call of this exec came through.
	routed int
	// depth is that of the plan item being run (planItem.Depth); nested
	// counts the execute_extension actions of this request.
	depth, nested int
	// busy tells that the bridge being built has a user who does not want
	// to be disturbed.
	busy bool
}

func (e *exec) add(v ...*Verb) { e.verbs = append(e.verbs, v...) }

func (e *exec) note(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	e.notes = append(e.notes, msg)
	logf("%s: %s", e.sess.CallSid, msg)
}

func (e *exec) hangup() {
	e.add(Hangup())
	e.stop = true
}

// hangupCause ends the call with a FreeSWITCH hangup cause, by name or number.
// Only a caller whom nothing has answered can tell causes apart, by the final
// SIP status. FreeSWITCH sends 486 for a busy line and 404 for a number that
// does not exist, and <Reject> has VoiceML send them; for <Hangup> it is 603.
func (e *exec) hangupCause(cause string) {
	if e.callerWaiting() {
		switch strings.ToUpper(strings.TrimSpace(cause)) {
		case "USER_BUSY", "17":
			e.add(Reject("busy"))
			e.stop = true
			return
		case "UNALLOCATED_NUMBER", "1", "NO_ROUTE_TRANSIT_NET", "2", "NO_ROUTE_DESTINATION", "3":
			e.add(Reject("rejected"))
			e.stop = true
			return
		}
	}
	e.hangup()
}

// callerWaiting tells whether nothing has answered the caller so far.
func (e *exec) callerWaiting() bool {
	if e.call.Status != "ringing" || e.sess.Answered {
		return false
	}
	return !slices.ContainsFunc(e.verbs, func(v *Verb) bool {
		return v.Name == "Say" || v.Name == "Play" || v.Name == "Gather" || v.Name == "Record"
	})
}

// halted reports whether this response is complete.
func (e *exec) halted() bool { return e.stop || e.block }

// callbackURL builds a runtime callback URL for the call's domain, issuing a
// fresh sequence number that the callback must echo.
func (e *exec) callbackURL(endpoint string, q url.Values) (string, int) {
	base := e.in.baseURL()
	if base == "" {
		return "", 0
	}
	e.sess.Seq++
	if q == nil {
		q = url.Values{}
	}
	q.Set("seq", strconv.Itoa(e.sess.Seq))
	return fmt.Sprintf("%s/domain/%s/%s?%s", base, e.call.DomainUUID, endpoint, q.Encode()), e.sess.Seq
}

// seqOK validates a callback's seq against the pending prompt. Callbacks
// without a seq (legacy URLs, the verify harness) are accepted.
func (e *exec) seqOK(seq string) bool {
	return e.sess.Pending == nil || seqIs(seq, e.sess.Pending.Seq)
}

func seqIs(seq string, want int) bool {
	return seq == "" || seq == strconv.Itoa(want)
}

// ---------------------------------------------------------------------------
// Hunting
// ---------------------------------------------------------------------------

// inlineApps are the applications FreeSWITCH executes during hunting when
// marked inline="true" (SAF_ROUTING_EXEC).
var inlineApps = map[string]bool{
	"set": true, "export": true, "unset": true, "log": true,
	"set_global": true, "set_profile_var": true, "eval": true, "translate": true,
	"multiset": true, "multiunset": true,
}

// hunt evaluates every enabled dialplan in the call's context (domain rows
// plus global rows) in numeric order and replaces the session plan with the
// collected action list.
func (e *exec) hunt() {
	c := e.call
	e.sess.Cursor = 0
	e.sess.Pending = nil
	e.sess.Menus = nil
	e.sess.Context = c.Context
	e.sess.Destination = c.DestinationNumber
	e.sess.Plan = e.collect()
}

// collect evaluates the dialplans for the call and returns the actions of
// those that match. Inline actions run while it does.
func (e *exec) collect() []planItem {
	plan, _ := e.collectUntil()
	return plan
}

// collectUntil is collect, and tells whether a dialplan ended the hunt: one
// that matches and does not let it continue.
func (e *exec) collectUntil() (plan []planItem, ended bool) {
	c := e.call
	for _, dp := range e.sn.dialplans {
		if !dp.Enabled {
			continue
		}
		if !servedIn(dp.Context, c.Context) {
			continue
		}
		if dp.DomainUUID != "" && dp.DomainUUID != c.DomainUUID {
			continue
		}
		if e.huntOne(dp, &plan) && !dp.Continue {
			return plan, true
		}
	}
	return plan, false
}

// isPublicContext reports whether calls from outside arrive in context: the
// names for which FusionPBX's dialplan class exports call_direction=inbound.
func isPublicContext(context string) bool {
	return context == "" || context == "public" || strings.HasPrefix(context, "public@") || strings.HasSuffix(context, ".public")
}

// servedIn reports whether FusionPBX's dialplan.lua gives the switch a
// dialplan of context for a call in callContext. The dialplans for every
// domain are not for public calls.
func servedIn(context, callContext string) bool {
	switch {
	case context == callContext:
		return true
	case isPublicContext(callContext) || strings.Contains(callContext, "@"):
		return false
	}
	return context == "global" || context == "${domain_name}"
}

// huntOne evaluates a single dialplan's condition groups and reports whether
// it matched: as in mod_dialplan_xml's parse_exten, the last condition
// evaluated decides, and one whose anti-actions ran counts as a match.
func (e *exec) huntOne(dp model.Dialplan, plan *[]planItem) (matched bool) {
	for _, g := range groupDetails(dp.Details) {
		// Resolved per group: an inline "set timezone=…" earlier in the hunt
		// changes the zone FreeSWITCH evaluates later datetime conditions in.
		ok, caps, timeOnly := g.matches(e.call, e.vars, e.location(), e.serverLocation())
		list := g.antiActions
		if ok {
			list = g.actions
		}
		matched = ok && !timeOnly || !ok && len(list) > 0
		for _, a := range list {
			app := strings.ToLower(strings.TrimSpace(a.Type))
			data := a.Data
			// FreeSWITCH runs switch_perform_substitution only on <action> data
			// (never <anti-action>), and only when the condition matched a
			// regex containing '(' (caps != nil). Without it $N stays literal.
			if ok && caps != nil {
				own := slices.Clone(caps)
				for i := range own {
					if app == "bridge" {
						own[i] = inDialString(own[i], e.sess.CallerName)
					}
				}
				data = substituteCaptures(a.Data, own)
			}
			if a.Inline && inlineApps[app] {
				e.runApp(app, data)
				continue
			}
			*plan = append(*plan, planItem{App: app, Data: data})
		}
		if g.shouldStop(ok) {
			break
		}
	}
	return matched
}

// ---------------------------------------------------------------------------
// Execution
// ---------------------------------------------------------------------------

// run executes the plan from the cursor until it blocks, stops or ends. An
// exhausted plan ends the call, as FreeSWITCH hangs up when the last
// dialplan application returns.
func (e *exec) run() {
	for !e.halted() && e.sess.Cursor < len(e.sess.Plan) {
		it := e.sess.Plan[e.sess.Cursor]
		e.sess.Cursor++
		if it.Restore != nil {
			e.restoreExtension(*it.Restore)
			continue
		}
		e.depth = it.Depth
		if step, ok := menuSteps[it.App]; ok && len(e.sess.Menus) > 0 {
			step(e, it.Data)
			continue
		}
		e.runApp(it.App, it.Data)
	}
	if !e.halted() {
		e.hangup()
	}
}

// resume continues a parked plan after a callback completed its action.
func (e *exec) resume() {
	e.sess.Pending = nil
	e.run()
}

// runApp executes one dialplan application with its data (captures already
// substituted; variables are expanded here).
func (e *exec) runApp(app, rawData string) {
	var data string
	if app == "bridge" {
		data = e.expandDialString(rawData)
	} else {
		data = e.vars.Expand(rawData)
	}
	e.runAction(model.DialplanDetail{Tag: "action", Type: app, Data: data, Enabled: true})
}

// ---------------------------------------------------------------------------
// Dial jobs: one or more <Dial> steps with a callback after each
// ---------------------------------------------------------------------------

// leg is one dial target.
type leg struct {
	Kind   string `json:"kind"` // sip, number
	Target string `json:"target"`
	// Byoc is the BYOC trunk a number is dialled over ("" = VoiceML's carrier).
	Byoc string `json:"byoc,omitempty"`
	// Confirm is the question for the called party (confirm.go), as the
	// query of its document's URL.
	Confirm string `json:"confirm,omitempty"`
}

// dialStep is one <Dial>: its legs ring simultaneously.
type dialStep struct {
	Legs    []leg `json:"legs"`
	Timeout int   `json:"timeout,omitempty"`
	// CallerID is the step's own caller ID, "" for the job's, and CallerName
	// its own name.
	CallerID   string `json:"caller_id,omitempty"`
	CallerName string `json:"caller_name,omitempty"`
	// Offline ring in place of Legs when that phone is not registered.
	Offline []leg `json:"offline,omitempty"`
	// Record starts the call's recording with this step (agent_record).
	Record bool `json:"record,omitempty"`
}

// dialJob is a sequence of steps (FreeSWITCH's "|" failover, ring-group
// sequence/rollover strategies, call-center agent hunting) plus what to do
// when the callee answers or every step fails.
type dialJob struct {
	Kind     string     // bridge, ringgroup, callcenter, followme, conference
	Ref      string     // ring group / queue uuid
	Steps    []dialStep // empty for conference jobs
	Step     int
	CallerID string
	// CallerName is the name that the called phones show, OutsideName the one
	// for telephone numbers when a ring group has it (callername.go).
	CallerName, OutsideName string
	// Rollover ring groups: every member who does not answer adds Each seconds
	// to Rung, and the group is over when Rung is Limit.
	Each, Limit, Rung int
	// Call-center jobs: when the caller came in, and when an agent was last
	// seen available (Unix time, 0 = not since then).
	Since, AgentSeen int64
	// Conference jobs: the <Conference> element to join.
	Room      string
	RoomAttrs []Attr
}

// maxDialTargets is Twilio's per-<Dial> noun cap, which the platform
// enforces: more than 10 <Number>/<Sip>/<Client> children refuse the whole
// document and no leg rings at all. A migrated group can have more members,
// so oversized steps are chunked into rounds.
const maxDialTargets = 10

// startDial emits the job's current step.
func (e *exec) startDial(job *dialJob) {
	if job.Kind != "conference" {
		job.Steps = e.chunkSteps(e.sanctionedSteps(job))
		if e.private() && len(job.Steps) > 0 {
			if job.Steps = withhold(job.Steps); len(job.Steps) == 0 {
				e.refusePrivate()
				return
			}
		}
	}
	// The step at hand can be one that sanctionedSteps left out.
	if job.Kind != "conference" && job.Step >= len(job.Steps) {
		e.note("%s produced no dialable legs", job.Kind)
		e.dialExhausted(job)
		return
	}
	if job.Kind != "callcenter" && job.Kind != "conference" {
		if q := e.confirmFor(func(name string) string { v, _ := e.vars.Get(name); return v }); q != nil {
			ask(job.Steps[job.Step].Legs, q)
		}
	}
	d := Dial()
	callerID := job.CallerID
	if job.Kind == "conference" {
		attrs := job.RoomAttrs
		if e.sess.Recording {
			attrs = recordRoom(attrs)
		}
		d.Conference(job.Room, attrs...)
	} else {
		st := job.Steps[job.Step]
		callerID = e.stepCallerID(job, st)
		d.CallerName(e.stepCallerName(job, st, callerID))
		if st.Timeout > 0 {
			d.Timeout(st.Timeout)
		}
		for _, l := range st.Legs {
			if l.Kind == "sip" {
				d.Sip(l.Target, e.confirmURL(l))
			} else {
				d.Number(l.Target, l.Byoc, e.confirmURL(l))
			}
		}
		if e.sess.Recording || st.Record {
			d.Record(e.dialRecording())
		}
	}
	if callerID != "" {
		d.CallerID(callerID)
	}
	if e.unanswered(job) {
		d.AnswerOnBridge()
	}
	action, seq := e.callbackURL(EndpointDial, nil)
	if action == "" {
		// No base URL: an inline <Dial> continues with the next verb
		// whatever the outcome — the closest TwiML can do without a
		// callback. Only tests run this way.
		e.add(d.Verb())
		return
	}
	d.Action(action).Method("POST")
	if job.canRefer() || job.Kind != "conference" && e.call.Caller != nil {
		// The transferred party goes on in the context the caller is in now
		// (see transfer.go).
		d.ReferURL(fmt.Sprintf("%s/domain/%s/%s?%s", e.in.baseURL(), e.call.DomainUUID, EndpointRefer,
			url.Values{"context": {e.call.Context}}.Encode()))
	}
	e.add(d.Verb())
	e.sess.Pending = &pending{Kind: "dial", Seq: seq, Job: job}
	e.block = true
}

// unanswered tells whether nothing has answered the caller when the job
// starts. FreeSWITCH's bridge leaves such a caller in ringing until a called
// party answers; <Dial> alone answers it as soon as one rings. The conference
// and callcenter applications answer the caller themselves.
func (e *exec) unanswered(job *dialJob) bool {
	return job.Kind != "conference" && job.Kind != "callcenter" && e.callerWaiting()
}

// RecordResult carries the <Record> action callback's recording fields (and
// a transcription that arrived on the same request when the platform sends
// one). Zero values mean no recording was made.
type RecordResult struct {
	SID           string
	URL           string
	Duration      string
	Transcription string // TranscriptionText when the request carries a completed one
	HungUp        bool   // the caller ended the recording by hanging up
}

// chunkSteps splits any step with more legs than one <Dial> may carry
// (Twilio's 10-noun cap) into 10-leg rounds. The rounds ring in turn: a
// later round only rings when nobody in the earlier rounds answered, so a
// very large simultaneous group rings in rounds instead of all at once —
// noted, because FreeSWITCH would have rung every member together. The
// chunking is idempotent: chunked jobs pass through unchanged, so a
// re-entered startDial notes nothing new.
func (e *exec) chunkSteps(steps []dialStep) []dialStep {
	out := steps
	for i := 0; i < len(out); i++ {
		if len(out[i].Legs) <= maxDialTargets {
			continue
		}
		st := out[i]
		var chunks []dialStep
		for len(st.Legs) > maxDialTargets {
			chunks = append(chunks, dialStep{Legs: st.Legs[:maxDialTargets:maxDialTargets], Timeout: st.Timeout, CallerID: st.CallerID, CallerName: st.CallerName, Record: st.Record})
			st.Legs = st.Legs[maxDialTargets:]
		}
		chunks = append(chunks, st)
		e.note("dial step has %d legs; TwiML caps a <Dial> at %d targets, so it rings in %d rounds (a round only rings when nobody answered before it)",
			len(out[i].Legs), maxDialTargets, len(chunks))
		out = append(out[:i:i], append(chunks, out[i+1:]...)...)
		i += len(chunks) - 1
	}
	return out
}

// resumeDial handles a <Dial action> callback (and a <Record> action: the
// record app returns to the dialplan the same way).
func (e *exec) resumeDial(seq, status, sipCode string, rec RecordResult) {
	p := e.sess.Pending
	if p != nil && p.Kind == "resume" && e.seqOK(seq) {
		if p.RecordBox != "" {
			e.resumeDeposit(p, rec)
			return
		}
		if p.Ref != "" {
			e.vars.Set(recordedVar+p.Ref, strings.TrimSpace(rec.URL))
		}
		e.resume() // <Record>/<Conference> returned to the dialplan
		return
	}
	if p != nil && p.Kind == "queue" && p.Job != nil && e.seqOK(seq) {
		e.resumeQueue(p.Job)
		return
	}
	if p == nil || p.Kind != "dial" || p.Job == nil || !e.seqOK(seq) {
		e.note("stale or unexpected dial callback (seq %q); hanging up", seq)
		e.hangup()
		return
	}
	job := p.Job
	status = strings.ToLower(strings.TrimSpace(status))
	transferred := status == dialTransferred
	if transferred {
		status = "completed"
	}
	answered := status == "completed" || status == "answered"
	cause := dialCause(status, sipCode)
	if cause == "NO_ANSWER" && p.Rejected {
		cause = "CALL_REJECTED"
	}
	e.vars.Set("originate_disposition", cause)
	e.vars.Set("last_bridge_hangup_cause", cause)
	e.vars.Unset("last_bridge_proto_specific_hangup_cause")
	if sipCode != "" {
		e.vars.Set("last_bridge_proto_specific_hangup_cause", "sip:"+sipCode)
	}
	e.sess.Pending = nil

	if job.Kind == "conference" {
		e.run() // conference app returned: the dialplan continues
		return
	}
	if job.Kind != "callcenter" { // mod_callcenter dials agents by itself
		listed := cause
		if answered {
			listed = "NONE"
		}
		e.addOriginateCause(listed)
	}
	if answered {
		e.linger = job.canRefer()
		e.vars.Set("bridge_hangup_cause", "NORMAL_CLEARING")
		// ring groups, call centers and follow-me set
		// hangup_after_bridge=true themselves.
		hab, _ := e.vars.Get("hangup_after_bridge")
		// A phone that transferred the called party ends its call when it hears
		// that this is done. It must not ring the next destination before that.
		if job.Kind != "bridge" || isTrue(hab) || transferred {
			e.hangup()
			return
		}
		e.run()
		return
	}
	if (cause == "NO_ANSWER" || cause == "NO_USER_RESPONSE") && sipCode == "480" { // not registered
		if st := &job.Steps[job.Step]; len(st.Offline) > 0 {
			st.Legs, st.Offline = st.Offline, nil
			e.startDial(job)
			return
		}
	} else if cause == "NO_ANSWER" || cause == "NO_USER_RESPONSE" {
		job.Rung += job.Each
	}
	// index.lua compares for equality: a sum that steps over the limit goes on.
	over := job.Limit > 0 && job.Rung == job.Limit
	if !over && job.Step+1 < len(job.Steps) {
		job.Step++
		e.startDial(job)
		return
	}
	e.dialExhausted(job)
}

// addOriginateCause lists the cause of a dialled leg in originate_causes the
// way FreeSWITCH does: "<uuid>;<CAUSE>", from the second entry on as
// "ARRAY::a|:b". The list covers all bridges of the call: switch_ivr_originate
// clears it only when preserve_originated_vars is set to false, which no
// FusionPBX dialplan does.
func (e *exec) addOriginateCause(cause string) {
	list, _ := e.vars.Get("originate_causes")
	entry := e.sess.CallSid + ";" + cause
	switch {
	case list == "":
		list = entry
	case strings.HasPrefix(list, "ARRAY::"):
		list += "|:" + entry
	default:
		list = "ARRAY::" + list + "|:" + entry
	}
	e.vars.Set("originate_causes", list)
}

// dialExhausted runs when every step of a job failed.
func (e *exec) dialExhausted(job *dialJob) {
	switch job.Kind {
	case "bridge":
		cause, _ := e.vars.Get("originate_disposition")
		if !e.continuesAfter(cause) {
			e.hangupCause(cause)
			return
		}
		e.run()
	case "ringgroup":
		rg := e.sn.findRingGroup(e.call.DomainUUID, job.Ref)
		cause, _ := e.vars.Get("originate_disposition")
		// index.lua runs the timeout destination only for these causes (or
		// when nobody could be dialled at all, leaving no cause).
		if rg != nil && strings.TrimSpace(rg.TimeoutApp) != "" && (cause == "" || ringGroupTimeoutCause(cause)) {
			e.runApp(strings.ToLower(rg.TimeoutApp), rg.TimeoutData)
		}
		if !e.halted() {
			e.run()
		}
	case "callcenter":
		e.queueRoundOver(job)
	default:
		e.followMeUnanswered()
	}
}

// ringGroupTimeoutCause reports whether app/ring_groups/index.lua runs
// ring_group_timeout_app for the dial's originate_disposition. It leaves out
// UNALLOCATED_NUMBER and ORIGINATOR_CANCEL, which the script's list omits;
// OUTGOING_CALL_BARRED is the runtime's own pre-dial refusal (a DISA call's
// outside member without a caller ID), where the group is over all the same.
func ringGroupTimeoutCause(cause string) bool {
	switch cause {
	case "ALLOTTED_TIMEOUT", "NO_ANSWER", "NO_USER_RESPONSE", "USER_NOT_REGISTERED",
		"NORMAL_TEMPORARY_FAILURE", "NO_ROUTE_DESTINATION", "USER_BUSY",
		"RECOVERY_ON_TIMER_EXPIRE", "failure", "CALL_REJECTED", "OUTGOING_CALL_BARRED":
		return true
	}
	return false
}

// dialCause maps a Twilio DialCallStatus and the phone's SIP status to the FreeSWITCH hangup cause a
// FusionPBX dialplan would test (originate_disposition). A <Sip> leg's final
// SIP response (DialSipResponseCode) becomes its cause as sofia does; a
// <Number> leg carries no SIP response, so its status alone decides.
func dialCause(status, sipCode string) string {
	switch status {
	case "completed", "answered":
		return "SUCCESS"
	case "busy":
		// 486/600 are USER_BUSY, 603 and the authentication refusals are
		// CALL_REJECTED, which VoiceML also reports as busy.
		if cause := sipCause(sipCode); cause != "" {
			return cause
		}
		return "USER_BUSY"
	case "no-answer":
		// 480 is what an unanswered phone and an unregistered one both
		// report; FreeSWITCH names it NO_USER_RESPONSE (sip:480 still
		// tells failure_handler the phone is not registered).
		if strings.TrimSpace(sipCode) == "480" {
			return "NO_USER_RESPONSE"
		}
		return "NO_ANSWER"
	case "canceled":
		return "ORIGINATOR_CANCEL"
	default:
		if cause := sipCause(sipCode); cause != "" {
			return cause
		}
		return "NORMAL_TEMPORARY_FAILURE"
	}
}

// sipCause ports sofia_glue_sip_cause_to_freeswitch
// (src/mod/endpoints/mod_sofia/sofia_glue.c on v1.11.4): the FreeSWITCH
// hangup cause of a called leg's final SIP response. "" for no code.
func sipCause(code string) string {
	n, err := strconv.Atoi(strings.TrimSpace(code))
	if err != nil || n <= 0 {
		return ""
	}
	switch n {
	case 200:
		return "NORMAL_CLEARING"
	case 401, 402, 403, 407, 603, 608:
		return "CALL_REJECTED"
	case 607:
		return "UNWANTED"
	case 404:
		return "UNALLOCATED_NUMBER"
	case 485, 604:
		return "NO_ROUTE_DESTINATION"
	case 408, 504:
		return "RECOVERY_ON_TIMER_EXPIRE"
	case 410:
		return "NUMBER_CHANGED"
	case 413, 414, 416, 420, 421, 423, 505, 513:
		return "INTERWORKING"
	case 480:
		return "NO_USER_RESPONSE"
	case 400, 481, 500, 503:
		return "NORMAL_TEMPORARY_FAILURE"
	case 486, 600:
		return "USER_BUSY"
	case 484:
		return "INVALID_NUMBER_FORMAT"
	case 488, 606:
		return "INCOMPATIBLE_DESTINATION"
	case 502:
		return "NETWORK_OUT_OF_ORDER"
	case 405:
		return "SERVICE_UNAVAILABLE"
	case 406, 415, 501:
		return "SERVICE_NOT_IMPLEMENTED"
	case 482, 483:
		return "EXCHANGE_ROUTING_ERROR"
	case 487:
		return "ORIGINATOR_CANCEL"
	case 428:
		return "NO_IDENTITY"
	case 429:
		return "BAD_IDENTITY_INFO"
	case 437:
		return "UNSUPPORTED_CERTIFICATE"
	case 438:
		return "INVALID_IDENTITY"
	default:
		return "NORMAL_UNSPECIFIED"
	}
}

// causeNumbers are the numbers of the causes a dial can end with here
// (dialCause, bridge), by which dialplans may name them too: FreeSWITCH's
// switch_call_cause_t values (src/include/switch_types.h).
var causeNumbers = map[string]string{
	"UNALLOCATED_NUMBER":             "1",
	"NO_ROUTE_TRANSIT_NET":           "2",
	"NO_ROUTE_DESTINATION":           "3",
	"CHANNEL_UNACCEPTABLE":           "6",
	"NORMAL_CLEARING":                "16",
	"USER_BUSY":                      "17",
	"NO_USER_RESPONSE":               "18",
	"NO_ANSWER":                      "19",
	"SUBSCRIBER_ABSENT":              "20",
	"CALL_REJECTED":                  "21",
	"NUMBER_CHANGED":                 "22",
	"REDIRECTION_TO_NEW_DESTINATION": "23",
	"EXCHANGE_ROUTING_ERROR":         "25",
	"DESTINATION_OUT_OF_ORDER":       "27",
	"INVALID_NUMBER_FORMAT":          "28",
	"NORMAL_UNSPECIFIED":             "31",
	"NORMAL_CIRCUIT_CONGESTION":      "34",
	"NETWORK_OUT_OF_ORDER":           "38",
	"NORMAL_TEMPORARY_FAILURE":       "41",
	"SWITCH_CONGESTION":              "42",
	"REQUESTED_CHAN_UNAVAIL":         "44",
	"OUTGOING_CALL_BARRED":           "52",
	"INCOMING_CALL_BARRED":           "54",
	"BEARERCAPABILITY_NOTAVAIL":      "58",
	"SERVICE_UNAVAILABLE":            "63",
	"SERVICE_NOT_IMPLEMENTED":        "79",
	"INCOMPATIBLE_DESTINATION":       "88",
	"RECOVERY_ON_TIMER_EXPIRE":       "102",
	"PROTOCOL_ERROR":                 "111",
	"INTERWORKING":                   "127",
	"SUCCESS":                        "142",
	"ORIGINATOR_CANCEL":              "487",
	"ALLOTTED_TIMEOUT":               "802",
	"USER_NOT_REGISTERED":            "806",
	"PROGRESS_TIMEOUT":               "807",
	"GATEWAY_DOWN":                   "809",
	"UNWANTED":                       "819",
	"NO_IDENTITY":                    "820",
	"BAD_IDENTITY_INFO":              "821",
	"UNSUPPORTED_CERTIFICATE":        "822",
	"INVALID_IDENTITY":               "823",
}

// continuesAfter reports whether the dialplan goes on after a bridge failed
// with cause, as switch_channel_handle_cause decides it: continue_on_fail is
// true or lists the causes to go on after, failure_causes those not to.
func (e *exec) continuesAfter(cause string) bool {
	listed := func(causes string) bool {
		return slices.ContainsFunc(strings.Split(causes, ","), func(c string) bool {
			c = strings.TrimSpace(c)
			return c != "" && (strings.EqualFold(c, cause) || c == causeNumbers[cause])
		})
	}
	goOn, _ := e.vars.Get("continue_on_fail")
	failures, _ := e.vars.Get("failure_causes")
	if goOn == "" && failures == "" {
		return cause == "NO_ANSWER" || cause == "NO_USER_RESPONSE" || cause == "ORIGINATOR_CANCEL"
	}
	return failures != "" && !listed(failures) || isTrue(goOn) || listed(goOn)
}
