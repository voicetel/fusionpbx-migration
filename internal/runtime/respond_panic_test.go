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
		{"no-code", "Decline", "<Hangup"},
		{"redirect-302", "302 sip:100@example.com", "<Hangup"},
		{"unmapped-500", "500", "<Hangup"},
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
				Context: "public", DestinationNumber: "0", CallerIDNumber: "+18025550102",
			}
			out := in.RunVoice(c, "")
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("respond data %q: expected output to contain %s, got %s", tc.data, tc.want, out)
			}
		})
	}
}

// Below 400, FreeSWITCH goes on with the next action, and the call is not answered.
func TestRespondBelow400GoesOn(t *testing.T) {
	for _, data := range []string{"100", "180 Ringing", "183", "200 OK", "301", "399"} {
		in := rinterp(rcfg(dp("a", "public", "1",
			detail("0", "condition", "destination_number", "^1$", ""),
			detail("0", "action", "respond", data, ""),
			detail("0", "action", "playback", "http://cdn/next.wav", ""),
		)))
		if got := body(in.RunVoice(destCall("1"), "")); !strings.Contains(got, "next.wav") || strings.Contains(got, "Reject") {
			t.Errorf("respond %q: %s", data, got)
		}
	}
}

func TestRespond200DoesNotAnswer(t *testing.T) {
	in := rinterp(rcfg(dp("a", "public", "1",
		detail("0", "condition", "destination_number", "^1$", ""),
		detail("0", "action", "respond", "200 OK", ""),
		detail("0", "action", "bridge", "user/1001@pbx.example.com", ""),
	)))
	c := destCall("1")
	c.Status = "ringing"
	if got := body(in.RunVoice(c, "")); !strings.Contains(got, `answerOnBridge="true"`) {
		t.Errorf("the call counts as answered: %s", got)
	}
}
