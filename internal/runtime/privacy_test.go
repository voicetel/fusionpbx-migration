package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// privacyConfig has FusionPBX's 270_call_privacy.xml, a route over a gateway,
// an extension and the 911 route.
func privacyConfig(t *testing.T, trunk bool) *model.Config {
	t.Helper()
	cfg := emergencyConfig(t, "sofia/gateway/g1/$1", map[string]string{"outbound_caller_id_number": "+12165550101"})
	cfg.Dialplans = append(cfg.Dialplans,
		dp("privacy", "pbx.example.com", "270",
			detail("0", "condition", "destination_number", `^\*67(\d+)$`, ""),
			detail("0", "action", "privacy", "full", ""),
			detail("0", "action", "set", "sip_h_Privacy=id", ""),
			detail("0", "action", "set", "privacy=yes", ""),
			detail("0", "action", "transfer", "$1 XML ${context}", "")),
		dp("out", "pbx.example.com", "500",
			detail("0", "condition", "destination_number", `^1?(\d{10})$`, ""),
			detail("0", "action", "set", "effective_caller_id_number=${outbound_caller_id_number}", ""),
			detail("0", "action", "bridge", "sofia/gateway/g1/1$1", "")),
		dp("local", "pbx.example.com", "890",
			detail("0", "condition", "destination_number", `^(10\d\d)$`, ""),
			detail("0", "action", "bridge", "user/$1@${domain_name}", "")))
	if trunk {
		cfg.Provisioned.ByocTrunks = map[string]string{"g1": "BY1"}
	}
	return cfg
}

func TestHiddenCallerID(t *testing.T) {
	const number = "2165550101"
	for _, tt := range []struct {
		name, dialed string
		trunk        bool
		want         []string
		no           []string
	}{
		{"over a trunk", "2085550103", true, []string{`callerId="anonymous"`, `<Number byoc="BY1">+12085550103</Number>`}, []string{number}},
		{"over VoiceML's carrier", "2085550103", false, []string{"<Say>Your call was not placed", "<Hangup/>"}, []string{"<Dial", number}},
		{"to a phone", "1000", false, []string{`callerId="anonymous"`, "<Sip>"}, []string{number, "not placed"}},
		{"emergency", "911", false, []string{`callerId="+12165550101"`, "<Number>911</Number>"}, []string{"anonymous", "not placed"}},
		{"emergency over a trunk", "911", true, []string{`callerId="+12165550101"`, ">911</Number>"}, []string{"anonymous", "not placed"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := privacyConfig(t, tt.trunk)
			in := rinterp(cfg)
			c := deviceCall(cfg, "*67"+tt.dialed)
			if got := body(in.RunVoice(c, "")); !strings.Contains(got, "transfer_to="+tt.dialed+"<") {
				t.Fatalf("*67: %s", got)
			}
			got := body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to="+tt.dialed, ""))
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("no %q: %s", w, got)
				}
			}
			for _, n := range tt.no {
				if strings.Contains(got, n) {
					t.Errorf("has %q: %s", n, got)
				}
			}
			// The next call shows the number again.
			c = deviceCall(cfg, "2085550103")
			c.CallSid = "CAnext"
			if got := body(in.RunVoice(c, "")); !strings.Contains(got, `callerId="+12165550101"`) {
				t.Errorf("the call after it: %s", got)
			}
		})
	}
}

func TestDISAWithPrivacy(t *testing.T) {
	cfg := disaConfig("pin_number=4711", "privacy=true", "outbound_caller_id_number=+18025550106")
	in, c := rinterp(cfg), pstnCall("*3472")
	in.RunVoice(c, "")
	cb(in, EndpointRead, c, "seq=1", "4711")
	cb(in, EndpointRead, c, "seq=2", "12165550101")
	got := body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=12165550101", ""))
	if strings.Contains(got, "<Dial") || !strings.Contains(got, "not placed") {
		t.Errorf("DISA with privacy: %s", got)
	}
}

func TestWithheldCallerID(t *testing.T) {
	if got := WithheldCallerID(privacyConfig(t, false)); len(got) != 1 {
		t.Errorf("places that hide the number = %q, want the *67 dialplan", got)
	}
	if got := WithheldCallerID(disaConfig("privacy=true")); len(got) != 1 {
		t.Errorf("DISA with privacy: %q", got)
	}
	if got := WithheldCallerID(disaConfig("privacy=false")); len(got) != 0 {
		t.Errorf("DISA without privacy: %q", got)
	}
}
