package runtime_test

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/report"
	"fusionpbx-migration/internal/runtime"
)

func runRingGroupWith480(t *testing.T, cfg *model.Config, dest string) (string, string) {
	t.Helper()
	in := runtime.New(cfg)
	in.BaseURL = "https://rt.example.com"
	c := &runtime.Call{CallSid: "CA-off-" + dest, DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: dest, CallerIDNumber: "+18029886911"}
	first := string(in.RunVoice(c, ""))
	res, err := in.Handle(runtime.Request{Endpoint: runtime.EndpointDial, Call: c,
		DialCallStatus: "no-answer", DialSipResponseCode: "480"})
	if err != nil {
		t.Fatal(err)
	}
	return first, string(res)
}

func TestOfflineReportDoesNotClaimWorkingOfflineRingDoesNotRing(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp1", DomainUUID: "d1", Name: "grp-dp", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^5000$", Enabled: true},
				{Group: "0", Tag: "action", Type: "ring_group", Data: "5000", Enabled: true},
			},
		}},
		Extensions: []model.Extension{
			{UUID: "e1001", DomainUUID: "d1", Extension: "1001", Enabled: true, Vars: map[string]string{
				"forward_user_not_registered_enabled":     "true",
				"forward_user_not_registered_destination": "2002",
			}},
			{UUID: "e2002", DomainUUID: "d1", Extension: "2002", Enabled: true},
			{UUID: "e1000", DomainUUID: "d1", Extension: "1000", Enabled: true},
		},
		Provisioned: model.Provisioned{SIPDomains: map[string]string{"pbx.example.com": "pbx.vml.voice.tel"}},
		RingGroups: []model.RingGroup{{
			UUID: "rg1", DomainUUID: "d1", Name: "grp", Extension: "5000", Strategy: "simultaneous",
			TimeoutSec: "30", Enabled: true,
			Destinations: []model.RingGroupDestination{
				{Number: "1000", TimeoutSec: "0"}, // 0 s: runtime produces no legs for this member (#122)
				{Number: "1001"},                  // offline destination 2002
			},
		}},
	}
	_, after480 := runRingGroupWith480(t, cfg, "5000")
	if !strings.Contains(after480, "sip:2002@") {
		t.Fatalf("runtime precondition: expected runtime to ring offline target 2002 on SIP 480, got: %s", after480)
	}
	r := report.Build(cfg, nil, time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC))
	for _, e := range r.Entries {
		if e.Feature == "ring_groups" && string(e.Status) == "not-migratable" &&
			strings.Contains(e.Detail, "1001 → 2002") && strings.Contains(e.Detail, "does not ring") {
			t.Fatalf("report claims 1001 → 2002 does not ring, yet runtime rang %s", after480)
		}
	}
}

func TestOfflineReportDoesNotNameDisabledMembersOfflineForward(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{
			{UUID: "e1009", DomainUUID: "d1", Extension: "1009", Enabled: false, Vars: map[string]string{
				"forward_user_not_registered_enabled":     "true",
				"forward_user_not_registered_destination": "2004",
			}},
			{UUID: "e2004", DomainUUID: "d1", Extension: "2004", Enabled: true},
		},
		RingGroups: []model.RingGroup{{
			UUID: "rg2", DomainUUID: "d1", Name: "grp2", Extension: "5001", Strategy: "simultaneous",
			TimeoutSec: "30", Enabled: true,
			Destinations: []model.RingGroupDestination{{Number: "1009"}, {Number: "1008", TimeoutSec: "0"}},
		}},
	}
	r := report.Build(cfg, nil, time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC))
	for _, e := range r.Entries {
		if e.Feature == "ring_groups" && strings.Contains(e.Detail, "1009 → 2004") {
			t.Fatalf("report names disabled extension 1009's offline forward 2004 (%q), but runtime findExtension ignores disabled extensions", e.Detail)
		}
	}
}

func TestOfflineReportSkipsGroupWithWholeGroupForward(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp1", DomainUUID: "d1", Name: "grp-dp", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^5000$", Enabled: true},
				{Group: "0", Tag: "action", Type: "ring_group", Data: "5000", Enabled: true},
			},
		}},
		Extensions: []model.Extension{
			{UUID: "e1001", DomainUUID: "d1", Extension: "1001", Enabled: true, Vars: map[string]string{
				"forward_user_not_registered_enabled":     "true",
				"forward_user_not_registered_destination": "2002",
			}},
			{UUID: "e2002", DomainUUID: "d1", Extension: "2002", Enabled: true},
			{UUID: "e1003", DomainUUID: "d1", Extension: "1003", Enabled: true},
			{UUID: "e2005", DomainUUID: "d1", Extension: "2005", Enabled: true},
		},
		Provisioned: model.Provisioned{SIPDomains: map[string]string{"pbx.example.com": "pbx.vml.voice.tel"}},
		RingGroups: []model.RingGroup{{
			UUID: "rg1", DomainUUID: "d1", Name: "fwd-group", Extension: "5000", Strategy: "simultaneous",
			TimeoutSec: "30", Enabled: true, ForwardEnabled: true, ForwardDest: "2005",
			Destinations: []model.RingGroupDestination{
				{Number: "1001"},
				{Number: "1003"},
			},
		}},
	}
	in := runtime.New(cfg)
	in.BaseURL = "https://rt.example.com"
	c := &runtime.Call{CallSid: "CA-fwd-rg", DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: "5000", CallerIDNumber: "+18029886911"}
	voice := string(in.RunVoice(c, ""))
	if !strings.Contains(voice, "2005") {
		t.Fatalf("precondition failed: expected runtime whole-group forward to 2005, got: %s", voice)
	}
	if strings.Contains(voice, "sip:1001@") || strings.Contains(voice, "sip:1003@") {
		t.Fatalf("precondition failed: runtime rang members despite whole-group forward: %s", voice)
	}
	r := report.Build(cfg, nil, time.Date(2026, 12, 26, 22, 20, 0, 0, time.UTC))
	for _, e := range r.Entries {
		if e.Feature == "ring_groups" && string(e.Status) == "not-migratable" &&
			strings.Contains(e.Detail, "does not ring") && strings.Contains(e.Detail, "1001 → 2002") {
			t.Fatalf("report warns member offline destination does not ring, but the group forwards whole to 2005 and never rings members (%s): %s", voice, e.Detail)
		}
	}
}

func TestOfflineReportStillWarnsWhenGroupForwardHasNoDestination(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp1", DomainUUID: "d1", Name: "grp-dp", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^5001$", Enabled: true},
				{Group: "0", Tag: "action", Type: "ring_group", Data: "5001", Enabled: true},
			},
		}},
		Extensions: []model.Extension{
			{UUID: "e1001", DomainUUID: "d1", Extension: "1001", Enabled: true, Vars: map[string]string{
				"forward_user_not_registered_enabled":     "true",
				"forward_user_not_registered_destination": "2002",
			}},
			{UUID: "e2002", DomainUUID: "d1", Extension: "2002", Enabled: true},
			{UUID: "e1003", DomainUUID: "d1", Extension: "1003", Enabled: true},
		},
		Provisioned: model.Provisioned{SIPDomains: map[string]string{"pbx.example.com": "pbx.vml.voice.tel"}},
		RingGroups: []model.RingGroup{{
			UUID: "rg1", DomainUUID: "d1", Name: "grp", Extension: "5001", Strategy: "simultaneous",
			TimeoutSec: "30", Enabled: true, ForwardEnabled: true, ForwardDest: "",
			Destinations: []model.RingGroupDestination{{Number: "1001"}, {Number: "1003"}},
		}},
	}
	_, after480 := runRingGroupWith480(t, cfg, "5001")
	if strings.Contains(after480, "sip:2002@") {
		t.Fatalf("control precondition: expected runtime with 2 legs to drop offline destination 2002 on SIP 480, got: %s", after480)
	}
	r := report.Build(cfg, nil, time.Date(2026, 12, 26, 22, 25, 0, 0, time.UTC))
	found := false
	for _, e := range r.Entries {
		if e.Feature == "ring_groups" && string(e.Status) == "not-migratable" &&
			strings.Contains(e.Detail, "does not ring") && strings.Contains(e.Detail, "1001 → 2002") {
			found = true
		}
	}
	if !found {
		t.Fatalf("report omitted the offline-destination warning for a group that actually rings 2 legs and drops 2002")
	}
}
