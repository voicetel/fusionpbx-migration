package runtime

import (
	"regexp"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// An outside number among the targets goes through the domain's dialplans.
func TestOutsideNumbersTakeTheRoute(t *testing.T) {
	const ctx = "pbx.example.com"
	bridge := func(id, expr string, actions ...string) model.Dialplan {
		d := []model.DialplanDetail{detail("0", "condition", "destination_number", expr, "")}
		for _, a := range actions {
			app, data, _ := strings.Cut(a, " ")
			d = append(d, detail("0", "action", app, data, ""))
		}
		return dp(id, ctx, id, d...)
	}
	direction := dp("001", ctx, "001", detail("0", "condition", "${call_direction}", "^inbound$", ""),
		model.DialplanDetail{Group: "0", Tag: "action", Type: "set", Data: "seen=yes", Inline: true, Enabled: true})
	direction.Continue = true
	tolls := dp("060", ctx, "060", detail("0", "condition", "${toll_allow}", "^international$", ""),
		detail("0", "condition", "destination_number", `^011(\d+)$`, ""),
		detail("0", "action", "bridge", "sofia/gateway/g1/$1", ""))
	cfg := rcfg(
		direction,
		bridge("010", `^5000$`, "ring_group 5000"),
		bridge("011", `^5001$`, "bridge loopback/92085550103,loopback/2085550103/elsewhere"),
		bridge("012", `^1001$`, "lua app.lua follow_me"),
		bridge("020", `^9(\d{10})$`, "set tech=7", "bridge sofia/gateway/g1/${tech}$1"),
		bridge("030", `^8(\d{10})$`, "bridge sofia/gateway/g2/$1|sofia/gateway/g1/$1"),
		bridge("040", `^71$`, "transfer 1000 XML pbx.example.com"),
		bridge("041", `^72$`, "transfer 73 XML pbx.example.com"),
		bridge("042", `^73$`, "transfer 72 XML pbx.example.com"),
		bridge("043", `^74$`, "answer", "echo"),
		bridge("044", `^75$`, "transfer 12165550105 XML pbx.example.com"),
		tolls,
	)
	cfg.Gateways = []model.Gateway{{UUID: "g1", DomainUUID: "d1", Enabled: true}, {UUID: "g2", DomainUUID: "d1", Enabled: true}}
	cfg.Provisioned.ByocTrunks = map[string]string{"g1": "BY1"}
	cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1001", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "92165550105"}}}}

	rings := func(dest string) string {
		c := pstnCall(dest)
		c.Context = ctx
		var got []string
		for _, m := range regexp.MustCompile(`<(?:Sip|Number)([^>]*)>([^<]*)<`).FindAllStringSubmatch(body(rinterp(cfg).RunVoice(c, "")), -1) {
			to := m[2]
			if strings.Contains(m[1], `byoc="BY1"`) {
				to += " over BY1"
			}
			got = append(got, to)
		}
		return strings.Join(got, ", ")
	}
	for member, want := range map[string]string{
		"92165550101": "72165550101 over BY1", // prefix off, the route's variable, its trunk
		"82165550101": "+12165550101",         // the first gateway, which has no trunk
		"2165550101":  "+12165550101",         // no route: as it is
		"71":          "sip:1000@pbx.example.com",
		"72":          "", // transfers in a circle
		"74":          "", // nothing to ring
		"75":          "", // transferred to a number without a route
	} {
		cfg.RingGroups = []model.RingGroup{{UUID: "rg", DomainUUID: "d1", Name: "sales", Extension: "5000", Enabled: true,
			Strategy: "simultaneous", Destinations: []model.RingGroupDestination{{Number: member}}}}
		if got := rings("5000"); got != want {
			t.Errorf("member %s rings %q, want %q", member, got, want)
		}
	}
	if got, want := rings("5001"), "72085550103 over BY1, +12085550103"; got != want {
		t.Errorf("loopback targets ring %q, want %q", got, want)
	}
	if got, want := rings("1001"), "72165550105 over BY1"; got != want {
		t.Errorf("follow-me rings %q, want %q", got, want)
	}

	// The leg's channel has the caller's toll_allow and direction, no other variable.
	in := rinterp(cfg)
	e := in.newExec(in.snap(), &Session{sessionState: sessionState{CallSid: "CA1", Vars: map[string]string{
		"toll_allow": "international", "call_direction": "inbound", "private": "x"}}}, pstnCall("5000"), true)
	l := e.loopback("0112165550101", "")
	if plan, ended := l.collectUntil(); !ended || len(plan) != 1 || plan[0].Data != "sofia/gateway/g1/2165550101" {
		t.Errorf("toll_allow is not on the leg: %v", plan)
	}
	if v, _ := l.vars.Get("seen"); v != "yes" {
		t.Error("call_direction is not on the leg")
	}
	if _, ok := l.vars.Get("private"); ok {
		t.Error("the leg has a variable of the caller's channel")
	}
	if _, ok := e.vars.Get("seen"); ok || e.call.DestinationNumber != "5000" {
		t.Error("the leg changed the caller's channel")
	}
}

// None of FusionPBX's own dialplans takes an outside number.
func TestStockDialplansLeaveOutsideNumbers(t *testing.T) {
	cfg := stockConfig(t)
	in := rinterp(cfg)
	for _, number := range []string{"2165550101", "12165550101", "+12165550101", "0112165550101"} {
		e := in.newExec(in.snap(), &Session{}, pstnCall("5000"), true)
		if plan, ended := e.loopback(number, "").collectUntil(); ended {
			t.Errorf("%s is taken: %v", number, plan)
		}
	}
}
