package runtime

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestSkippedAppLuaCommandsAreNamed(t *testing.T) {
	got := SkippedActions([]model.Dialplan{dp("911", "d", "1",
		detail("0", "action", "lua", "app.lua emergency 1", ""),
		detail("0", "action", "lua", "app.lua custom_one x", ""),
		detail("0", "action", "lua", "app.lua custom_two", ""),
		detail("0", "action", "lua", "own.lua x", ""))})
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
