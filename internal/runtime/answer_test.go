package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A caller is answered when somebody picks up, as FreeSWITCH's bridge does it,
// and not when a phone starts to ring (#283).
func TestDialLeavesTheCallerRinging(t *testing.T) {
	const bridge = "user/1000@pbx.example.com"
	for _, tc := range []struct {
		name, status string
		before       []string
		want         bool
	}{
		{"nothing answered", "ringing", nil, true},
		{"the call is up", "in-progress", nil, false},
		{"status not told", "", nil, false},
		{"answer in the dialplan", "ringing", []string{"answer", ""}, false},
		{"a pause does not answer", "ringing", []string{"sleep", "2000"}, true},
		{"a prompt answers", "ringing", []string{"playback", "https://media.example.com/hello.wav"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			details := []model.DialplanDetail{detail("0", "condition", "destination_number", "^12165550101$", "")}
			if tc.before != nil {
				details = append(details, detail("0", "action", tc.before[0], tc.before[1], ""))
			}
			in := rinterp(rcfg(dp("p", "public", "10", append(details, detail("0", "action", "bridge", bridge, ""))...)))
			out, err := in.Handle(in.Webhook("d1", EndpointVoice, nil, url.Values{"CallSid": {"CA1"}, "CallStatus": {tc.status},
				"From": {"+12085550103"}, "To": {"+12165550101"}}))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), "<Dial ") {
				t.Fatalf("no <Dial>: %s", out)
			}
			if got := strings.Contains(string(out), ` answerOnBridge="true"`); got != tc.want {
				t.Errorf("answerOnBridge = %v, want %v: %s", got, tc.want, out)
			}
		})
	}
}
