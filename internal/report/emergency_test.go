package report

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestEmergencyCallsAreReported(t *testing.T) {
	route := model.Dialplan{Name: "911", Enabled: true, Details: []model.DialplanDetail{
		{Tag: "condition", Type: "destination_number", Data: "(^911$|^933$)", Enabled: true},
		{Tag: "action", Type: "bridge", Data: "sofia/gateway/g1/$1", Enabled: true}}}
	cfg := &model.Config{
		Extensions: []model.Extension{
			{UUID: "a", Extension: "1000", Enabled: true, Vars: map[string]string{"emergency_caller_id_number": "8025550102"}},
			{UUID: "b", Extension: "1001", Enabled: true, Vars: map[string]string{"outbound_caller_id_number": "+12165550101"}},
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
	cfg.Provisioned = model.Provisioned{AccountSid: "AC1", PhoneNumbers: map[string]string{"+18025550102": "PN1"}}
	if got := details(); !strings.Contains(got, "1 extension(s) present a number") || !strings.Contains(got, "did not route") || !strings.HasSuffix(got, ": 1001") {
		t.Errorf("number of another account:\n%s", got)
	}

	cfg.Variables = map[string]string{"default_emergency_caller_id_number": "8025550102"}
	if got := details(); strings.Contains(got, "refuses") || strings.Contains(got, "1001") {
		t.Errorf("site-wide number:\n%s", got)
	}

	cfg.Variables = map[string]string{"default_emergency_caller_id_number": "$${main_number}", "main_number": "2165550101"}
	if got := details(); strings.Contains(got, "refuses") || !strings.HasSuffix(got, ": 1001, 1002") {
		t.Errorf("reference to a number of another account:\n%s", got)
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

func TestRoutesEmergencyNeedsEnabledDetailsInTheSameGroup(t *testing.T) {
	route := func(details ...model.DialplanDetail) []model.Dialplan {
		return []model.Dialplan{{Name: "911", Enabled: true, Details: details}}
	}
	cond := func(group string, enabled bool) model.DialplanDetail {
		return model.DialplanDetail{Group: group, Tag: "condition", Type: "destination_number", Data: "^911$", Enabled: enabled}
	}
	bridge := func(group string, enabled bool) model.DialplanDetail {
		return model.DialplanDetail{Group: group, Tag: "action", Type: "bridge", Data: "sofia/gateway/g1/$1", Enabled: enabled}
	}
	for name, tc := range map[string]struct {
		dialplans []model.Dialplan
		want      bool
	}{
		"enabled route":         {route(cond("0", true), bridge("0", true)), true},
		"disabled bridge":       {route(cond("0", true), bridge("0", false)), false},
		"disabled condition":    {route(cond("0", false), bridge("0", true)), false},
		"unrelated groups":      {route(cond("0", true), bridge("1", true)), false},
		"disabled dialplan":     {[]model.Dialplan{{Name: "911", Enabled: false, Details: []model.DialplanDetail{cond("0", true), bridge("0", true)}}}, false},
		"another enabled route": {route(cond("0", true), bridge("0", false), cond("1", true), bridge("1", true)), true},
	} {
		if got := routesEmergency(tc.dialplans); got != tc.want {
			t.Errorf("%s: routesEmergency = %v, want %v", name, got, tc.want)
		}
	}
}

func TestExtensionsWithoutOutboundCallerID(t *testing.T) {
	cfg := &model.Config{Extensions: []model.Extension{
		{UUID: "a", Extension: "1000", Enabled: true, Vars: map[string]string{"emergency_caller_id_number": "8025550102"}},
		{UUID: "b", Extension: "1001", Enabled: true, Vars: map[string]string{"outbound_caller_id_number": "+12165550101"}},
		{UUID: "c", Extension: "1002"},
	}}
	outside := func() (all []string) {
		for _, e := range find(t, Build(cfg, nil, now), "caller_ids", StatusManualFollowUp) {
			if strings.Contains(e.Detail, "outside calls") {
				all = append(all, e.Detail)
			}
		}
		return all
	}
	if got := outside(); len(got) != 1 || !strings.Contains(got[0], "no outbound caller ID") || !strings.HasSuffix(got[0], ": 1000") {
		t.Errorf("without: %q", got)
	}
	cfg.Variables = map[string]string{"default_outbound_caller_id_number": "8025550102"}
	if got := outside(); len(got) != 0 {
		t.Errorf("site default: %q", got)
	}
	cfg.Provisioned = model.Provisioned{AccountSid: "AC1", PhoneNumbers: map[string]string{"+18025550102": "PN1"}}
	if got := outside(); len(got) != 1 || !strings.Contains(got[0], "did not route") || !strings.Contains(got[0], "--assign-phone") || !strings.HasSuffix(got[0], ": 1001") {
		t.Errorf("foreign: %q", got)
	}
}
