package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// VoiceML sends a Voice SDK client's call with From=client:<identity> and the
// To the client connected with. An extension's client is that extension.
func TestVoiceSDKClientCalls(t *testing.T) {
	cfg := rcfg(
		dp("out", "pbx.example.com", "1", detail("0", "condition", "destination_number", `^1?(\d{10})$`, ""),
			detail("0", "action", "bridge", "sofia/gateway/main/$1", "")),
		dp("user", "pbx.example.com", "2", detail("0", "condition", "destination_number", `^(10\d\d)$`, ""),
			detail("0", "action", "bridge", "user/$1@${sip_from_host}", "")),
		dp("who", "pbx.example.com", "3", detail("0", "condition", "destination_number", `^\*65$`, ""),
			detail("0", "action", "playback", "http://cdn/${user_data ${sip_from_user}@${sip_from_host} var user_context}-${call_direction}.wav", "")),
		dp("public", "public", "4", detail("0", "condition", "destination_number", "", ""),
			detail("0", "action", "playback", "http://cdn/outside.wav", "")))
	x := &cfg.Extensions[0]
	x.NumberAlias, x.UserContext = "5000", "pbx.example.com"
	x.Vars = map[string]string{"outbound_caller_id_number": "8025550102", "user_context": "pbx.example.com"}
	cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "off", DomainUUID: "d1", Extension: "1009"})

	const outside = "http://cdn/outside.wav"
	for _, tc := range []struct{ from, to, want string }{
		{"client:1000", "+12165550101", `callerId="+18025550102"`},
		{"client:5000", "2165550101", `callerId="+18025550102"`},
		{"client:1000", "1001", "<Sip>sip:1001@pbx.example.com</Sip>"},
		{"client:1000", " client:1001", "<Sip>sip:1001@pbx.example.com</Sip>"},
		{"client:1000", "sip:1001@pbx-example-com.vml.voice.tel", "<Sip>sip:1001@pbx.example.com</Sip>"},
		{"client:1000", "*65", "http://cdn/pbx.example.com-.wav"},
		{"client:1000", "", "<Response><Hangup/></Response>"},
		{"client:visitor", "1001", outside},
		{"client:1009", "1001", outside}, // disabled
		{"client:", "1001", outside},
		{"1000", "1001", outside},
		{"+1000", "1001", outside},
	} {
		in := rinterp(cfg)
		out, err := in.Handle(in.Webhook("d1", EndpointVoice, url.Values{}, url.Values{"CallSid": {"CA1"}, "From": {tc.from}, "To": {tc.to}}))
		if got := body(out); err != nil || !strings.Contains(got, tc.want) {
			t.Errorf("%s calls %q: got %s, want %s", tc.from, tc.to, got, tc.want)
		}
	}
}
