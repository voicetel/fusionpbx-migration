package runtime

import (
	"net/url"
	"testing"
)

// VoiceML requests the <Redirect> behind a prompt once more after the caller
// has hung up. The dialplan has effects and must not run for that (#284).
func TestNothingRunsForAnEndedCall(t *testing.T) {
	const empty = `<Response/>`
	in := rinterp(rcfg(dp("p", "public", "10",
		detail("0", "condition", "destination_number", "^12165285911$", ""),
		detail("0", "action", "bridge", "user/1000@${domain_name}", ""),
	)))
	post := func(endpoint, status string, query url.Values) string {
		t.Helper()
		out, err := in.Handle(in.Webhook("d1", endpoint, query, url.Values{"CallSid": {"CA1"}, "CallStatus": {status},
			"From": {"+12083790911"}, "To": {"+12165285911"}, "DialCallStatus": {"no-answer"}}))
		if err != nil {
			t.Fatal(err)
		}
		return body(out)
	}
	for _, tc := range []struct {
		endpoint string
		query    url.Values
	}{
		{EndpointVM, url.Values{"seq": {"3"}}},
		{EndpointRead, url.Values{"seq": {"3"}}},
		{EndpointIVR, url.Values{"menu": {"m1"}, "seq": {"1"}}},
		{EndpointVoice, url.Values{"transfer_to": {"1000"}, "context": {"public"}}},
		{EndpointVoice, nil},
	} {
		if got := post(tc.endpoint, "completed", tc.query); got != empty {
			t.Errorf("%s after the call: %s, want %s", tc.endpoint, got, empty)
		}
		if n := in.LiveSessions(); n != 0 {
			t.Errorf("%s after the call leaves %d session(s)", tc.endpoint, n)
		}
	}
	// A live call whose state is lost still starts over.
	if got := post(EndpointVM, "in-progress", url.Values{"seq": {"3"}}); got == empty {
		t.Error("a live call with lost state got nothing")
	}
}
