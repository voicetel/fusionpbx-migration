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
