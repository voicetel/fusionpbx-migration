package runtime

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

// A caller whom nothing has answered is told why the call ended.
func TestHangupCause(t *testing.T) {
	const (
		busy    = `<Response><Reject reason="busy"/></Response>`
		unknown = `<Response><Reject reason="rejected"/></Response>`
		other   = `<Response><Hangup/></Response>`
		// What FusionPBX's outbound routes set.
		route = "continue_on_fail=1,2,3,6,18,21,27,28,31,34,38,41,42,44,58,88,111,403,501,602,607,809"
	)
	plan := func(actions ...model.DialplanDetail) *model.Config {
		return rcfg(dp("p", "public", "10",
			append([]model.DialplanDetail{detail("0", "condition", "destination_number", "^12165285911$", "")}, actions...)...))
	}
	act := func(app, data string) model.DialplanDetail { return detail("0", "action", app, data, "") }
	outbound := plan(act("set", route), act("bridge", "sofia/gateway/one/12165285911"))

	for name, tc := range map[string]struct {
		cfg          *model.Config
		to, status   string // the call's destination and CallStatus
		dialed, want string
	}{
		"busy number":            {outbound, "12165285911", "ringing", "busy", busy},
		"number does not answer": {outbound, "12165285911", "ringing", "no-answer", other},
		"answered before":        {outbound, "12165285911", "in-progress", "busy", other},
		"no dialplan":            {outbound, "12083790911", "ringing", "", unknown},
		"hangup by name":         {plan(act("hangup", "USER_BUSY")), "12165285911", "ringing", "", busy},
		"hangup by number":       {plan(act("hangup", "17")), "12165285911", "ringing", "", busy},
		"number does not exist":  {plan(act("hangup", "UNALLOCATED_NUMBER")), "12165285911", "ringing", "", unknown},
		"hangup":                 {plan(act("hangup", "")), "12165285911", "ringing", "", other},
		"answer application":     {plan(act("answer", ""), act("hangup", "USER_BUSY")), "12165285911", "ringing", "", other},
		"nobody to ring":         {plan(act("bridge", "error/user_busy")), "12165285911", "ringing", "", busy},
		"busy, no forward destination": {plan(act("set", "continue_on_fail=true"), act("set", "dialed_extension=1000"), act("set", "forward_busy_enabled=true"),
			act("bridge", "user/1000@pbx.example.com"), act("lua", "app.lua failure_handler")), "12165285911", "ringing", "busy", busy},
	} {
		in := rinterp(tc.cfg)
		c := destCall(tc.to)
		c.Status = tc.status
		got := body(in.RunVoice(c, ""))
		if tc.dialed != "" {
			got = body(in.RunDialResult(c, tc.dialed))
		}
		if got != tc.want {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}
