package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// VoiceML refuses a phone's <Dial> of a <Number> without an outside caller ID.
func TestOutsideLegsOfAPhonesCall(t *testing.T) {
	const own, group = "+18025550102", "+12085550103"
	for _, tc := range []struct{ name, dest, from, groupID, want string }{
		{"ring group", "600", "1000", "", own},
		{"ring group with a number", "600", "1000", "2085550103", group},
		{"follow-me", "1001", "1000", "", own},
		{"bridge", "602", "1000", "", own},
		{"inside phones only", "603", "1000", "", ""},
		{"site number", "600", "1001", "", "+12165550105"},
		{"outside caller", "600", "", "", ""},
	} {
		cfg := rcfg(
			dp("e", "pbx.example.com", "1", detail("0", "condition", "destination_number", "^60[023]$", ""),
				detail("0", "action", "set", "effective_caller_id_number=${caller_id_number}", "")),
			dp("g", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^600$", ""),
				detail("0", "action", "ring_group", "g1", "")),
			dp("b", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^602$", ""),
				detail("0", "action", "bridge", "user/1001@pbx.example.com,sofia/gateway/main/2165550101", "")),
			dp("i", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^603$", ""),
				detail("0", "action", "bridge", "user/1001@pbx.example.com", "")),
			dp("u", "pbx.example.com", "3", detail("0", "condition", "destination_number", `^(10\d\d)$`, ""),
				detail("0", "action", "lua", "app.lua follow_me", ""),
				detail("0", "action", "bridge", "user/$1@pbx.example.com", "")))
		cfg.Dialplans[0].Continue = true
		cfg.Variables = map[string]string{"default_outbound_caller_id_number": "2165550105"}
		cfg.RingGroups = []model.RingGroup{{UUID: "g1", DomainUUID: "d1", Strategy: "sequence", CallerIDNumber: tc.groupID,
			Destinations: []model.RingGroupDestination{{Number: "1000"}, {Number: "2165550101"}}}}
		cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1001", Enabled: true,
			Destinations: []model.FollowMeDestination{{DestNumber: "1000"}, {DestNumber: "2165550101"}}}}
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

// FusionPBX has an extension's own number in effective_caller_id_number for its
// calls inside. VoiceML refuses it as a callerId, also for a phone.
func TestExtensionNumberIsNotACallerID(t *testing.T) {
	cfg := rcfg(
		dp("b", "pbx.example.com", "1", detail("0", "condition", "destination_number", `^(1001)$`, ""),
			detail("0", "action", "bridge", "user/$1@pbx.example.com", "")),
		dp("f", "pbx.example.com", "1", detail("0", "condition", "destination_number", "^1002$", ""),
			detail("0", "action", "lua", "app.lua follow_me", "")),
		dp("q", "pbx.example.com", "1", detail("0", "condition", "destination_number", "^800$", ""),
			detail("0", "action", "callcenter", "sales@pbx.example.com", "")),
		dp("o", "pbx.example.com", "1", detail("0", "condition", "destination_number", `^(\d{10})$`, ""),
			detail("0", "action", "bridge", "sofia/gateway/main/$1", "")))
	caller := model.Extension{UUID: "x2000", DomainUUID: "d1", Extension: "2000", Enabled: true, Vars: map[string]string{
		"effective_caller_id_number": "2000", "outbound_caller_id_number": "8025550102"}}
	cfg.Extensions = []model.Extension{caller,
		{UUID: "x1001", DomainUUID: "d1", Extension: "1001", Enabled: true},
		{UUID: "x1002", DomainUUID: "d1", Extension: "1002", Enabled: true}}
	cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1002", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "1001"}}}}
	cfg.Queues = []model.Queue{{UUID: "q1", DomainUUID: "d1", Name: "sales", Extension: "800",
		Agents: []model.QueueAgent{{UUID: "a1", Contact: "user/1001@pbx.example.com", Status: "Available"}}}}
	for dest, want := range map[string]string{"1001": "", "1002": "", "800": "", "2165550101": "+18025550102"} {
		c := destCall(dest)
		c.PlacedBy(&caller, dest)
		c.Context = "pbx.example.com"
		got := body(rinterp(cfg).RunVoice(c, ""))
		if !strings.Contains(got, "<Dial") || want == "" && strings.Contains(got, "callerId=") ||
			want != "" && !strings.Contains(got, `callerId="`+want+`"`) {
			t.Errorf("2000 calls %s: %s, want caller ID %q", dest, got, want)
		}
	}
}

// index.lua bridges on the caller's channel: a group without a number of its
// own presents the caller ID that the dialplan has set.
func TestRingGroupPresentsTheDialplansCallerID(t *testing.T) {
	const site, own = "+12085550103", "+12165550105"
	group := func(set ...model.DialplanDetail) model.Dialplan {
		return dp("rg", "pbx.example.com", "700", append(append([]model.DialplanDetail{
			detail("0", "condition", "destination_number", "^(7000)$", "")}, set...),
			detail("0", "action", "ring_group", "rg1", ""))...)
	}
	with := func(cfg *model.Config, number string) *model.Config {
		cfg.RingGroups = []model.RingGroup{{UUID: "rg1", DomainUUID: "d1", Enabled: true, Strategy: "simultaneous", CallerIDNumber: number,
			Destinations: []model.RingGroupDestination{{Number: "1001"}, {Number: "2165550101"}}}}
		return cfg
	}
	set := detail("0", "action", "set", "effective_caller_id_number="+site, "")
	for _, tc := range []struct {
		name, want string
		cfg        *model.Config
	}{
		{"set by the dialplan", site, with(rcfg(group(set)), "")},
		{"the group's own number", own, with(rcfg(group(set)), own)},
		{"nothing set", "", with(rcfg(group()), "")},
	} {
		c := pstnCall("7000")
		c.Context = "pbx.example.com"
		got := body(rinterp(tc.cfg).RunVoice(c, ""))
		if !strings.Contains(got, "<Number>+12165550101</Number>") || strings.Contains(got, "callerId=") != (tc.want != "") ||
			!strings.Contains(got, tc.want) {
			t.Errorf("%s: %s, want caller ID %q", tc.name, got, tc.want)
		}
	}

	cfg := with(disaConfig("pin_number=4711", "digit_min_length=4", "outbound_caller_id_number="+site), "")
	cfg.Dialplans = append(cfg.Dialplans, group())
	c, in := pstnCall("*3472"), rinterp(cfg)
	in.RunVoice(c, "")
	cb(in, EndpointRead, c, "seq=1", "4711")
	cb(in, EndpointRead, c, "seq=2", "7000")
	got := body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=7000", ""))
	if !strings.Contains(got, "<Number>+12165550101</Number>") || !strings.Contains(got, `callerId="`+site+`"`) {
		t.Errorf("by DISA: %s, want the outside member with caller ID %s", got, site)
	}
}
