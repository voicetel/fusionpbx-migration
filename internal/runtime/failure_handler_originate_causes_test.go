package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A failover bridge whose first leg was busy and whose last leg was not
// answered: failure_handler.lua turns it into USER_BUSY from the first
// originate_causes entry, so the busy forward wins over no-answer.
func TestFailureHandlerUsesFirstOriginateCause(t *testing.T) {
	cfg := rcfg(stock(t, "10", forwardVars), stock(t, "890", stockLocalExtension), stock(t, "900", `<extension name="after">
	<condition field="destination_number" expression="^10">
		<action application="playback" data="http://cdn/after.wav"/>
	</condition>
</extension>`))
	cfg.Dialplans = []model.Dialplan{dp("failover", "public", "10",
		detail("0", "condition", "destination_number", "^1000$", ""),
		detail("0", "action", "set", "dialed_extension=1000", ""),
		detail("0", "action", "set", "continue_on_fail=true", ""),
		detail("0", "action", "set", "forward_busy_enabled=true", ""),
		detail("0", "action", "set", "forward_busy_destination=1001", ""),
		detail("0", "action", "set", "forward_no_answer_enabled=true", ""),
		detail("0", "action", "set", "forward_no_answer_destination=1002", ""),
		detail("0", "action", "set", "hangup_after_bridge=true", ""),
		detail("0", "action", "bridge", "user/1000@pbx.example.com|18025550102", ""),
		detail("0", "action", "lua", "app.lua failure_handler", ""),
	), stock(t, "900", `<extension name="after">
	<condition field="destination_number" expression="^10">
		<action application="playback" data="http://cdn/after.wav"/>
	</condition>
</extension>`)}
	in, c := rinterp(cfg), destCall("1000")

	first := body(in.RunVoice(c, ""))
	if !strings.Contains(first, "<Sip>sip:1000@pbx.example.com</Sip>") {
		t.Fatalf("first leg: %s", first)
	}
	second := body(dialed(in, c, "seq=1", "busy"))
	if !strings.Contains(second, "<Number>+18025550102</Number>") {
		t.Fatalf("failover leg: %s", second)
	}
	final := body(dialed(in, c, "seq=2", "no-answer"))
	if !strings.Contains(final, "transfer_to=1001") || strings.Contains(final, "transfer_to=1002") {
		t.Fatalf("busy forward lost: %s", final)
	}
}

// The list covers all bridges of the call: once a first extension was busy, a
// second one that does not answer counts as busy as well. An answered bridge
// is listed too, and then the last cause decides.
func TestOriginateCausesCoverTheCall(t *testing.T) {
	for first, want := range map[string]string{"busy": "transfer_to=1002", "completed": "transfer_to=1003"} {
		cfg := rcfg(dp("two bridges", "public", "10",
			detail("0", "condition", "destination_number", "^1000$", ""),
			detail("0", "action", "set", "continue_on_fail=true", ""),
			detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
			detail("0", "action", "set", "dialed_extension=1001", ""),
			detail("0", "action", "set", "forward_busy_enabled=true", ""),
			detail("0", "action", "set", "forward_busy_destination=1002", ""),
			detail("0", "action", "set", "forward_no_answer_enabled=true", ""),
			detail("0", "action", "set", "forward_no_answer_destination=1003", ""),
			detail("0", "action", "bridge", "user/1001@pbx.example.com", ""),
			detail("0", "action", "lua", "app.lua failure_handler", "")))
		in, c := rinterp(cfg), destCall("1000")
		in.RunVoice(c, "")
		dialed(in, c, "seq=1", first)
		if got := body(dialed(in, c, "seq=2", "no-answer")); !strings.Contains(got, want) {
			t.Errorf("first bridge %s: got %s, want %s", first, got, want)
		}
	}
}
