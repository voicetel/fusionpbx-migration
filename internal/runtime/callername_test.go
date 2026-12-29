package runtime

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// nameOf is the callerDisplayName of the document's <Dial>, "-" without one.
func nameOf(t *testing.T, doc string) string {
	t.Helper()
	if !strings.Contains(doc, "<Dial") {
		t.Fatalf("no <Dial>: %s", doc)
	}
	_, rest, ok := strings.Cut(doc, `callerDisplayName="`)
	if !ok {
		return "-"
	}
	name, _, _ := strings.Cut(rest, `"`)
	return name
}

func actions(data ...string) []model.DialplanDetail {
	out := []model.DialplanDetail{detail("0", "condition", "destination_number", "^700$", "")}
	for _, d := range data {
		app, arg, _ := strings.Cut(d, " ")
		out = append(out, detail("0", "action", app, arg, ""))
	}
	return out
}

func TestCallerNameOfABridge(t *testing.T) {
	const ring = "bridge user/1001@pbx.example.com"
	long := strings.Repeat("n", 255)
	for _, tt := range []struct {
		name string
		app  []string
		want string
	}{
		{"none set", []string{ring}, "-"},
		{"effective", []string{"set effective_caller_id_name=Front Desk", ring}, "Front Desk"},
		{"exported", []string{"set effective_caller_id_name=Front Desk", "export nolocal:origination_caller_id_name=Exported", ring}, "Exported"},
		{"of the leg", []string{"set effective_caller_id_name=Front Desk", "bridge [origination_caller_id_name=Leg]user/1001@pbx.example.com"}, "Leg"},
		{"no name", []string{"set effective_caller_id_name=_undef_", ring}, "-"},
		{"too short", []string{"set effective_caller_id_name=x", ring}, "-"},
		{"longest", []string{"set effective_caller_id_name=" + long, ring}, long},
		{"too long", []string{"set effective_caller_id_name=" + long + "n", ring}, "-"},
		{"control character", []string{"set effective_caller_id_name=Front\tDesk", ring}, "-"},
		{"hidden", []string{"set effective_caller_id_name=Front Desk", "privacy full", ring}, "-"},
		{"name hidden", []string{"set effective_caller_id_name=Front Desk", "privacy name", ring}, "-"},
		{"shown again", []string{"set effective_caller_id_name=Front Desk", "privacy name", "privacy off", ring}, "Front Desk"},
		{"beside a caller ID", []string{"set effective_caller_id_number=+18029886911", ring}, "Alice"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := pstnCall("700")
			c.CallerIDName = "Alice"
			c.From, c.CallerIDNumber = "+12083790911", "12083790911"
			in := rinterp(rcfg(dp("p", "pbx.example.com", "10", actions(tt.app...)...)))
			if got := nameOf(t, body(in.RunVoice(c, ""))); got != tt.want {
				t.Errorf("name = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCallerNameOfAConference(t *testing.T) {
	cfg := conferenceDialplan("700@default")
	c := destCall("700")
	c.Context = cfg.Dialplans[0].Context
	if doc := body(rinterp(cfg).RunVoice(c, "")); strings.Contains(doc, "callerDisplayName") {
		t.Errorf("a conference has a name: %s", doc)
	}
}

func TestCallerNameOfARingGroup(t *testing.T) {
	for _, tt := range []struct {
		name            string
		prefix, own     string
		caller, members string
		vars            map[string]string // of the calling extension, nil for a call from outside
		want            string
	}{
		{"plain", "", "", "Alice", "1001", nil, "-"},
		{"prefix", "Sales", "", "Alice", "1001", nil, "Sales#Alice"},
		{"prefix without a name", "Sales", "", "", "1001", nil, "Sales#18029886911"},
		{"prefix, outside member", "Sales", "", "Alice", "1001 12165285911", nil, "Sales#Alice"},
		{"group's name, inside", "", "Our Firm", "Alice", "1001", nil, "-"},
		{"group's name, outside", "", "Our Firm", "Alice", "1001 12165285911", nil, "Our Firm"},
		{"extension", "", "", "", "1001", map[string]string{"effective_caller_id_name": "Bob"}, "Bob"},
		{"extension with prefix", "Sales", "", "", "1001", map[string]string{"effective_caller_id_name": "Bob"}, "Sales#Bob"},
		{"extension, outside member", "Sales", "", "", "1001 12165285911",
			map[string]string{"effective_caller_id_name": "Bob", "outbound_caller_id_name": "Our Firm"}, "Our Firm"},
		{"extension without an outside name", "", "", "", "12165285911", map[string]string{"effective_caller_id_name": "Bob"}, "-"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := rcfg(dp("p", "pbx.example.com", "10", actions("set ring_group_uuid=rg", "lua app.lua ring_groups")...))
			rg := model.RingGroup{UUID: "rg", DomainUUID: "d1", Name: "Sales", Extension: "700", Strategy: "simultaneous",
				Enabled: true, CIDNamePrefix: tt.prefix, CallerIDName: tt.own}
			for _, m := range strings.Fields(tt.members) {
				rg.Destinations = append(rg.Destinations, model.RingGroupDestination{Number: m, TimeoutSec: "20"})
			}
			cfg.RingGroups = []model.RingGroup{rg}
			c := pstnCall("700")
			if tt.vars != nil {
				cfg.Extensions[0].Vars = tt.vars
				c = deviceCall(cfg, "700")
			}
			c.CallerIDName = tt.caller
			if got := nameOf(t, body(rinterp(cfg).RunVoice(c, ""))); got != tt.want {
				t.Errorf("name = %q, want %q", got, tt.want)
			}
		})
	}
}

// A <Dial> takes ten targets: every round of a larger group has the name.
func TestCallerNameInEachRound(t *testing.T) {
	cfg := rcfg(dp("p", "pbx.example.com", "10", actions("set ring_group_uuid=rg", "lua app.lua ring_groups")...))
	rg := model.RingGroup{UUID: "rg", DomainUUID: "d1", Extension: "700", Strategy: "simultaneous", Enabled: true, CIDNamePrefix: "Sales"}
	for i := range 11 {
		n := fmt.Sprint(1100 + i)
		cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "x" + n, DomainUUID: "d1", Extension: n, Enabled: true})
		rg.Destinations = append(rg.Destinations, model.RingGroupDestination{Number: n, TimeoutSec: "20"})
	}
	cfg.RingGroups = []model.RingGroup{rg}
	in, c := rinterp(cfg), pstnCall("700")
	c.CallerIDName = "Alice"
	if got := nameOf(t, body(in.RunVoice(c, ""))); got != "Sales#Alice" {
		t.Errorf("first round: %q", got)
	}
	out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, DialCallStatus: "no-answer", Query: map[string][]string{"seq": {"1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := nameOf(t, body(out)); got != "Sales#Alice" {
		t.Errorf("second round: %q", got)
	}
}

func TestCallerNameOfAQueue(t *testing.T) {
	c := newQueueCall(t, func(*model.Queue) {})
	// call_centers/app_defaults.php writes queue_cid_prefix into the dialplan.
	queue := &c.cfg.Dialplans[len(c.cfg.Dialplans)-1]
	queue.Details = slices.Insert(queue.Details, 1, detail("0", "action", "set", "effective_caller_id_name=Help#${caller_id_name}", ""))
	c.in = rinterp(c.cfg)
	c.call.CallerIDName = "Alice"
	got := c.start()
	c.want(t, "queue", got, "<Dial")
	if n := nameOf(t, got); n != "Help#Alice" {
		t.Errorf("name = %q", n)
	}
}
