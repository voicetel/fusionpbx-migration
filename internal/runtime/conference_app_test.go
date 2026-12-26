package runtime

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// conferenceDialplan is what FusionPBX's conference_edit.php writes.
func conferenceDialplan(data string, more ...model.DialplanDetail) *model.Config {
	details := []model.DialplanDetail{
		detail("0", "condition", "destination_number", "^3100$", ""),
		detail("0", "action", "answer", "", ""),
		detail("0", "action", "set", "conference_extension=3100", ""),
	}
	details = append(details, more...)
	return rcfg(dp("room", "public", "333", append(details,
		detail("0", "action", "conference", data, ""),
		detail("0", "action", "playback", "https://cdn.example.com/after.wav", ""))...))
}

func TestConferenceAppPIN(t *testing.T) {
	cfg := conferenceDialplan("3100@pbx.example.com@default+4711+flags{'mute'}")
	enter := func(in *Interpreter, seq int, digits string) string {
		return body(cb(in, EndpointConfPIN, destCall("3100"), fmt.Sprintf("seq=%d", seq), digits))
	}

	in := rinterp(cfg)
	got := body(in.RunVoice(destCall("3100"), ""))
	if strings.Contains(got, "<Conference") || !strings.Contains(got, `numDigits="4"`) || !strings.Contains(got, "/confpin?seq=1") {
		t.Fatalf("the PIN must be asked for: %s", got)
	}
	if got = enter(in, 1, "4712"); strings.Contains(got, "<Conference") || !strings.Contains(got, "<Gather") {
		t.Fatalf("a wrong PIN asks again: %s", got)
	}
	if got = enter(in, 2, "4711"); !strings.Contains(got, `<Conference muted="true">pbx-example-com--3100</Conference>`) {
		t.Fatalf("the right PIN joins: %s", got)
	}

	// Without a valid PIN the caller never gets in and the dialplan goes on.
	in = rinterp(cfg)
	in.RunVoice(destCall("3100"), "")
	for seq, digits := range []string{"", "471"} {
		if got = enter(in, seq+1, digits); strings.Contains(got, "<Conference") || !strings.Contains(got, "<Gather") {
			t.Fatalf("PIN %q asks again: %s", digits, got)
		}
	}
	if got = enter(in, 3, "47111"); strings.Contains(got, "<Conference") || strings.Contains(got, "<Gather") || !strings.Contains(got, "after.wav") {
		t.Fatalf("the third wrong PIN ends the application: %s", got)
	}

	// A callback of an earlier prompt does not count.
	in = rinterp(cfg)
	in.RunVoice(destCall("3100"), "")
	if got = enter(in, 7, "4711"); strings.Contains(got, "<Conference") {
		t.Fatalf("stale callback joined: %s", got)
	}
}

func TestConferenceAppModeratorPIN(t *testing.T) {
	cfg := conferenceDialplan("3100@pbx.example.com@default+11+flags{wait-mod}",
		detail("0", "action", "set", "conference_moderator_pin=2222", ""))
	for pin, start := range map[string]string{"11": "false", "2222": "true"} {
		in := rinterp(cfg)
		if got := body(in.RunVoice(destCall("3100"), "")); !strings.Contains(got, `numDigits="4"`) {
			t.Fatalf("prompt: %s", got)
		}
		got := body(cb(in, EndpointConfPIN, destCall("3100"), "seq=1", pin))
		if strings.Count(got, "startConferenceOnEnter") != 1 || !strings.Contains(got, `startConferenceOnEnter="`+start+`"`) {
			t.Fatalf("PIN %s: %s", pin, got)
		}
	}
}

func TestParseConference(t *testing.T) {
	for data, want := range map[string]conferenceData{
		"3100@pbx.example.com@default+flags{''}":               {Room: "3100"},
		"3100@pbx.example.com@default+4711+flags{'moderator'}": {Room: "3100", PIN: "4711", Flags: []string{"moderator"}},
		"3100@default+flags{mute|endconf}":                     {Room: "3100", Flags: []string{"mute", "endconf"}},
		"3100+4711+flags{Mute,endconf}":                        {Room: "3100", PIN: "4711", Flags: []string{"mute", "endconf"}},
		// One quoted string is one flag, which FreeSWITCH does not know.
		"3100@default+flags{'mute|endconf'}": {Room: "3100", Flags: []string{"mute|endconf"}},
		"3100":                               {Room: "3100"},
		"@default":                           {},
	} {
		got := parseConference(data)
		if got.Room != want.Room || got.PIN != want.PIN || !slices.Equal(got.Flags, want.Flags) {
			t.Errorf("%s: %+v, want %+v", data, got, want)
		}
	}
}
