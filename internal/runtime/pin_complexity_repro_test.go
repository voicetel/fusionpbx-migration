package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestPinChangeWithComplexityOffAcceptsOneDigitLikeFusionPBX(t *testing.T) {
	// change_password.lua: playAndGetDigits(1, 20, ...) and
	// if (password_complexity ~= "true") then valid_password = "true" then UPDATE v_voicemails.
	in := vmInterp(t, vmDepositConfig(func(c *model.Config) {
		c.Domains[0].Settings = map[string]string{"voicemail/password_complexity/boolean": "false"}
	}))
	press, _ := advancedMenu(t, in)
	hears(t, press("6"), "enter your new pin number")
	got := press("7")
	if strings.Contains(got, "at least") || strings.Contains(got, "was not changed") {
		t.Fatalf("1-digit PIN rejected with password_complexity off (%s); change_password.lua saves it", got)
	}
	// Confirm by logging in with the new 1-digit PIN after restart.
	c := vmCallerCall("*97", "1000")
	in.RunVoice(c, "")
	hears(t, body(in.RunVoicemailDigits(c, "7")), "You have 0 new messages.")
}
