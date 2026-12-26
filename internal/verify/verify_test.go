package verify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// referenceSuite is the shipped scenario suite, replayed in-process so a
// runtime change that alters any golden TwiML fails the build.
const referenceSuite = "../../scenarios/reference"

func TestRunSuite_Reference(t *testing.T) {
	res, err := RunSuite(referenceSuite, false)
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}
	// The shipped suite is the source of truth: derive the expected shape
	// from the case files rather than hard-coding counts that drift as
	// scenarios are added or extended.
	files, err := filepath.Glob(filepath.Join(referenceSuite, "cases", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob cases: %v (%d files)", err, len(files))
	}
	wantSteps := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		var sc Scenario
		if err := json.Unmarshal(raw, &sc); err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		wantSteps += len(sc.Steps)
	}
	if res.Scenarios != len(files) {
		t.Errorf("scenarios = %d, want %d", res.Scenarios, len(files))
	}
	if res.Failed != 0 {
		for _, r := range res.Results {
			if !r.Pass {
				t.Errorf("%s step %d failed: err=%q\nwant %s\ngot  %s", r.Scenario, r.Step, r.Err, r.Want, r.Got)
			}
		}
		t.Fatalf("%d step(s) failed", res.Failed)
	}
	if res.Passed != wantSteps {
		t.Errorf("passed = %d, want %d", res.Passed, wantSteps)
	}
	if res.Updated != 0 {
		t.Errorf("updated = %d outside update mode, want 0", res.Updated)
	}
}

// copySuite mirrors the reference suite into a temp dir so update mode can be
// exercised without touching the shipped goldens.
func copySuite(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	data, err := os.ReadFile(filepath.Join(referenceSuite, "ir.json"))
	if err != nil {
		t.Fatalf("read ir.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "ir.json"), data, 0o600); err != nil {
		t.Fatalf("write ir.json: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dst, "cases"), 0o755); err != nil {
		t.Fatalf("mkdir cases: %v", err)
	}
	files, err := filepath.Glob(filepath.Join(referenceSuite, "cases", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob cases: %v (%d files)", err, len(files))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if err := os.WriteFile(filepath.Join(dst, "cases", filepath.Base(f)), b, 0o600); err != nil {
			t.Fatalf("write %s: %v", filepath.Base(f), err)
		}
	}
	return dst
}

func TestRunSuite_UpdateRewritesExpects(t *testing.T) {
	dir := copySuite(t)
	casePath := filepath.Join(dir, "cases", "conference.json")

	// Blank the expect, then let update mode restore it from observed output.
	var sc Scenario
	raw, err := os.ReadFile(casePath)
	if err != nil {
		t.Fatalf("read case: %v", err)
	}
	if err := json.Unmarshal(raw, &sc); err != nil {
		t.Fatalf("unmarshal case: %v", err)
	}
	want := sc.Steps[0].Expect
	sc.Steps[0].Expect = ""
	blanked, err := json.Marshal(sc)
	if err != nil {
		t.Fatalf("marshal case: %v", err)
	}
	if err := os.WriteFile(casePath, blanked, 0o600); err != nil {
		t.Fatalf("write blanked case: %v", err)
	}

	// A plain run fails on the blanked expect.
	res, err := RunSuite(dir, false)
	if err != nil {
		t.Fatalf("RunSuite (plain): %v", err)
	}
	if res.Failed == 0 {
		t.Fatal("blanked expect should fail without update mode")
	}

	// Update mode rewrites it and reports the change.
	res, err = RunSuite(dir, true)
	if err != nil {
		t.Fatalf("RunSuite (update): %v", err)
	}
	if res.Failed != 0 {
		t.Fatalf("update mode should pass every step, %d failed", res.Failed)
	}
	if res.Updated != 1 {
		t.Errorf("updated = %d, want 1", res.Updated)
	}

	// The rewritten file carries the original golden again, and a plain
	// replay of the updated suite passes.
	updated, err := os.ReadFile(casePath)
	if err != nil {
		t.Fatalf("read updated case: %v", err)
	}
	var sc2 Scenario
	if err := json.Unmarshal(updated, &sc2); err != nil {
		t.Fatalf("unmarshal updated case: %v", err)
	}
	if sc2.Steps[0].Expect != want {
		t.Errorf("update rewrote expect to %q, want the original golden %q", sc2.Steps[0].Expect, want)
	}
	if res, err := RunSuite(dir, false); err != nil || res.Failed != 0 {
		t.Fatalf("updated suite should replay clean: err=%v res=%+v", err, res)
	}
}

func TestRunSuite_Errors(t *testing.T) {
	if _, err := RunSuite(filepath.Join(t.TempDir(), "missing"), false); err == nil {
		t.Error("missing suite dir should error")
	}

	// IR present but no case files.
	dir := t.TempDir()
	ir, err := os.ReadFile(filepath.Join(referenceSuite, "ir.json"))
	if err != nil {
		t.Fatalf("read ir.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ir.json"), ir, 0o600); err != nil {
		t.Fatalf("write ir.json: %v", err)
	}
	if _, err := RunSuite(dir, false); err == nil || !strings.Contains(err.Error(), "no case files") {
		t.Errorf("empty cases dir should error with 'no case files', got %v", err)
	}
}

// writeCase drops one case file into a suite dir built from the reference IR.
func writeCase(t *testing.T, dir, body string) {
	t.Helper()
	path := filepath.Join(dir, "cases", "bad.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write case: %v", err)
	}
}

func TestRunSuite_BadScenarios(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr string // substring of the scenario-level or step-level Err
	}{
		{
			name:    "missing domain_uuid",
			body:    `{"call":{"destination":"1000"},"steps":[{"endpoint":"voice","expect":""}]}`,
			wantErr: "domain_uuid is required",
		},
		{
			name:    "missing destination",
			body:    `{"call":{"domain_uuid":"d1"},"steps":[{"endpoint":"voice","expect":""}]}`,
			wantErr: "destination is required",
		},
		{
			name:    "no steps",
			body:    `{"call":{"domain_uuid":"d1","destination":"1000"},"steps":[]}`,
			wantErr: "no steps",
		},
		{
			name:    "bad now",
			body:    `{"call":{"domain_uuid":"d1","destination":"1000","now":"not-a-time"},"steps":[{"endpoint":"voice","expect":""}]}`,
			wantErr: "call.now",
		},
		{
			name:    "unknown endpoint",
			body:    `{"call":{"domain_uuid":"d1","destination":"1000"},"steps":[{"endpoint":"fax","expect":""}]}`,
			wantErr: `unknown endpoint "fax"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ir, err := os.ReadFile(filepath.Join(referenceSuite, "ir.json"))
			if err != nil {
				t.Fatalf("read ir.json: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "ir.json"), ir, 0o600); err != nil {
				t.Fatalf("write ir.json: %v", err)
			}
			if err := os.Mkdir(filepath.Join(dir, "cases"), 0o755); err != nil {
				t.Fatalf("mkdir cases: %v", err)
			}
			writeCase(t, dir, tc.body)

			res, err := RunSuite(dir, false)
			if err != nil {
				t.Fatalf("RunSuite: %v", err)
			}
			if res.Failed == 0 {
				t.Fatal("bad scenario should fail")
			}
			found := false
			for _, r := range res.Results {
				if strings.Contains(r.Err, tc.wantErr) {
					found = true
				}
			}
			if !found {
				t.Errorf("no result carries %q; results: %+v", tc.wantErr, res.Results)
			}
		})
	}
}

// callConfig speaks what the interpreter knows about the call.
func callConfig(mapped bool) *model.Config {
	d := func(tag, typ, data string) model.DialplanDetail {
		return model.DialplanDetail{Group: "0", Tag: tag, Type: typ, Data: data, Enabled: true}
	}
	say := d("action", "playback", "say:${caller_id_number} ${destination_number} ${sip_from_user}@${sip_from_host} ${context}")
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "x1", DomainUUID: "d1", Extension: "1000", Enabled: true, UserContext: "sales"}},
		Dialplans: []model.Dialplan{
			{UUID: "a", DomainUUID: "d1", Context: "public", Order: "1", Enabled: true, Details: []model.DialplanDetail{
				d("condition", "caller_id_number", "^12165280000$"), d("condition", "destination_number", "^12085551234$"), say,
			}},
			{UUID: "b", DomainUUID: "d1", Context: "sales", Order: "1", Enabled: true, Details: []model.DialplanDetail{
				d("condition", "destination_number", "^1001$"), say,
			}},
			{UUID: "c", DomainUUID: "d1", Context: "public", Order: "2", Enabled: true, Details: []model.DialplanDetail{
				d("condition", "destination_number", "^500$"), d("condition", "hour", "7"), d("action", "playback", "say:open"),
			}},
		},
	}
	if mapped {
		cfg.Provisioned.SIPDomains = map[string]string{"pbx.example.com": "pbx-example-com.vml.voice.tel"}
	}
	return cfg
}

func replay(t *testing.T, cfg *model.Config, sc Scenario) []string {
	t.Helper()
	res, _ := runScenario(cfg, "t", &sc, true)
	var got []string
	for _, r := range res {
		if r.Err != "" {
			t.Fatalf("step %d: %s", r.Step, r.Err)
		}
		got = append(got, r.Got)
	}
	return got
}

// The replayed call is the call the HTTP server would build from the webhook.
func TestReplayedCallIsTheWebhookCall(t *testing.T) {
	voice := []Step{{Endpoint: "voice"}}
	for _, tc := range []struct {
		name   string
		mapped bool
		call   CallSpec
		want   string
	}{
		{"telephone", true, CallSpec{Destination: "+12085551234", CallerIDNumber: "+12165280000"}, "12165280000 12085551234 "},
		{"device", true, CallSpec{Destination: "1001", CallerExtension: "1000"}, "1000 1001 1000@pbx.example.com sales"},
		{"device before map", false, CallSpec{Destination: "1001", CallerExtension: "1000"}, "1000 1001 1000@pbx.example.com sales"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.call.DomainUUID = "d1"
			got := replay(t, callConfig(tc.mapped), Scenario{Call: tc.call, Steps: voice})[0]
			if !strings.Contains(got, "<Say>"+tc.want) {
				t.Errorf("got %s, want it to say %q", got, tc.want)
			}
		})
	}
}

func TestStepTimeZone(t *testing.T) {
	call := CallSpec{DomainUUID: "d1", Destination: "500", Now: "2026-12-08T12:30:00Z"}
	got := replay(t, callConfig(true), Scenario{Call: call, Steps: []Step{
		{Endpoint: "voice"},
		{Endpoint: "voice", Call: &CallSpec{TimeZone: "America/New_York"}},
		{Endpoint: "voice", Call: &CallSpec{}},
	}})
	for i, open := range []bool{false, true, false} {
		if strings.Contains(got[i], "open") != open {
			t.Errorf("step %d: open = %v, want %v: %s", i+1, !open, open, got[i])
		}
	}
}

// A step that names the scenario's call goes on with it; one that names none
// is a new call.
func TestStepCallSid(t *testing.T) {
	in := func(sid string) string {
		cfg := callConfig(true)
		cfg.Dialplans = []model.Dialplan{{UUID: "a", DomainUUID: "d1", Context: "public", Order: "1", Enabled: true, Details: []model.DialplanDetail{
			{Group: "0", Tag: "condition", Type: "destination_number", Data: "^500$", Enabled: true},
			{Group: "0", Tag: "action", Type: "set", Data: "continue_on_fail=true", Enabled: true},
			{Group: "0", Tag: "action", Type: "bridge", Data: "user/1000@pbx.example.com", Enabled: true},
			{Group: "0", Tag: "action", Type: "playback", Data: "say:resumed", Enabled: true},
		}}}
		return replay(t, cfg, Scenario{Call: CallSpec{CallSid: "CA1", DomainUUID: "d1", Destination: "500"}, Steps: []Step{
			{Endpoint: "voice"},
			{Endpoint: "dial", Query: map[string]string{"seq": "1"}, DialCallStatus: "busy", Call: &CallSpec{CallSid: sid, CallerIDName: "x"}},
		}})[1]
	}
	if got := in("CA1"); !strings.Contains(got, "resumed") {
		t.Errorf("the scenario's own call should go on: %s", got)
	}
	if got := in(""); strings.Contains(got, "resumed") {
		t.Errorf("a step without a call_sid is a new call: %s", got)
	}
}
