package runtime

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// ---------------------------------------------------------------------------
// Call flows (call_flow.lua semantics)
// ---------------------------------------------------------------------------

const xmlHeader = `<?xml version="1.0" encoding="UTF-8"?>`

func testCallFlow(status string) model.CallFlow {
	return model.CallFlow{
		UUID: "cf1", DomainUUID: "d1", Name: "After Hours Flow",
		Extension: "9000", FeatureCode: "*7000",
		FirstDestApp: "playback", FirstDestData: "http://cdn/first.wav",
		AltDestApp: "playback", AltDestData: "http://cdn/alt.wav",
		Status: status, Enabled: true,
	}
}

func destCall(dest string) *Call {
	c := call()
	c.DestinationNumber = dest
	return c
}

// A normal call routes through the status-selected destination: status
// "true"/empty → call_flow_app/data, "false" → the alternate pair.
func TestRunVoice_CallFlow_NormalRouting(t *testing.T) {
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallFlows: []model.CallFlow{testCallFlow("")},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "333", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^9000$", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(destCall("9000"), ""))
	want := xmlHeader + `<Response><Play>http://cdn/first.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("status true → first dest:\n got %s\nwant %s", got, want)
	}

	cfg.CallFlows[0].Status = "false"
	got = string(interp(cfg).RunVoice(destCall("9000"), ""))
	want = xmlHeader + `<Response><Play>http://cdn/alt.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("status false → alternate dest:\n got %s\nwant %s", got, want)
	}
}

// A feature-code call with no PIN toggles the status (confirmation tone per
// call_flow.lua: sleep 2000 + tone_stream) and hangs up. The toggle is global
// for the interpreter's lifetime: the next normal call takes the other branch.
func TestRunVoice_CallFlow_ToggleGlobal(t *testing.T) {
	f := testCallFlow("")
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallFlows: []model.CallFlow{f},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "333", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", `^(?:flow\+)?\*7000$`, "on-true"),
				detail("0", "action", "answer", "", ""),
				detail("0", "action", "sleep", "200", ""),
				detail("0", "action", "set", "feature_code=true", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}, {
			UUID: "dp2", DomainUUID: "d1", Context: "public", Order: "334", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^9000$", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}},
	}
	in := interp(cfg)

	got := string(in.RunVoice(destCall("*7000"), ""))
	want := xmlHeader + `<Response><Pause length="1"/><Pause length="2"/>` +
		`<Play>tone_stream://%(200,0,500,600,700)</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("toggle:\n got %s\nwant %s", got, want)
	}

	// Same interpreter, same CallFlow row (Status still ""): the live toggle
	// now routes normal calls to the ALTERNATE destination.
	got = string(in.RunVoice(destCall("9000"), ""))
	want = xmlHeader + `<Response><Play>http://cdn/alt.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("post-toggle routing:\n got %s\nwant %s", got, want)
	}

	// Toggle back.
	if got = string(in.RunVoice(destCall("*7000"), "")); got == "" {
		t.Fatal("second toggle produced no TwiML")
	}
	got = string(in.RunVoice(destCall("9000"), ""))
	want = xmlHeader + `<Response><Play>http://cdn/first.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("toggle back:\n got %s\nwant %s", got, want)
	}
}

// A PIN-protected feature code gathers digits (call_flow.lua's
// playAndGetDigits → <Gather> re-entering with ?call_flow_pin=). A wrong PIN
// fails auth WITHOUT toggling; the right PIN toggles.
func TestRunVoice_CallFlow_PIN(t *testing.T) {
	f := testCallFlow("")
	f.PinNumbers = "1234"
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallFlows: []model.CallFlow{f},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "333", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", `^(?:flow\+)?\*7000$`, "on-true"),
				detail("0", "action", "answer", "", ""),
				detail("0", "action", "set", "feature_code=true", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}, {
			UUID: "dp2", DomainUUID: "d1", Context: "public", Order: "334", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^9000$", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"

	got := string(in.RunVoice(destCall("*7000"), ""))
	want := xmlHeader + `<Response><Gather numDigits="5" timeout="5" finishOnKey="#" input="dtmf" ` +
		`action="https://rt.example.com/domain/d1/pin?call_flow_pin=cf1&amp;seq=1" method="POST">` +
		`<Say>Please enter your pin number, followed by the pound key.</Say></Gather>` +
		`<Redirect>https://rt.example.com/domain/d1/pin?call_flow_pin=cf1&amp;seq=1</Redirect></Response>`
	if got != want {
		t.Fatalf("PIN gather:\n got %s\nwant %s", got, want)
	}

	// Three wrong PINs: auth failure, no toggle.
	for range 2 {
		if got = string(in.RunCallFlowPIN(destCall("*7000"), "cf1", "9999")); !strings.HasPrefix(got, xmlHeader+"<Response><Gather") {
			t.Fatalf("a wrong PIN can be entered again: %s", got)
		}
	}
	got = string(in.RunCallFlowPIN(destCall("*7000"), "cf1", "9999"))
	want = xmlHeader + `<Response><Say>Authentication failed.</Say><Hangup/></Response>`
	if got != want {
		t.Fatalf("wrong PIN:\n got %s\nwant %s", got, want)
	}
	got = string(in.RunVoice(destCall("9000"), ""))
	want = xmlHeader + `<Response><Play>http://cdn/first.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("wrong PIN must not toggle:\n got %s\nwant %s", got, want)
	}

	// The right PIN without its prompt pending, or for another prompt.
	pin := func(query string) string {
		return body(cb(in, EndpointPIN, destCall("*7000"), "call_flow_pin=cf1&"+query, "1234"))
	}
	if got = pin("seq=1"); got != "<Response><Hangup/></Response>" {
		t.Fatalf("PIN after the call: %s", got)
	}
	in.RunVoice(destCall("*7000"), "")
	if got = pin("seq=99"); got != "<Response><Hangup/></Response>" || in.flowStatus(&cfg.CallFlows[0]) != "true" {
		t.Fatalf("PIN for another prompt: %s, %s", got, in.flowStatus(&cfg.CallFlows[0]))
	}

	// Correct PIN: toggles to alternate, once.
	in.RunVoice(destCall("*7000"), "")
	got = string(in.RunCallFlowPIN(destCall("*7000"), "cf1", "1234"))
	want = xmlHeader + `<Response><Pause length="2"/>` +
		`<Play>tone_stream://%(200,0,500,600,700)</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("correct PIN toggle:\n got %s\nwant %s", got, want)
	}
	got = string(in.RunVoice(destCall("9000"), ""))
	want = xmlHeader + `<Response><Play>http://cdn/alt.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("post-PIN routing:\n got %s\nwant %s", got, want)
	}

	if pin("seq=1"); in.flowStatus(&cfg.CallFlows[0]) != "false" {
		t.Fatal("a repeated request switched the flow back")
	}

	// Unknown flow UUID on the callback: hang up, don't crash.
	got = string(in.RunCallFlowPIN(destCall("*7000"), "nope", "1234"))
	want = xmlHeader + `<Response><Hangup/></Response>`
	if got != want {
		t.Fatalf("unknown flow:\n got %s\nwant %s", got, want)
	}
}

// A flow without a feature code has its PIN for the callers.
func TestCallFlowPINWithoutFeatureCode(t *testing.T) {
	cfg := rcfg(dp("flow", "public", "333",
		detail("0", "condition", "destination_number", "^9000$", ""),
		detail("0", "action", "set", "call_flow_uuid=cf1", ""),
		detail("0", "action", "lua", "call_flow.lua", ""),
		detail("0", "action", "playback", "http://cdn/after.wav", ""),
	))
	f := testCallFlow("")
	f.FeatureCode, f.PinNumbers = "", "1234"
	cfg.CallFlows = []model.CallFlow{f}
	const again, failed = "<Response><Gather", "<Response><Say>Authentication failed.</Say><Hangup/></Response>"
	const joined = "<Response><Play>http://cdn/first.wav</Play><Play>http://cdn/after.wav</Play><Hangup/></Response>"
	for name, tc := range map[string]struct {
		digits []string
		want   string
	}{
		"asked first":           {nil, again},
		"right":                 {[]string{"1234"}, joined},
		"right the third time":  {[]string{"1111", "2222", "1234"}, joined},
		"three wrong":           {[]string{"1111", "2222", "3333"}, failed},
		"a digit too many":      {[]string{"12345", "1234"}, joined},
		"three digits too many": {[]string{"12345", "12345", "12345"}, failed},
		"silence is no try":     {[]string{"", "12", "1111", "2222", ""}, again},
		"nine times too little": {[]string{"", "", "", "", "1", "", "", "", ""}, failed},
	} {
		in := rinterp(cfg)
		got := body(in.RunVoice(destCall("9000"), ""))
		for i, d := range tc.digits {
			got = body(cb(in, EndpointPIN, destCall("9000"), fmt.Sprintf("call_flow_pin=cf1&seq=%d", i+1), d))
		}
		if !strings.HasPrefix(got, tc.want) || in.flowStatus(&cfg.CallFlows[0]) != "true" {
			t.Errorf("%s: %s", name, got)
		}
	}

	// With a feature code, ordinary calls go through without the PIN.
	cfg.CallFlows[0].FeatureCode = "*7000"
	if got := body(rinterp(cfg).RunVoice(destCall("9000"), "")); got != joined {
		t.Errorf("flow with a feature code: %s", got)
	}
	cfg.CallFlows[0].Enabled = false
	if got := body(rinterp(cfg).RunVoice(destCall("9000"), "")); got != "<Response><Hangup/></Response>" {
		t.Errorf("disabled flow: %s", got)
	}
}

// A call_flow_pin_number containing a comma is one literal PIN, not a
// comma-separated list: call_flow.lua compares digits == pin_number against
// the whole value and gathers len+1 digits for it. Partial values never pass,
// and three wrong entries fail authentication.
func TestCallFlowPINCommaValueIsExact(t *testing.T) {
	cfg := rcfg(dp("flow", "public", "333",
		detail("0", "condition", "destination_number", "^9000$", ""),
		detail("0", "action", "set", "call_flow_uuid=cf1", ""),
		detail("0", "action", "lua", "call_flow.lua", ""),
	))
	f := testCallFlow("")
	f.FeatureCode, f.PinNumbers = "", "1234,5678"
	cfg.CallFlows = []model.CallFlow{f}

	// The gather requests the whole 9-character value plus the trailing digit.
	in := rinterp(cfg)
	got := body(in.RunVoice(destCall("9000"), ""))
	if !strings.Contains(got, `numDigits="10"`) {
		t.Fatalf("comma PIN gather: %s", got)
	}

	const failed = "<Response><Say>Authentication failed.</Say><Hangup/></Response>"
	const joined = "<Response><Play>http://cdn/first.wav</Play><Hangup/></Response>"
	for _, partial := range []string{"1234", "5678"} {
		in := rinterp(cfg)
		body(in.RunVoice(destCall("9000"), ""))
		for i := range 3 {
			got = body(cb(in, EndpointPIN, destCall("9000"), fmt.Sprintf("call_flow_pin=cf1&seq=%d", i+1), partial))
			if got == joined || strings.HasPrefix(got, failed) {
				t.Fatalf("partial PIN %q was treated as a complete entry: %s", partial, got)
			}
		}
		if in.flowStatus(&cfg.CallFlows[0]) != "true" {
			t.Fatalf("partial PIN %q changed flow state", partial)
		}
	}

	// Three wrong entries of the requested length fail authentication.
	in = rinterp(cfg)
	body(in.RunVoice(destCall("9000"), ""))
	for i := range 3 {
		got = body(cb(in, EndpointPIN, destCall("9000"), fmt.Sprintf("call_flow_pin=cf1&seq=%d", i+1), "123456789"))
	}
	if got != failed {
		t.Fatalf("three wrong comma-PIN entries: %s", got)
	}

	// The exact whole value (including the comma) matches; DTMF cannot type a
	// comma, so this pins the comparison itself to the stored value.
	in = rinterp(cfg)
	body(in.RunVoice(destCall("9000"), ""))
	got = body(cb(in, EndpointPIN, destCall("9000"), "call_flow_pin=cf1&seq=1", "1234,5678"))
	if got != joined {
		t.Fatalf("exact comma PIN: %s", got)
	}
}

// End-to-end from the raw dialplan_xml call_flow_edit.php writes: parse it the
// way the model builder does and run both conditions.
func TestRunVoice_CallFlow_FromRawDialplanXML(t *testing.T) {
	raw := `<extension name="After Hours Flow" continue="" uuid="cf-dp-1">
	<condition field="destination_number" expression="^(?:flow\+)?\*7000$" break="on-true">
		<action application="answer" data=""/>
		<action application="sleep" data="200"/>
		<action application="set" data="feature_code=true"/>
		<action application="set" data="call_flow_uuid=cf-1"/>
		<action application="lua" data="call_flow.lua"/>
	</condition>
	<condition field="destination_number" expression="^9000$">
		<action application="set" data="call_flow_uuid=cf-1"/>
		<action application="lua" data="call_flow.lua"/>
	</condition>
</extension>
`
	details, cont, err := model.ParseDialplanXML(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cont {
		t.Fatal("continue flag should be false")
	}
	f := testCallFlow("")
	f.UUID = "cf-1"
	f.FirstDestApp, f.FirstDestData = "transfer", "15559990000 XML public"
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallFlows: []model.CallFlow{f},
		Dialplans: []model.Dialplan{{
			UUID: "cf-dp-1", DomainUUID: "d1", Name: "After Hours Flow",
			Context: "pbx.example.com", Order: "333", Enabled: true,
			Details: details,
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"

	// Call flows default to call_flow_context = the domain name, and inbound
	// calls enter with that context (not "public").
	flowCall := func(dest string) *Call {
		c := destCall(dest)
		c.Context = "pbx.example.com"
		return c
	}

	// Extension condition: transfer to the first destination.
	got := string(in.RunVoice(flowCall("9000"), ""))
	if !contains(got, `<Redirect>`) {
		t.Fatalf("extension leg should transfer via Redirect, got %s", got)
	}

	// Feature-code condition (also via the flow+ alias): toggle.
	for _, dest := range []string{"*7000", "flow+*7000"} {
		got = string(in.RunVoice(flowCall(dest), ""))
		want := xmlHeader + `<Response><Pause length="1"/><Pause length="2"/>` +
			`<Play>tone_stream://%(200,0,500,600,700)</Play><Hangup/></Response>`
		if got != want {
			t.Fatalf("feature %q:\n got %s\nwant %s", dest, got, want)
		}
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// ---------------------------------------------------------------------------
// Follow-me (app/follow_me/index.lua + follow_me.lua semantics)
// ---------------------------------------------------------------------------

// followMeCfg has extension 1000 with follow-me and a dialplan that runs it or,
// when it is off, rings the phone.
func followMeCfg(enabled bool) *model.Config {
	app, data := "bridge", "user/1000@pbx.example.com"
	if enabled {
		app, data = "lua", "app.lua follow_me"
	}
	return &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{
			{UUID: "x1000", DomainUUID: "d1", Extension: "1000", Enabled: true},
			{UUID: "x1001", DomainUUID: "d1", Extension: "1001", Enabled: true},
		},
		FollowMes: []model.FollowMe{{
			UUID: "fm1", DomainUUID: "d1", Extension: "1000", Enabled: enabled,
			Destinations: []model.FollowMeDestination{
				{DestNumber: "1001", TimeoutSec: "20"},
				{DestNumber: "15559876543", TimeoutSec: "30", DelaySec: "5"},
			},
		}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("0", "action", app, data, ""),
			},
		}},
	}
}

// An active follow-me rule rings its destinations together with the largest
// destination timeout: extensions as <Sip>, outside numbers as <Number> legs.
func TestRunVoice_FollowMe(t *testing.T) {
	got := string(interp(followMeCfg(true)).RunVoice(destCall("1000"), ""))
	want := xmlHeader + `<Response><Dial timeout="30">` +
		`<Sip>sip:1001@pbx.example.com</Sip><Number>+15559876543</Number></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("follow-me:\n got %s\nwant %s", got, want)
	}
}

// A call that nobody on the follow-me list took goes to the user's no-answer
// destination, else to voicemail (end of app/follow_me/index.lua). The stock
// dialplan has nothing after the script.
func TestFollowMeUnanswered(t *testing.T) {
	const context = "&amp;transfer_to="
	for name, tc := range map[string]struct {
		status, sip string
		forward     bool
		want        string
	}{
		"no answer":               {"no-answer", "", false, "context=pbx.example.com" + context + "%2A991000<"},
		"busy":                    {"busy", "486", false, "context=pbx.example.com" + context + "%2A991000<"},
		"failed":                  {"failed", "", false, "context=pbx.example.com" + context + "%2A991000<"},
		"no-answer forward":       {"no-answer", "", true, "context=pbx.example.com" + context + "1001<"},
		"declined":                {"busy", "603", false, "<Response><Hangup/></Response>"},
		"unallocated":             {"failed", "404", false, "<Response><Hangup/></Response>"},
		"no user response":        {"no-answer", "480", false, "context=pbx.example.com" + context + "%2A991000<"},
		"answered and hung up":    {"completed", "", true, "<Response><Hangup/></Response>"},
		"the caller has given up": {"canceled", "", true, "<Response><Hangup/></Response>"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := followMeCfg(true)
			x := &cfg.Extensions[0]
			x.UserContext = "pbx.example.com"
			x.Vars = map[string]string{"follow_me_enabled": "true", "forward_no_answer_enabled": strconv.FormatBool(tc.forward),
				"forward_no_answer_destination": "1001"}
			cfg.Dialplans = []model.Dialplan{stock(t, "10", stockUserExists), stock(t, "520", stockFollowMe), stock(t, "890", stockLocalExtension)}
			in, c := rinterp(cfg), pstnCall("1000")
			if got := body(in.RunVoice(c, "")); !strings.Contains(got, "sip:1001@") {
				t.Fatalf("follow-me did not ring: %s", got)
			}
			out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, DialCallStatus: tc.status, DialSipResponseCode: tc.sip})
			if got := body(out); err != nil || !strings.Contains(got, tc.want) {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// A disabled rule leaves the plain extension bridge alone.
func TestRunVoice_FollowMe_Disabled(t *testing.T) {
	got := string(interp(followMeCfg(false)).RunVoice(destCall("1000"), ""))
	want := xmlHeader + `<Response><Dial timeout="55"><Sip>sip:1000@pbx.example.com</Sip></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("disabled follow-me:\n got %s\nwant %s", got, want)
	}
}

// *21 (follow_me.lua) toggles the calling user's rule and confirms. The live
// toggle then changes how the next call to that extension is routed.
func TestRunVoice_FollowMe_Star21Toggle(t *testing.T) {
	cfg := followMeCfg(false)
	cfg.Dialplans = append(cfg.Dialplans, model.Dialplan{
		UUID: "dp21", DomainUUID: "d1", Context: "public", Order: "5", Enabled: true,
		Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", `^\*21$`, ""),
			detail("0", "action", "answer", "", ""),
			detail("0", "action", "lua", "follow_me.lua", ""),
		},
	})
	in := interp(cfg)

	// A PSTN caller presenting the extension's number as caller ID must
	// never toggle anyone's follow-me.
	spoof := destCall("*21")
	spoof.CallerIDNumber = "1000"
	got := string(in.RunVoice(spoof, ""))
	if got != xmlHeader+`<Response><Say>Authentication failed.</Say><Hangup/></Response>` {
		t.Fatalf("*21 from an unauthenticated caller:\n got %s", got)
	}

	// The authenticated device (a call from the domain's VoiceML SIP
	// domain resolves Call.Caller) toggles its own rule.
	c := destCall("*21")
	c.CallerIDNumber = "1000"
	c.Caller = &cfg.Extensions[0]
	got = string(in.RunVoice(c, ""))
	want := xmlHeader + `<Response><Pause length="2"/>` +
		`<Say>Call forwarding has been set.</Say><Pause length="1"/><Hangup/></Response>`
	if got != want {
		t.Fatalf("*21 activate:\n got %s\nwant %s", got, want)
	}

	// The rule is now live-active: a call to 1000 gets the follow-me dial.
	got = string(in.RunVoice(destCall("1000"), ""))
	if got == xmlHeader+`<Response><Dial><Sip>sip:1000@pbx.example.com</Sip></Dial></Response>` {
		t.Fatalf("*21 toggle did not activate follow-me: %s", got)
	}

	// Without a rule the script changes the extension all the same.
	x := &cfg.Extensions[1]
	x.Vars = map[string]string{"do_not_disturb": "true"}
	norule := destCall("*21")
	norule.Caller = x
	for _, sound := range []string{"has been set", "has been cancelled"} {
		if got = string(in.RunVoice(norule, "")); !strings.Contains(got, sound) {
			t.Fatalf("*21 without rule: got %s, want %q", got, sound)
		}
		if doNotDisturb(in.directoryEntry(x)) {
			t.Error("*21 without rule left do-not-disturb on")
		}
	}
}

// follow_me.lua clears do_not_disturb and forward_all_enabled on the
// extension as it toggles the rule, so an extension in do-not-disturb or
// forwarding all calls really starts following the rule after *21.
func TestRunVoice_FollowMe_Star21ClearsDoNotDisturbAndForwardAll(t *testing.T) {
	for name, setup := range map[string]func(*model.Extension){
		"do not disturb": func(x *model.Extension) { x.Vars = map[string]string{"do_not_disturb": "true"} },
		"forward all":    func(x *model.Extension) { x.ForwardEnabled, x.ForwardDest = true, "15552223333" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := followMeCfg(true)
			cfg.FollowMes[0].Enabled = false
			cfg.Dialplans = append(cfg.Dialplans, model.Dialplan{
				UUID: "dp21", DomainUUID: "d1", Context: "public", Order: "5", Enabled: true,
				Details: []model.DialplanDetail{
					detail("0", "condition", "destination_number", `^\*21$`, ""),
					detail("0", "action", "answer", "", ""),
					detail("0", "action", "lua", "follow_me.lua", ""),
				},
			})
			x := &cfg.Extensions[0]
			setup(x)
			dest := x.ForwardDest
			in := interp(cfg)
			c := destCall("*21")
			c.CallerIDNumber = "1000"
			c.Caller = x
			if got := string(in.RunVoice(c, "")); !strings.Contains(got, "Call forwarding has been set.") {
				t.Fatalf("*21 toggle: %s", got)
			}
			got := string(in.RunVoice(destCall("1000"), ""))
			if !strings.Contains(got, "<Number>+15559876543</Number>") || strings.Contains(got, "USER_BUSY") {
				t.Errorf("after *21 the follow-me rule does not route: %s", got)
			}
			over := in.directoryEntry(x)
			if doNotDisturb(over) || over.ForwardEnabled || over.ForwardDest != dest {
				t.Errorf("extension flags after *21: do_not_disturb=%v forward=%v/%q, want false/false/%q",
					doNotDisturb(over), over.ForwardEnabled, over.ForwardDest, dest)
			}
		})
	}
}

// index.lua's get_forward_all: a local destination with forward_all_enabled is
// replaced by its forward destination before dialing.
func TestRunVoice_FollowMe_ForwardAll(t *testing.T) {
	cfg := followMeCfg(true)
	cfg.Extensions[1].ForwardEnabled = true
	cfg.Extensions[1].ForwardDest = "15552223333"
	got := string(interp(cfg).RunVoice(destCall("1000"), ""))
	want := xmlHeader + `<Response><Dial timeout="30">` +
		`<Number>+15552223333</Number><Number>+15559876543</Number></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("forward-all destination:\n got %s\nwant %s", got, want)
	}
}

// A sip: destination keeps its own domain (SIP-domain mapping applied by
// sipTarget when provisioned) and never gets a doubled scheme prefix.
func TestRunVoice_FollowMe_SIPDestination(t *testing.T) {
	cfg := followMeCfg(true)
	cfg.FollowMes[0].Destinations = []model.FollowMeDestination{
		{DestNumber: "sip:alice@remote.example.net"},
		{DestNumber: "sofia/external/bob@remote.example.net"},
	}
	got := string(interp(cfg).RunVoice(destCall("1000"), ""))
	want := xmlHeader + `<Response><Dial timeout="25">` +
		`<Sip>sip:alice@remote.example.net</Sip><Sip>sip:bob@remote.example.net</Sip></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("sip destinations:\n got %s\nwant %s", got, want)
	}
}

// ---------------------------------------------------------------------------
// Other verb goldens (end-to-end through runDialplans)
// ---------------------------------------------------------------------------

func TestRunVoice_RingGroupGolden(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		RingGroups: []model.RingGroup{{
			UUID: "rg1", DomainUUID: "d1", Name: "team", Extension: "7100",
			Strategy: "simultaneous", TimeoutSec: "25",
			Destinations: []model.RingGroupDestination{{Number: "user/1001@pbx.example.com"}, {Number: "15559876543"}},
		}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^7100$", ""),
				detail("0", "action", "ring_group", "rg1", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(destCall("7100"), ""))
	want := xmlHeader + `<Response><Dial timeout="20">` +
		`<Sip>sip:1001@pbx.example.com</Sip><Number>+15559876543</Number></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("ring group:\n got %s\nwant %s", got, want)
	}
}

// TestRunVoice_RingGroupChunksBeyondDialCap: TwiML refuses a <Dial> with
// more than 10 nouns (the platform mirrors Twilio's cap and rejects the
// whole document, so no member would ring at all). A group with more
// members rings in rounds: 10 legs first, the rest only when nobody
// answered the earlier round.
func TestRunVoice_RingGroupChunksBeyondDialCap(t *testing.T) {
	var exts []model.Extension
	var dests []model.RingGroupDestination
	for i := 1; i <= 12; i++ {
		exts = append(exts, model.Extension{
			UUID: fmt.Sprintf("x%d", i), DomainUUID: "d1",
			Extension: fmt.Sprintf("10%02d", i), Enabled: true,
		})
		dests = append(dests, model.RingGroupDestination{
			Number: fmt.Sprintf("user/10%02d@pbx.example.com", i),
		})
	}
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: exts,
		RingGroups: []model.RingGroup{{
			UUID: "rg12", DomainUUID: "d1", Name: "big", Extension: "7101",
			Strategy: "simultaneous", TimeoutSec: "30", Destinations: dests,
		}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^7101$", ""),
				detail("0", "action", "ring_group", "rg12", ""),
			},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://runtime.invalid" // park the <Dial> on its action callback
	got := string(in.RunVoice(destCall("7101"), ""))
	if strings.Count(got, "<Sip>") != 10 || !strings.Contains(got, `sip:1001@`) || strings.Contains(got, "sip:1011@") {
		t.Fatalf("the first round should carry the first 10 legs only:\n%s", got)
	}
	// Nobody answers the first round: the remaining members ring next.
	got = string(in.RunDialResult(destCall("7101"), "no-answer"))
	if strings.Count(got, "<Sip>") != 2 || !strings.Contains(got, "sip:1011@") || !strings.Contains(got, "sip:1012@") {
		t.Fatalf("the second round should carry the remaining 2 legs:\n%s", got)
	}
}

func TestRunVoice_QueueGolden(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "x1", DomainUUID: "d1", Extension: "1001", Enabled: true}},
		Queues: []model.Queue{{
			UUID: "q1", DomainUUID: "d1", Name: "support", Extension: "8200", Strategy: "longest-idle-agent", MaxWaitSec: "40",
			Agents: []model.QueueAgent{
				{UUID: "a1", Contact: "user/1001@pbx.example.com", CallTimeoutSec: "15"},
				{UUID: "a2", Contact: "user/1002@pbx.example.com", Status: "Logged Out"},
				{UUID: "a3", Contact: "{call_timeout=25}sofia/gateway/gw1/18029886911"},
			},
		}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^8200$", ""),
				detail("0", "action", "set", "hangup_after_bridge=true", ""),
				detail("0", "action", "callcenter", "8200@pbx.example.com", ""),
				detail("0", "action", "transfer", "*99100 XML pbx.example.com", ""),
			},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"
	// Agents ring one at a time in tier order; the logged-out agent is
	// skipped.
	got := string(in.RunVoice(destCall("8200"), ""))
	want := xmlHeader + `<Response><Dial timeout="10" action="https://rt.example.com/domain/d1/dial?seq=1" method="POST" referUrl="https://rt.example.com/domain/d1/refer?context=public" referMethod="POST">` +
		`<Sip>sip:1001@pbx.example.com</Sip></Dial></Response>`
	if got != want {
		t.Fatalf("queue first agent:\n got %s\nwant %s", got, want)
	}
	got = string(in.RunDialResult(destCall("8200"), "no-answer"))
	want = xmlHeader + `<Response><Dial timeout="20" action="https://rt.example.com/domain/d1/dial?seq=2" method="POST">` +
		`<Number url="https://rt.example.com/domain/d1/confirm?key=1&amp;sound=ivr%2Fivr-accept_reject_voicemail.wav">+18029886911</Number></Dial></Response>`
	if got != want {
		t.Fatalf("queue second agent:\n got %s\nwant %s", got, want)
	}
	// Nobody answers within the maximum wait: the app returns and the
	// dialplan's timeout action runs.
	in.Now = func() time.Time { return time.Now().Add(41 * time.Second) }
	got = string(in.RunDialResult(destCall("8200"), "busy"))
	if !strings.Contains(got, "transfer_to=%2A99100") {
		t.Fatalf("queue timeout action should run:\n got %s", got)
	}
}

func TestRunVoice_ConferenceGolden(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^3000$", ""),
				detail("0", "action", "conference", "3000@default", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(destCall("3000"), ""))
	want := xmlHeader + `<Response><Dial><Conference>pbx-example-com--3000</Conference></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("conference:\n got %s\nwant %s", got, want)
	}
}

// A time-condition dialplan (v_dialplans rows whose conditions carry
// FreeSWITCH datetime fields) routes by the interpreter's clock: Tue
// 2026-12-08 12:00 UTC matches hour 9-17 + wday 1-7 but not wday 1 (Sunday).
func TestRunVoice_TimeConditionEndToEnd(t *testing.T) {
	open := model.Dialplan{
		UUID: "tc-open", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
		Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", "^8100$", ""),
			detail("0", "condition", "hour", "9-17", ""),
			detail("0", "condition", "wday", "2-6", ""),
			detail("0", "action", "playback", "http://cdn/open.wav", ""),
		},
	}
	sunday := model.Dialplan{
		UUID: "tc-sun", DomainUUID: "d1", Context: "public", Order: "20", Enabled: true,
		Details: []model.DialplanDetail{
			detail("0", "condition", "destination_number", "^8100$", ""),
			detail("0", "condition", "wday", "1", ""),
			detail("0", "action", "playback", "http://cdn/sunday.wav", ""),
		},
	}
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{open, sunday},
	}
	got := string(interp(cfg).RunVoice(destCall("8100"), ""))
	want := xmlHeader + `<Response><Play>http://cdn/open.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("Tuesday noon → open branch:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_VoicemailRecord(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^4000$", ""),
				detail("0", "action", "voicemail", "default 1000", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(destCall("4000"), ""))
	want := xmlHeader + `<Response><Say>Record your message at the tone, press any key or stop talking to end the recording.</Say><Record maxLength="300" timeout="3" playBeep="true"/><Hangup/></Response>`
	if got != want {
		t.Fatalf("voicemail record:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_VoicemailGreetingAndTranscription(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Voicemails: []model.Voicemail{{
			UUID: "v1", DomainUUID: "d1", Extension: "1000",
			GreetingID: "g1", Transcription: true, Enabled: true,
		}},
		VoicemailGreetings: []model.VoicemailGreeting{{
			UUID: "g1", DomainUUID: "d1", MigratedURL: "https://media.example.com/greeting.wav",
		}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^4000$", ""),
				detail("0", "action", "voicemail", "default pbx.example.com 1000", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(destCall("4000"), ""))
	want := xmlHeader + `<Response><Play>https://media.example.com/greeting.wav</Play><Say>Record your message at the tone, press any key or stop talking to end the recording.</Say><Record maxLength="300" timeout="3" playBeep="true" transcribe="true"/><Hangup/></Response>`
	if got != want {
		t.Fatalf("voicemail greeting+transcribe:\n got %s\nwant %s", got, want)
	}
}
