package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestNumbersOutsideNorthAmerica(t *testing.T) {
	for _, tc := range []struct{ country, exit, dialed, want string }{
		{"44", "00", "2079460000", "+442079460000"},
		{"44", "00", "02079460000", "+442079460000"},
		{"44", "00", "442079460000", "+442079460000"},
		{"44", "00", "00442079460000", "+442079460000"},
		{"44", "00", "0012165550101", "+12165550101"},
		{"44", "00", "+12165550101", "+12165550101"},
		{"44", "00", "12165550101", "+12165550101"},
		{"44", "011", "01134960000", "+441134960000"}, // Leeds
		{"44", "", "1134960000", "+441134960000"},
		{"44", "00", "1000", "1000"},
		{"44", "00", "101", "101"},
		{"+44", "00", "(020) 7946-0000", "+442079460000"},
		{"61", "0011", "001112165550101", "+12165550101"},
		{"45", "00", "4532123456", "+4532123456"},
		{"45", "00", "32123456", "+4532123456"},
		{"39", "00", "0612345678", "+390612345678"},
		{"91", "00", "9123456789", "+919123456789"},
		{"91", "00", "919123456789", "+919123456789"},
		{"55", "00", "55912345678", "+5555912345678"},
		{"86", "00", "13800138000", "+8613800138000"},
		{"7", "810", "84951234567", "+74951234567"},
		{"7", "810", "7011234567", "+77011234567"},
		{"7", "810", "74951234567", "+74951234567"},
		{"7", "810", "81012165550101", "+12165550101"},
		{"33", "00", "331234567", "+33331234567"},
		{"33", "00", "33123456789", "+33123456789"},
		{"41", "00", "412345678", "+41412345678"},
		{"41", "00", "41412345678", "+41412345678"},
		{"31", "00", "313123456", "+31313123456"},
		{"48", "00", "481234567", "+48481234567"},
		{"84", "00", "841234567", "+84841234567"},
		{"49", "00", "04921123456", "+494921123456"}, // Emden
		{"49", "00", "4921123456", "+4921123456"},    // either; see nationalDigits
		// North America, and what is no country code.
		{"1", "011", "2165550101", "+12165550101"},
		{"1242", "011", "2165550101", "+12165550101"},
		{"", "", "2165550101", "+12165550101"},
		{"US", "", "2165550101", "+12165550101"},
	} {
		v := NewVars(nil, nil, map[string]string{CountryCodeVar: tc.country, "default_exitcode": tc.exit})
		if got := v.normalizeNumber(tc.dialed); got != tc.want {
			t.Errorf("country %q, exit code %q: %s is %s, want %s", tc.country, tc.exit, tc.dialed, got, tc.want)
		}
	}
}

func TestBridgeOutsideNorthAmerica(t *testing.T) {
	cfg := rcfg(dp("out", "public", "1", detail("0", "condition", "destination_number", `^9(\d+)$`, ""),
		detail("0", "action", "set", "effective_caller_id_number=2079460001", ""),
		detail("0", "action", "bridge", "sofia/gateway/gw/$1", "")))
	cfg.Variables = map[string]string{CountryCodeVar: "44"}
	got := body(rinterp(cfg).RunVoice(destCall("92079460000"), ""))
	if !strings.Contains(got, `callerId="+442079460001"`) || !strings.Contains(got, "+442079460000</Number>") {
		t.Errorf("rings %s", got)
	}
	x := &model.Extension{Vars: map[string]string{"outbound_caller_id_number": "02079460001"}}
	if got := OutboundCallerID(cfg, x); got != "+442079460001" {
		t.Errorf("caller ID %s", got)
	}
}
