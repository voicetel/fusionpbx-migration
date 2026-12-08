package verify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
