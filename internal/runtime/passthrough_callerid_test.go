package runtime

import (
	"net/url"
	"strings"
	"testing"
)

// FusionPBX's call-forward-all gives an outside call that it forwards the
// caller's number to present. VoiceML passes that number on by itself and
// refuses it as an explicit callerId.
func TestForwardedOutsideCallPassesItsCallerThrough(t *testing.T) {
	const host = "pbx-example-com.vml.voice.tel"
	route := func(callerID string) *Interpreter {
		cfg := rcfg(dp("fwd", "public", "1",
			detail("0", "condition", "destination_number", `^\+?1?(2165550101)$`, ""),
			detail("0", "action", "set", "outbound_caller_id_number="+callerID, "true"),
			detail("0", "action", "set", "effective_caller_id_number=${outbound_caller_id_number}", ""),
			detail("0", "action", "bridge", "sofia/gateway/g1/18025550106", "")))
		cfg.Provisioned.SIPDomains = map[string]string{"pbx.example.com": host}
		return rinterp(cfg)
	}
	const own, caller = "12165550105", "${caller_id_number}"
	for _, tt := range []struct{ name, callerID, from, to, want string }{
		{"the caller's number", caller, "+12085550103", "+12165550101", ""},
		{"a number of the site", own, "+12085550103", "+12165550101", `callerId="+12165550105"`},
		{"a carrier's SIP call", caller, "sip:+12085550103@carrier.example.net", "sip:+12165550101@" + host, `callerId="+12165550101"`},
	} {
		c := route(tt.callerID).Webhook("d1", EndpointVoice, nil,
			url.Values{"CallSid": {"CA1"}, "From": {tt.from}, "To": {tt.to}}).Call
		got := body(route(tt.callerID).RunVoice(c, ""))
		if !strings.Contains(got, "<Number>+18025550106</Number>") {
			t.Errorf("%s: not dialed: %s", tt.name, got)
		}
		if tt.want == "" && strings.Contains(got, "callerId") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: want %q in %s", tt.name, tt.want, got)
		}
	}
}
