package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestConditionFieldResolutionMatchesCallerProfileRules(t *testing.T) {
	cases := []struct {
		name       string
		field      string
		expression string
		wantMatch  bool
	}{
		// FreeSWITCH field without '$' -> switch_caller_get_field_by_name (profile fields only).
		{"domain_name is not a profile field", "domain_name", `^$`, true},
		{"domain_name not read from DomainName", "domain_name", `^pbx\.example\.com$`, false},
		{"call_uuid is not a profile field", "call_uuid", `^$`, true},
		{"bare channel variable name not read", "sip_from_user", `^\+18025550102$`, false},
		{"profile field names are case-insensitive", "CALLER_ID_NUMBER", `^\+18025550102$`, true},
		{"mixed case destination_number", "Destination_Number", `^1000$`, true},
		// Positive controls (same on FreeSWITCH and today):
		{"destination_number matches", "destination_number", `^1000$`, true},
		{"uuid profile field matches CallSid", "uuid", `^CA-field$`, true},
		{"context profile field matches", "context", `^public$`, true},
		{"${sip_from_user} expands via variable syntax", "${sip_from_user}", `^\+18025550102$`, true},
		{"${domain_name} expands via variable syntax", "${domain_name}", `^pbx\.example\.com$`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &model.Config{
				Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
				Dialplans: []model.Dialplan{{
					UUID: "dp1", DomainUUID: "d1", Name: "d", Context: "public", Order: "10", Enabled: true,
					Details: []model.DialplanDetail{
						{Group: "0", Tag: "condition", Type: tc.field, Data: tc.expression, Enabled: true},
						{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/matched.wav", Enabled: true},
					},
				}},
			}
			in := New(cfg)
			in.BaseURL = "https://rt.example.com"
			c := &Call{
				CallSid: "CA-field", DomainUUID: "d1", DomainName: "pbx.example.com",
				Context: "public", DestinationNumber: "1000", CallerIDNumber: "+18025550102",
			}
			out := string(in.RunVoice(c, ""))
			got := strings.Contains(out, "matched.wav")
			if got != tc.wantMatch {
				t.Fatalf("field=%q expression=%q: matched=%v, want %v (TwiML: %s)", tc.field, tc.expression, got, tc.wantMatch, out)
			}
		})
	}
}
