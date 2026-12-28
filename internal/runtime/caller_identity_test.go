package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// directory.lua gives a phone's call the variables caller_id_number (the
// number alias, else the extension) and caller_id_name (the extension). A bare
// condition field reads the caller profile, which has the SIP user.
func TestCallerIdentityVariablesOfAPhone(t *testing.T) {
	const host = "pbx-example-com.vml.voice.tel"
	show := dp("show", "pbx.example.com", "1",
		detail("0", "condition", "destination_number", `^700$`, ""),
		detail("0", "condition", "caller_id_number", `^(.*)$`, ""),
		detail("0", "action", "set", "field=$1", "true"),
		detail("0", "action", "transfer", "x${field}x${caller_id_number}x${caller_id_name}x XML pbx.example.com", ""))
	outside := dp("show", "public", "1",
		detail("0", "condition", "destination_number", `^\+?1?2165285911$`, ""),
		detail("0", "action", "transfer", "x${caller_id_number}x${caller_id_name}x XML pbx.example.com", ""))
	for _, tt := range []struct{ name, alias, from, to, want string }{
		{"no alias", "", "sip:1001@" + host, "sip:700@" + host, "x1001x1001x1001x"},
		{"an alias", "2001", "sip:1001@" + host, "sip:700@" + host, "x1001x2001x1001x"},
		{"from outside", "", "+12083790911", "+12165285911", "x12083790911xIDAHOx"},
	} {
		cfg := rcfg(show, outside)
		cfg.Extensions = []model.Extension{{UUID: "e1", DomainUUID: "d1", Extension: "1001", NumberAlias: tt.alias, Enabled: true}}
		cfg.Provisioned.SIPDomains = map[string]string{"pbx.example.com": host}
		in := rinterp(cfg)
		form := url.Values{"CallSid": {"CA1"}, "From": {tt.from}, "To": {tt.to}, "CallerName": {"IDAHO"}}
		got, err := url.QueryUnescape(body(in.RunVoice(in.Webhook("d1", EndpointVoice, nil, form).Call, "")))
		if err != nil || !strings.Contains(got, tt.want) {
			t.Errorf("%s: want %q in %s (%v)", tt.name, tt.want, got, err)
		}
	}
}

// A caller ID variable that a dialplan sets stays through a transfer, as a
// channel variable does; set to nothing, the caller's own counts again.
func TestCallerIdentityVariablesKeepWhatADialplanSet(t *testing.T) {
	const ctx = "pbx.example.com"
	for _, tt := range []struct{ name, set, want string }{
		{"set", "VIP", "xVIPx"},
		{"not set", "", "xIDAHOx"},
	} {
		in := rinterp(rcfg(
			dp("first", ctx, "1",
				detail("0", "condition", "destination_number", "^700$", ""),
				detail("0", "action", "set", "caller_id_name="+tt.set, ""),
				detail("0", "action", "transfer", "701 XML "+ctx, "")),
			dp("second", ctx, "2",
				detail("0", "condition", "destination_number", "^701$", ""),
				detail("0", "action", "transfer", "x${caller_id_name}x XML "+ctx, ""))))
		run := func(dest string) string {
			c := destCall(dest)
			c.Context, c.CallerIDName = ctx, "IDAHO"
			return body(in.RunVoice(c, ""))
		}
		run("700")
		if got := run("701"); !strings.Contains(got, tt.want) {
			t.Errorf("%s: want %q in %s", tt.name, tt.want, got)
		}
	}
}
