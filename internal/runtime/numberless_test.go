package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A caller who hides the number is forwarded outside.
func TestNumberlessCallerForwarded(t *testing.T) {
	const called = `callerId="+12165550101"`
	for _, tt := range []struct {
		name, from, set, bridge string
		trunk                   bool
		want                    string // "" for no caller ID
	}{
		{name: "anonymous", from: "anonymous", want: called},
		{name: "a SIP address", from: "sip:anonymous@anonymous.invalid", want: called},
		{name: "zeros", from: "0000000000", want: called},
		{name: "empty", want: called},
		{name: "the dialplan passes it on", from: "anonymous", set: "effective_caller_id_number=${caller_id_number}", want: called},
		{name: "the dialplan has a number", from: "anonymous", set: "effective_caller_id_number=+12165550108", want: `callerId="+12165550108"`},
		{name: "a caller with a number", from: "+18025550102"},
		{name: "over a trunk", from: "anonymous", trunk: true},
		{name: "to a phone", from: "anonymous", bridge: "user/1000@pbx.example.com"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set == "" {
				tt.set = "x=y"
			}
			if tt.bridge == "" {
				tt.bridge = "sofia/gateway/g1/12085550103"
			}
			cfg := rcfg(dp("in", "public", "10",
				detail("0", "condition", "destination_number", `^12165550101$`, ""),
				detail("0", "action", "set", tt.set, ""),
				detail("0", "action", "bridge", tt.bridge, "")))
			if tt.trunk {
				cfg.Gateways = []model.Gateway{{UUID: "g1", DomainUUID: "d1", Name: "g1", Enabled: true}}
				cfg.Provisioned.ByocTrunks = map[string]string{"g1": "BY1"}
			}
			in := rinterp(cfg)
			c := in.Webhook("d1", EndpointVoice, nil, url.Values{"CallSid": {"CA1"}, "From": {tt.from}, "To": {"+12165550101"}}).Call
			got := body(in.RunVoice(c, ""))
			if !strings.Contains(got, "<Dial") || !strings.Contains(got, tt.want) || tt.want == "" && strings.Contains(got, "callerId=") {
				t.Errorf("want %q: %s", tt.want, got)
			}
		})
	}
}

// disa.lua's caller ID is the extension's: without one, such a caller reaches
// no telephone number, and not under the number that was called either.
func TestNumberlessCallerThroughDISA(t *testing.T) {
	cfg := disaConfig("pin_number=4711", "digit_min_length=3")
	in := rinterp(cfg)
	c := pstnCall("*3472")
	c.From, c.To, c.CallerIDNumber = "anonymous", "+12165550101", "anonymous"
	in.RunVoice(c, "")
	cb(in, EndpointRead, c, "seq=1", "4711")
	cb(in, EndpointRead, c, "seq=2", "12085550103")
	got := body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=12085550103", ""))
	if strings.Contains(got, "<Number") || !strings.Contains(got, "<Hangup") {
		t.Errorf("a telephone number without a DISA caller ID: %s", got)
	}
}
