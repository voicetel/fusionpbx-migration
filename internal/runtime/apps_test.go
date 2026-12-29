package runtime

import (
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

const (
	stockConfXfer = `<extension name="conf-xfer">
	<condition field="destination_number" expression="^conf_enter_number$" break="on-true">
		<action application="read" data="2 11 'tone_stream://%(10000,0,350,440)' target_num 30000 #"/>
		<action application="execute_extension" data="conf_bridge_${target_num} XML conf-xfer@${domain_name}"/>
	</condition>
	<condition field="destination_number" expression="^conf_bridge_(\d{2,7})$" break="on-true">
		<action application="set" data="continue_on_fail=true"/>
		<action application="bridge" data="user/$1@${domain_name}"/>
		<action application="execute_extension" data="conf_enter_number  XML conf-xfer@${domain_name}"/>
	</condition>
	<condition field="destination_number" expression="^conf_bridge_" break="on-true">
		<action application="playback" data="http://cdn/invalid.wav"/>
		<action application="execute_extension" data="conf_enter_number XML conf-xfer@${domain_name}"/>
	</condition>
</extension>`
	stockClock = `<extension name="talking clock date and time">
	<condition field="destination_number" expression="^\*9172$">
		<action application="answer"/>
		<action application="say" data="${default_language} CURRENT_DATE_TIME pronounced ${strepoch()}"/>
		<action application="hangup"/>
	</condition>
</extension>`
	forwardVars = `<extension name="user_exists" continue="true">
	<condition field="" expression="" break="">
		<action application="set" data="user_exists=${user_exists id ${destination_number} ${domain_name}}" inline="true"/>
	</condition>
	<condition field="${user_exists}" expression="^true$" break="">
		<action application="set" data="forward_busy_enabled=${user_data ${destination_number}@${domain_name} var forward_busy_enabled}" inline="true"/>
		<action application="set" data="forward_busy_destination=${user_data ${destination_number}@${domain_name} var forward_busy_destination}" inline="true"/>
		<action application="set" data="forward_no_answer_enabled=${user_data ${destination_number}@${domain_name} var forward_no_answer_enabled}" inline="true"/>
		<action application="set" data="forward_no_answer_destination=${user_data ${destination_number}@${domain_name} var forward_no_answer_destination}" inline="true"/>
		<action application="set" data="forward_user_not_registered_enabled=${user_data ${destination_number}@${domain_name} var forward_user_not_registered_enabled}" inline="true"/>
		<action application="set" data="forward_user_not_registered_destination=${user_data ${destination_number}@${domain_name} var forward_user_not_registered_destination}" inline="true"/>
	</condition>
</extension>`
)

func inContext(p model.Dialplan, context string) model.Dialplan {
	p.Context = context
	return p
}

// dialed posts a <Dial> result with a raw query string.
func dialed(in *Interpreter, c *Call, query, status string) []byte {
	q, _ := url.ParseQuery(query)
	return in.must(Request{Endpoint: EndpointDial, Call: c, Query: q, DialCallStatus: status})
}

func TestReadAndExecuteExtension(t *testing.T) {
	const context = "conf-xfer@pbx.example.com"
	in := rinterp(rcfg(inContext(stock(t, "250", stockConfXfer), context)))
	c := destCall("conf_enter_number")
	c.Context = context
	got := body(in.RunVoice(c, ""))
	want := `<Response><Gather numDigits="11" timeout="30" finishOnKey="#" actionOnEmptyResult="true" input="dtmf" action="https://rt.example.com/domain/d1/read?seq=1" method="POST"><Play>tone_stream://%(10000,0,350,440)</Play></Gather>` +
		`<Redirect>https://rt.example.com/domain/d1/read?seq=1</Redirect></Response>`
	if got != want {
		t.Fatalf("read:\n%s\nwant\n%s", got, want)
	}
	// Too few digits for an extension: the prompt says so and asks again.
	got = body(cb(in, EndpointRead, c, "seq=1", "9"))
	if !strings.Contains(got, "<Play>http://cdn/invalid.wav</Play><Gather") || !strings.Contains(got, "seq=2") {
		t.Fatalf("invalid number: %s", got)
	}
	got = body(cb(in, EndpointRead, c, "seq=2", "1001"))
	if !strings.Contains(got, "<Sip>sip:1001@pbx.example.com</Sip>") {
		t.Fatalf("number not dialed: %s", got)
	}
	// The extension goes on after its bridge, and asks for the next number.
	if got = body(dialed(in, c, "seq=3", "busy")); !strings.Contains(got, "<Gather") {
		t.Fatalf("not asked again: %s", got)
	}
	if got = body(cb(in, EndpointRead, c, "seq=1", "1001")); !strings.Contains(got, "<Hangup") {
		t.Errorf("stale digits accepted: %s", got)
	}
}

func TestReadResult(t *testing.T) {
	for _, tc := range []struct{ data, digits, attrs, want string }{
		{"4 4 silence pin 100 #", "1234", `numDigits="4" timeout="1"`, "1234-success"},
		{"4 4 silence pin 5500 #", "12", `timeout="6"`, "12-failure"},
		{"0 0 http://cdn/ask.wav pin 5000 =*", "", `numDigits="1" timeout="5" finishOnKey="*"`, "-failure"},
		{"1 9 silence pin 5000 none", "12", `finishOnKey=""`, "12-timeout"},
	} {
		in := rinterp(rcfg(dp("p", "public", "10",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "set", "pin=old", ""),
			detail("0", "action", "read", tc.data, ""),
			detail("0", "action", "playback", "http://cdn/${pin}-${read_result}.wav", ""))))
		c := destCall("500")
		if got := body(in.RunVoice(c, "")); !strings.Contains(got, tc.attrs) || strings.Contains(got, "ask.wav") != strings.Contains(tc.data, "ask.wav") {
			t.Errorf("read %q: %s", tc.data, got)
		}
		if got := body(cb(in, EndpointRead, c, "seq=1", tc.digits)); !strings.Contains(got, "http://cdn/"+tc.want+".wav") {
			t.Errorf("read %q with %q: %s, want %s", tc.data, tc.digits, got, tc.want)
		}
	}
}

func TestExecuteExtensionReturnsAndEnds(t *testing.T) {
	in := rinterp(rcfg(
		dp("main", "public", "10",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "execute_extension", "sub", ""),
			detail("0", "action", "execute_extension", "missing", ""),
			detail("0", "action", "playback", "http://cdn/back-${destination_number}.wav", "")),
		dp("sub", "public", "20",
			detail("0", "condition", "destination_number", "^sub$", ""),
			detail("0", "action", "playback", "http://cdn/sub.wav", "")),
		dp("loop", "public", "30",
			detail("0", "condition", "destination_number", "^loop$", ""),
			detail("0", "action", "execute_extension", "loop", ""),
			detail("0", "action", "execute_extension", "loop", ""))))
	if got := body(in.RunVoice(destCall("500"), "")); !strings.Contains(got, "<Play>http://cdn/sub.wav</Play><Play>http://cdn/back-500.wav</Play>") {
		t.Errorf("got %s", got)
	}
	c := destCall("loop")
	c.CallSid = "CA-loop"
	if got := body(in.RunVoice(c, "")); !strings.Contains(got, "<Hangup") {
		t.Errorf("endless extension: %s", got)
	}
}

func TestExecuteExtensionKeepsInnerContextForActions(t *testing.T) {
	in := rinterp(rcfg(
		dp("main", "public", "10",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "execute_extension", "sub XML other", ""),
			detail("0", "action", "playback", "http://cdn/back-${destination_number}-${context}.wav", "")),
		dp("sub", "other", "20",
			detail("0", "condition", "destination_number", "^sub$", ""),
			detail("0", "action", "playback", "http://cdn/in-${destination_number}-${context}.wav", ""))))
	got := body(in.RunVoice(destCall("500"), ""))
	if !strings.Contains(got, "<Play>http://cdn/in-sub-other.wav</Play>") ||
		!strings.Contains(got, "<Play>http://cdn/back-500-public.wav</Play>") {
		t.Errorf("execute_extension context: %s", got)
	}
}

// A blocking inner application (read) resumes with the inner destination and
// context until its extension's actions are finished.
func TestExecuteExtensionKeepsInnerContextAcrossCallback(t *testing.T) {
	in := rinterp(rcfg(
		dp("main", "public", "10",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "execute_extension", "sub XML other", ""),
			detail("0", "action", "playback", "http://cdn/back-${destination_number}-${context}.wav", "")),
		dp("sub", "other", "20",
			detail("0", "condition", "destination_number", "^sub$", ""),
			detail("0", "action", "read", "1 1 silence got 1000 #", ""),
			detail("0", "action", "playback", "http://cdn/in-${destination_number}-${context}.wav", ""))))
	c := destCall("500")
	if got := body(in.RunVoice(c, "")); !strings.Contains(got, "/domain/d1/read?seq=1") {
		t.Fatalf("inner read did not prompt: %s", got)
	}
	got := body(cb(in, EndpointRead, c, "seq=1", "1"))
	if !strings.Contains(got, "<Play>http://cdn/in-sub-other.wav</Play>") ||
		!strings.Contains(got, "<Play>http://cdn/back-500-public.wav</Play>") {
		t.Errorf("after inner read callback: %s", got)
	}
}

func TestFailureHandlerForwards(t *testing.T) {
	for _, tc := range []struct {
		name, vars, status, sip, want string
	}{
		{"busy", "forward_busy_enabled=true forward_busy_destination=1001", "busy", "486", "transfer_to=1001<"},
		{"busy without a destination", "forward_busy_enabled=true", "busy", "486", "<Hangup"},
		{"busy, forwarding off", "forward_busy_destination=1001", "busy", "486", "after.wav"},
		{"declined", "forward_busy_enabled=true forward_busy_destination=1001", "busy", "603", "after.wav"},
		{"forbidden with call reject hangup", "hangup_on_call_reject=true", "busy", "403", "<Hangup"},
		{"no answer", "forward_no_answer_enabled=true forward_no_answer_destination=1001", "no-answer", "", "transfer_to=1001<"},
		{"not registered", "forward_user_not_registered_enabled=true forward_user_not_registered_destination=1001", "no-answer", "480", "transfer_to=1001<"},
		{"not registered, forwarding off", "forward_no_answer_enabled=true forward_no_answer_destination=1001", "no-answer", "480", "after.wav"},
		{"no answer is not unregistered", "forward_user_not_registered_enabled=true forward_user_not_registered_destination=1001", "no-answer", "", "after.wav"},
	} {
		cfg := rcfg(stock(t, "10", forwardVars), stock(t, "890", stockLocalExtension), stock(t, "900", `<extension name="after">
	<condition field="destination_number" expression="^10">
		<action application="playback" data="http://cdn/after.wav"/>
	</condition>
</extension>`))
		cfg.Extensions[0].Vars = map[string]string{}
		for _, v := range strings.Fields(tc.vars) {
			k, val, _ := strings.Cut(v, "=")
			cfg.Extensions[0].Vars[k] = val
		}
		in, c := rinterp(cfg), pstnCall("1000")
		in.RunVoice(c, "")
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, Query: url.Values{"seq": {"1"}}, DialCallStatus: tc.status, DialSipResponseCode: tc.sip})
		if err != nil || !strings.Contains(string(out), tc.want) {
			t.Errorf("%s: %s (%v), want %s", tc.name, out, err, tc.want)
		}
	}
}

func TestBusyForwardingLoopEnds(t *testing.T) {
	cfg := rcfg(stock(t, "10", forwardVars), stock(t, "890", stockLocalExtension))
	cfg.Extensions[0].Vars = map[string]string{"forward_busy_enabled": "true", "forward_busy_destination": "1000"}
	in, c := rinterp(cfg), pstnCall("1000")
	in.RunVoice(c, "")
	if got := body(dialed(in, c, "seq=1", "busy")); !strings.Contains(got, "transfer_to=1000<") {
		t.Fatalf("not forwarded: %s", got)
	}
	if got := body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=1000", "")); !strings.Contains(got, "sip:1000@") {
		t.Fatalf("not rung again: %s", got)
	}
	if got := body(dialed(in, c, "seq=2", "busy")); strings.Contains(got, "<Dial") {
		t.Errorf("forwarded to the same extension for ever: %s", got)
	}
}

func TestSay(t *testing.T) {
	cfg := rcfg(stock(t, "530", stockClock))
	cfg.Domains[0].Settings = map[string]string{"domain/time_zone/name": "America/New_York"}
	c := pstnCall("*9172")
	c.Now = time.Date(2026, 12, 26, 19, 5, 0, 0, time.UTC)
	if got := body(rinterp(cfg).RunVoice(c, "")); !strings.Contains(got, ">Saturday, December 26, 2026 at 2:05 PM</Say>") {
		t.Errorf("talking clock: %s", got)
	}
	for data, want := range map[string]string{
		"en CURRENT_DATE pronounced 1798311900":        ">Saturday, December 26, 2026</Say>",
		"en CURRENT_TIME pronounced 1798311900":        ">2:05 PM</Say>",
		"en NUMBER pronounced 1234":                    ">1234</Say>",
		"en number iterated 1234":                      ">1 2 3 4</Say>",
		"en TELEPHONE_NUMBER pronounced FEMININE 9119": ">9 1 1 9</Say>",
		"en NAME_SPELLED pronounced 'ab c'":            ">a b   c</Say>",
		"en CURRENCY pronounced 5":                     "<Response><Hangup",
		"en NUMBER":                                    "<Response><Hangup",
	} {
		cfg.Dialplans = []model.Dialplan{dp("p", "pbx.example.com", "10",
			detail("0", "condition", "destination_number", "", ""), detail("0", "action", "say", data, ""))}
		if got := body(rinterp(cfg).RunVoice(c, "")); !strings.Contains(got, want) {
			t.Errorf("say %q: %s, want %s", data, got, want)
		}
	}
}

func TestTransferWithLegFlag(t *testing.T) {
	for data, want := range map[string]string{
		"-bleg 600": "stay.wav",
		"-both":     "stay.wav",
		"-both 600": "transfer_to=600<",
		"600":       "transfer_to=600<",
	} {
		in := rinterp(rcfg(
			dp("p", "public", "10", detail("0", "condition", "destination_number", "^500$", ""),
				detail("0", "action", "transfer", data, ""), detail("0", "action", "playback", "http://cdn/stay.wav", ""))))
		if got := body(in.RunVoice(destCall("500"), "")); !strings.Contains(got, want) {
			t.Errorf("transfer %q: %s, want %s", data, got, want)
		}
	}
}

func TestPlaybackOfStreams(t *testing.T) {
	for data, want := range map[string]string{
		"{loops=-1}tone_stream://%(251,0,1004)":       "<Play>tone_stream://%(251,0,1004);loops=-1</Play>",
		"{loops=2}tone_stream://%(200,0,500)":         "<Play>tone_stream://%(200,0,500);loops=2</Play>",
		"{loops=2}tone_stream://%(200,0,500);loops=9": "<Play>tone_stream://%(200,0,500);loops=2</Play>",
		"silence_stream://2000":                       `<Pause length="2"/>`,
		"{loops=2}http://cdn/a.wav":                   "<Play>http://cdn/a.wav</Play>",
	} {
		in := rinterp(rcfg(dp("p", "public", "10", detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "playback", data, ""))))
		got := strings.ReplaceAll(body(in.RunVoice(destCall("500"), "")), "></Hangup>", "/>")
		if got = strings.ReplaceAll(got, "></Pause>", "/>"); !strings.Contains(got, want) {
			t.Errorf("playback %q: %s, want %s", data, got, want)
		}
	}
}

func TestSkippedActions(t *testing.T) {
	off := dp("off", "public", "30", detail("0", "action", "fifo", "x in", ""))
	off.Enabled = false
	b, a := dp("b", "public", "10",
		detail("0", "condition", "destination_number", "echo", ""),
		detail("0", "action", "echo", "", ""),
		detail("0", "action", "hash", "insert/a/b/c", ""),
		detail("0", "action", "lua", "app.lua failure_handler", ""),
		detail("0", "action", "lua", "page.lua", ""),
		detail("0", "anti-action", "frobnicate", "x", "")),
		dp("a", "public", "20",
			detail("0", "action", "echo", "", ""),
			detail("0", "action", "echo", "", ""),
			detail("0", "action", "lua", "custom.lua a b", ""))
	b.Name, a.Name = "b", "a"
	got := SkippedActions(&model.Config{Dialplans: []model.Dialplan{b, a, off}})
	names := make([]string, len(got))
	for i, s := range got {
		names[i] = s.Name
		if s.Missing == "" {
			t.Errorf("%s: no text", s.Name)
		}
	}
	if !slices.Equal(names, []string{"echo", "frobnicate", "lua custom.lua", "lua page.lua"}) {
		t.Errorf("names = %v", names)
	}
	if !slices.Equal(got[0].UsedBy, []string{`dialplan "a"`, `dialplan "b"`}) {
		t.Errorf("echo is used in %v", got[0].UsedBy)
	}
}

// Every action is either carried out or known to be missing, not both.
func TestSkippedAppsAreNotHandled(t *testing.T) {
	for app := range skippedApps {
		if appHandlers[app] != nil {
			t.Errorf("%s is handled and listed as skipped", app)
		}
	}
	for _, s := range skippedScripts {
		if luaHandler(s.part) != nil {
			t.Errorf("%s is handled and listed as skipped", s.part)
		}
	}
}

// With a FusionPBX checkout: none of its dialplans uses something unknown.
func TestStockDialplansAreKnown(t *testing.T) {
	dir := os.Getenv("FUSIONPBX_DIALPLANS")
	if dir == "" {
		t.Skip("FUSIONPBX_DIALPLANS is not set")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var dialplans []model.Dialplan
	for _, f := range files {
		xml, err := os.ReadFile(dir + "/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		p := stock(t, "1", string(xml))
		p.Name = strings.TrimSuffix(f.Name(), ".xml")
		dialplans = append(dialplans, p)
	}
	for _, s := range SkippedActions(&model.Config{Dialplans: dialplans}) {
		t.Logf("%s: %s %v", s.Name, s.Missing, s.UsedBy)
		if strings.Contains(s.Missing, "does not know") {
			t.Errorf("%s in %v is not known", s.Name, s.UsedBy)
		}
	}
}

func TestMultiset(t *testing.T) {
	in := rinterp(rcfg(dp("p", "public", "10", detail("0", "condition", "destination_number", "^500$", ""),
		detail("0", "action", "multiset", "a=1 b=2", ""),
		detail("0", "action", "multiset", "^^,c=x y,d=4", ""),
		detail("0", "action", "multiunset", "a d", ""),
		detail("0", "action", "say", "en NAME_SPELLED pronounced '${a}${b}${d}'", ""),
		detail("0", "action", "playback", "http://cdn/${c}.wav", ""))))
	if got := body(in.RunVoice(destCall("500"), "")); !strings.Contains(got, ">2</Say><Play>http://cdn/x y.wav</Play>") {
		t.Errorf("got %s", got)
	}
}
