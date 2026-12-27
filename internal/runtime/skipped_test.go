package runtime

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestSkippedAppLuaCommandsAreNamed(t *testing.T) {
	got := SkippedActions(&model.Config{Dialplans: []model.Dialplan{dp("911", "d", "1",
		detail("0", "action", "lua", "app.lua emergency 1", ""),
		detail("0", "action", "lua", "app.lua custom_one x", ""),
		detail("0", "action", "lua", "app.lua custom_two", ""),
		detail("0", "action", "lua", "own.lua x", ""))}})
	want := []string{"lua app.lua custom_one", "lua app.lua custom_two", "lua app.lua emergency", "lua own.lua"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, w := range want {
		if got[i].Name != w || (got[i].Missing == "a script the runtime does not know") == (w == "lua app.lua emergency") {
			t.Errorf("%d: %+v, want %s", i, got[i], w)
		}
	}
}

func TestSkippedActionsOfOptionsAndDestinations(t *testing.T) {
	cfg := &model.Config{
		IVRMenus: []model.IVRMenu{{Name: "main", Options: []model.IVRMenuOption{
			{Digits: "1", Action: "menu-exec-app", Param: "fifo sales in"},
			{Digits: "2", Action: "menu-exec-app", Param: "transfer 1000 XML d"},
			{Digits: "3", Action: "menu-top"},
			{Digits: "4", Action: "menu-say-phrase", Param: "x"},
			{Digits: "5"},
			{Digits: "6", Action: "phrase", Param: "x"},
		}}},
		CallFlows: []model.CallFlow{{Name: "night", FirstDestApp: "lua", FirstDestData: "own.lua x",
			AltDestApp: "bridge", AltDestData: "group/sales"}},
		RingGroups: []model.RingGroup{{Name: "all"}, {Name: "sales", TimeoutApp: "fifo", TimeoutData: "x in"}},
	}
	var got []string
	for _, s := range SkippedActions(cfg) {
		got = append(got, s.Name+": "+strings.Join(s.UsedBy, ", "))
	}
	want := []string{
		`fifo: IVR menu "main" option "1", ring group "sales" timeout destination`,
		`lua own.lua: call flow "night" destination`,
		`menu-say-phrase: IVR menu "main" option "4"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestUnresolvedCalls(t *testing.T) {
	first := dp("a", "public", "10",
		detail("0", "condition", "${sofia_contact */${destination_number}@${domain_name}}", "^error", ""),
		detail("0", "condition", "${user_exists id 1 d}", "${group_call(x@y)}", ""),
		detail("0", "action", "set", "x=${regex(${db(select/r/k)}|a|b)} ${strftime(%H)} ${caller_id_number:-10}", ""),
		detail("0", "action", "set", "y=${unclosed(", ""),
		detail("0", "action", "bridge", "${sofia_contact(1000@${domain_name})}", ""),
		detail("0", "action", "fifo", "${fifo_member(x)}", ""))
	off := dp("off", "public", "20", detail("0", "action", "set", "x=${curl(x)}", ""))
	off.Enabled = false
	first.Name = "a"
	cfg := &model.Config{Dialplans: []model.Dialplan{first, off},
		IVRMenus: []model.IVRMenu{{Name: "main", Options: []model.IVRMenuOption{
			{Digits: "1", Action: "menu-exec-app", Param: "transfer ${db(select/r/k)} XML d"}}}}}
	var got []string
	for _, s := range UnresolvedCalls(cfg) {
		got = append(got, s.Name+": "+strings.Join(s.UsedBy, ", "))
	}
	want := []string{`db: IVR menu "main" option "1", dialplan "a"`, `group_call: dialplan "a"`, `sofia_contact: dialplan "a"`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// What the report calls evaluated is.
func TestEvaluatedAPIs(t *testing.T) {
	in := rinterp(rcfg())
	e := in.newExec(in.snap(), &Session{sessionState: sessionState{CallSid: "CA1"}}, destCall("1"), true)
	for name := range evaluatedAPIs {
		args := "a b c"
		switch name {
		case "strepoch":
			args = ""
		case "uuid_record":
			args = "CA1 start x"
		}
		if _, ok := e.vars.api(name, args); !ok {
			t.Errorf("%s is not evaluated", name)
		}
	}
	if _, ok := e.vars.api("db", "1"); ok {
		t.Error("db is evaluated: add it to evaluatedAPIs")
	}
}
