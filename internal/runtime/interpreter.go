// Package runtime is the fusion-runtime interpreter: it evaluates migrated
// FusionPBX dialplans/IVRs/call flows/time conditions per call and emits
// TwiML for the VoiceML platform. Phase 4 — the fidelity heart of the
// project.
//
// Evaluation model (mirrors FreeSWITCH mod_dialplan_xml + FusionPBX):
//   - Hunting: dialplans in the call's context are evaluated in numeric
//     order. Within a dialplan, detail rows form condition groups (one group
//     number per <condition>). Matching groups contribute their actions,
//     failing groups their anti-actions, with $N regex captures substituted;
//     inline actions (set/export/unset with inline="true") run immediately
//     so later conditions see them. break (default on-false) and the
//     dialplan's continue flag decide how far hunting goes.
//   - Execution: the collected action list runs in order. Actions that wait
//     on the caller or a callee (IVR <Gather>, <Dial> with an action
//     callback, PIN prompts) park the list; their webhook callback resumes
//     it at the next action, exactly as the FreeSWITCH application would have
//     returned control to the dialplan.
//   - Per-call state (variable table, parked plan, pending prompt) is keyed
//     by CallSid with a TTL; every webhook for a call is serialized on the
//     session's lock.
package runtime

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fusionpbx-migration/internal/model"
)

// Logf is the package logger (notes about approximations, unsupported
// actions, invalid data). Replace it to redirect or silence runtime logs.
var Logf = func(format string, args ...any) { log.Printf("[fusion-runtime] "+format, args...) }

func logf(format string, args ...any) { Logf(format, args...) }

// ErrUnknownDomain is returned for a webhook addressed to a domain UUID the
// loaded configuration does not contain.
var ErrUnknownDomain = errors.New("runtime: unknown domain")

// ErrMissingCallSid is returned for a webhook without a CallSid.
var ErrMissingCallSid = errors.New("runtime: missing CallSid")

// Call is the resolved inbound call for one webhook request.
type Call struct {
	CallSid           string
	DomainUUID        string
	DomainName        string
	Context           string // public, <domain name>, …
	DestinationNumber string
	CallerIDNumber    string
	CallerIDName      string
	To                string // raw To
	From              string // raw From
	Called            bool   // a <Dial> called this party; From is then the party's own address
	Status            string // CallStatus: "ringing" until something answers the call

	// Caller is the migrated extension that placed the call when it came
	// from one of the domain's registered SIP devices (nil for PSTN and
	// unauthenticated callers). Its directory variables seed the channel and
	// it is the identity the *21 follow-me toggle acts on.
	Caller *model.Extension

	// Now is the evaluation time for time conditions; the interpreter stamps
	// it from its (overridable) clock when the call is first seen.
	Now time.Time
}

// String renders a short description for logs.
func (c *Call) String() string {
	return fmt.Sprintf("%s→%s@%s(%s)", c.CallerIDNumber, c.DestinationNumber, c.DomainName, c.Context)
}

// Interpreter evaluates inbound calls against the migrated config.
type Interpreter struct {
	// BaseURL is the public URL of this runtime (https://host[:port]); every
	// callback (Gather, Dial action, transfer) is built from it. Without it
	// the runtime cannot park a plan: blocking actions degrade to inline
	// TwiML and transfers are dropped (tests only — cmd/fusion-runtime
	// refuses to start without it).
	BaseURL string

	// ServerLocation is the old FreeSWITCH server's time zone (--default-tz).
	// FreeSWITCH uses it for every time condition of a call whose dialplan set
	// neither timezone nor tod_tz_offset; it knows nothing of the domain's
	// time_zone setting. nil means unknown: the setting is used then.
	ServerLocation *time.Location

	// DefaultLocation is the time zone for time conditions when
	// ServerLocation is unknown and neither the channel nor the domain
	// settings name one. nil means the host's local zone.
	DefaultLocation *time.Location

	// Now is overridable for time-condition tests.
	Now func() time.Time

	// OnMessages, when set, is called after a call changed a mailbox's
	// messages. It must not block.
	OnMessages func()

	cur      atomic.Pointer[snapshot]
	sessions *sessionStore
	toggles  *toggleState

	// coreVars is FreeSWITCH's process-wide core variable table (set_global /
	// switch_core_set_variable) for this Interpreter, seeded from the initial
	// global settings in New and updated by Reload. Access is guarded by
	// coreMu. It is process-local: instances sharing a --store=postgres Store
	// do not share it with each other.
	coreMu   sync.RWMutex
	coreVars map[string]string
}

// snapshot is one loaded configuration plus its lookup indexes. Reload swaps
// it atomically; every request evaluates against the snapshot it started
// with.
type snapshot struct {
	cfg           *model.Config
	domainsByUUID map[string]*model.Domain
	domainsByName map[string]*model.Domain
	extensions    map[string]*model.Extension // domainUUID|extension (and number alias)
	dialplans     []model.Dialplan            // sorted by numeric order
	global        map[string]string
	// sipDomains maps a FusionPBX domain name (lower case) to the VoiceML SIP
	// domain that hosts its extensions, as the map phase recorded it.
	sipDomains map[string]string
	// translations are the enabled number translation profiles by name.
	translations map[string][]model.TranslationRule
}

func buildSnapshot(cfg *model.Config) *snapshot {
	sn := &snapshot{
		cfg:           cfg,
		domainsByUUID: map[string]*model.Domain{},
		domainsByName: map[string]*model.Domain{},
		extensions:    map[string]*model.Extension{},
		global:        map[string]string{},
		sipDomains:    map[string]string{},
		translations:  map[string][]model.TranslationRule{},
	}
	for _, t := range cfg.NumberTranslations {
		if t.Enabled {
			sn.translations[t.Name] = t.Rules
		}
	}
	for name, sip := range cfg.Provisioned.SIPDomains {
		sn.sipDomains[strings.ToLower(name)] = strings.ToLower(sip)
	}
	for i := range cfg.Domains {
		d := &cfg.Domains[i]
		sn.domainsByUUID[d.UUID] = d
		sn.domainsByName[strings.ToLower(d.Name)] = d
		for k, val := range d.Settings {
			if strings.HasPrefix(k, "global.") {
				sn.global[strings.TrimPrefix(k, "global.")] = val
			}
		}
	}
	maps.Copy(sn.global, cfg.Variables)
	for i := range cfg.Extensions {
		x := &cfg.Extensions[i]
		if !x.Enabled {
			continue // a disabled extension does not exist for user_exists
		}
		sn.extensions[x.DomainUUID+"|"+x.Extension] = x
		if x.NumberAlias != "" {
			if _, taken := sn.extensions[x.DomainUUID+"|"+x.NumberAlias]; !taken {
				sn.extensions[x.DomainUUID+"|"+x.NumberAlias] = x
			}
		}
	}
	sn.dialplans = append([]model.Dialplan(nil), cfg.Dialplans...)
	sort.SliceStable(sn.dialplans, func(a, b int) bool {
		return orderNum(sn.dialplans[a].Order) < orderNum(sn.dialplans[b].Order)
	})
	return sn
}

// trunkFor returns the BYOC trunk of a gateway as a bridge names it ("" when
// it is not mapped): by uuid, as FusionPBX writes it, or by name, where the
// calling domain's own gateway comes before a shared one.
func (sn *snapshot) trunkFor(domainUUID, name string) string {
	if _, bare, ok := strings.Cut(name, "::"); ok {
		name = bare // <profile>::<gateway>
	}
	shared := ""
	for i := range sn.cfg.Gateways {
		g := &sn.cfg.Gateways[i]
		trunk := sn.cfg.Provisioned.ByocTrunks[g.UUID]
		switch {
		case strings.EqualFold(g.UUID, name):
			return trunk
		case !g.Enabled || !strings.EqualFold(g.Name, name):
		case g.DomainUUID == domainUUID:
			return trunk
		case g.DomainUUID == "":
			shared = trunk
		}
	}
	return shared
}

// New builds an interpreter over a loaded IR document.
func New(cfg *model.Config) *Interpreter {
	sn := buildSnapshot(cfg)
	in := &Interpreter{
		Now:      time.Now,
		sessions: newSessionStore(DefaultMaxSessions),
		toggles:  newToggleState(),
		coreVars: maps.Clone(sn.global),
	}
	in.cur.Store(sn)
	return in
}

// getCoreVar reads a process-wide core variable (set_global).
func (in *Interpreter) getCoreVar(name string) (string, bool) {
	in.coreMu.RLock()
	v, ok := in.coreVars[name]
	in.coreMu.RUnlock()
	return v, ok
}

// setCoreVar sets a process-wide core variable (set_global name=value).
func (in *Interpreter) setCoreVar(name, value string) {
	in.coreMu.Lock()
	if in.coreVars == nil {
		in.coreVars = map[string]string{}
	}
	in.coreVars[name] = value
	in.coreMu.Unlock()
}

// delCoreVar deletes a process-wide core variable (set_global name= or name
// without "="; switch_core_set_variable with NULL value removes it).
func (in *Interpreter) delCoreVar(name string) {
	in.coreMu.Lock()
	delete(in.coreVars, name)
	in.coreMu.Unlock()
}

// Reload atomically replaces the configuration. In-flight requests finish on
// the old snapshot; live sessions and toggles are kept (a session whose
// parked plan references an object the new config dropped degrades to the
// "not found" path of that action). The global variables of the new config take
// effect, over a set_global of the same name, as reloadxml sets them again in
// FreeSWITCH; what only set_global made stays.
func (in *Interpreter) Reload(cfg *model.Config) {
	sn := buildSnapshot(cfg)
	in.coreMu.Lock()
	defer in.coreMu.Unlock()
	for name := range in.cur.Swap(sn).global {
		delete(in.coreVars, name)
	}
	maps.Copy(in.coreVars, sn.global)
}

// SetMaxSessions bounds the number of live call sessions.
func (in *Interpreter) SetMaxSessions(n int) { in.sessions = newSessionStore(n) }

// SweepSessions evicts idle sessions; it returns how many were dropped.
// cmd/fusion-runtime runs it periodically.
func (in *Interpreter) SweepSessions() int { return in.sessions.sweep(in.Now()) }

// LiveSessions reports the number of tracked calls.
func (in *Interpreter) LiveSessions() int { return in.sessions.len() }

// UseStateFile loads persisted call-flow / follow-me toggles from path and
// writes every later toggle through to it.
func (in *Interpreter) UseStateFile(path string) error { return in.toggles.load(path) }

// UseStore makes sessions and toggles live in a shared Store (a restart or a
// second instance keeps serving calls mid-flow). After UseStateFile, a Store
// without toggles takes over the file's. Later errors from the Store degrade to
// the in-memory path; see the Store contract.
func (in *Interpreter) UseStore(s Store) error {
	if err := in.toggles.useStore(s); err != nil {
		return fmt.Errorf("runtime: load state from store: %w", err)
	}
	in.sessions.store = s
	return nil
}

func (in *Interpreter) snap() *snapshot { return in.cur.Load() }

func orderNum(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 1 << 30
	}
	return n
}

func (in *Interpreter) baseURL() string { return strings.TrimSuffix(in.BaseURL, "/") }

// DomainName returns the FusionPBX domain name for a uuid ("" when unknown).
func (in *Interpreter) DomainName(uuid string) string {
	if d := in.snap().domainsByUUID[uuid]; d != nil {
		return d.Name
	}
	return ""
}

// HasDomain reports whether uuid is one of this configuration's domains
// (the multi-tenant server routes each webhook by it).
func (in *Interpreter) HasDomain(uuid string) bool { return in.snap().domainsByUUID[uuid] != nil }

// ResolveSIPCaller maps a webhook From/To pair for a call that arrived from
// one of the domain's VoiceML SIP endpoints to the calling extension and the
// dialed user. ok is false for any other call (PSTN, foreign SIP). VoiceML
// lets a call into the SIP domain when it has a credential of the domain or
// comes from an address admitted with map --map-acl. It takes the From of the
// latter as it is, so such an address can call as any extension.
func (in *Interpreter) ResolveSIPCaller(domainUUID, from, to string) (caller *model.Extension, dialed string, ok bool) {
	sn := in.snap()
	d := sn.domainsByUUID[domainUUID]
	if d == nil {
		return nil, "", false
	}
	sipDomain := sn.sipDomains[strings.ToLower(d.Name)]
	if sipDomain == "" {
		return nil, "", false
	}
	fu, fh, fok := splitSIPURI(from)
	if !fok || !strings.EqualFold(fh, sipDomain) {
		return nil, "", false
	}
	x := sn.extensions[domainUUID+"|"+fu]
	if x == nil {
		return nil, "", false
	}
	tu, _, tok := splitSIPURI(to)
	if !tok {
		tu = strings.TrimPrefix(to, "+")
	}
	return x, tu, true
}

// resolveClientCaller is ResolveSIPCaller for a call that a Voice SDK client
// placed through the domain's application. The identity in From is that of the
// client's access token, which VoiceML has verified; the parameters the client
// connects with cannot change it. To is what the client asked for: a number,
// an extension or a client. An identity that is no extension is a caller from
// outside.
func (in *Interpreter) resolveClientCaller(domainUUID, from, to string) (caller *model.Extension, dialed string, ok bool) {
	identity, ok := cutClient(from)
	if !ok {
		return nil, "", false
	}
	x := in.snap().extensions[domainUUID+"|"+identity]
	if x == nil {
		return nil, "", false
	}
	if user, _, ok := splitSIPURI(to); ok {
		return x, user, true
	}
	to = strings.TrimSpace(to)
	if user, ok := cutClient(to); ok {
		return x, user, true
	}
	return x, strings.TrimPrefix(to, "+"), true
}

// cutClient is the identity of a "client:<identity>" address.
func cutClient(s string) (string, bool) {
	const scheme = "client:"
	if len(s) <= len(scheme) || !strings.EqualFold(s[:len(scheme)], scheme) {
		return "", false
	}
	return s[len(scheme):], true
}

// splitSIPURI parses "sip:user[;params]@host[:port][;params]" → user, host.
func splitSIPURI(s string) (user, host string, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(strings.ToLower(s), "sip:") {
		return "", "", false
	}
	s = s[4:]
	user, host, found := strings.Cut(s, "@")
	user, _, _ = strings.Cut(user, ";") // a carrier's ";npdi=yes" is not the number
	if !found || user == "" {
		return "", "", false
	}
	if i := strings.IndexAny(host, ";?>"); i >= 0 {
		host = host[:i]
	}
	if h, _, hasPort := strings.Cut(host, ":"); hasPort {
		host = h
	}
	return user, host, true
}

// ---------------------------------------------------------------------------
// Requests
// ---------------------------------------------------------------------------

// Endpoint names a runtime webhook route.
const (
	EndpointVoice     = "voice"     // initial VoiceUrl fetch and transfer re-entry
	EndpointIVR       = "ivr"       // IVR <Gather> callback
	EndpointDial      = "dial"      // <Dial action> callback
	EndpointPIN       = "pin"       // call-flow PIN <Gather> callback
	EndpointConfPIN   = "confpin"   // conference-center PIN <Gather> callback
	EndpointPINNumber = "pinnumber" // pin_number.lua <Gather> callback
	EndpointRead      = "read"      // read application <Gather> callback
	EndpointVM        = "vm"        // voicemail retrieval <Gather> callback (*97)
	EndpointVMTrans   = "vmtrans"   // voicemail <Record> transcribeCallback
	EndpointRefer     = "refer"     // <Dial referUrl>: a phone transfers the other party
	EndpointConfirm   = "confirm"   // url of a <Dial> target: asks the called party (confirm.go)
	EndpointHangup    = "hangup"    // status callback: call ended
)

// Request is one webhook invocation, already parsed by the HTTP layer (or
// the verify harness).
type Request struct {
	Endpoint string
	Call     *Call
	// Query carries the callback parameters the runtime put on its own
	// URLs (transfer_to, context, menu, seq, call_flow_pin, center).
	Query url.Values
	// Digits and DialCallStatus are the webhook form values.
	Digits         string
	DialCallStatus string
	// FinishedOnKey is the <Gather> DTMF callback's finish key value: the key
	// that ended collection, or "" when numDigits or the timeout ended it.
	FinishedOnKey string
	// DialBridged is "false" when the called party hung up before the
	// caller was connected; DialCallStatus may be completed all the same.
	DialBridged string
	// DialCallDuration is how long the parties talked. A dial that ended
	// because the calling phone transferred the called party has none.
	DialCallDuration string
	// ParentCallSid is the caller's call, on a request for a <Dial> target.
	ParentCallSid string
	// DialSipResponseCode is the called phone's final SIP status.
	DialSipResponseCode string
	// RecordingSid/URL/Duration are the <Record> action callback's form
	// values (empty when the caller left no recording).
	RecordingSid      string
	RecordingURL      string
	RecordingDuration string
	// TranscriptionText/Status arrive on the voicemail <Record>'s
	// transcribeCallback request (TranscriptionStatus "completed" or
	// "failed").
	TranscriptionText   string
	TranscriptionStatus string
	// ReferTransferTarget is the Refer-To of a transfer, with its angle
	// brackets.
	ReferTransferTarget string
}

// Handle evaluates one webhook and returns the TwiML document. Errors are
// request-level (unknown domain, missing CallSid, session limit) and carry
// no TwiML.
func (in *Interpreter) Handle(r Request) ([]byte, error) {
	c := r.Call
	if c == nil || c.CallSid == "" {
		return nil, ErrMissingCallSid
	}
	sn := in.snap()
	d := sn.domainsByUUID[c.DomainUUID]
	if d == nil {
		return nil, ErrUnknownDomain
	}
	if c.DomainName == "" {
		c.DomainName = d.Name
	}
	if r.Endpoint == EndpointHangup {
		in.DropSession(c.CallSid)
		return nil, nil
	}

	in.toggles.refresh()

	if r.Endpoint == EndpointVMTrans {
		// The transcription arrives asynchronously, typically after the
		// deposit call ended and its session was dropped: it updates the
		// mailbox index by RecordingSid and needs no session.
		return in.vmTranscript(sn, c, r), nil
	}

	if r.Endpoint == EndpointConfirm {
		return in.confirm(sn, c, r.Query, r.Digits, r.ParentCallSid), nil
	}

	sess, err := in.sessions.acquire(c.CallSid, in.Now())
	if err != nil {
		return nil, err
	}
	defer in.sessions.release(sess)
	if sess.Ended {
		sess.Ended = false
		if r.Endpoint != EndpointRefer {
			// Not the transfer the state was kept for: start clean.
			sess.sessionState = sessionState{CallSid: sess.CallSid, LastSeen: sess.LastSeen, Vars: map[string]string{}}
		}
	}

	q := r.Query
	if q == nil {
		q = url.Values{}
	}
	if c.Now.IsZero() {
		c.Now = in.Now()
	}

	if c.ended() && in.nothingLeft(sess, r) {
		logf("%s: the call is over (%s); nothing to do", c.CallSid, c.Status)
		in.sessions.drop(c.CallSid)
		return Render(&Verb{Name: "Response"}), nil
	}

	switch r.Endpoint {
	case EndpointVoice:
		return in.voice(sn, sess, c, q.Get("transfer_to"), q.Get("context")), nil
	case EndpointIVR:
		return in.callback(sn, sess, c, func(e *exec) { e.resumeIVR(q.Get("menu"), q.Get("seq"), r.Digits, r.FinishedOnKey) }, false), nil
	case EndpointDial:
		status := r.DialCallStatus
		if r.DialBridged == "false" && status == "completed" {
			status = "no-answer" // the called party did not accept the call
		}
		rec := r.recorded()
		if r.TranscriptionStatus == "completed" {
			rec.Transcription = strings.TrimSpace(r.TranscriptionText)
		}
		if box := q.Get("voicemail"); box != "" && sess.Pending == nil && len(sess.Plan) == 0 {
			return in.callback(sn, sess, c, func(e *exec) { e.resumeDeposit(&pending{RecordBox: box}, rec) }, false), nil
		}
		if (status == "completed" || status == "answered") && sess.Pending == nil && len(sess.Plan) == 0 {
			// The state is lost, but the two have talked. The dialplan
			// would ring the called party again.
			return in.callback(sn, sess, c, func(e *exec) {
				e.note("the dial ended after a conversation and the call's state is lost; hanging up")
				e.hangup()
			}, false), nil
		}
		if r.callerTransferred() {
			status = dialTransferred
		}
		return in.callback(sn, sess, c, func(e *exec) { e.resumeDial(q.Get("seq"), status, r.DialSipResponseCode, rec) }, true), nil
	case EndpointPIN:
		return in.callback(sn, sess, c, func(e *exec) { e.resumeCallFlowPIN(q.Get("call_flow_pin"), q.Get("seq"), r.Digits) }, false), nil
	case EndpointConfPIN:
		return in.callback(sn, sess, c, func(e *exec) { e.resumeConferencePIN(q.Get("center"), q.Get("seq"), r.Digits) }, true), nil
	case EndpointPINNumber:
		return in.callback(sn, sess, c, func(e *exec) { e.resumePINNumber(q.Get("seq"), r.Digits) }, true), nil
	case EndpointRead:
		return in.callback(sn, sess, c, func(e *exec) { e.resumeRead(q.Get("seq"), r.Digits, r.FinishedOnKey) }, true), nil
	case EndpointRefer:
		return in.refer(sn, sess, c, r.ReferTransferTarget, q.Get("context")), nil
	case EndpointVM:
		return in.callback(sn, sess, c, func(e *exec) { e.resumeVoicemail(q.Get("seq"), r.Digits, r.recorded()) }, true), nil
	}
	return nil, fmt.Errorf("runtime: unknown endpoint %q", r.Endpoint)
}

// ended tells whether the request came after the end of the call.
func (c *Call) ended() bool {
	switch c.Status {
	case "completed", "busy", "failed", "no-answer", "canceled":
		return true
	}
	return false
}

// nothingLeft tells whether a request about an ended call has nothing to
// finish. When a caller hangs up during a prompt, VoiceML requests the
// <Redirect> behind it once more, like Twilio, and does not execute the
// answer; the dialplan must not run for it. A callback that finds its state
// goes on: a voicemail that ends with a hang-up is filed that way, and one
// whose state is lost names its mailbox.
func (in *Interpreter) nothingLeft(sess *Session, r Request) bool {
	switch r.Endpoint {
	case EndpointVoice:
		return true
	case EndpointRefer:
		return false
	case EndpointDial:
		if r.Query.Get("voicemail") != "" {
			return false
		}
	}
	return sess.Pending == nil && len(sess.Plan) == 0
}

// recorded is what the request says about a <Record> that ended.
func (r Request) recorded() RecordResult {
	return RecordResult{SID: r.RecordingSid, URL: r.RecordingURL, Duration: r.RecordingDuration, HungUp: r.Digits == "hangup"}
}

// RunVoice handles the initial voice webhook (and transfer re-entries) for a
// call and returns the TwiML document to answer with. Errors render as a
// <Hangup/> document (see Handle for the request-level form).
func (in *Interpreter) RunVoice(c *Call, transferTo string) []byte {
	return in.must(Request{Endpoint: EndpointVoice, Call: c, Query: url.Values{"transfer_to": {transferTo}, "context": {c.Context}}})
}

// RunIVRDigits handles the <Gather> callback carrying the caller's digits for
// a pending IVR menu ("" digits = the Gather timed out).
func (in *Interpreter) RunIVRDigits(c *Call, menuUUID, digits string) []byte {
	return in.must(Request{Endpoint: EndpointIVR, Call: c, Query: url.Values{"menu": {menuUUID}}, Digits: digits})
}

// RunDialResult handles a <Dial action> callback.
func (in *Interpreter) RunDialResult(c *Call, dialCallStatus string) []byte {
	return in.must(Request{Endpoint: EndpointDial, Call: c, DialCallStatus: dialCallStatus})
}

// RunCallFlowPIN handles the <Gather> callback for a PIN-protected call-flow
// feature code. A correct PIN toggles the flow and confirms; a wrong PIN
// plays the auth failure and hangs up WITHOUT toggling — call_flow.lua
// semantics.
func (in *Interpreter) RunCallFlowPIN(c *Call, flowUUID, digits string) []byte {
	return in.must(Request{Endpoint: EndpointPIN, Call: c, Query: url.Values{"call_flow_pin": {flowUUID}}, Digits: digits})
}

// RunVoicemailDigits handles the <Gather> callback for the *97 voicemail
// retrieval flow ("" digits = a Gather timeout).
func (in *Interpreter) RunVoicemailDigits(c *Call, digits string) []byte {
	return in.must(Request{Endpoint: EndpointVM, Call: c, Digits: digits})
}

// RunVMTranscript handles the voicemail <Record>'s transcribeCallback: it
// files the transcription text into the mailbox index entry the deposit's
// action callback created. The deposit call is typically already over.
func (in *Interpreter) RunVMTranscript(c *Call, recordingSid, text, status string) []byte {
	return in.must(Request{
		Endpoint: EndpointVMTrans, Call: c,
		RecordingSid: recordingSid, TranscriptionText: text, TranscriptionStatus: status,
	})
}

func (in *Interpreter) must(r Request) []byte {
	out, err := in.Handle(r)
	if err != nil {
		logf("request rejected: %v", err)
		return Render(Response(Hangup()))
	}
	return out
}

// DropSession removes per-call state (called on hangup callbacks).
func (in *Interpreter) DropSession(callSid string) { in.sessions.drop(callSid) }

// voice runs a fresh hunt for the call (initial fetch or transfer).
func (in *Interpreter) voice(sn *snapshot, sess *Session, c *Call, transferTo, context string) []byte {
	reentry := transferTo != ""
	if reentry {
		// FreeSWITCH "transfer <dest> XML <context>": destination_number and
		// context change, channel variables persist.
		cc := *c
		cc.DestinationNumber = withoutReferences(transferTo)
		cc.Context = context
		if cc.Context == "" {
			cc.Context = sess.Context
		}
		if cc.Context == "" {
			cc.Context = c.Context
		}
		c = &cc
	} else if len(sess.Plan) > 0 || sess.Pending != nil {
		// A repeated initial fetch for a live call (platform retry): start
		// over rather than mixing two hunts.
		sess.Plan, sess.Cursor, sess.Pending = nil, 0, nil
		sess.DirectoryVars = false
	}
	e := in.newExec(sn, sess, c, true)

	e.hunt()
	if len(sess.Plan) == 0 {
		e.note("no dialplan matched destination %q in context %q; hanging up", c.DestinationNumber, c.Context)
		e.hangupCause("NO_ROUTE_DESTINATION")
		return in.finish(e)
	}
	e.run()
	return in.finish(e)
}

// callback restores the parked call and runs fn (which resumes the plan).
// When nothing is parked — the session was lost to a restart, a store miss
// or the TTL sweep while the call is still up — endpoints whose resume
// would otherwise hang up on the missing state (reenterOnLost) re-enter the
// dialplan from the top instead: the closest safe answer for a live call
// whose state is gone (a voicemail deposit caught mid-loss still leaves its
// recording on the platform; only the index entry is lost). The IVR and
// call-flow-PIN callbacks are excluded: their resumes already restart from
// the callback's own parameters, which is narrower than a fresh hunt.
func (in *Interpreter) callback(sn *snapshot, sess *Session, c *Call, fn func(e *exec), reenterOnLost bool) []byte {
	if reenterOnLost && len(sess.Plan) == 0 && sess.Pending == nil {
		logf("%s: callback with no parked plan (state lost); re-entering the dialplan for %s", c.CallSid, c.DestinationNumber)
		return in.voice(sn, sess, c, "", "")
	}
	// A callback carries only the raw To/From; the hunt's context and
	// destination live on the session.
	cc := *c
	if sess.Context != "" {
		cc.Context = sess.Context
	}
	if sess.Destination != "" {
		cc.DestinationNumber = sess.Destination
	}
	e := in.newExec(sn, sess, &cc, false)
	fn(e)
	return in.finish(e)
}

func (in *Interpreter) newExec(sn *snapshot, sess *Session, c *Call, fresh bool) *exec {
	e := &exec{in: in, sn: sn, sess: sess, call: c}
	if c.CallerIDName != "" {
		sess.CallerName = c.CallerIDName
	}
	e.vars = in.buildVars(sn, c, sess, fresh)
	e.vars.uuidRecord, e.vars.hash = e.uuidRecord, e.hash
	e.vars.strepoch = func() string { return strconv.FormatInt(c.Now.Unix(), 10) }
	e.vars.strftimeTZ = func(args string) string { return apiStrftimeTZ(args, c.Now) }
	e.vars.strftime = func(format string) string { return apiStrftime(format, c.Now.In(e.serverLocation())) }
	return e
}

// finish renders the accumulated verbs into the TwiML document and persists
// or drops the session. With a Store configured, a surviving session is
// written through so another instance (or a restart) can resume the call.
func (in *Interpreter) finish(e *exec) []byte {
	if len(e.verbs) == 0 {
		e.verbs = append(e.verbs, Hangup())
	}
	if ended := callEnded(e.verbs); ended && e.linger {
		e.sess.Vars, e.sess.Ended = e.vars.Snapshot(), true
		e.sess.Plan, e.sess.Cursor, e.sess.Pending, e.sess.Menus = nil, 0, nil, nil
		in.sessions.saveShared(e.sess)
	} else if ended {
		// The call ends here (Hangup/Reject emitted): no callback can follow,
		// so drop per-call state instead of persisting it — a reused CallSid
		// must never inherit stale vars like feature_code or call_flow_uuid.
		in.sessions.drop(e.sess.CallSid)
	} else {
		e.sess.Vars = e.vars.Snapshot()
		in.sessions.saveShared(e.sess)
	}
	return Render(Response(e.verbs...))
}

// callEnded reports whether the emitted TwiML ends the call. Gather, Dial
// and Redirect stops continue the call through a callback webhook, so the
// session must survive them.
func callEnded(verbs []*Verb) bool {
	for _, v := range verbs {
		if v.Name == "Hangup" || v.Name == "Reject" {
			return true
		}
	}
	return false
}

// buildVars restores the session variable table and seeds the call's
// intrinsic variables (the names FusionPBX dialplans read). The intrinsic
// seeds always reflect the current hunt (a transfer changes
// destination_number); everything else a dialplan set persists.
func (in *Interpreter) buildVars(sn *snapshot, c *Call, sess *Session, fresh bool) *Vars {
	channel := map[string]string{}
	if c.Caller != nil && !sess.DirectoryVars {
		// FreeSWITCH copies the authenticated user's directory variables
		// onto the channel, once: what a dialplan removes stays removed.
		sess.DirectoryVars = true
		for k, val := range in.directoryEntry(c.Caller).Vars {
			channel[k] = val
		}
		channel["extension_uuid"] = c.Caller.UUID
		channel["user_name"] = c.Caller.Extension
		channel["sip_from_user"] = c.Caller.Extension
		// The device registers with VoiceML's SIP domain; dialplans compare
		// and look up the FusionPBX domain it stands for.
		channel["sip_from_host"] = c.DomainName
	}
	for k, val := range sess.Vars {
		channel[k] = val
	}
	seeds := map[string]string{
		"destination_number": c.DestinationNumber,
		"caller_id_number":   c.CallerIDNumber,
		"caller_id_name":     c.callerName(),
		"context":            c.Context,
		"domain_name":        c.DomainName,
		"domain_uuid":        c.DomainUUID,
		"call_uuid":          c.CallSid,
		"uuid":               c.CallSid,
		"sip_to_user":        c.DestinationNumber,
		"leg":                "a",
	}
	if x := c.Caller; x != nil {
		// directory.lua gives a phone's call these two. A condition's bare field
		// caller_id_number reads the caller profile instead (profileFieldValue).
		seeds["caller_id_name"] = x.Extension
		seeds["caller_id_number"] = cmp.Or(x.NumberAlias, x.Extension)
	}
	for _, k := range []string{"caller_id_name", "caller_id_number"} {
		// A dialplan or a menu's prefix may have set these: a channel variable
		// stays for the whole call. Set to nothing, the caller's own is back.
		if channel[k] != "" {
			delete(seeds, k)
		}
	}
	for k, val := range seeds {
		channel[k] = val
	}
	// Set once per call: they describe the INVITE and survive a transfer.
	fromUser, fromHost, isSIP := splitSIPURI(c.From)
	if fromUser = callerNumber(fromUser); !isSIP {
		fromUser = c.CallerIDNumber // PSTN: a user of no domain of ours
	}
	for _, d := range [][2]string{
		{"sip_from_user", fromUser},
		{"sip_from_host", fromHost},
		{"sip_to_host", c.DomainName},
		{"sip_req_user", c.DestinationNumber},
		{"sip_req_host", c.DomainName},
	} {
		if _, ok := channel[d[0]]; !ok {
			channel[d[0]] = d[1]
		}
	}
	// Dialplans set call_direction and test before that whether it is empty.
	// Only a call from outside that is already in a domain's context has it:
	// the public dialplan that sent it there exported it. A party outside that a
	// phone called has what the outbound route exported.
	if _, ok := channel["call_direction"]; !ok && c.Caller == nil && !isPublicContext(c.Context) {
		channel["call_direction"] = "inbound"
		if c.Called {
			channel["call_direction"] = "outbound"
		}
	}
	// The caller profile's username is the From user, authenticated or not.
	if _, ok := channel["username"]; !ok {
		channel["username"] = channel["sip_from_user"]
	}
	var domainSettings map[string]string
	if d := sn.domainsByUUID[c.DomainUUID]; d != nil {
		domainSettings = d.Settings
	}
	v := NewVars(channel, domainSettings, sn.global)
	v.coreGet = in.getCoreVar
	v.translations = sn.translations
	v.directory = func(user, domain string) *model.Extension {
		d := sn.domainsByName[strings.ToLower(domain)]
		if d == nil {
			return nil
		}
		x := in.directoryEntry(sn.extensions[d.UUID+"|"+user])
		if x == nil {
			return nil
		}
		// The dialplan asks for this value, and directory.lua works it out.
		out := *x
		out.Vars = maps.Clone(x.Vars)
		if out.Vars == nil {
			out.Vars = map[string]string{}
		}
		out.Vars["follow_me_enabled"] = boolText(in.activeFollowMe(sn, x) != nil)
		return &out
	}
	return v
}

// location resolves the time zone time conditions are evaluated in:
// FreeSWITCH's channel variables first (tod_tz_offset in hours, then
// timezone), then its server's zone. Only when that is not known, the domain's
// time_zone setting, the default setting and the runtime default stand in:
// FusionPBX ships the default setting as UTC, and FreeSWITCH never sees it
// until somebody saves it, which writes timezone into the dialplan.
func (e *exec) location() *time.Location {
	if off, ok := e.vars.Get("tod_tz_offset"); ok {
		if h, err := strconv.Atoi(strings.TrimSpace(off)); err == nil {
			return time.FixedZone(fmt.Sprintf("UTC%+d", h), h*3600)
		}
	}
	if tz, ok := e.vars.Get("timezone"); ok {
		if loc := loadLocation(tz); loc != nil {
			return loc
		}
	}
	if e.in.ServerLocation != nil {
		return e.in.ServerLocation
	}
	if d := e.sn.domainsByUUID[e.call.DomainUUID]; d != nil {
		if loc := settingLocation(d.Settings); loc != nil {
			return loc
		}
	}
	if loc := settingLocation(e.sn.global); loc != nil {
		return loc
	}
	if e.in.DefaultLocation != nil {
		return e.in.DefaultLocation
	}
	return time.Local
}

// settingLocation is the zone of the setting domain > time_zone, whose type is
// "text" since June 2026 and was "name" before.
func settingLocation(settings map[string]string) *time.Location {
	if loc := loadLocation(settings["domain/time_zone/text"]); loc != nil {
		return loc
	}
	return loadLocation(settings["domain/time_zone/name"])
}

// serverLocation is the FreeSWITCH server's time zone, which date-time and dst
// conditions, ${strftime} and conference room schedules follow whatever the
// call's zone is. --default-tz stands for it when it is given. Without it the call's zone is used, as the runtime always did.
func (e *exec) serverLocation() *time.Location {
	if e.in.ServerLocation != nil {
		return e.in.ServerLocation
	}
	return e.location()
}

// ---------------------------------------------------------------------------
// Config lookups
// ---------------------------------------------------------------------------

func (sn *snapshot) findIVRMenu(domainUUID, key string) *model.IVRMenu {
	for i := range sn.cfg.IVRMenus {
		m := &sn.cfg.IVRMenus[i]
		if m.DomainUUID == domainUUID && key != "" && (m.UUID == key || m.Extension == key || m.Name == key) {
			return m
		}
	}
	return nil
}

func (sn *snapshot) findRingGroup(domainUUID, key string) *model.RingGroup {
	for i := range sn.cfg.RingGroups {
		g := &sn.cfg.RingGroups[i]
		if g.DomainUUID == domainUUID && key != "" && (g.UUID == key || g.Extension == key || g.Name == key) {
			return g
		}
	}
	return nil
}

func (sn *snapshot) findQueue(domainUUID, key string) *model.Queue {
	for i := range sn.cfg.Queues {
		q := &sn.cfg.Queues[i]
		if q.DomainUUID == domainUUID && key != "" && (q.UUID == key || q.Name == key || (q.Extension != "" && q.Extension == key)) {
			return q
		}
	}
	return nil
}

func (sn *snapshot) findCallFlow(domainUUID, key string) *model.CallFlow {
	for i := range sn.cfg.CallFlows {
		f := &sn.cfg.CallFlows[i]
		if f.DomainUUID == domainUUID && key != "" && (f.UUID == key || f.Extension == key || f.FeatureCode == key || f.Name == key) {
			return f
		}
	}
	return nil
}

func (sn *snapshot) findConference(domainUUID, key string) *model.Conference {
	for i := range sn.cfg.Conferences {
		c := &sn.cfg.Conferences[i]
		if c.DomainUUID == domainUUID && key != "" && (c.UUID == key || c.Extension == key || c.Name == key) {
			return c
		}
	}
	return nil
}

// findExtension looks up a migrated, enabled extension by number (or number
// alias) on a domain — the runtime proxy for FreeSWITCH's `user_exists id
// <num> <domain>`.
func (sn *snapshot) findExtension(domainUUID, key string) *model.Extension {
	if key == "" {
		return nil
	}
	if x := sn.extensions[domainUUID+"|"+key]; x != nil {
		return x
	}
	for i := range sn.cfg.Extensions {
		x := &sn.cfg.Extensions[i]
		if x.DomainUUID == domainUUID && x.UUID == key && x.Enabled {
			return x
		}
	}
	return nil
}

// findVoicemail looks up a migrated mailbox by extension (voicemail_id) or
// uuid on a domain.
func (sn *snapshot) findVoicemail(domainUUID, key string) *model.Voicemail {
	if key == "" {
		return nil
	}
	for i := range sn.cfg.Voicemails {
		v := &sn.cfg.Voicemails[i]
		if v.DomainUUID == domainUUID && (v.Extension == key || v.UUID == key) {
			return v
		}
	}
	return nil
}

// findVoicemailGreeting looks up a mailbox's greeting by its number. Every
// mailbox numbers its greetings from 1. A document built before greetings
// carried their mailbox has the number as the UUID and no mailbox.
func (sn *snapshot) findVoicemailGreeting(box *model.Voicemail, number string) *model.VoicemailGreeting {
	for i := range sn.cfg.VoicemailGreetings {
		g := &sn.cfg.VoicemailGreetings[i]
		if g.DomainUUID != box.DomainUUID {
			continue
		}
		if g.GreetingID == number && g.Mailbox == box.Extension || g.Mailbox == "" && g.UUID == number {
			return g
		}
	}
	return nil
}
