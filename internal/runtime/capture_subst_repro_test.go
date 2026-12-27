package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func runSingleDialplan(t *testing.T, details []model.DialplanDetail) string {
	t.Helper()
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp1", DomainUUID: "d1", Name: "d", Context: "public", Order: "10", Enabled: true,
			Details: details,
		}},
	}
	in := New(cfg)
	in.BaseURL = "https://rt.example.com"
	c := &Call{
		CallSid: "CA-cap", DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: "1000", CallerIDNumber: "+18029886911",
	}
	return string(in.RunVoice(c, ""))
}

func TestAntiActionDoesNotSubstituteCaptures(t *testing.T) {
	out := runSingleDialplan(t, []model.DialplanDetail{
		{Group: "0", Tag: "condition", Type: "destination_number", Data: `^9999$`, BreakOn: "never", Enabled: true},
		{Group: "0", Tag: "anti-action", Type: "set", Data: "anti0=$0", Enabled: true},
		{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/should-not-play.wav", Enabled: true},
		{Group: "1", Tag: "condition", Type: "destination_number", Data: `^1000$`, Enabled: true},
		{Group: "1", Tag: "action", Type: "playback", Data: "https://cdn.example/anti/${anti0}.wav", Enabled: true},
	})
	// FreeSWITCH passes anti-action data verbatim (no switch_perform_substitution),
	// so anti0 becomes the literal string "$0", not "".
	if !strings.Contains(out, "https://cdn.example/anti/$0.wav") {
		t.Fatalf("anti-action $0 was rewritten before execution; TwiML: %s", out)
	}
}

func TestActionWithoutParenRegexDoesNotSubstituteDollarRefs(t *testing.T) {
	out := runSingleDialplan(t, []model.DialplanDetail{
		{Group: "0", Tag: "condition", Type: "destination_number", Data: `^1000$`, Enabled: true},
		{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/cap/$0-$1.wav", Enabled: true},
	})
	// FreeSWITCH substitutes $0/$1 in action data only when the condition's
	// expression contains '(' (switch_perform_substitution guard).
	if !strings.Contains(out, "https://cdn.example/cap/$0-$1.wav") {
		t.Fatalf("$0/$1 substituted despite no '(' in regex; TwiML: %s", out)
	}
}

func TestActionWithParenRegexStillSubstitutes(t *testing.T) {
	out := runSingleDialplan(t, []model.DialplanDetail{
		{Group: "0", Tag: "condition", Type: "destination_number", Data: `^(1000)$`, Enabled: true},
		{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/cap/$1.wav", Enabled: true},
	})
	if !strings.Contains(out, "https://cdn.example/cap/1000.wav") {
		t.Fatalf("capture $1 was not substituted for pattern with '(': %s", out)
	}
}
