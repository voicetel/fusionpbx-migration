package runtime

import (
	"regexp"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A destination that is a number of the domain is not sent to the carrier.
func TestInsideNumberDisabledCallFlowAndConference(t *testing.T) {
	cfg := &model.Config{
		CallFlows: []model.CallFlow{
			{UUID: "cf-off", DomainUUID: "d1", Name: "off", Extension: "702", FeatureCode: "*702", Enabled: false},
			{UUID: "cf-on", DomainUUID: "d1", Name: "on", Extension: "712", FeatureCode: "*712", Enabled: true},
		},
		Conferences: []model.Conference{
			{UUID: "c-off", DomainUUID: "d1", Name: "closed", Extension: "703", Enabled: false},
			{UUID: "c-on", DomainUUID: "d1", Name: "open", Extension: "713", Enabled: true},
		},
	}
	for number, want := range map[string]string{
		"702":  `disabled call flow "off"`,
		"*702": `disabled call flow "off"`,
		"703":  `disabled conference "closed"`,
		"712":  `call flow "on"`,
		"713":  `conference "open"`,
	} {
		if got, g := InsideNumber(cfg, "d1", number); g != nil || got != want {
			t.Errorf("InsideNumber(%q) = %q, %v; want %q", number, got, g, want)
		}
	}
}

func TestInsideNumbersAsTargets(t *testing.T) {
	group := func(ext string, members ...string) model.RingGroup {
		g := model.RingGroup{UUID: "g" + ext, DomainUUID: "d1", Name: ext, Extension: ext, Enabled: true, Strategy: "simultaneous"}
		for _, m := range members {
			g.Destinations = append(g.Destinations, model.RingGroupDestination{Number: m})
		}
		return g
	}
	cfg := rcfg(
		dp("g", "pbx.example.com", "1", detail("0", "condition", "destination_number", `^(6\d\d)$`, ""),
			detail("0", "action", "ring_group", "$1", "")),
		dp("f", "pbx.example.com", "2", detail("0", "condition", "destination_number", "^1003$", ""),
			detail("0", "action", "lua", "app.lua follow_me", "")),
		dp("b", "pbx.example.com", "3", detail("0", "condition", "destination_number", "^5000$", ""),
			detail("0", "action", "bridge", "loopback/601,loopback/700,sofia/gateway/gw/601", "")))
	cfg.Extensions = nil
	for _, x := range []string{"1001", "1002", "1003"} {
		cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: x, DomainUUID: "d1", Extension: x, Enabled: true})
	}
	cfg.Extensions[1].Vars = map[string]string{"do_not_disturb": "true"}
	forwarded := group("604", "1001")
	forwarded.ForwardEnabled, forwarded.ForwardDest = true, "2165550101"
	off := group("605", "1001")
	off.Enabled = false
	cfg.RingGroups = []model.RingGroup{
		group("600", "1001", "601", "2165550101"), // with another group
		group("601", "1002", "1003", "2085550103"),
		group("602", "1001", "700", "701", "605"), // with a menu, another domain's menu, a disabled group
		group("603", "1003", "603", "604"),        // with itself and a forwarded group
		forwarded, off,
	}
	cfg.IVRMenus = []model.IVRMenu{{UUID: "m1", DomainUUID: "d1", Name: "main", Extension: "700"},
		{UUID: "m2", DomainUUID: "d2", Name: "other", Extension: "701"}}
	cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1003", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "1001"}, {DestNumber: "700"}, {DestNumber: "601"}}}}

	const x1, x3 = "sip:1001@pbx.example.com", "sip:1003@pbx.example.com"
	for dest, want := range map[string][]string{
		"600":  {x1, x3, "+12085550103", "+12165550101"},
		"602":  {x1, "701"},
		"603":  {x3, "+12165550101"},
		"1003": {x1, x3, "+12085550103"},
		"5000": {x3, "+12085550103", "601"},
	} {
		c := pstnCall(dest)
		c.Context = "pbx.example.com"
		out := body(rinterp(cfg).RunVoice(c, ""))
		var got []string
		for _, m := range regexp.MustCompile(`<(?:Sip|Number)[^>]*>([^<]*)<`).FindAllStringSubmatch(out, -1) {
			got = append(got, m[1])
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s rings %v, want %v", dest, got, want)
		}
	}
}
