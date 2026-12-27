package runtime

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func ringTimesConfig(strategy, limit, members string) *model.Config {
	cfg := rcfg(dp("rg", "public", "1", detail("0", "condition", "destination_number", "^600$", ""), detail("0", "action", "ring_group", "g1", "")))
	rg := model.RingGroup{UUID: "g1", DomainUUID: "d1", Strategy: strategy, TimeoutSec: limit, TimeoutApp: "playback", TimeoutData: "http://cdn/nobody.wav"}
	for i, m := range strings.Fields(members) { // timeout[+delay], "-" for no timeout
		to, delay, _ := strings.Cut(m, "+")
		number := fmt.Sprint(1000 + i)
		rg.Destinations = append(rg.Destinations, model.RingGroupDestination{Number: number, TimeoutSec: strings.Trim(to, "-"), DelaySec: delay})
		if i > 1 {
			cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "x" + number, DomainUUID: "d1", Extension: number, Enabled: true})
		}
	}
	cfg.RingGroups = []model.RingGroup{rg}
	return cfg
}

var (
	dialTimeout = regexp.MustCompile(`timeout="(\d+)"`)
	dialedPhone = regexp.MustCompile(`sip:(\d+)@`)
)

// rings lists the rounds of a call as "members/timeout", each ending with the
// next of results (the last one repeats).
func rings(t *testing.T, cfg *model.Config, results ...string) string {
	t.Helper()
	in := rinterp(cfg)
	out := body(in.RunVoice(destCall("600"), ""))
	var got []string
	for i := 0; strings.Contains(out, "<Dial"); i++ {
		if i == 20 {
			t.Fatal("the group rings on and on")
		}
		var phones []string
		for _, m := range dialedPhone.FindAllStringSubmatch(out, -1) {
			phones = append(phones, m[1])
		}
		got = append(got, strings.Join(phones, ",")+"/"+dialTimeout.FindStringSubmatch(out)[1])
		status, code, _ := strings.Cut(results[min(i, len(results)-1)], ":")
		b, err := in.Handle(Request{Endpoint: EndpointDial, Call: destCall("600"), DialCallStatus: status, DialSipResponseCode: code})
		if err != nil {
			t.Fatal(err)
		}
		out = body(b)
	}
	if !strings.Contains(out, "nobody.wav") {
		t.Errorf("no timeout destination: %s", out)
	}
	return strings.Join(got, " ")
}

func TestRingGroupTimes(t *testing.T) {
	for _, tc := range []struct{ name, strategy, limit, members, want string }{
		{"limit of the group", "simultaneous", "20", "30 40", "1000,1001/20"},
		{"below the limit", "simultaneous", "60", "30 40", "1000,1001/40"},
		{"no limit set", "simultaneous", "", "30 100", "1000,1001/100"},
		{"limit that is no number", "simultaneous", "abc", "30 100", "1000,1001/60"},
		{"no timeout of its own", "simultaneous", "25", "- -", "1000,1001/25"},
		{"set to 0", "simultaneous", "60", "30 0 40", "1000,1002/40"},
		{"delay within the limit", "simultaneous", "30", "10 30+10", "1000,1001/30"},
		{"delay beyond the limit", "simultaneous", "30", "20 30+30", "1000/20"},
		{"enterprise", "enterprise", "20", "30 40", "1000,1001/20"},
		{"all set to 0", "simultaneous", "30", "0 0", ""},
		{"one member, its own timeout", "simultaneous", "20", "45", "1000/45"},
		{"sequence", "sequence", "20", "30 0 10", "1000/20 1002/10"},
		{"sequence, delays", "sequence", "20", "30+5 10+20", "1000/15"},
		{"rollover, first uses it up", "rollover", "30", "30 30 30", "1000/30"},
		{"rollover, two rounds", "rollover", "60", "30 30 30", "1000/30 1001/30"},
		{"rollover, never equal", "rollover", "50", "30 30 30", "1000/30 1001/30 1002/30"},
		{"rollover, the last timeout", "rollover", "40", "10 0 20 0", "1000/20 1001/20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rings(t, ringTimesConfig(tc.strategy, tc.limit, tc.members), "no-answer"); got != tc.want {
				t.Errorf("rings %q, want %q", got, tc.want)
			}
		})
	}
}

// Only members who let it ring count towards a rollover group's limit.
func TestRolloverCountsUnanswered(t *testing.T) {
	cfg := ringTimesConfig("rollover", "30", "30 30 30 30")
	if got, want := rings(t, cfg, "busy", "no-answer:480", "no-answer"), "1000/30 1001/30 1002/30"; got != want {
		t.Errorf("rings %q, want %q", got, want)
	}
}

func TestMemberInDoNotDisturbHasNoTimes(t *testing.T) {
	for _, tc := range []struct{ name, strategy, limit, members, want string }{
		{"the only one left", "simultaneous", "10", "60 30", "1001/30"},
		{"two left", "simultaneous", "10", "60 30 30", "1001,1002/10"},
		{"rollover, the last", "rollover", "60", "60 20 30", "1001/30 1002/30"},
		{"sequence", "sequence", "10", "60 30", "1001/30"},
		{"nobody left", "simultaneous", "10", "60", ""},
	} {
		cfg := ringTimesConfig(tc.strategy, tc.limit, tc.members)
		cfg.Extensions[0].Vars = map[string]string{"do_not_disturb": "true"}
		if got := rings(t, cfg, "no-answer"); got != tc.want {
			t.Errorf("%s: rings %q, want %q", tc.name, got, tc.want)
		}
	}
	// The timeout of a member who is left out is not the rollover's.
	cfg := ringTimesConfig("rollover", "60", "20 20 60")
	cfg.Extensions[2].Vars = map[string]string{"do_not_disturb": "true"}
	if got := rings(t, cfg, "no-answer"); got != "1000/20 1001/20" {
		t.Errorf("rollover: rings %q", got)
	}
}

func TestFollowMeOfMemberSetToZero(t *testing.T) {
	cfg := ringTimesConfig("simultaneous", "30", "0 20")
	cfg.RingGroups[0].FollowFollowMe = true
	cfg.FollowMes = []model.FollowMe{{UUID: "f", DomainUUID: "d1", Extension: "1000", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "12165550101", TimeoutSec: "15"}}}}
	if got := body(rinterp(cfg).RunVoice(destCall("600"), "")); strings.Contains(got, "12165550101") || !strings.Contains(got, "sip:1001@") {
		t.Errorf("rings %s", got)
	}
}

func TestOfflineMemberIsReplaced(t *testing.T) {
	config := func(strategy, limit, members, to string) *model.Config {
		cfg := ringTimesConfig(strategy, limit, members)
		cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "x1009", DomainUUID: "d1", Extension: "1009", Enabled: true})
		cfg.Extensions[0].Vars = map[string]string{"forward_user_not_registered_enabled": "true", "forward_user_not_registered_destination": to}
		return cfg
	}
	for _, tc := range []struct {
		name string
		cfg  *model.Config
		want string
	}{
		{"sequence", config("sequence", "30", "20 30", "1009"), "1000/20 1009/20 1001/30"},
		{"one member", config("simultaneous", "30", "20", "1009"), "1000/20 1009/20"},
		{"no destination", config("sequence", "30", "20 30", ""), "1000/20 1001/30"},
		{"rollover counts it once", config("rollover", "60", "30 30 30", "1009"), "1000/30 1009/30 1001/30"},
		{"together", config("simultaneous", "30", "20 30", "1009"), "1000,1001/30"},
	} {
		if got := rings(t, tc.cfg, "no-answer:480", "no-answer"); got != tc.want {
			t.Errorf("%s: rings %q, want %q", tc.name, got, tc.want)
		}
	}
	// Online, but nobody answers: no replacement.
	if got := rings(t, config("sequence", "30", "20 30", "1009"), "no-answer:487"); got != "1000/20 1001/30" {
		t.Errorf("online: rings %q", got)
	}
	// The replacement's own forwarding is followed where the group is set to.
	cfg := config("sequence", "30", "20", "1009")
	cfg.RingGroups[0].FollowForwards = true
	cfg.Extensions[2].ForwardEnabled, cfg.Extensions[2].ForwardDest = true, "1001"
	if got := rings(t, cfg, "no-answer:480", "no-answer"); got != "1000/20 1001/20" {
		t.Errorf("forwarded: rings %q", got)
	}
}
