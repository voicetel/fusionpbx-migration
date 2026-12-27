package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// The 911 route that FusionPBX's outbound route form writes.
func emergencyConfig(t *testing.T, bridge string, vars map[string]string) *model.Config {
	t.Helper()
	cfg := settingsConfig(t)
	cfg.Extensions[0].Vars = vars
	cfg.Gateways = []model.Gateway{{UUID: "g1", DomainUUID: "d1", Name: "acme", Enabled: true}}
	cfg.Dialplans = []model.Dialplan{dp("911", "pbx.example.com", "100",
		detail("0", "condition", "destination_number", "(^911$|^933$)", ""),
		detail("0", "action", "set", "effective_caller_id_number=${emergency_caller_id_number}", ""),
		detail("0", "action", "bridge", bridge, ""))}
	return cfg
}

func TestEmergencyCalls(t *testing.T) {
	const emergency, outbound = "+18029886911", "+12165285911"
	both := map[string]string{"emergency_caller_id_number": "8029886911", "outbound_caller_id_number": outbound}
	line := map[string]string{"outbound_caller_id_number": "2165285911"}
	for name, tt := range map[string]struct {
		dialed, bridge string
		vars           map[string]string
		number, cid    string
	}{
		"emergency caller ID":        {"911", "sofia/gateway/g1/$1", both, "911", emergency},
		"outbound caller ID instead": {"911", "sofia/gateway/g1/$1", line, "911", outbound},
		"none":                       {"911", "sofia/gateway/g1/$1", nil, "911", ""},
		"not a number":               {"911", "sofia/gateway/g1/$1", map[string]string{"emergency_caller_id_number": "1000"}, "911", ""},
		"route with a prefix":        {"911", "sofia/gateway/g1/1$1", both, "911", emergency},
		"address check":              {"933", "sofia/gateway/g1/$1", line, "922", outbound},
		"address check, prefix":      {"933", "sofia/gateway/g1/1$1", both, "922", emergency},
	} {
		cfg := emergencyConfig(t, tt.bridge, tt.vars)
		got := body(rinterp(cfg).RunVoice(deviceCall(cfg, tt.dialed), ""))
		if !strings.Contains(got, "<Number>"+tt.number+"</Number>") {
			t.Errorf("%s: %s", name, got)
		}
		if tt.cid == "" && strings.Contains(got, `callerId="+`) || tt.cid != "" && !strings.Contains(got, `callerId="`+tt.cid+`"`) {
			t.Errorf("%s: caller ID, want %q: %s", name, tt.cid, got)
		}
	}
}

// The customer's own carrier gets what the route says, and a caller ID.
func TestEmergencyCallOverATrunk(t *testing.T) {
	for _, tt := range []struct{ dialed, bridge, number string }{
		{"911", "sofia/gateway/g1/$1", "911"},
		{"911", "sofia/gateway/g1/1$1", "1911"},
		{"933", "sofia/gateway/g1/$1", "933"},
		{"933", "sofia/gateway/g1/1$1", "1933"},
	} {
		cfg := emergencyConfig(t, tt.bridge, map[string]string{"outbound_caller_id_number": "+12165285911"})
		cfg.Provisioned.ByocTrunks = map[string]string{"g1": "BY1"}
		got := body(rinterp(cfg).RunVoice(deviceCall(cfg, tt.dialed), ""))
		if !strings.Contains(got, `<Number byoc="BY1">`+tt.number+`</Number>`) || !strings.Contains(got, `callerId="+12165285911"`) {
			t.Errorf("%s over %s: %s", tt.dialed, tt.bridge, got)
		}
	}
}

// A route that leaves another outside call without a caller ID.
func TestOtherCallsPresentTheOutboundNumber(t *testing.T) {
	cfg := emergencyConfig(t, "sofia/gateway/g1/18029886911", map[string]string{"outbound_caller_id_number": "+12165285911"})
	if got := body(rinterp(cfg).RunVoice(deviceCall(cfg, "911"), "")); !strings.Contains(got, `callerId="+12165285911"`) {
		t.Error(got)
	}
}

// Switch variables often hold a reference to another one.
func TestCallerIDFromReferences(t *testing.T) {
	for _, ref := range []string{"$${main_number}", "${main_number}"} {
		cfg := emergencyConfig(t, "sofia/gateway/g1/$1", nil)
		cfg.Variables = map[string]string{"default_emergency_caller_id_number": "${unset}",
			"default_outbound_caller_id_number": ref, "main_number": "$${area}9886911", "area": "802"}
		if got := body(rinterp(cfg).RunVoice(deviceCall(cfg, "911"), "")); !strings.Contains(got, `callerId="+18029886911"`) {
			t.Errorf("%s: %s", ref, got)
		}
		x := &cfg.Extensions[0]
		if e, o := EmergencyCallerID(cfg, x), OutboundCallerID(cfg, x); e != "+18029886911" || o != e {
			t.Errorf("%s: emergency %q, outbound %q", ref, e, o)
		}
	}
}
