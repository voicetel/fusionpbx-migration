package report

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestEmergencyCallsAreReported(t *testing.T) {
	route := model.Dialplan{Name: "911", Enabled: true, Details: []model.DialplanDetail{
		{Tag: "condition", Type: "destination_number", Data: "(^911$|^933$)"},
		{Tag: "action", Type: "bridge", Data: "sofia/gateway/g1/$1"}}}
	cfg := &model.Config{
		Extensions: []model.Extension{
			{UUID: "a", Extension: "1000", Enabled: true, Vars: map[string]string{"emergency_caller_id_number": "8029886911"}},
			{UUID: "b", Extension: "1001", Enabled: true, Vars: map[string]string{"outbound_caller_id_number": "+12165285911"}},
			{UUID: "c", Extension: "1002", Enabled: true},
			{UUID: "d", Extension: "1003"},
		},
		Dialplans: []model.Dialplan{route},
	}
	details := func() string {
		var all []string
		for _, e := range find(t, Build(cfg, nil, now), "emergency_calls", StatusManualFollowUp) {
			all = append(all, e.Detail)
		}
		return strings.Join(all, "\n")
	}
	got := details()
	for _, want := range []string{"register an emergency address", "from 1 extension(s)", ": 1002"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"no enabled dialplan", "did not find", "1003"} {
		if strings.Contains(got, not) {
			t.Errorf("unexpected %q:\n%s", not, got)
		}
	}

	// After map the account's numbers are known.
	cfg.Provisioned = model.Provisioned{AccountSid: "AC1", PhoneNumbers: map[string]string{"+18029886911": "PN1"}}
	if got := details(); !strings.Contains(got, "1 extension(s) present a number") || !strings.HasSuffix(got, ": 1001") {
		t.Errorf("number of another account:\n%s", got)
	}

	cfg.Variables = map[string]string{"default_emergency_caller_id_number": "8029886911"}
	if got := details(); strings.Contains(got, "refuses") || strings.Contains(got, "1001") {
		t.Errorf("site-wide number:\n%s", got)
	}

	cfg.Dialplans[0].Enabled = false
	if got := details(); !strings.Contains(got, "no enabled dialplan sends 911") {
		t.Errorf("no route:\n%s", got)
	}
	cfg.Extensions = nil
	if got := details(); got != "" {
		t.Errorf("no phones: %s", got)
	}
}
