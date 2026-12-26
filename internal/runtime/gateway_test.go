package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestTrunkFor(t *testing.T) {
	sn := buildSnapshot(&model.Config{
		Gateways: []model.Gateway{
			{UUID: "AAAA-1", Name: "shared", Enabled: true},
			{UUID: "bbbb-2", DomainUUID: "d2", Name: "shared", Enabled: true},
			{UUID: "cccc-3", DomainUUID: "d1", Name: "old"},
			{UUID: "dddd-4", DomainUUID: "d1", Name: "plain", Enabled: true},
			{UUID: "eeee-5", DomainUUID: "d2", Name: "theirs", Enabled: true},
		},
		Provisioned: model.Provisioned{ByocTrunks: map[string]string{"AAAA-1": "BY1", "bbbb-2": "BY2", "cccc-3": "BY3", "eeee-5": "BY5"}},
	})
	for _, c := range []struct{ domain, name, want string }{
		{"d1", "aaaa-1", "BY1"},
		{"d1", "Shared", "BY1"},
		{"d2", "shared", "BY2"}, // the domain's own first
		{"d1", "external::shared", "BY1"},
		{"d1", "old", ""},    // disabled
		{"d1", "plain", ""},  // not mapped
		{"d1", "theirs", ""}, // another domain's
		{"d1", "none", ""},
	} {
		if got := sn.trunkFor(c.domain, c.name); got != c.want {
			t.Errorf("%s in %s: %q, want %q", c.name, c.domain, got, c.want)
		}
	}
}

func TestBridgeOverTrunkKeepsFailover(t *testing.T) {
	cfg := rcfg(dp("out", "public", "10",
		detail("0", "condition", "destination_number", `^9(\d+)$`, ""),
		detail("0", "action", "bridge", "sofia/gateway/g1/$1|sofia/gateway/g2/$1", "")))
	cfg.Gateways = []model.Gateway{{UUID: "g1", Enabled: true}, {UUID: "g2", Enabled: true}}
	cfg.Provisioned.ByocTrunks = map[string]string{"g1": "BY1"}
	in := rinterp(cfg)
	c := destCall("918025550102")
	out, err := in.Handle(Request{Endpoint: EndpointVoice, Call: c})
	if err != nil {
		t.Fatal(err)
	}
	if got := body(out); !strings.Contains(got, `<Number byoc="BY1">+18025550102</Number>`) {
		t.Errorf("first gateway: %s", got)
	}
	if out, err = in.Handle(Request{Endpoint: EndpointDial, Call: c, DialCallStatus: "failed"}); err != nil {
		t.Fatal(err)
	}
	if got := body(out); !strings.Contains(got, "<Number>+18025550102</Number>") {
		t.Errorf("second gateway: %s", got)
	}
}
