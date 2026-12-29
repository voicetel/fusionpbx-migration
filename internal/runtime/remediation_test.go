package runtime

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

const rt = "https://rt.example.com"

func rcfg(dps ...model.Dialplan) *model.Config {
	return &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{
			{UUID: "x1000", DomainUUID: "d1", Extension: "1000", Enabled: true,
				Vars: map[string]string{"outbound_caller_id_number": "+18025550102", "forward_no_answer_enabled": "true"}},
			{UUID: "x1001", DomainUUID: "d1", Extension: "1001", Enabled: true},
		},
		Dialplans: dps,
	}
}

func dp(uuid, ctx, order string, details ...model.DialplanDetail) model.Dialplan {
	return model.Dialplan{UUID: uuid, DomainUUID: "d1", Context: ctx, Order: order, Enabled: true, Details: details}
}

func rinterp(cfg *model.Config) *Interpreter {
	in := interp(cfg)
	in.BaseURL = rt
	return in
}

func body(b []byte) string { return strings.TrimPrefix(string(b), xmlHeader) }

// cb posts a runtime callback with a raw query string and Digits.
func cb(in *Interpreter, endpoint string, c *Call, query, digits string) []byte {
	q, err := url.ParseQuery(query)
	if err != nil {
		panic(err)
	}
	out, err := in.Handle(Request{Endpoint: endpoint, Call: c, Query: q, Digits: digits})
	if err != nil {
		return []byte("error: " + err.Error())
	}
	return out
}

func TestRegexCapturesSubstituted(t *testing.T) {
	in := rinterp(rcfg(dp("p", "public", "10",
		detail("0", "condition", "destination_number", `^(10\d\d)$`, ""),
		detail("0", "action", "bridge", "user/$1@${domain_name}", ""),
	)))
	got := body(in.RunVoice(destCall("1001"), ""))
	if !strings.Contains(got, "<Sip>sip:1001@pbx.example.com</Sip>") {
		t.Fatalf("captures not substituted: %s", got)
	}
}

func TestRegexAnyGroup(t *testing.T) {
	cfg := rcfg(dp("p", "public", "10",
		model.DialplanDetail{Group: "0", Tag: "condition", Regex: "any", Enabled: true},
		model.DialplanDetail{Group: "0", Tag: "condition", Type: "destination_number", Data: "^5$", Regex: "any", Enabled: true},
		model.DialplanDetail{Group: "0", Tag: "condition", Type: "destination_number", Data: "^6$", Regex: "any", Enabled: true},
		detail("0", "action", "playback", "http://cdn/x.wav", ""),
	))
	if got := body(rinterp(cfg).RunVoice(destCall("6"), "")); !strings.Contains(got, "x.wav") {
		t.Fatalf("regex=any should match the second row: %s", got)
	}
}

// Hunting runs inline sets immediately (later conditions see them) but
// defers plain sets to execution, as mod_dialplan_xml does.
func TestInlineVersusExecutionSet(t *testing.T) {
	cfg := rcfg(
		dp("a", "public", "10",
			detail("0", "condition", "destination_number", "^1$", ""),
			model.DialplanDetail{Group: "0", Tag: "action", Type: "set", Data: "seen_inline=yes", Inline: true, Enabled: true},
			detail("0", "action", "set", "seen_late=yes", ""),
		),
		model.Dialplan{UUID: "b", DomainUUID: "d1", Context: "public", Order: "20", Enabled: true, Continue: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "${seen_inline}", "^yes$", ""),
				detail("0", "action", "playback", "http://cdn/inline.wav", ""),
			}},
		dp("c", "public", "30",
			detail("0", "condition", "${seen_late}", "^yes$", ""),
			detail("0", "action", "playback", "http://cdn/late.wav", ""),
		),
	)
	cfg.Dialplans[0].Continue = true
	got := body(rinterp(cfg).RunVoice(destCall("1"), ""))
	if !strings.Contains(got, "inline.wav") || strings.Contains(got, "late.wav") {
		t.Fatalf("inline/execution set semantics: %s", got)
	}
}

func TestBridgeFailoverAndContinueOnFail(t *testing.T) {
	cfg := rcfg(dp("p", "public", "10",
		detail("0", "condition", "destination_number", "^1000$", ""),
		detail("0", "action", "set", "continue_on_fail=true", ""),
		detail("0", "action", "set", "hangup_after_bridge=true", ""),
		detail("0", "action", "bridge", "user/1000@pbx.example.com|18025550102", ""),
		detail("0", "action", "playback", "http://cdn/fallback.wav", ""),
	))
	in := rinterp(cfg)
	got := body(in.RunVoice(destCall("1000"), ""))
	want := `<Response><Dial timeout="55" action="https://rt.example.com/domain/d1/dial?seq=1" method="POST" referUrl="https://rt.example.com/domain/d1/refer?context=public" referMethod="POST"><Sip>sip:1000@pbx.example.com</Sip></Dial></Response>`
	if got != want {
		t.Fatalf("first step:\n got %s\nwant %s", got, want)
	}
	got = body(in.RunDialResult(destCall("1000"), "no-answer"))
	if !strings.Contains(got, "<Number>+18025550102</Number>") || !strings.Contains(got, "seq=2") {
		t.Fatalf("failover step: %s", got)
	}
	got = body(in.RunDialResult(destCall("1000"), "busy"))
	want = `<Response><Play>http://cdn/fallback.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("continue_on_fail should run the next action:\n got %s\nwant %s", got, want)
	}
}

func TestBridgeAnsweredHangsUpAfterBridge(t *testing.T) {
	cfg := rcfg(dp("p", "public", "10",
		detail("0", "condition", "destination_number", "^1000$", ""),
		detail("0", "action", "set", "hangup_after_bridge=true", ""),
		detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
		detail("0", "action", "playback", "http://cdn/never.wav", ""),
	))
	in := rinterp(cfg)
	in.RunVoice(destCall("1000"), "")
	if got := body(in.RunDialResult(destCall("1000"), "completed")); got != `<Response><Hangup/></Response>` {
		t.Fatalf("answered bridge: %s", got)
	}
}

func TestBridgeFailureDecidesWhetherTheDialplanGoesOn(t *testing.T) {
	// What the outbound route wizard writes since FusionPBX 5.0.1.
	const wizard = "continue_on_fail=1,2,3,6,18,21,27,28,31,34,38,41,42,44,58,88,111,403,501,602,607,809"
	for _, c := range []struct {
		set, status string
		goesOn      bool
	}{
		{"", "no-answer", true},
		{"", "canceled", true},
		{"", "busy", false},
		{"", "failed", false},
		{"continue_on_fail=false", "no-answer", false},
		{wizard, "failed", true},
		{wizard, "busy", false},
		{wizard, "no-answer", false},
		{"continue_on_fail=user_busy, 19", "busy", true},
		{"continue_on_fail=user_busy, 19", "no-answer", true},
		{"continue_on_fail=user_busy, 19", "failed", false},
		{"failure_causes=17", "busy", false},
		{"failure_causes=17", "failed", true},
	} {
		first := []model.DialplanDetail{detail("0", "condition", "destination_number", "^18025550102$", "")}
		if c.set != "" {
			first = append(first, detail("0", "action", "set", c.set, ""))
		}
		first = append(first, detail("0", "action", "bridge", "sofia/gateway/one/18025550102", ""))
		cfg := rcfg(dp("one", "public", "10", first...),
			dp("two", "public", "20",
				detail("0", "condition", "destination_number", "^18025550102$", ""),
				detail("0", "action", "playback", "http://cdn/two.wav", "")))
		cfg.Dialplans[0].Continue = true
		in := rinterp(cfg)
		in.RunVoice(destCall("18025550102"), "")
		got := body(in.RunDialResult(destCall("18025550102"), c.status))
		if strings.Contains(got, "two.wav") != c.goesOn {
			t.Errorf("%q, %s: %s", c.set, c.status, got)
		}
	}
}

func TestStaleDialCallbackRejected(t *testing.T) {
	cfg := rcfg(dp("p", "public", "10",
		detail("0", "condition", "destination_number", "^1000$", ""),
		detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
	))
	in := rinterp(cfg)
	in.RunVoice(destCall("1000"), "")
	out, err := in.Handle(Request{Endpoint: EndpointDial, Call: destCall("1000"),
		Query: map[string][]string{"seq": {"99"}}, DialCallStatus: "completed"})
	if err != nil || body(out) != `<Response><Hangup/></Response>` {
		t.Fatalf("stale callback: %s %v", out, err)
	}
}

// ---------------------------------------------------------------------------
// IVR
// ---------------------------------------------------------------------------

func ivrCfg() *model.Config {
	cfg := rcfg(dp("ivr", "public", "10",
		detail("0", "condition", "destination_number", "^8200$", ""),
		detail("0", "action", "set", "ivr_menu_uuid=m1", ""),
		detail("0", "action", "lua", "ivr_menu.lua", ""),
		detail("0", "action", "transfer", "1001 XML pbx.example.com", ""),
	))
	cfg.IVRMenus = []model.IVRMenu{{
		UUID: "m1", DomainUUID: "d1", Name: "main", Extension: "8200",
		Greeting: "http://cdn/long.wav", GreetShort: "http://cdn/short.wav",
		InvalidSound: "http://cdn/invalid.wav", ExitSound: "http://cdn/exit.wav",
		MaxRetries: "2", MaxTimeouts: "2", TimeoutMS: "3000", DigitLen: "4", DirectDial: "true",
		Options: []model.IVRMenuOption{
			{Digits: "1", Action: "menu-exec-app", Param: "transfer 1000 XML pbx.example.com"},
			{Digits: `9(\d)`, Action: "menu-exec-app", Param: "transfer 100$1 XML pbx.example.com"},
			{Digits: "5", Action: "phrase", Param: "voicemail_fail_auth"},
		},
	}}
	return cfg
}

// ivrPINCfg is ivrCfg with a PIN, run by the ivr application.
func ivrPINCfg() *model.Config {
	cfg := ivrCfg()
	cfg.IVRMenus[0].PIN = "4321"
	cfg.Dialplans[0].Details[2] = detail("0", "action", "ivr", "m1", "")
	return cfg
}

func TestIVRPIN(t *testing.T) {
	const (
		asks  = `<Gather numDigits="4" timeout="5" finishOnKey="#" input="dtmf" action="https://rt.example.com/domain/d1/read?seq=`
		wrong = `<Response><Say>That pin number is not valid.</Say>`
		menu  = "http://cdn/long.wav"
	)
	in := rinterp(ivrPINCfg())
	if got := body(in.RunVoice(destCall("8200"), "")); !strings.Contains(got, asks+"1") || strings.Contains(got, menu) {
		t.Fatalf("the PIN is not asked for: %s", got)
	}
	if got := body(cb(in, EndpointRead, destCall("8200"), "seq=1", "1111")); !strings.HasPrefix(got, wrong+asks+"2") {
		t.Fatalf("wrong PIN: %s", got)
	}
	if got := body(cb(in, EndpointRead, destCall("8200"), "seq=2", "4321")); !strings.Contains(got, menu) {
		t.Fatalf("right PIN: %s", got)
	}

	// Three wrong ones, silence counting as one: the dialplan goes on.
	in = rinterp(ivrPINCfg())
	in.RunVoice(destCall("8200"), "")
	cb(in, EndpointRead, destCall("8200"), "seq=1", "")
	cb(in, EndpointRead, destCall("8200"), "seq=2", "4322")
	if got := body(cb(in, EndpointRead, destCall("8200"), "seq=3", "43")); !strings.HasPrefix(got, wrong+"<Redirect>") || !strings.Contains(got, "transfer_to=1001") {
		t.Fatalf("after three wrong PINs: %s", got)
	}

	// A menu request without a live prompt does not open the menu.
	in = rinterp(ivrPINCfg())
	if got := body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=1", "1")); !strings.Contains(got, asks) || strings.Contains(got, "transfer_to") {
		t.Fatalf("menu request without a call state: %s", got)
	}

	// ivr_menu.lua has no PIN.
	cfg := ivrCfg()
	cfg.IVRMenus[0].PIN = "4321"
	if got := body(rinterp(cfg).RunVoice(destCall("8200"), "")); !strings.Contains(got, menu) {
		t.Fatalf("ivr_menu.lua: %s", got)
	}
}

func TestIVRMenuExecApp(t *testing.T) {
	in := rinterp(ivrCfg())
	got := body(in.RunVoice(destCall("8200"), ""))
	want := `<Response><Gather numDigits="4" timeout="3" finishOnKey="#" input="dtmf" action="https://rt.example.com/domain/d1/ivr?menu=m1&amp;seq=1" method="POST"><Play>http://cdn/long.wav</Play></Gather><Redirect>https://rt.example.com/domain/d1/ivr?menu=m1&amp;seq=1</Redirect></Response>`
	if got != want {
		t.Fatalf("menu prompt:\n got %s\nwant %s", got, want)
	}
	got = body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=1", "1"))
	want = `<Response><Play>http://cdn/exit.wav</Play><Redirect>https://rt.example.com/domain/d1/voice?context=pbx.example.com&amp;transfer_to=1000</Redirect></Response>`
	if got != want {
		t.Fatalf("menu-exec-app transfer:\n got %s\nwant %s", got, want)
	}
}

func TestIVRRegexOptionCapture(t *testing.T) {
	in := rinterp(ivrCfg())
	in.RunVoice(destCall("8200"), "")
	got := body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=1", "91"))
	if !strings.Contains(got, "transfer_to=1001") {
		t.Fatalf("regex option $1: %s", got)
	}
}

func TestIVRTimeoutsThenGiveUpRunsExitAction(t *testing.T) {
	in := rinterp(ivrCfg())
	in.RunVoice(destCall("8200"), "") // try 1 (long greeting, 1 attempt)
	// Timeout on try 1 → try 2 with the short greeting.
	got := body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=1", ""))
	if !strings.Contains(got, "short.wav") || !strings.Contains(got, "seq=2") {
		t.Fatalf("second pass should use greet_short: %s", got)
	}
	// Try 2 has max_timeouts=2 attempts: one more prompt, then give up.
	got = body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=2", ""))
	if !strings.Contains(got, "short.wav") || !strings.Contains(got, "seq=3") {
		t.Fatalf("second attempt of try 2: %s", got)
	}
	got = body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=3", ""))
	if !strings.Contains(got, "transfer_to=1001") {
		t.Fatalf("giving up should run the dialplan's exit action: %s", got)
	}
}

func TestIVRDirectDialAndPhraseReturn(t *testing.T) {
	in := rinterp(ivrCfg())
	in.RunVoice(destCall("8200"), "")
	got := body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=1", "1001"))
	if !strings.Contains(got, "transfer_to=1001") {
		t.Fatalf("direct dial: %s", got)
	}

	in = rinterp(ivrCfg())
	in.RunVoice(destCall("8200"), "")
	got = body(cb(in, EndpointIVR, destCall("8200"), "menu=m1&seq=1", "5"))
	if !strings.HasPrefix(got, "<Response><Say>Authentication failed.</Say><Gather") {
		t.Fatalf("phrase option should return to the menu: %s", got)
	}
}

// ---------------------------------------------------------------------------
// ring groups, conference centers, pin_number.lua
// ---------------------------------------------------------------------------

func TestRingGroupLuaSequenceThenTimeoutApp(t *testing.T) {
	cfg := rcfg(dp("rg", "public", "10",
		detail("0", "condition", "destination_number", "^2000$", ""),
		detail("0", "action", "set", "ring_group_uuid=rg1", ""),
		detail("0", "action", "lua", "app.lua ring_groups", ""),
	))
	cfg.RingGroups = []model.RingGroup{{
		UUID: "rg1", DomainUUID: "d1", Name: "sales", Extension: "2000", Strategy: "sequence",
		Destinations: []model.RingGroupDestination{{Number: "1000", TimeoutSec: "15"}, {Number: "8025550102", TimeoutSec: "20"}},
		TimeoutApp:   "transfer", TimeoutData: "*99100 XML pbx.example.com",
	}}
	in := rinterp(cfg)
	got := body(in.RunVoice(destCall("2000"), ""))
	if !strings.Contains(got, `<Dial timeout="10"`) || !strings.Contains(got, "<Sip>sip:1000@pbx.example.com</Sip>") {
		t.Fatalf("first member must be the local user as SIP: %s", got)
	}
	got = body(in.RunDialResult(destCall("2000"), "no-answer"))
	if !strings.Contains(got, `<Dial timeout="15"`) || !strings.Contains(got, "<Number>+18025550102</Number>") {
		t.Fatalf("external member must be a normalized number: %s", got)
	}
	got = body(in.RunDialResult(destCall("2000"), "no-answer"))
	if !strings.Contains(got, "transfer_to=%2A99100") {
		t.Fatalf("timeout app should run: %s", got)
	}
}

func TestConferenceCenterPIN(t *testing.T) {
	cfg := rcfg(dp("cc", "public", "10",
		detail("0", "condition", "destination_number", `^(3000)(\d{0,20})$`, ""),
		detail("0", "action", "set", "destination_number=$1", ""),
		detail("0", "action", "set", "pin_number=$2", ""),
		detail("0", "action", "lua", "app.lua conference_center", ""),
	))
	cfg.Conferences = []model.Conference{{
		UUID: "cc1", DomainUUID: "d1", Name: "main", Extension: "3000", Enabled: true,
		Rooms: []model.ConferenceRoom{{UUID: "r1", MeetingUUID: "m1", ModeratorPIN: "4321", ParticipantPIN: "1234",
			WaitMod: true, Mute: true, MaxMembers: "10", Enabled: true}},
	}}
	in := rinterp(cfg)
	got := body(in.RunVoice(destCall("3000"), ""))
	if !strings.Contains(got, `/confpin?center=cc1`) {
		t.Fatalf("PIN prompt: %s", got)
	}
	got = body(cb(in, EndpointConfPIN, destCall("3000"), "center=cc1&seq=1", "1234"))
	want := `<Response><Dial action="https://rt.example.com/domain/d1/dial?seq=2" method="POST"><Conference startConferenceOnEnter="false" muted="true" maxParticipants="10">pbx-example-com--m1</Conference></Dial></Response>`
	if got != want {
		t.Fatalf("participant join:\n got %s\nwant %s", got, want)
	}

	// The PIN dialed after the extension skips the prompt.
	in = rinterp(cfg)
	got = body(in.RunVoice(destCall("30004321"), ""))
	if !strings.Contains(got, `startConferenceOnEnter="true"`) || strings.Contains(got, "muted") {
		t.Fatalf("moderator join via dialed PIN: %s", got)
	}

	// The moderator ends the room when it is set to, a participant never.
	room := &cfg.Conferences[0].Rooms[0]
	room.ModeratorEnds, room.Silent, room.Record, room.AnnounceRecording = true, true, true, true
	for pin, ends := range map[string]bool{"4321": true, "1234": false} {
		got = body(rinterp(cfg).RunVoice(destCall("3000"+pin), ""))
		if strings.Contains(got, `endConferenceOnExit="true"`) != ends ||
			!strings.HasPrefix(got, `<Response><Say>Recording started.</Say><Dial`) || !strings.Contains(got, `beep="false"`) {
			t.Fatalf("PIN %s: %s", pin, got)
		}
	}

	// Four bad PINs: bad-pin message and hang up.
	in = rinterp(cfg)
	in.RunVoice(destCall("3000"), "")
	for seq := 1; seq <= 3; seq++ {
		got = body(cb(in, EndpointConfPIN, destCall("3000"), fmt.Sprintf("center=cc1&seq=%d", seq), "99"))
		if !strings.Contains(got, "<Gather") {
			t.Fatalf("attempt %d should re-prompt: %s", seq, got)
		}
	}
	got = body(cb(in, EndpointConfPIN, destCall("3000"), "center=cc1&seq=4", "99"))
	if !strings.HasSuffix(got, "<Hangup/></Response>") {
		t.Fatalf("fourth failure should hang up: %s", got)
	}
}

func TestPINNumberLua(t *testing.T) {
	cfg := rcfg(dp("pin", "public", "10",
		detail("0", "condition", "destination_number", `^9(\d+)$`, ""),
		detail("0", "action", "set", "pin_number=database", ""),
		detail("0", "action", "lua", "pin_number.lua", ""),
		detail("0", "action", "bridge", "$1", ""),
	))
	cfg.PINNumbers = []model.PINNumber{{UUID: "p1", DomainUUID: "d1", PIN: "2468", AccountCode: "acct7", Enabled: true}}
	in := rinterp(cfg)
	got := body(in.RunVoice(destCall("98025550102"), ""))
	if !strings.Contains(got, "/pinnumber?seq=1") {
		t.Fatalf("PIN prompt: %s", got)
	}
	got = body(cb(in, EndpointPINNumber, destCall("98025550102"), "seq=1", "0000"))
	if !strings.Contains(got, "Authentication failed.") || !strings.Contains(got, "seq=2") {
		t.Fatalf("wrong PIN should retry: %s", got)
	}
	got = body(cb(in, EndpointPINNumber, destCall("98025550102"), "seq=2", "2468"))
	if !strings.Contains(got, "<Number>+18025550102</Number>") {
		t.Fatalf("correct PIN should continue the dialplan: %s", got)
	}
}

// pin_number=voicemail asks for an extension and checks its mailbox password.
func TestPINNumberLuaVoicemail(t *testing.T) {
	cfg := rcfg(dp("pin", "public", "10",
		detail("0", "condition", "destination_number", `^9(\d+)$`, ""),
		detail("0", "action", "set", "pin_number=voicemail", ""),
		detail("0", "action", "lua", "pin_number.lua", ""),
		detail("0", "action", "bridge", "$1", ""),
	))
	cfg.Voicemails = []model.Voicemail{
		{UUID: "v1", DomainUUID: "d1", Extension: "1000", Password: "1234", Enabled: true},
		{UUID: "v2", DomainUUID: "d1", Extension: "1001", Password: "5678"},
		{UUID: "v3", DomainUUID: "d1", Extension: "1002", Enabled: true},
	}
	const ext, pin, fail, through = "enter your extension", "enter your pin", "Authentication failed.", "<Number>+18025550102</Number>"
	for name, steps := range map[string][][2]string{
		"right":             {{"1000", pin}, {"1234", through}},
		"wrong, then right": {{"1000", pin}, {"0000", fail}, {"1000", pin}, {"1234", through}},
		"three wrong":       {{"1000", pin}, {"0000", ext}, {"1000", pin}, {"0000", ext}, {"1000", pin}, {"0000", "<Hangup/>"}},
		"mailbox off":       {{"1001", pin}, {"5678", fail}},
		"no password set":   {{"1002", pin}, {"", fail}},
		"no extension":      {{"", ext}, {"", ext}, {"", "<Hangup/>"}},
		"mailbox uuid":      {{"v1", pin}, {"1234", fail}},
	} {
		t.Run(name, func(t *testing.T) {
			in := rinterp(cfg)
			if got := body(in.RunVoice(destCall("98025550102"), "")); !strings.Contains(got, ext) {
				t.Fatalf("extension prompt: %s", got)
			}
			for i, s := range steps {
				if got := body(cb(in, EndpointPINNumber, destCall("98025550102"), "", s[0])); !strings.Contains(got, s[1]) {
					t.Fatalf("step %d (%q): got %s, want %q", i+1, s[0], got, s[1])
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// request handling, sessions, state
// ---------------------------------------------------------------------------

func TestHandleRejectsUnknownDomainAndMissingCallSid(t *testing.T) {
	in := rinterp(rcfg(dp("g", "public", "10",
		detail("0", "condition", "destination_number", `^9(\d+)$`, ""),
		detail("0", "action", "bridge", "sofia/gateway/gw1/$1", ""),
	)))
	c := destCall("918025550102")
	c.DomainUUID = "not-a-domain"
	if _, err := in.Handle(Request{Endpoint: EndpointVoice, Call: c}); !errors.Is(err, ErrUnknownDomain) {
		t.Fatalf("unknown domain: %v", err)
	}
	c = destCall("1")
	c.CallSid = ""
	if _, err := in.Handle(Request{Endpoint: EndpointVoice, Call: c}); !errors.Is(err, ErrMissingCallSid) {
		t.Fatalf("missing CallSid: %v", err)
	}
}

func TestConcurrentCallbacksSameCallSid(t *testing.T) {
	in := rinterp(ivrCfg())
	in.RunVoice(destCall("8200"), "")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				in.RunIVRDigits(destCall("8200"), "m1", "7")
				in.RunVoice(destCall("8200"), "")
			}
		}()
	}
	wg.Wait()
}

func TestSessionCapAndSweep(t *testing.T) {
	in := rinterp(ivrCfg())
	in.SetMaxSessions(2)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in.Now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		c := destCall("8200")
		c.CallSid = fmt.Sprintf("CA%d", i)
		in.RunVoice(c, "")
	}
	c := destCall("8200")
	c.CallSid = "CA-over"
	if _, err := in.Handle(Request{Endpoint: EndpointVoice, Call: c}); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("cap: %v", err)
	}
	now = now.Add(sessionTTL + time.Minute)
	if n := in.SweepSessions(); n != 2 {
		t.Fatalf("swept %d, want 2", n)
	}
	if _, err := in.Handle(Request{Endpoint: EndpointVoice, Call: c}); err != nil {
		t.Fatalf("after sweep: %v", err)
	}
}

func TestDomainTimeZone(t *testing.T) {
	cfg := rcfg(dp("tc", "public", "10",
		detail("0", "condition", "destination_number", "^8100$", ""),
		detail("0", "condition", "hour", "9-17", ""),
		detail("0", "action", "playback", "http://cdn/open.wav", ""),
	))
	// 2026-12-08 12:00 UTC is 07:00 in New York: closed.
	cfg.Domains[0].Settings = map[string]string{"domain/time_zone/name": "America/New_York"}
	got := body(interp(cfg).RunVoice(destCall("8100"), ""))
	if strings.Contains(got, "open.wav") {
		t.Fatalf("time condition must use the domain zone: %s", got)
	}
	// An inline timezone channel variable wins.
	cfg.Dialplans[0].Details = append([]model.DialplanDetail{
		{Group: "-1", Tag: "condition", Enabled: true},
		{Group: "-1", Tag: "action", Type: "set", Data: "timezone=UTC", Inline: true, Enabled: true},
	}, cfg.Dialplans[0].Details...)
	cfg.Dialplans[0].Details[0].BreakOn = "never"
	got = body(interp(cfg).RunVoice(destCall("8100"), ""))
	if !strings.Contains(got, "open.wav") {
		t.Fatalf("timezone variable should win: %s", got)
	}
}

func TestUserDataExpansionAndDestinationReseed(t *testing.T) {
	cfg := rcfg(
		dp("p", "public", "10",
			detail("0", "condition", "destination_number", "^7000$", ""),
			detail("0", "action", "transfer", "1000 XML pbx.example.com", ""),
		),
		dp("q", "pbx.example.com", "10",
			detail("0", "condition", "${user_exists(id ${destination_number} ${domain_name})}", "^true$", ""),
			detail("0", "action", "log", "x", ""),
			detail("0", "action", "playback", "http://cdn/${destination_number}-${user_data(${destination_number}@${domain_name} var forward_no_answer_enabled)}.wav", ""),
		),
	)
	in := rinterp(cfg)
	in.RunVoice(destCall("7000"), "")
	c := destCall("7000")
	c.Context = "pbx.example.com"
	got := body(in.RunVoice(c, "1000"))
	if !strings.Contains(got, "http://cdn/1000-true.wav") {
		t.Fatalf("user_data/destination after transfer: %s", got)
	}
}

func TestResolveSIPCaller(t *testing.T) {
	cfg := rcfg()
	cfg.Provisioned.SIPDomains = map[string]string{"pbx.example.com": "pbx-example-com.vml.voice.tel"}
	in := New(cfg)
	x, dialed, ok := in.ResolveSIPCaller("d1", "sip:1000@pbx-example-com.vml.voice.tel", "sip:*21@pbx-example-com.vml.voice.tel")
	if !ok || x.Extension != "1000" || dialed != "*21" {
		t.Fatalf("resolve: %v %q %v", x, dialed, ok)
	}
	if _, _, ok := in.ResolveSIPCaller("d1", "+18025550102", "+12165550101"); ok {
		t.Fatal("a PSTN caller must not resolve to an extension")
	}
	if _, _, ok := in.ResolveSIPCaller("d1", "sip:1000@evil.example.com", "sip:*21@x"); ok {
		t.Fatal("a foreign SIP host must not resolve")
	}
}

func TestToggleStatePersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	f := testCallFlow("")
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallFlows: []model.CallFlow{f},
		Dialplans: []model.Dialplan{dp("t", "public", "1",
			detail("0", "condition", "destination_number", `^\*7000$`, ""),
			detail("0", "action", "set", "feature_code=true", ""),
			detail("0", "action", "set", "call_flow_uuid=cf1", ""),
			detail("0", "action", "lua", "call_flow.lua", ""),
		)},
	}
	in := interp(cfg)
	if err := in.UseStateFile(path); err != nil {
		t.Fatal(err)
	}
	in.RunVoice(destCall("*7000"), "")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	in2 := interp(cfg)
	if err := in2.UseStateFile(path); err != nil {
		t.Fatal(err)
	}
	if got := in2.flowStatus(&cfg.CallFlows[0]); got != "false" {
		t.Fatalf("restored status = %q", got)
	}
}

func TestReloadSwapsConfig(t *testing.T) {
	in := rinterp(rcfg(dp("a", "public", "1",
		detail("0", "condition", "destination_number", "^1$", ""),
		detail("0", "action", "playback", "http://cdn/old.wav", ""),
	)))
	in.Reload(rcfg(dp("a", "public", "1",
		detail("0", "condition", "destination_number", "^1$", ""),
		detail("0", "action", "playback", "http://cdn/new.wav", ""),
	)))
	if got := body(in.RunVoice(destCall("1"), "")); !strings.Contains(got, "new.wav") {
		t.Fatalf("reload: %s", got)
	}
}

func TestRespondUsesTwilioRejectReasons(t *testing.T) {
	in := rinterp(rcfg(dp("a", "public", "1",
		detail("0", "condition", "destination_number", "^1$", ""),
		detail("0", "action", "respond", "603 Decline", ""),
	)))
	if got := body(in.RunVoice(destCall("1"), "")); got != `<Response><Reject reason="rejected"/></Response>` {
		t.Fatalf("respond 603: %s", got)
	}
}

func TestNormalizeNumber(t *testing.T) {
	cases := map[string]string{
		"8025550102":      "+18025550102",
		"18025550102":     "+18025550102",
		"+18025550102":    "+18025550102",
		"011442071234567": "+442071234567",
		"1000":            "1000",
		"(802) 555-0102":  "+18025550102",
	}
	for in, want := range cases {
		if got := NewVars(nil, nil, nil).normalizeNumber(in); got != want {
			t.Errorf("normalizeNumber(%q) = %q, want %q", in, got, want)
		}
	}
}

// A reload replaces the SIP domain mapping, for calls and callers alike, and
// may run while calls are being served.
func TestReloadReplacesSIPDomains(t *testing.T) {
	cfg := func(sip string) *model.Config {
		c := rcfg(dp("p", "public", "10",
			detail("0", "condition", "destination_number", "^1000$", ""),
			detail("0", "action", "bridge", "user/1000@${domain_name}", "")))
		if sip != "" {
			c.Provisioned.SIPDomains = map[string]string{"pbx.example.com": sip}
		}
		return c
	}
	in := rinterp(cfg("old.vml.voice.tel"))
	resolves := func(host string) bool {
		_, _, ok := in.ResolveSIPCaller("d1", "sip:1000@"+host, "sip:1001@"+host)
		return ok
	}
	in.Reload(cfg("new.vml.voice.tel"))
	if resolves("old.vml.voice.tel") || !resolves("new.vml.voice.tel") {
		t.Error("callers are still resolved by the old mapping")
	}
	if got := body(in.RunVoice(destCall("1000"), "")); !strings.Contains(got, "sip:1000@new.vml.voice.tel") {
		t.Errorf("bridge: %s", got)
	}
	in.Reload(cfg(""))
	if resolves("new.vml.voice.tel") {
		t.Error("a removed mapping still applies")
	}

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for n := range 200 {
				if i == 0 {
					in.Reload(cfg(fmt.Sprintf("sip-%d.vml.voice.tel", n)))
				} else {
					resolves("new.vml.voice.tel")
				}
			}
		})
	}
	wg.Wait()
}

// mod_dialplan_xml: the last condition evaluated decides whether a dialplan
// matched, and one whose anti-actions ran did.
func TestLastConditionDecidesTheMatch(t *testing.T) {
	first := func(second ...model.DialplanDetail) *model.Config {
		return rcfg(
			dp("a", "public", "10", append([]model.DialplanDetail{
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("1", "condition", "caller_id_number", "^nobody$", ""),
				detail("1", "action", "playback", "http://cdn/never.wav", ""),
			}, second...)...),
			dp("b", "public", "20",
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("0", "action", "playback", "http://cdn/next.wav", "")),
		)
	}
	if got := body(rinterp(first()).RunVoice(destCall("1000"), "")); !strings.Contains(got, "next.wav") {
		t.Errorf("the hunt stopped at a dialplan that did not match: %s", got)
	}
	got := body(rinterp(first(detail("1", "anti-action", "playback", "http://cdn/anti.wav", ""))).RunVoice(destCall("1000"), ""))
	if !strings.Contains(got, "anti.wav") || strings.Contains(got, "next.wav") {
		t.Errorf("an anti-action counts as a match: %s", got)
	}
}

func TestDialplansForEveryDomain(t *testing.T) {
	for _, c := range []struct {
		dialplan, call string
		runs           bool
	}{
		{"${domain_name}", "pbx.example.com", true},
		{"global", "pbx.example.com", true},
		{"global", "custom", true},
		{"pbx.example.com", "pbx.example.com", true},
		{"public", "public", true},
		{"public@pbx.example.com", "public@pbx.example.com", true},
		{"${domain_name}", "public", false},
		{"global", "public", false},
		{"global", "public@pbx.example.com", false},
		{"public", "pbx.example.com", false},
		{"pbx.example.com.public", "pbx.example.com.public", true},
		{"${domain_name}", "pbx.example.com.public", false},
		{"global", "pbx.example.com.public", false},
	} {
		every := dp("p", c.dialplan, "10",
			detail("0", "condition", "destination_number", "^1000$", ""),
			detail("0", "action", "playback", "http://cdn/ran.wav", ""))
		every.DomainUUID = ""
		call := destCall("1000")
		call.Context = c.call
		got := body(rinterp(rcfg(every)).RunVoice(call, ""))
		if strings.Contains(got, "ran.wav") != c.runs {
			t.Errorf("dialplan in %q, call in %q: %s", c.dialplan, c.call, got)
		}
	}
}

func TestIVRMenuCIDPrefix(t *testing.T) {
	cfg := ivrCfg()
	cfg.IVRMenus[0].CIDPrefix = "9"

	named := destCall("8200")
	in := rinterp(cfg)
	in.RunVoice(named, "")
	sess := in.sessions.sessions[named.CallSid]
	if sess == nil {
		t.Fatal("no session for the IVR call")
	}
	if got := sess.Vars["caller_id_name"]; got != "9#Alice" {
		t.Errorf("caller_id_name = %q, want 9#Alice", got)
	}
	if got := sess.Vars["effective_caller_id_name"]; got != "9#Alice" {
		t.Errorf("effective_caller_id_name = %q, want 9#Alice", got)
	}

	// An unnamed caller's name is the number in FreeSWITCH.
	unnamed := destCall("8200")
	unnamed.CallerIDName = ""
	in = rinterp(cfg)
	in.RunVoice(unnamed, "")
	sess = in.sessions.sessions[unnamed.CallSid]
	if sess == nil {
		t.Fatal("no session for the unnamed IVR call")
	}
	if got := sess.Vars["caller_id_name"]; got != "9#"+unnamed.CallerIDNumber {
		t.Errorf("caller_id_name = %q, want the prefixed number", got)
	}
	if got := sess.Vars["effective_caller_id_name"]; got != "9#"+unnamed.CallerIDNumber {
		t.Errorf("effective_caller_id_name = %q, want the prefixed number", got)
	}
}
