package model

import "testing"

func TestCallFlowEnabled(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com"}},
		"v_call_flows": {
			{"call_flow_uuid": "c1", "domain_uuid": "d1"}, // FusionPBX of 2020
			{"call_flow_uuid": "c2", "domain_uuid": "d1", "call_flow_enabled": "true"},
			{"call_flow_uuid": "c3", "domain_uuid": "d1", "call_flow_enabled": "false"},
		},
	}))
	if err != nil || len(cfg.CallFlows) != 3 {
		t.Fatalf("%v, %+v", err, cfg)
	}
	for i, want := range []bool{true, true, false} {
		if f := cfg.CallFlows[i]; f.Enabled != want {
			t.Errorf("%s: enabled %v, want %v", f.UUID, f.Enabled, want)
		}
	}
}
