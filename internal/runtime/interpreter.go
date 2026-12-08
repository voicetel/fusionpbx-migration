// Package runtime is the fusion-runtime interpreter: it evaluates migrated
// FusionPBX dialplans/IVRs/call flows/time conditions per call and emits
// TwiML for the VoiceML platform. Phase 4 — the fidelity heart of the
// project.
//
// Evaluation model (mirrors FreeSWITCH mod_dialplan_xml + FusionPBX):
//   - Dialplans in the call's context are evaluated in numeric order.
//   - Within a dialplan, detail rows form condition groups (one group number
//     per <condition>; see the FusionPBX dialplan importer). All condition
//     rows in a group are ANDed. Actions run when the group matches,
//     anti-actions when it does not.
//   - break (default on-false) decides whether evaluation continues to the
//     next group; continue="true" on the dialplan keeps evaluating further
//     dialplans after a match.
//   - Per-call state (variable table, pending IVR menu, retries) is keyed by
//     CallSid with a TTL, so <Gather> callbacks resume where they left off.
package runtime

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fusionpbx-migration/internal/model"
)

// Call is the resolved inbound call for one webhook request.
type Call struct {
	CallSid           string
	DomainUUID        string
	DomainName        string
	Context           string // public, default, …
	DestinationNumber string
	CallerIDNumber    string
	CallerIDName      string
	To                string // raw To header / called number if different
	From              string // raw From if different

	// Now is the evaluation time for time conditions; the interpreter stamps
	// it from its (overridable) clock when the call is first seen.
	Now time.Time
}

// Session is the per-call interpreter state, keyed by CallSid.
type Session struct {
	CallSid    string
	Vars       map[string]string // channel variables surviving across webhooks
	PendingIVR string            // IVR menu UUID awaiting digits
	IVRTries   int               // invalid-entry counter for the pending menu
	LastSeen   time.Time
	FlowPos    map[string]string // call-flow pin state: flow UUID → "alt"/"first"
}

// sessionTTL is how long an idle session is kept. A call that has not sent a
// webhook in this long is over.
const sessionTTL = 4 * time.Hour

// Interpreter evaluates inbound calls against the migrated config.
type Interpreter struct {
	Config *model.Config

	// SIPDomains maps a FusionPBX domain name to the VoiceML SIP domain that
	// hosts its extensions (filled by the mapping layer).
	SIPDomains map[string]string

	// BaseURL is the public URL of this runtime (https://host[:port]); Gather
	// and transfer callbacks are built from it. Empty in tests.
	BaseURL string

	// Now is overridable for time-condition tests.
	Now func() time.Time

	mu       sync.Mutex
	sessions map[string]*Session

	// Live toggles. FusionPBX persists the call-flow status toggle
	// (call_flow.lua UPDATEs v_call_flows) and the *21 follow-me toggle
	// (follow_me.lua UPDATEs v_extensions.follow_me_enabled) in the database,
	// globally across calls. The runtime approximates this with in-memory
	// maps guarded by mu: state survives across calls but resets on restart
	// and is not shared between runtime instances (documented limitation).
	callFlowStatus map[string]string // call-flow UUID → "true"/"false"
	followMeToggle map[string]bool   // domainUUID|extension → enabled

	// indexes built once at New
	domainsByUUID map[string]*model.Domain
	dialplans     []model.Dialplan // sorted by (context match is per call)
}

// New builds an interpreter over a loaded IR document.
func New(cfg *model.Config) *Interpreter {
	in := &Interpreter{
		Config:         cfg,
		SIPDomains:     map[string]string{},
		Now:            time.Now,
		sessions:       map[string]*Session{},
		callFlowStatus: map[string]string{},
		followMeToggle: map[string]bool{},
		domainsByUUID:  map[string]*model.Domain{},
	}
	for i := range cfg.Domains {
		in.domainsByUUID[cfg.Domains[i].UUID] = &cfg.Domains[i]
	}
	// The map phase records the VoiceML SIP domain for each FusionPBX domain
	// inside the IR itself; adopt it so bridge targets resolve without extra
	// wiring. Explicit assignments after New still take precedence.
	for name, sip := range cfg.Provisioned.SIPDomains {
		in.SIPDomains[name] = sip
	}
	// Pre-sort dialplans by numeric order; per-call we filter by context.
	in.dialplans = append([]model.Dialplan(nil), cfg.Dialplans...)
	sort.SliceStable(in.dialplans, func(a, b int) bool {
		return orderNum(in.dialplans[a].Order) < orderNum(in.dialplans[b].Order)
	})
	return in
}

func orderNum(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 1 << 30
	}
	return n
}

func (in *Interpreter) baseURL() string { return strings.TrimSuffix(in.BaseURL, "/") }

// ---------------------------------------------------------------------------
// Live toggle state (call flows, follow-me)
// ---------------------------------------------------------------------------

// flowStatus returns the effective call-flow status: the live toggle when the
// flow has been switched during this runtime's lifetime, otherwise the
// migrated call_flow_status ("true"/empty = first destination active).
func (in *Interpreter) flowStatus(f *model.CallFlow) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	if s, ok := in.callFlowStatus[f.UUID]; ok {
		return s
	}
	if f.Status == "" {
		return "true"
	}
	return f.Status
}

func (in *Interpreter) setFlowStatus(uuid, status string) {
	in.mu.Lock()
	in.callFlowStatus[uuid] = status
	in.mu.Unlock()
}

// followMeEnabled resolves the effective follow-me state for an extension:
// the live *21 toggle wins over the migrated follow_me_enabled flag.
func (in *Interpreter) followMeEnabled(domainUUID, ext string, fm *model.FollowMe) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if on, ok := in.followMeToggle[domainUUID+"|"+ext]; ok {
		return on
	}
	return fm.Enabled
}

func (in *Interpreter) setFollowMeEnabled(domainUUID, ext string, on bool) {
	in.mu.Lock()
	in.followMeToggle[domainUUID+"|"+ext] = on
	in.mu.Unlock()
}

// pinMatches reports whether the collected digits equal one of the flow's
// comma-separated PINs (call_flow.lua compares the playAndGetDigits result
// against call_flow_pin_number).
func pinMatches(pins, digits string) bool {
	digits = strings.TrimSpace(digits)
	for _, p := range strings.Split(pins, ",") {
		if p = strings.TrimSpace(p); p != "" && p == digits {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Session management
// ---------------------------------------------------------------------------

func (in *Interpreter) session(callSid string) *Session {
	in.mu.Lock()
	defer in.mu.Unlock()
	now := in.Now()
	// Lazy prune of expired sessions.
	for k, s := range in.sessions {
		if now.Sub(s.LastSeen) > sessionTTL {
			delete(in.sessions, k)
		}
	}
	s, ok := in.sessions[callSid]
	if !ok {
		s = &Session{CallSid: callSid, Vars: map[string]string{}, FlowPos: map[string]string{}}
		in.sessions[callSid] = s
	}
	s.LastSeen = now
	return s
}

// DropSession removes per-call state (called on hangup callbacks).
func (in *Interpreter) DropSession(callSid string) {
	in.mu.Lock()
	delete(in.sessions, callSid)
	in.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Config lookups
// ---------------------------------------------------------------------------

func (in *Interpreter) domain(uuid string) *model.Domain { return in.domainsByUUID[uuid] }

func (in *Interpreter) findIVRMenu(domainUUID, key string) *model.IVRMenu {
	for i := range in.Config.IVRMenus {
		m := &in.Config.IVRMenus[i]
		if m.DomainUUID != domainUUID {
			continue
		}
		if m.UUID == key || m.Extension == key || m.Name == key {
			return m
		}
	}
	return nil
}

func (in *Interpreter) findRingGroup(domainUUID, key string) *model.RingGroup {
	for i := range in.Config.RingGroups {
		g := &in.Config.RingGroups[i]
		if g.DomainUUID != domainUUID {
			continue
		}
		if g.UUID == key || g.Extension == key || g.Name == key {
			return g
		}
	}
	return nil
}

func (in *Interpreter) findQueue(domainUUID, key string) *model.Queue {
	for i := range in.Config.Queues {
		q := &in.Config.Queues[i]
		if q.DomainUUID != domainUUID {
			continue
		}
		if q.UUID == key || q.Name == key || (q.Extension != "" && q.Extension == key) {
			return q
		}
	}
	return nil
}

func (in *Interpreter) findCallFlow(domainUUID, key string) *model.CallFlow {
	for i := range in.Config.CallFlows {
		f := &in.Config.CallFlows[i]
		if f.DomainUUID != domainUUID {
			continue
		}
		if f.UUID == key || f.Extension == key || f.FeatureCode == key || f.Name == key {
			return f
		}
	}
	return nil
}

func (in *Interpreter) findTimeCondition(domainUUID, key string) *model.TimeCondition {
	for i := range in.Config.TimeConds {
		t := &in.Config.TimeConds[i]
		if t.DomainUUID != domainUUID {
			continue
		}
		if t.UUID == key || t.Name == key {
			return t
		}
	}
	return nil
}

func (in *Interpreter) findConference(domainUUID, key string) *model.Conference {
	for i := range in.Config.Conferences {
		c := &in.Config.Conferences[i]
		if c.DomainUUID != domainUUID {
			continue
		}
		if c.UUID == key || c.Extension == key || c.Name == key {
			return c
		}
	}
	return nil
}

// findExtension looks up a migrated extension by its number (or UUID) on a
// domain. This is the runtime proxy for FreeSWITCH's `user_exists id <num>
// <domain>` API, which follow-me (app/follow_me/index.lua) uses to tell local
// users from external numbers.
func (in *Interpreter) findExtension(domainUUID, key string) *model.Extension {
	if key == "" {
		return nil
	}
	for i := range in.Config.Extensions {
		x := &in.Config.Extensions[i]
		if x.DomainUUID != domainUUID {
			continue
		}
		if x.Extension == key || x.UUID == key {
			return x
		}
	}
	return nil
}

// domainName resolves a domain UUID to its name ("" when unknown).
func (in *Interpreter) domainName(domainUUID string) string {
	for i := range in.Config.Domains {
		if in.Config.Domains[i].UUID == domainUUID {
			return in.Config.Domains[i].Name
		}
	}
	return ""
}

// callBlocked reports whether a CallBlock row matches this caller, and how it
// wants the call rejected.
func (in *Interpreter) callBlocked(c *Call) (blockType string, blocked bool) {
	for i := range in.Config.CallBlocks {
		cb := &in.Config.CallBlocks[i]
		if !cb.Enabled || cb.DomainUUID != c.DomainUUID {
			continue
		}
		if cb.Number != "" && cb.Number != c.CallerIDNumber {
			continue
		}
		if cb.Name == "" && cb.Number == "" {
			continue
		}
		// Name-only rows match every call on the domain (FusionPBX uses the
		// name as a label; the real filter lives in the ACL/number). Keep
		// conservative: only block when a Number matched.
		if cb.Number == "" {
			continue
		}
		switch strings.ToLower(cb.BlockType) {
		case "busy", "busy signal":
			return "busy", true
		default: // "reject", "hold" (hold music is not modeled yet) and anything else
			return "declined", true
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// Evaluation entry points
// ---------------------------------------------------------------------------

// RunVoice handles the initial voice webhook (and transfer re-entries) for a
// call and returns the TwiML document to answer with.
func (in *Interpreter) RunVoice(c *Call, transferTo string) []byte {
	// Transfer re-entry: actTransfer redirected the webhook here with the
	// destination in ?transfer_to= (and the dialplan context in ?context=,
	// which the HTTP layer already folded into c.Context). Re-evaluate the
	// dialplan for that destination, mirroring FreeSWITCH's transfer
	// semantics; session variables persist across the hop, as they do on a
	// real channel.
	if transferTo != "" {
		reentered := *c
		reentered.DestinationNumber = transferTo
		c = &reentered
	}

	sess := in.session(c.CallSid)
	v := in.buildVars(c, sess)

	e := &exec{in: in, sess: sess, call: c, vars: v}

	// Call blocking (v_call_block) runs before the dialplan, mirroring the
	// built-in 040_call_block.xml.
	if bt, blocked := in.callBlocked(c); blocked {
		e.add(Reject(bt))
		e.stop = true
		return in.finish(e)
	}

	in.runDialplans(e, c, v)
	return in.finish(e)
}

// RunIVRDigits handles the <Gather> callback carrying the caller's digits for
// a pending IVR menu.
func (in *Interpreter) RunIVRDigits(c *Call, menuUUID, digits string) []byte {
	sess := in.session(c.CallSid)
	v := in.buildVars(c, sess)
	e := &exec{in: in, sess: sess, call: c, vars: v}

	if menuUUID == "" {
		menuUUID = sess.PendingIVR
	}
	menu := in.findIVRMenu(c.DomainUUID, menuUUID)
	if menu == nil {
		e.note("ivr callback for unknown menu %q; hanging up", menuUUID)
		e.add(Hangup())
		e.stop = true
		return in.finish(e)
	}

	// Look up the digit option.
	var opt *model.IVRMenuOption
	for i := range menu.Options {
		if menu.Options[i].Digits == digits {
			opt = &menu.Options[i]
			break
		}
	}
	if opt == nil {
		sess.IVRTries++
		max := atoiOr(menu.MaxRetries, 3)
		if sess.IVRTries > max {
			e.note("ivr %q: out of retries after digits %q", menu.Name, digits)
			if menu.InvalidSound != "" {
				e.add(Play(menu.InvalidSound))
			}
			e.add(Hangup())
			e.stop = true
			return in.finish(e)
		}
		// Re-prompt: re-run the menu.
		sess.PendingIVR = menu.UUID
		e.runAction(model.DialplanDetail{Tag: "action", Type: "ivr", Data: menu.UUID, Enabled: true})
		return in.finish(e)
	}
	sess.IVRTries = 0
	sess.PendingIVR = ""

	in.runIVROption(e, menu, opt)
	return in.finish(e)
}

// RunCallFlowPIN handles the <Gather> callback for a PIN-protected call-flow
// feature code (actCallFlow redirected here via ?call_flow_pin=<uuid>). A
// correct PIN toggles the flow and confirms; a wrong PIN plays the auth
// failure and hangs up WITHOUT toggling — call_flow.lua semantics.
func (in *Interpreter) RunCallFlowPIN(c *Call, flowUUID, digits string) []byte {
	sess := in.session(c.CallSid)
	v := in.buildVars(c, sess)
	e := &exec{in: in, sess: sess, call: c, vars: v}

	f := in.findCallFlow(c.DomainUUID, flowUUID)
	if f == nil {
		e.note("call-flow PIN callback for unknown flow %q; hanging up", flowUUID)
		e.add(Hangup())
		e.stop = true
		return in.finish(e)
	}
	if !pinMatches(f.PinNumbers, digits) {
		e.note("call flow %q: PIN mismatch; no status change", f.Name)
		// phrase:voicemail_fail_auth approximated as <Say>.
		e.add(Say("Authentication failed.", "", ""))
		e.add(Hangup())
		e.stop = true
		return in.finish(e)
	}
	e.toggleCallFlow(f)
	return in.finish(e)
}

// runIVROption executes one IVR menu option. Action/Param mirror the
// FusionPBX option grammar: action is the application name (transfer, bridge,
// menu, voicemail, hangup, …) and param carries its data; a legacy combined
// "verb:data" action string is split.
func (in *Interpreter) runIVROption(e *exec, menu *model.IVRMenu, opt *model.IVRMenuOption) {
	action := strings.TrimSpace(opt.Action)
	param := opt.Param
	if verb, rest, ok := strings.Cut(action, ":"); ok && rest != "" && param == "" {
		action, param = verb, rest
	}
	switch strings.ToLower(action) {
	case "menu", "menu-exec":
		e.runAction(model.DialplanDetail{Tag: "action", Type: "ivr", Data: param, Enabled: true})
	case "transfer":
		// param may be "1000 XML default"
		e.runAction(model.DialplanDetail{Tag: "action", Type: "transfer", Data: param, Enabled: true})
	case "bridge":
		e.runAction(model.DialplanDetail{Tag: "action", Type: "bridge", Data: param, Enabled: true})
	case "voicemail":
		e.runAction(model.DialplanDetail{Tag: "action", Type: "voicemail", Data: param, Enabled: true})
	case "hangup":
		e.add(Hangup())
		e.stop = true
	case "play", "playback":
		e.runAction(model.DialplanDetail{Tag: "action", Type: "playback", Data: param, Enabled: true})
	default:
		e.note("ivr %q option %q: unsupported action %q (param %q)", menu.Name, opt.Digits, action, param)
		e.add(Hangup())
		e.stop = true
	}
}

// runDialplans evaluates every enabled dialplan in the call's context (domain
// rows plus global rows) in numeric order.
func (in *Interpreter) runDialplans(e *exec, c *Call, v *Vars) {
	for i := range in.dialplans {
		if e.stop {
			return
		}
		dp := in.dialplans[i]
		if !dp.Enabled {
			continue
		}
		if dp.Context != "" && dp.Context != c.Context {
			continue
		}
		if dp.DomainUUID != "" && dp.DomainUUID != c.DomainUUID {
			continue
		}
		matched := in.runOneDialplan(e, dp, c, v)
		if matched && !dp.Continue {
			return
		}
	}
	if !e.stop && len(e.verbs) == 0 {
		e.note("no dialplan matched destination %q in context %q; hanging up", c.DestinationNumber, c.Context)
		e.add(Hangup())
		e.stop = true
	}
}

// runOneDialplan evaluates a single dialplan's condition groups. It reports
// whether any group matched (ran actions).
func (in *Interpreter) runOneDialplan(e *exec, dp model.Dialplan, c *Call, v *Vars) bool {
	groups := groupDetails(dp.Details)
	matchedAny := false
	for _, g := range groups {
		m := g.matches(c, v)
		if m {
			matchedAny = true
			for _, a := range g.actions {
				if e.stop {
					return matchedAny
				}
				e.runAction(a)
			}
		} else {
			for _, a := range g.antiActions {
				if e.stop {
					return matchedAny
				}
				e.runAction(a)
			}
		}
		if g.shouldStop(m) {
			return matchedAny
		}
	}
	return matchedAny
}

// finish renders the accumulated verbs (or an empty-response fallback) into
// the TwiML document. It persists the writable variable table back onto the
// session so the next webhook (Gather callback, transfer re-entry) sees it.
// callEnded reports whether the emitted TwiML ends the call. Gather and
// Redirect stops continue the call through a callback webhook, so the session
// must survive them (PendingIVR, IVRTries, FlowPos, transfer vars).
func callEnded(verbs []*Verb) bool {
	for _, v := range verbs {
		if v.Name == "Hangup" || v.Name == "Reject" {
			return true
		}
	}
	return false
}

func (in *Interpreter) finish(e *exec) []byte {
	if len(e.verbs) == 0 && !e.stop {
		e.verbs = append(e.verbs, Hangup())
	}
	if callEnded(e.verbs) {
		// The call ends here (Hangup/Reject emitted): no callback can follow,
		// so drop per-call state instead of persisting it — a reused CallSid
		// must never inherit stale vars like feature_code or call_flow_uuid.
		// Mirrors the hangup-webhook DropSession path.
		in.DropSession(e.call.CallSid)
	} else {
		in.syncVars(e.sess, e.vars)
	}
	root := Response(e.verbs...)
	return Render(root)
}

// buildVars restores the session variable table and seeds the call's
// intrinsic variables (the names FusionPBX dialplans read).
func (in *Interpreter) buildVars(c *Call, sess *Session) *Vars {
	if c.Now.IsZero() {
		c.Now = in.Now()
	}
	channel := map[string]string{
		"destination_number": c.DestinationNumber,
		"caller_id_number":   c.CallerIDNumber,
		"caller_id_name":     c.CallerIDName,
		"context":            c.Context,
		"domain_name":        c.DomainName,
		"domain_uuid":        c.DomainUUID,
		"call_uuid":          c.CallSid,
		"sip_to_user":        c.To,
		"sip_from_user":      c.From,
		"call_direction":     "inbound",
		"leg":                "a",
	}
	// Session variables written by earlier webhooks (set/export) win over the
	// seeds, so a transfer keeps its state.
	for k, val := range sess.Vars {
		channel[k] = val
	}
	var domainSettings, globalSettings map[string]string
	if d := in.domain(c.DomainUUID); d != nil {
		domainSettings = d.Settings
	}
	globalSettings = in.globalSettings()
	v := NewVars(channel, domainSettings, globalSettings)
	return v
}

// globalSettings collects v_default_settings captured into Meta-adjacent
// config (domain "" entries are not modeled; the mapping layer stores globals
// on the first domain's Settings under the "global." prefix or on Config).
func (in *Interpreter) globalSettings() map[string]string {
	out := map[string]string{}
	for _, d := range in.Config.Domains {
		for k, val := range d.Settings {
			if strings.HasPrefix(k, "global.") {
				out[strings.TrimPrefix(k, "global.")] = val
			}
		}
	}
	return out
}

// SyncSessionVars persists the writable channel variables back onto the
// session after a webhook completes (called from finish paths via exec).
func (in *Interpreter) syncVars(sess *Session, v *Vars) {
	sess.Vars = v.Snapshot()
}

// String renders a short description for logs.
func (c *Call) String() string {
	return fmt.Sprintf("%s→%s@%s(%s)", c.CallerIDNumber, c.DestinationNumber, c.DomainName, c.Context)
}
