package verify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

func TestRunSuiteHonorsCallStatusJSON(t *testing.T) {
	// Minimal IR with a domain-context bridge on 1000.
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{
			{UUID: "x1000", DomainUUID: "d1", Extension: "1000", UserContext: "pbx.example.com", Enabled: true},
			{UUID: "x1001", DomainUUID: "d1", Extension: "1001", UserContext: "pbx.example.com", Enabled: true},
		},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "pbx.example.com", Order: "1", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^1000$", Enabled: true},
				{Group: "0", Tag: "action", Type: "bridge", Data: "user/1000@pbx.example.com", Enabled: true},
			},
		}},
	}
	dir := t.TempDir()
	ib, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dir, "ir.json"), ib, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "cases"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Written via map[string]any so this test compiles before CallSpec has CallStatus
	// and fails on behavior (call_status silently dropped).
	sc := map[string]any{
		"call": map[string]any{
			"domain_uuid": "d1", "destination": "1000", "context": "pbx.example.com",
			"caller_extension": "1001", "call_status": "ringing",
		},
		"steps": []map[string]any{{
			"endpoint": "voice",
			"expect":   `<?xml version="1.0" encoding="UTF-8"?><Response><Dial timeout="55" answerOnBridge="true" action="https://runtime.invalid/domain/d1/dial?seq=1" method="POST" referUrl="https://runtime.invalid/domain/d1/refer?context=pbx.example.com" referMethod="POST"><Sip>sip:1000@pbx.example.com</Sip></Dial></Response>`,
		}},
	}
	sb, _ := json.Marshal(sc)
	if err := os.WriteFile(filepath.Join(dir, "cases", "s.json"), sb, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := RunSuite(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || !res.Results[0].Pass {
		t.Fatalf("scenario with call_status=ringing did not produce answerOnBridge document: %+v", res.Results)
	}
	if !strings.Contains(res.Results[0].Got, `answerOnBridge="true"`) {
		t.Fatalf("got %s, want timeout=55 and answerOnBridge", res.Results[0].Got)
	}
}

func TestCallSpecCallStatusMergeAndRequest(t *testing.T) {
	base := CallSpec{DomainUUID: "d1", Destination: "1000", Context: "pbx.example.com", CallStatus: "ringing"}
	merged := mergeCallSpec(base, CallSpec{Destination: "1001"})
	if merged.CallStatus != "ringing" || merged.Destination != "1001" {
		t.Errorf("mergeCallSpec inheritance lost CallStatus: %+v", merged)
	}
	merged = mergeCallSpec(base, CallSpec{CallStatus: "in-progress"})
	if merged.CallStatus != "in-progress" || merged.Destination != "1000" {
		t.Errorf("mergeCallSpec override failed: %+v", merged)
	}

	cfg := &model.Config{Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}}}
	in := runtime.New(cfg)
	req, err := request(in, cfg, merged, &Step{Endpoint: "voice"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.Call.Status != "in-progress" {
		t.Errorf("request() Call.Status = %q, want in-progress", req.Call.Status)
	}
	// Unset CallStatus leaves Status empty (existing goldens unchanged).
	req2, err := request(in, cfg, CallSpec{DomainUUID: "d1", Destination: "1000"}, &Step{Endpoint: "voice"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if req2.Call.Status != "" {
		t.Errorf("request() without call_status set Status = %q, want empty", req2.Call.Status)
	}
}
