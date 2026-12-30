package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestOptionCaptures(t *testing.T) {
	for expr, want := range map[string]string{
		`^9(\d)$`:       "transfer 1007 XML a", // the group
		`^(?:9)\d$`:     "transfer 100 XML a",  // a parenthesis, no group
		`^(?:9)(\d)?7$`: "transfer 100 XML a",  // a group that took no part
		`^9\d$`:         "transfer 100$1 XML a",
		`^9[(]?\d$`:     "transfer 100 XML a",
	} {
		app, data, ok := vmOption(model.VoicemailOption{Digits: expr, Action: "menu-exec-app", Param: "transfer 100$1 XML a"}, "97")
		if got := app + " " + data; !ok || got != want {
			t.Errorf("mailbox option %s: %q, want %q", expr, got, want)
		}
	}

	cfg := ivrCfg()
	cfg.IVRMenus[0].Options = []model.IVRMenuOption{
		{Digits: `^(?:9)7$`, Action: "menu-exec-app", Param: "transfer 1000$1 XML pbx.example.com"}}
	c := destCall("8200")
	in := rinterp(cfg)
	in.RunVoice(c, "")
	got := body(in.RunIVRDigits(c, "m1", "97"))
	if !strings.Contains(got, "transfer_to=1000<") {
		t.Errorf("menu option: %s", got)
	}
}
