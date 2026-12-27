package runtime

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

const newGreeting = "https://api.example/Recordings/REgreeting"

// advancedMenu opens the advanced menu of mailbox 1000. record posts the
// result of the <Record> of a greeting.
func advancedMenu(t *testing.T, in *Interpreter) (press, record func(string) string) {
	t.Helper()
	press, _ = checkMail(in)
	if got := press("5"); !strings.Contains(got, "To change your pin number, press 6.") {
		t.Fatalf("no advanced menu: %s", got)
	}
	return press, func(audio string) string {
		return body(in.must(Request{Endpoint: EndpointVM, Call: vmCallerCall("*97", "1000"), Query: url.Values{}, Digits: "#", RecordingSid: "REgreeting", RecordingURL: audio, RecordingDuration: "4"}))
	}
}

func greeted(in *Interpreter) string {
	c := vmDepositCall()
	c.CallSid = "CAgreeted" // beside the call in the menu
	defer in.DropSession(c.CallSid)
	return body(in.RunVoice(c, ""))
}

func hears(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("no %q in %s", want, got)
	}
}

func TestAdvancedMenuPIN(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	start := func() *Interpreter {
		in := vmInterp(t, vmDepositConfig(nil))
		if err := in.UseStateFile(state); err != nil {
			t.Fatal(err)
		}
		return in
	}
	in := start()
	press, _ := advancedMenu(t, in)
	hears(t, press("6"), "enter your new pin number")
	hears(t, press(""), "at least 1 digit") // timeout does not clear the PIN
	hears(t, press("7"), "changed to 7.")   // 1 digit is accepted with complexity off, as change_password.lua
	hears(t, press("6"), "enter your new pin number")
	hears(t, press("8642"), "changed to 8 6 4 2.")
	hears(t, press("0"), "You have 0 new messages.")

	in = start() // after a restart
	c := vmCallerCall("*97", "1000")
	in.RunVoice(c, "")
	hears(t, body(in.RunVoicemailDigits(c, "1234")), "Authentication failed.")
	hears(t, body(in.RunVoicemailDigits(c, "8642")), "You have 0 new messages.")
	if in.snap().cfg.Voicemails[0].Password != "1234" {
		t.Error("the migrated mailbox was changed")
	}
}

func TestAdvancedMenuPINNotTaken(t *testing.T) {
	in := vmInterp(t, vmDepositConfig(func(c *model.Config) {
		c.Domains[0].Settings = map[string]string{"voicemail/password_complexity/boolean": "true", "voicemail/password_min_length/numeric": "4"}
	}))
	press, _ := advancedMenu(t, in)
	press("6")
	hears(t, press("864"), "at least 4 digits")
	hears(t, press("8111"), "not secure")
	got := press("9345")
	hears(t, got, "was not changed")
	hears(t, got, "press 6")
	press("6")
	hears(t, press("9876"), "changed to 9 8 7 6.") // as change_password.lua
}

func TestAdvancedMenuRecordGreeting(t *testing.T) {
	in := vmInterp(t, vmDepositConfig(nil))
	press, record := advancedMenu(t, in)
	press("1")
	hears(t, press("0"), "Invalid greeting number.")
	hears(t, press("3"), `<Record maxLength="90" timeout="3" playBeep="true" action=`)
	hears(t, record(""), "To record a greeting, press 1.") // nothing recorded

	press("1")
	press("3")
	hears(t, record(newGreeting), "To save the recording, press 2.")
	hears(t, press("1"), "<Play>"+newGreeting+"</Play>")
	if strings.Contains(greeted(in), newGreeting) {
		t.Error("in use before it was saved")
	}
	hears(t, press("3"), "<Record ")
	record(newGreeting)
	hears(t, press("2"), "Greeting saved.")
	hears(t, greeted(in), "<Play>"+newGreeting+"</Play>")

	// The default greeting, and back.
	press("2")
	hears(t, press("4"), "Invalid greeting number.")
	hears(t, press("0"), "Greeting 0 selected.")
	hears(t, greeted(in), "The person at extension")
	press("2")
	hears(t, press("3"), "<Play>"+newGreeting+"</Play>")
	hears(t, greeted(in), "<Play>"+newGreeting+"</Play>")

	// A deleted or an abandoned recording changes nothing.
	const other = "https://api.example/Recordings/REother"
	for _, end := range []string{"7", "*"} {
		press("1")
		press("3")
		record(other)
		press(end)
	}
	hears(t, greeted(in), newGreeting)
}

func TestAdvancedMenuEnds(t *testing.T) {
	press, _ := advancedMenu(t, vmInterp(t, vmDepositConfig(nil)))
	press("9")
	press("")
	hears(t, press("9"), "To record a greeting, press 1.") // third invalid key asks again
	hears(t, press("9"), "<Hangup/>")                      // fourth ends the call
}
