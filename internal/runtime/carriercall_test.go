package runtime

import (
	"net/url"
	"strings"
	"testing"
)

// A carrier's call to the SIP domain has SIP addresses in From and To. It runs
// the inbound route of the number, with the caller's number.
func TestCarrierCallToSIPDomain(t *testing.T) {
	const host = "@pbx-example-com.vml.voice.tel"
	route := func(bridge string) *Interpreter {
		cfg := rcfg(dp("in", "public", "1",
			detail("0", "condition", "caller_id_number", `^18025550102$`, ""),
			detail("0", "condition", "destination_number", `^\+?1?(2165550101)$`, ""),
			detail("0", "action", "bridge", bridge, ""),
		))
		cfg.Provisioned.SIPDomains = map[string]string{"pbx.example.com": host[1:]}
		return rinterp(cfg)
	}
	run := func(in *Interpreter, from, to string) (*Call, string) {
		c := in.Webhook("d1", EndpointVoice, nil, url.Values{"CallSid": {"CA1"}, "From": {from}, "To": {to}}).Call
		return c, body(in.RunVoice(c, ""))
	}
	for _, tt := range []struct{ from, to string }{
		{"sip:+18025550102@carrier.example.net", "sip:+12165550101" + host},
		{"sip:18025550102@198.51.100.7:5060;user=phone", "sip:2165550101" + host + ":5060"},
		{"sip:+18025550102;npdi=yes@carrier.example.net", "sip:+12165550101;rn=+12165550105;npdi=yes" + host},
		{"+18025550102", "+12165550101"},
	} {
		c, got := run(route("user/1000@pbx.example.com"), tt.from, tt.to)
		if c.Caller != nil || c.Context != "public" || !strings.Contains(got, "<Sip>sip:1000@") {
			t.Errorf("%s to %s: context %q, %s", tt.from, tt.to, c.Context, got)
		}
	}

	// Outside, VoiceML wants a caller ID from a SIP call only.
	const from = "sip:+18025550102@carrier.example.net"
	const outside = "sofia/gateway/g1/18025550106"
	if _, got := run(route(outside), from, "sip:+12165550101"+host); !strings.Contains(got, `callerId="+12165550101"`) {
		t.Errorf("forwarded outside without the called number: %s", got)
	}
	if _, got := run(route(outside), "+18025550102", "+12165550101"); !strings.Contains(got, "<Number") || strings.Contains(got, "callerId") {
		t.Errorf("a PSTN call passes its caller through: %s", got)
	}

	// Without a number to present, the site's own is next.
	cfg := rcfg(dp("in", "public", "1",
		detail("0", "condition", "destination_number", `^7000$`, ""),
		detail("0", "action", "bridge", outside, "")))
	cfg.Variables = map[string]string{"default_outbound_caller_id_number": "2165550108"}
	if _, got := run(rinterp(cfg), from, "sip:7000"+host); !strings.Contains(got, `callerId="+12165550108"`) {
		t.Errorf("no caller ID of the site: %s", got)
	}
}

// The runbook's comparison before the numbers are ported: the voice webhook of a
// test number names the number it stands for.
func TestTestNumberStandsForAnother(t *testing.T) {
	in := rinterp(rcfg(dp("in", "public", "1",
		detail("0", "condition", "destination_number", `^\+?1?(2165550101)$`, ""),
		detail("0", "action", "bridge", "user/1000@pbx.example.com", ""))))
	call := func(sid string, query url.Values) string {
		out, err := in.Handle(in.Webhook("d1", EndpointVoice, query,
			url.Values{"CallSid": {sid}, "From": {"+12085550103"}, "To": {"+12165550105"}}))
		if err != nil {
			t.Fatal(err)
		}
		return body(out)
	}
	if got := call("CA1", nil); !strings.Contains(got, "<Hangup") {
		t.Errorf("no route knows the test number: %s", got)
	}
	if got := call("CA2", url.Values{"transfer_to": {"12165550101"}, "context": {"public"}}); !strings.Contains(got, "<Sip>sip:1000@") {
		t.Errorf("the route of the number it stands for: %s", got)
	}
}

func TestSplitSIPURI(t *testing.T) {
	for in, want := range map[string][2]string{
		"sip:1000@pbx.example.com":               {"1000", "pbx.example.com"},
		"SIP:+1216;npdi@h.example.com:5060;a=b":  {"+1216", "h.example.com"},
		"sip:1000@h.example.com?Replaces=a%40b":  {"1000", "h.example.com"},
		"sip:*21@h.example.com;transport=tcp>;x": {"*21", "h.example.com"},
		"sip:h.example.com":                      {},
		"sip:;x@h.example.com":                   {},
		"+12165550101":                           {},
	} {
		if user, host, _ := splitSIPURI(in); user != want[0] || host != want[1] {
			t.Errorf("%s: %q %q", in, user, host)
		}
	}
}
