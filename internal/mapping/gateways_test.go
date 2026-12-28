package mapping

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func gatewayConfig() *model.Config {
	return &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "a.example.com"}, {UUID: "d2", Name: "b.example.com"}},
		Gateways: []model.Gateway{
			{UUID: "11111111-aaaa", DomainUUID: "d1", Name: "acme", Proxy: "sip.acme.example:5080", Transport: "tcp",
				Username: "user", Password: "pw", Register: "true", Enabled: true},
			{UUID: "22222222-bbbb", DomainUUID: "d1", Name: "twin", Proxy: "203.0.113.9", Enabled: true},
			{UUID: "33333333-cccc", DomainUUID: "d2", Name: "twin", Proxy: "203.0.113.10", Enabled: true},
			{UUID: "44444444-dddd", Name: "off", Proxy: "sip.off.example"},
			{UUID: "55555555-eeee", Name: "lan", Proxy: "192.168.1.5", Enabled: true},
		},
	}
}

func gatewayPlan(t *testing.T, cfg *model.Config, gateways map[string]string) (*PlanResult, Options, []Op) {
	t.Helper()
	o := Options{RuntimeBaseURL: "https://fusion.example.com", Gateways: gateways}
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{"connection_policy", "policy_target", "byoc_trunk"}
	var ops []Op
	for _, op := range plan.Ops {
		if slices.Contains(kinds, op.Kind) {
			ops = append(ops, op)
		}
	}
	return plan, o, ops
}

func TestPlanGatewaysIsOptIn(t *testing.T) {
	if _, _, ops := gatewayPlan(t, gatewayConfig(), nil); len(ops) != 0 {
		t.Errorf("ops without --map-gateway: %v", ops)
	}
}

func TestPlanGatewaysRefusals(t *testing.T) {
	for name, want := range map[string]string{
		"nope": "no such gateway",
		"twin": "2 gateways have this name; use the uuid (22222222-bbbb, 33333333-cccc)",
		"off":  "disabled",
		"lan":  "private address",
	} {
		_, _, ops := gatewayPlan(t, gatewayConfig(), map[string]string{name: "byoc"})
		if len(ops) != 1 || ops[0].Executable() || !strings.Contains(ops[0].SkipReason, want) {
			t.Errorf("%s: %+v, want a skip with %q", name, ops, want)
		}
	}
	_, _, ops := gatewayPlan(t, gatewayConfig(), map[string]string{"acme": "carrier"})
	if len(ops) != 1 || !strings.Contains(ops[0].SkipReason, "only one is byoc") {
		t.Errorf("unknown mode: %+v", ops)
	}
}

func TestGatewayTarget(t *testing.T) {
	for _, c := range []struct {
		g    model.Gateway
		want string // "" = refused
	}{
		{model.Gateway{Proxy: "sip.acme.example"}, "sip:sip.acme.example"},
		{model.Gateway{Proxy: "SIP:sip.acme.example:5080", Transport: "udp"}, "sip:sip.acme.example:5080"},
		{model.Gateway{Proxy: "sip.acme.example", Transport: "tls"}, ""}, // VoiceML has no TLS towards a carrier (a VoiceML limitation)
		{model.Gateway{Proxy: "sip.acme.example;transport=TLS"}, ""},
		{model.Gateway{Proxy: "sip.acme.example;transport=tcp", Transport: "udp"}, "sip:sip.acme.example;transport=tcp"},
		{model.Gateway{Proxy: "sips:sip.acme.example:5061"}, ""},
		{model.Gateway{Proxy: "SIPS:sip.acme.example", Transport: "tcp"}, "sip:sip.acme.example;transport=tcp"},
		{model.Gateway{Proxy: "sips:sip.acme.example;transport=udp"}, "sip:sip.acme.example"},
		{model.Gateway{OutboundProxy: "sips:edge.acme.example"}, ""},
		{model.Gateway{Realm: "realm.example"}, "sip:realm.example"},
		{model.Gateway{Proxy: "sip.acme.example", OutboundProxy: "edge.acme.example"}, "sip:edge.acme.example"},
		{model.Gateway{Proxy: "[2001:db8::1]:5060"}, "sip:[2001:db8::1]:5060"},
		{model.Gateway{Proxy: "2001:db8::1"}, "sip:[2001:db8::1]"},
		{model.Gateway{Proxy: "2001:db8::1", Transport: "tcp"}, "sip:[2001:db8::1];transport=tcp"},
		{model.Gateway{Proxy: "10.0.0.1:5060"}, ""},
		{model.Gateway{Proxy: "127.0.0.1"}, ""},
		{model.Gateway{Proxy: "user@host"}, ""},
		{model.Gateway{}, ""},
	} {
		got, err := gatewayTarget(&c.g)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%+v: %q, %v; want %q", c.g, got, err, c.want)
		}
	}
}

func TestGatewayBecomesTrunk(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	cfg := gatewayConfig()
	// Both the name and the uuid name the first one.
	plan, o, ops := gatewayPlan(t, cfg, map[string]string{"acme": "byoc", "11111111-aaaa": "byoc", "33333333-cccc": "BYOC"})
	if len(ops) != 6 {
		t.Fatalf("ops = %+v", ops)
	}
	run := func() *RunResult {
		t.Helper()
		res, err := executor(base, state).Run(plan, cfg, o)
		if err != nil || res.Failed != 0 {
			t.Fatalf("%+v, %v", res, err)
		}
		return res
	}
	run()
	trunks := cfg.Provisioned.ByocTrunks
	if len(trunks) != 2 || !strings.HasPrefix(trunks["11111111-aaaa"], "BY") || trunks["11111111-aaaa"] == trunks["33333333-cccc"] {
		t.Errorf("provisioned trunks = %v", trunks)
	}
	if len(n.rows["/v1/ByocTrunks"]) != 2 || len(n.rows["/v1/ConnectionPolicies"]) != 2 {
		t.Errorf("tenant = %v", n.rows)
	}
	trunk := slices.IndexFunc(ops, func(o Op) bool { return o.Key == "byoc_trunk:11111111-aaaa" })
	if w := ops[trunk].Warning; !strings.Contains(w, "do not migrate") || strings.Contains(w, "pw") {
		t.Errorf("warning = %q", w)
	}

	before := n.total()
	if res := run(); res.Created != 0 || n.total() != before {
		t.Errorf("the second run created %d", res.Created)
	}

	// With the ledger lost, the same resources are found again: the second
	// policy and trunk are on page two of their v1 lists.
	state = emptyState()
	if res := run(); res.Created != 0 || n.total() != before {
		t.Errorf("the run without a ledger created %d", res.Created)
	}

	n.posts = nil
	if by := teardownRun(t, base, state, true); len(by["failed"]) != 0 || n.total() != 0 {
		t.Errorf("teardown = %v, left %v", by, n.rows)
	}
	first := func(prefix string) int {
		return slices.IndexFunc(n.posts, func(p string) bool { return strings.HasPrefix(p, prefix) })
	}
	if first("delete /v1/ByocTrunks/") > first("delete /v1/ConnectionPolicies/") {
		t.Errorf("a policy was deleted before its trunk: %v", n.posts)
	}
}
