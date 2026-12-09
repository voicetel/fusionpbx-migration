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
	Context        string `json:"context,omitempty"`          // default: public
	Destination    string `json:"destination"`                // dialed number / feature code
	CallerIDNumber string `json:"caller_id_number,omitempty"` // default: +18029886911 (platform test number)
	CallerIDName   string `json:"caller_id_name,omitempty"`
	Now            string `json:"now,omitempty"` // RFC 3339; freezes the interpreter clock (time conditions)
	// CallerExtension marks the call as placed by this migrated extension
	// from its authenticated VoiceML SIP device (feature codes like *21).
	CallerExtension string `json:"caller_extension,omitempty"`
	// TimeZone is the runtime's default zone for time conditions
	// (default UTC, so goldens do not depend on the host).
	TimeZone string `json:"time_zone,omitempty"`
}

// Step is one webhook invocation against the scenario's shared session.
type Step struct {
	// Endpoint selects the runtime route, exactly as cmd/fusion-runtime
	// dispatches it: voice (initial fetch, or ?transfer_to= re-entry), ivr,
	// dial (a <Dial action> callback), pin (call-flow PIN), confpin
	// (conference-center PIN) or pinnumber (pin_number.lua).
	Endpoint string `json:"endpoint"`
	// Query carries the route's query parameters as the runtime put them on
	// its callback URL (transfer_to, context, menu, seq, call_flow_pin,
	// center).
	Query map[string]string `json:"query,omitempty"`
	// Digits is the posted Digits form value (Gather callbacks).
	Digits string `json:"digits,omitempty"`
	// DialCallStatus is the posted DialCallStatus (dial callbacks).
	DialCallStatus string `json:"dial_call_status,omitempty"`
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
	in.DefaultLocation = time.UTC
	if sc.Call.TimeZone != "" {
		loc, err := time.LoadLocation(sc.Call.TimeZone)
		if err != nil {
			return []StepResult{{Scenario: name, Err: fmt.Sprintf("call.time_zone: %v", err)}}, false
		}
		in.DefaultLocation = loc
	}

	call := runtime.Call{
		CallSid:           sc.Call.CallSid,
		DomainUUID:        sc.Call.DomainUUID,
		Context:           sc.Call.Context,
		DestinationNumber: sc.Call.Destination,
		CallerIDNumber:    sc.Call.CallerIDNumber,
		CallerIDName:      sc.Call.CallerIDName,
		To:                sc.Call.Destination,
	}
	if call.CallSid == "" {
		call.CallSid = "verify-" + name
	}
	if call.Context == "" {
		call.Context = "public"
	}
	if call.CallerIDNumber == "" {
		call.CallerIDNumber = "+18029886911" // platform dedicated test number
	}
	if d := findDomain(cfg, sc.Call.DomainUUID); d != nil {
		call.DomainName = d.Name
	}
	if sc.Call.CallerExtension != "" {
		for i := range cfg.Extensions {
			x := &cfg.Extensions[i]
			if x.DomainUUID == sc.Call.DomainUUID && x.Extension == sc.Call.CallerExtension {
				call.Caller = x
			}
		}
		if call.Caller == nil {
			return []StepResult{{Scenario: name, Err: fmt.Sprintf("call.caller_extension %q not in the IR", sc.Call.CallerExtension)}}, false
		}
		call.CallerIDNumber = sc.Call.CallerExtension
		if call.Context == "public" && sc.Call.Context == "" {
			call.Context = call.DomainName
		}
	}
	if sc.Call.Now != "" {
		t, err := time.Parse(time.RFC3339, sc.Call.Now)
		if err != nil {
			return []StepResult{{Scenario: name, Err: fmt.Sprintf("call.now: %v", err)}}, false
		}
		in.Now = func() time.Time { return t }
	}

	results := make([]StepResult, 0, len(sc.Steps))
	changed := false
	for i := range sc.Steps {
		st := &sc.Steps[i]
		r := StepResult{Scenario: name, Step: i + 1, Endpoint: st.Endpoint}
		q := url.Values{}
		for k, v := range st.Query {
			q.Set(k, v)
		}
		c := call // each webhook builds a fresh Call, like the HTTP layer
		switch st.Endpoint {
		case runtime.EndpointVoice, runtime.EndpointIVR, runtime.EndpointDial, runtime.EndpointPIN,
			runtime.EndpointConfPIN, runtime.EndpointPINNumber, runtime.EndpointVM:
		default:
			r.Err = fmt.Sprintf("unknown endpoint %q (want voice, ivr, dial, pin, confpin, pinnumber or vm)", st.Endpoint)
			results = append(results, r)
			continue
		}
		got, err := in.Handle(runtime.Request{
			Endpoint: st.Endpoint, Call: &c, Query: q,
			Digits: st.Digits, DialCallStatus: st.DialCallStatus,
		})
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

func findDomain(cfg *model.Config, uuid string) *model.Domain {
	for i := range cfg.Domains {
		if cfg.Domains[i].UUID == uuid {
			return &cfg.Domains[i]
		}
	}
	return nil
}
