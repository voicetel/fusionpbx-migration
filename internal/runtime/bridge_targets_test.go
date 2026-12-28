package runtime

import (
	"regexp"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A target of another kind is not a telephone number made of its digits.
func TestBridgeTargets(t *testing.T) {
	for target, want := range map[string]string{
		"sofia/internal/1001%pbx.example.com":                     "sip:1001@pbx.example.com",
		"${sofia_contact(1001@${domain_name})}":                   "sip:1001@pbx.example.com",
		"[leg_timeout=20]${sofia_contact */1001@pbx.example.com}": "sip:1001@pbx.example.com",
		"${group_call(sales@${domain_name}+A)}":                   "sip:1002@pbx.example.com",
		"sofia/internal/1001%10.20.30.40":                         "",
		"sofia/internal/1009%pbx.example.com":                     "",
		"${sofia_contact(1009@${domain_name})}":                   "",
		"loopback/app=voicemail:default ${domain_name} 1001":      "",
		"loopback/wait":                          "",
		"loopback/*991001":                       "",
		"null/1":                                 "",
		"sofia/gateway/gw/*672165550101":         "",
		"sofia/gateway/gw/2165550101":            "+12165550101",
		"sofia/gateway/gw/(216) 555-0101":        "+12165550101",
		"sofia/gateway/gw/+12165550101;npdi=yes": "+12165550101",
		"loopback/2165550101/pbx.example.com":    "+12165550101",
	} {
		cfg := rcfg(dp("b", "pbx.example.com", "1", detail("0", "condition", "destination_number", "^5000$", ""),
			detail("0", "action", "bridge", target, "")))
		cfg.Extensions = []model.Extension{
			{UUID: "x1", DomainUUID: "d1", Extension: "1001", Enabled: true},
			{UUID: "x2", DomainUUID: "d1", Extension: "1002", Enabled: true, CallGroup: "sales"}}
		c := destCall("5000")
		c.Context = "pbx.example.com"
		out := body(rinterp(cfg).RunVoice(c, ""))
		got := ""
		if m := regexp.MustCompile(`<(?:Sip|Number)[^>]*>([^<]*)<`).FindStringSubmatch(out); m != nil {
			got = m[1]
		}
		if got != want || want == "" && strings.Contains(out, "<Dial") {
			t.Errorf("bridge %s: %s, want target %q", target, out, want)
		}
	}
}
