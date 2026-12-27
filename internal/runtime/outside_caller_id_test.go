package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// VoiceML refuses a phone's <Dial> of a <Number> without an outside caller ID.
func TestOutsideLegsOfAPhonesCall(t *testing.T) {
	const own, group = "+18029886911", "+12083790911"
	for _, tc := range []struct{ name, dest, from, groupID, want string }{
		{"ring group", "600", "1000", "", own},
		{"ring group with a number", "600", "1000", "2083790911", group},
		{"follow-me", "1001", "1000", "", own},
		{"bridge", "602", "1000", "", own},
		{"inside phones only", "603", "1000", "", "1000"},
		{"site number", "600", "1001", "", "+12165280911"},
		{"outside caller", "600", "", "", ""},
	} {
		cfg := rcfg(
			dp("e", "pbx.example.com", "1", detail("0", "condition", "destination_number", "^60[023]$", ""),
				detail("0", "action", "set", "effective_caller_id_number=${caller_id_number}", "")),
			dp("g", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^600$", ""),
				detail("0", "action", "ring_group", "g1", "")),
			dp("b", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^602$", ""),
				detail("0", "action", "bridge", "user/1001@pbx.example.com,sofia/gateway/main/2165285911", "")),
			dp("i", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^603$", ""),
				detail("0", "action", "bridge", "user/1001@pbx.example.com", "")),
			dp("u", "pbx.example.com", "3", detail("0", "condition", "destination_number", `^(10\d\d)$`, ""),
				detail("0", "action", "lua", "app.lua follow_me", ""),
				detail("0", "action", "bridge", "user/$1@pbx.example.com", "")))
		cfg.Dialplans[0].Continue = true
		cfg.Variables = map[string]string{"default_outbound_caller_id_number": "2165280911"}
		cfg.RingGroups = []model.RingGroup{{UUID: "g1", DomainUUID: "d1", Strategy: "sequence", CallerIDNumber: tc.groupID,
			Destinations: []model.RingGroupDestination{{Number: "1000"}, {Number: "2165285911"}}}}
		cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1001", Enabled: true,
			Destinations: []model.FollowMeDestination{{DestNumber: "1000"}, {DestNumber: "2165285911"}}}}
		if tc.dest != "1001" {
			cfg.FollowMes = nil
		}
		in := rinterp(cfg)
		call := func() *Call {
			c := destCall(tc.dest)
			c.Context = "pbx.example.com"
			for i := range cfg.Extensions {
				if x := &cfg.Extensions[i]; x.Extension == tc.from {
					c.PlacedBy(x, tc.dest)
					c.Context = "pbx.example.com"
				}
			}
			return c
		}
		got := body(in.RunVoice(call(), ""))
		if tc.dest == "600" { // the outside number is the second step
			if strings.Contains(got, "<Number") {
				t.Fatalf("%s: %s", tc.name, got)
			}
			got = body(in.RunDialResult(call(), "no-answer"))
		}
		if !strings.Contains(got, "<Dial") || strings.Contains(got, "<Number") == (tc.dest == "603") {
			t.Errorf("%s: %s", tc.name, got)
		}
		if tc.want != "" && !strings.Contains(got, `callerId="`+tc.want+`"`) || strings.Contains(got, own) != (tc.want == own) {
			t.Errorf("%s: %s, want caller ID %q", tc.name, got, tc.want)
		}
	}
}
