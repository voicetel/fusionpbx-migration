package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestRespondEmptyDataDoesNotPanic(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{"empty", "", "<Hangup"},
		{"spaces", "   ", "<Hangup"},
		{"tabs-newlines", "\t\n", "<Hangup"},
		{"unset-variable", "${respond_code_unset}", "<Hangup"},
		{"busy-486", "486", `reason="busy"`},
		{"busy-with-phrase", "486 Busy Here", `reason="busy"`},
		{"busy-600", "600", `reason="busy"`},
		{"rejected-404", "404", `reason="rejected"`},
		{"rejected-503", "503 Service Unavailable", `reason="rejected"`},
		{"unmapped-180", "180 Ringing", "<Hangup"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &model.Config{
				Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
				Dialplans: []model.Dialplan{{
					UUID: "dp1", DomainUUID: "d1", Name: "d", Context: "public", Order: "10", Enabled: true,
					Details: []model.DialplanDetail{
						{Group: "0", Tag: "condition", Type: "destination_number", Data: `^0$`, Enabled: true},
						{Group: "0", Tag: "action", Type: "respond", Data: tc.data, Enabled: true},
					},
				}},
			}
			in := New(cfg)
			in.BaseURL = "https://rt.example.com"
			c := &Call{
				CallSid: "CA-respond", DomainUUID: "d1", DomainName: "pbx.example.com",
				Context: "public", DestinationNumber: "0", CallerIDNumber: "+18029886911",
			}
			out := in.RunVoice(c, "")
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("respond data %q: expected output to contain %s, got %s", tc.data, tc.want, out)
			}
		})
	}
}
