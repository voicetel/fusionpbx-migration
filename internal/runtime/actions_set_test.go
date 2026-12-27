package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func setTestConfig(actions ...string) *model.Config {
	rows := []model.DialplanDetail{detail("0", "condition", "destination_number", "^500$", "")}
	for _, a := range actions {
		rows = append(rows, detail("0", "action", "set", a, ""))
	}
	rows = append(rows, detail("0", "action", "playback", "http://cdn/${foo}.wav", ""))
	cfg := rcfg(dp("p", "public", "10", rows...))
	cfg.Domains[0].Settings = map[string]string{"foo": "domainval"}
	return cfg
}

func TestSetEmptyClearsAndUndefIsLiteral(t *testing.T) {
	for name, tc := range map[string]struct {
		actions []string
		want    string
	}{
		"empty removes the channel variable": {[]string{"foo=hello", "foo="}, "domainval"},
		"undef is a literal value":           {[]string{"foo=hello", "foo=_undef_"}, "_undef_"},
	} {
		t.Run(name, func(t *testing.T) {
			got := body(rinterp(setTestConfig(tc.actions...)).RunVoice(destCall("500"), ""))
			if want := "http://cdn/" + tc.want + ".wav"; !strings.Contains(got, want) {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

func TestTextCallerIDIsNotPresented(t *testing.T) {
	for value, want := range map[string]string{
		"_undef_":      "",
		"Unknown":      "",
		"anonymous":    `callerId="anonymous"`,
		"+12165550101": `callerId="+12165550101"`,
	} {
		t.Run(value, func(t *testing.T) {
			cfg := rcfg(dp("p", "public", "10",
				detail("0", "condition", "destination_number", "^500$", ""),
				detail("0", "action", "set", "effective_caller_id_number="+value, ""),
				detail("0", "action", "bridge", "sofia/gateway/gw/+18025550102", "")))
			got := body(rinterp(cfg).RunVoice(destCall("500"), ""))
			if !strings.Contains(got, "<Dial") || !strings.Contains(got, "18025550102") {
				t.Fatalf("no dial: %s", got)
			}
			if want == "" && strings.Contains(got, "callerId=") || !strings.Contains(got, want) {
				t.Errorf("got %s, want %q", got, want)
			}
		})
	}
}

// TestClampTimeout pins the FS ring seconds → VoiceML <Dial timeout>
// conversion: VoiceML adds Twilio's five-second grace to the attribute, so
// the runtime emits max(1, N-5); ring times below 6 s cannot be reproduced
// (XML 1 is the platform floor and rings 6 s), and XML caps at 600
// (605 s of ringing).
func TestClampTimeout(t *testing.T) {
	for _, tc := range []struct{ ring, want int }{
		{0, 55}, // unset: the switch's 60 s default, minus the grace
		{1, 1},  // the platform floor: XML 1 rings 6 s, not 1 s
		{4, 1},  // below the floor
		{5, 1},  // 5 s: still the floor
		{6, 1},  // exact from here on: XML = N-5
		{8, 3},
		{30, 25},
		{60, 55},
		{600, 595},
		{605, 600},
		{610, 600}, // the XML cap: 605 s of ringing
	} {
		if got := clampTimeout(tc.ring); got != tc.want {
			t.Errorf("clampTimeout(%d) = %d, want %d", tc.ring, got, tc.want)
		}
	}
}
