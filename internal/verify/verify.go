// Package verify replays JSON call scenarios against the fusion-runtime
// interpreter and compares the emitted TwiML byte-for-byte.
//
// A suite is a directory:
//
//	<suite>/ir.json        the migration IR the runtime evaluates
//	<suite>/cases/*.json    one scenario per file, replayed in sorted order
//
// Each scenario pins one call (destination, caller ID, optional frozen clock)
// and an ordered list of webhook steps; the session carries across the steps
// of one scenario but every scenario gets a fresh Interpreter, so call-flow
// and follow-me toggles never leak between scenarios.
//
// This is the replay half of the Phase-6 verification harness (PLAN.md): the
// live A/B half — placing the same calls against the source FusionPBX and a
// migrated VoiceML tenant — needs operator site access and is covered by the
// cutover runbook.
package verify

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

// DefaultBaseURL is the runtime base URL scenarios see unless overridden.
// The .invalid TLD (RFC 2606) guarantees a misconfigured client can never
// reach a real host with replayed webhook traffic.
const DefaultBaseURL = "https://runtime.invalid"

// CallSpec describes the inbound call a scenario replays.
type CallSpec struct {
	CallSid        string `json:"call_sid,omitempty"`         // default: verify-<scenario>
	DomainUUID     string `json:"domain_uuid"`                // required; must exist in the IR
	Context        string `json:"context,omitempty"`          // default: public, or the caller_extension's context
	Destination    string `json:"destination"`                // the webhook's To: dialed number / feature code
	CallerIDNumber string `json:"caller_id_number,omitempty"` // the webhook's From; default: +18029886911 (platform test number)
	CallerIDName   string `json:"caller_id_name,omitempty"`
	Now            string `json:"now,omitempty"` // RFC 3339; freezes the interpreter clock (time conditions)
	// CallerExtension marks the call as placed by this migrated extension
	// from its authenticated VoiceML SIP device (feature codes like *21).
	CallerExtension string `json:"caller_extension,omitempty"`
	// TimeZone is the old server's zone, as fusion-runtime --default-tz.
	// Without it the time zone setting counts, then UTC, so goldens do not
	// depend on the host.
	TimeZone string `json:"time_zone,omitempty"`
	// CallStatus is the webhook's CallStatus form value (e.g. "ringing" on the
	// initial VoiceUrl request, "in-progress" on action callbacks). Left unset
	// when omitted, so existing scenarios keep their goldens.
	CallStatus string `json:"call_status,omitempty"`
	// Direction is the webhook's Direction form value. "outbound-dial" is a
	// leg that a <Dial> called: destination is then the party on it, and
	// caller_extension is not inherited from the scenario call.
	Direction string `json:"direction,omitempty"`
}

// Step is one webhook invocation against the scenario's shared session.
type Step struct {
	// Endpoint selects the runtime route, exactly as cmd/fusion-runtime
	// dispatches it: voice (initial fetch, or ?transfer_to= re-entry), ivr,
	// dial (a <Dial action> callback), pin (call-flow PIN), confpin
	// (conference-center PIN), pinnumber (pin_number.lua), read (the read
	// application's digits callback), vm (*97 retrieval), vmtrans (voicemail
	// <Record> transcribeCallback), refer (a phone transfers the other
	// party), confirm (the called party is asked before being connected) or
	// hangup.
	Endpoint string `json:"endpoint"`
	// Query carries the route's query parameters as the runtime put them on
	// its callback URL (transfer_to, context, menu, seq, call_flow_pin,
	// center).
	Query map[string]string `json:"query,omitempty"`
	// Digits is the posted Digits form value (Gather callbacks).
	Digits string `json:"digits,omitempty"`
	// FinishedOnKey is the posted FinishedOnKey form value (Gather DTMF callbacks).
	FinishedOnKey string `json:"finished_on_key,omitempty"`
	// DialCallStatus is the posted DialCallStatus (dial callbacks).
	DialCallStatus string `json:"dial_call_status,omitempty"`
	// DialBridged is the posted DialBridged.
	DialBridged string `json:"dial_bridged,omitempty"`
	// DialCallDuration is the posted DialCallDuration.
	DialCallDuration string `json:"dial_call_duration,omitempty"`
	// DialSipResponseCode is the posted DialSipResponseCode.
	DialSipResponseCode string `json:"dial_sip_response_code,omitempty"`
	// ParentCallSid is the caller's call, posted for the called party's leg
	// (confirm).
	ParentCallSid string `json:"parent_call_sid,omitempty"`
	// RecordingSid/URL/Duration are the <Record> action callback's form
	// values; TranscriptionText/Status the transcribeCallback's.
	RecordingSid        string `json:"recording_sid,omitempty"`
	RecordingURL        string `json:"recording_url,omitempty"`
	RecordingDuration   string `json:"recording_duration,omitempty"`
	TranscriptionText   string `json:"transcription_text,omitempty"`
	TranscriptionStatus string `json:"transcription_status,omitempty"`
	// ReferTransferTarget is the Refer-To of a transfer (refer).
	ReferTransferTarget string `json:"refer_transfer_target,omitempty"`
	// Call overrides the scenario call for this step, replaying a second
	// call on the same interpreter — a caller leaving a voicemail, then the
	// mailbox owner dialling *97. Empty fields inherit the scenario call;
	// call_sid defaults to verify-<scenario>-<step> so the second call does
	// not resume the first call's session. Name the scenario call's call_sid
	// to go on with that call.
	Call *CallSpec `json:"call,omitempty"`
	// Expect is the exact TwiML document the step must return, including
	// the XML header. --update rewrites it from the observed output.
	Expect string `json:"expect"`
}

// Scenario is one case file: a call plus its ordered webhook steps.
type Scenario struct {
	Description string   `json:"description,omitempty"`
	Call        CallSpec `json:"call"`
	Steps       []Step   `json:"steps"`
}

// StepResult is the outcome of one step.
type StepResult struct {
	Scenario string `json:"scenario"` // case file name without .json
	Step     int    `json:"step"`     // 1-based
	Endpoint string `json:"endpoint,omitempty"`
	Pass     bool   `json:"pass"`
	Want     string `json:"want,omitempty"`
	Got      string `json:"got,omitempty"`
	Err      string `json:"err,omitempty"` // scenario-level or step-level error
}

// SuiteResult summarizes a full RunSuite call.
type SuiteResult struct {
	Dir       string       `json:"dir"`
	Scenarios int          `json:"scenarios"`
	Passed    int          `json:"passed"`
	Failed    int          `json:"failed"`
	Updated   int          `json:"updated"` // steps whose expect was rewritten (update mode)
	Results   []StepResult `json:"results"`
}

// RunSuite loads <dir>/ir.json and replays every <dir>/cases/*.json scenario
// in sorted file-name order. In update mode each scenario file is rewritten
// with the observed TwiML so goldens can be refreshed deliberately (review
// the diff before committing).
func RunSuite(dir string, update bool) (*SuiteResult, error) {
	cfg, err := model.Load(filepath.Join(dir, "ir.json"))
	if err != nil {
		return nil, fmt.Errorf("verify: load IR: %w", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "cases", "*.json"))
	if err != nil {
		return nil, fmt.Errorf("verify: list cases: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("verify: no case files in %s", filepath.Join(dir, "cases"))
	}
	sort.Strings(files)

	out := &SuiteResult{Dir: dir}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		sc, err := loadScenario(f)
		if err != nil {
			out.Results = append(out.Results, StepResult{Scenario: name, Err: err.Error()})
			out.Failed++
			out.Scenarios++
			continue
		}
		res, changed := runScenario(cfg, name, sc, update)
		out.Results = append(out.Results, res...)
		out.Scenarios++
		for _, r := range res {
			if r.Pass {
				out.Passed++
			} else {
				out.Failed++
			}
		}
		if update && changed {
			if err := saveScenario(f, sc); err != nil {
				return nil, err
			}
			out.Updated++
		}
	}
	return out, nil
}

func loadScenario(path string) (*Scenario, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-supplied suite path
	if err != nil {
		return nil, err
	}
	var sc Scenario
	if err := json.Unmarshal(b, &sc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	if sc.Call.DomainUUID == "" {
		return nil, fmt.Errorf("%s: call.domain_uuid is required", filepath.Base(path))
	}
	if sc.Call.Destination == "" {
		return nil, fmt.Errorf("%s: call.destination is required", filepath.Base(path))
	}
	if len(sc.Steps) == 0 {
		return nil, fmt.Errorf("%s: scenario has no steps", filepath.Base(path))
	}
	return &sc, nil
}

func saveScenario(path string, sc *Scenario) error {
	buf, err := json.MarshalIndent(sc, "", "  ")
	if err != nil {
		return fmt.Errorf("verify: marshal %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(buf, '\n'), 0o600); err != nil {
		return fmt.Errorf("verify: write %s: %w", path, err)
	}
	return nil
}

// runScenario replays one scenario on a fresh interpreter. It returns the
// per-step results and whether any expect value changed (update mode).
func runScenario(cfg *model.Config, name string, sc *Scenario, update bool) ([]StepResult, bool) {
	in := runtime.New(cfg)
	in.BaseURL = DefaultBaseURL
	base := sc.Call
	if base.CallSid == "" {
		base.CallSid = "verify-" + name
	}

	results := make([]StepResult, 0, len(sc.Steps))
	changed := false
	for i := range sc.Steps {
		st := &sc.Steps[i]
		r := StepResult{Scenario: name, Step: i + 1, Endpoint: st.Endpoint}
		spec := base
		if st.Call != nil {
			spec = mergeCallSpec(base, *st.Call)
			if st.Call.CallSid == "" {
				spec.CallSid = fmt.Sprintf("verify-%s-%d", name, i+1)
			}
		}
		q := url.Values{}
		for k, v := range st.Query {
			q.Set(k, v)
		}
		switch st.Endpoint {
		case runtime.EndpointVoice, runtime.EndpointIVR, runtime.EndpointDial, runtime.EndpointPIN,
			runtime.EndpointConfPIN, runtime.EndpointPINNumber, runtime.EndpointRead, runtime.EndpointVM,
			runtime.EndpointVMTrans, runtime.EndpointRefer, runtime.EndpointConfirm, runtime.EndpointHangup:
		default:
			r.Err = fmt.Sprintf("unknown endpoint %q (want voice, ivr, dial, pin, confpin, pinnumber, read, vm, vmtrans, refer, confirm or hangup)", st.Endpoint)
			results = append(results, r)
			continue
		}
		req, err := request(in, cfg, spec, st, q)
		if err != nil {
			r.Err = err.Error()
			results = append(results, r)
			continue
		}
		got, err := in.Handle(req)
		if err != nil {
			r.Err = err.Error()
			results = append(results, r)
			continue
		}
		r.Got = string(got)
		r.Want = st.Expect
		switch {
		case r.Got == r.Want:
			r.Pass = true
		case update:
			st.Expect = r.Got
			r.Want = r.Got
			r.Pass = true
			changed = true
		}
		results = append(results, r)
	}
	return results, changed
}

// mergeCallSpec layers a step's call override over the scenario call: every
// field the override sets wins, the rest inherit.
func mergeCallSpec(base, ov CallSpec) CallSpec {
	out := base
	if ov.Direction != "" {
		out.Direction, out.CallerExtension = ov.Direction, ""
	}
	if ov.CallSid != "" {
		out.CallSid = ov.CallSid
	}
	if ov.DomainUUID != "" {
		out.DomainUUID = ov.DomainUUID
	}
	if ov.Context != "" {
		out.Context = ov.Context
	}
	if ov.Destination != "" {
		out.Destination = ov.Destination
	}
	if ov.CallerIDNumber != "" {
		out.CallerIDNumber = ov.CallerIDNumber
	}
	if ov.CallerIDName != "" {
		out.CallerIDName = ov.CallerIDName
	}
	if ov.Now != "" {
		out.Now = ov.Now
	}
	if ov.CallerExtension != "" {
		out.CallerExtension = ov.CallerExtension
	}
	if ov.TimeZone != "" {
		out.TimeZone = ov.TimeZone
	}
	if ov.CallStatus != "" {
		out.CallStatus = ov.CallStatus
	}
	return out
}

// request builds the form VoiceML would post for the step and reads it the
// way the HTTP server does (runtime.Webhook).
func request(in *runtime.Interpreter, cfg *model.Config, spec CallSpec, st *Step, q url.Values) (runtime.Request, error) {
	var none runtime.Request
	in.DefaultLocation, in.ServerLocation = time.UTC, nil
	if spec.TimeZone != "" {
		loc, err := time.LoadLocation(spec.TimeZone)
		if err != nil {
			return none, fmt.Errorf("call.time_zone: %w", err)
		}
		in.ServerLocation = loc
	}

	from, to := spec.CallerIDNumber, spec.Destination
	if from == "" {
		from = "+18029886911" // platform dedicated test number
	}
	var caller *model.Extension
	if spec.CallerExtension != "" {
		if caller = findExtension(cfg, spec.DomainUUID, spec.CallerExtension); caller == nil {
			return none, fmt.Errorf("call.caller_extension %q not in the IR", spec.CallerExtension)
		}
		host := sipDomain(cfg, in.DomainName(spec.DomainUUID))
		from = "sip:" + spec.CallerExtension + "@" + host
		to = "sip:" + spec.Destination + "@" + host
	}
	form := url.Values{}
	for k, v := range map[string]string{
		"CallSid": spec.CallSid, "From": from, "To": to, "CallerName": spec.CallerIDName,
		"Digits": st.Digits, "FinishedOnKey": st.FinishedOnKey, "DialCallStatus": st.DialCallStatus,
		"DialBridged": st.DialBridged, "DialSipResponseCode": st.DialSipResponseCode,
		"ParentCallSid": st.ParentCallSid,
		"RecordingSid":  st.RecordingSid, "RecordingUrl": st.RecordingURL, "RecordingDuration": st.RecordingDuration,
		"TranscriptionText": st.TranscriptionText, "TranscriptionStatus": st.TranscriptionStatus,
		"ReferTransferTarget": st.ReferTransferTarget, "CallStatus": spec.CallStatus,
		"Direction": spec.Direction, "DialCallDuration": st.DialCallDuration,
	} {
		if v != "" {
			form.Set(k, v)
		}
	}
	req := in.Webhook(spec.DomainUUID, st.Endpoint, q, form)
	if caller != nil && req.Call.Caller == nil {
		// An IR that map has not enriched names no VoiceML SIP domain to
		// recognize the device by.
		req.Call.PlacedBy(caller, spec.Destination)
	}
	if spec.Context != "" {
		req.Call.Context = spec.Context
	}
	if spec.Now != "" {
		t, err := time.Parse(time.RFC3339, spec.Now)
		if err != nil {
			return none, fmt.Errorf("call.now: %w", err)
		}
		req.Call.Now = t
	}
	return req, nil
}

// sipDomain is the VoiceML SIP domain of a FusionPBX domain, or the domain
// name itself before the map phase created one.
func sipDomain(cfg *model.Config, name string) string {
	for fusion, sip := range cfg.Provisioned.SIPDomains {
		if strings.EqualFold(fusion, name) {
			return sip
		}
	}
	return name
}

func findExtension(cfg *model.Config, domainUUID, number string) *model.Extension {
	for i := range cfg.Extensions {
		if x := &cfg.Extensions[i]; x.DomainUUID == domainUUID && x.Extension == number {
			return x
		}
	}
	return nil
}
