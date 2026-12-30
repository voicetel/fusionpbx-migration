package runtime

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// ---------------------------------------------------------------------------
// Vars / expansion
// ---------------------------------------------------------------------------

func TestVarsExpand_ChannelDomainGlobal(t *testing.T) {
	v := NewVars(
		map[string]string{"destination_number": "1000"},
		map[string]string{"domain_name": "pbx.example.com"},
		map[string]string{"global_thing": "gv"},
	)
	if got := v.Expand("user/${destination_number}@${domain_name}"); got != "user/1000@pbx.example.com" {
		t.Fatalf("expand: %q", got)
	}
	if got := v.Expand("${global_thing}"); got != "gv" {
		t.Fatalf("global fallback: %q", got)
	}
	if got := v.Expand("[${missing}]"); got != "[]" {
		t.Fatalf("unknown expands empty: %q", got)
	}
	// $$ form is the same table for our purposes.
	if got := v.Expand("$${domain_name}"); got != "pbx.example.com" {
		t.Fatalf("dollar-dollar: %q", got)
	}
}

func TestVarsExpand_APILeftVerbatim(t *testing.T) {
	v := NewVars(nil, nil, nil)
	in := "${user_data(default 1000 foo)}"
	if got := v.Expand(in); got != in {
		t.Fatalf("api expansion should be left verbatim, got %q", got)
	}
}

func TestVarsSetPrecedence(t *testing.T) {
	v := NewVars(map[string]string{"x": "chan"}, map[string]string{"x": "dom"}, nil)
	if got, _ := v.Get("x"); got != "chan" {
		t.Fatalf("channel should win: %q", got)
	}
	v.Set("x", "new")
	if got, _ := v.Get("x"); got != "new" {
		t.Fatalf("set should win: %q", got)
	}
}

// ---------------------------------------------------------------------------
// Condition matching
// ---------------------------------------------------------------------------

func call() *Call {
	return &Call{
		CallSid: "CA1", DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: "1000",
		CallerIDNumber: "15551234567", CallerIDName: "Alice",
	}
}

func TestMatchCondition(t *testing.T) {
	c := call()
	v := NewVars(map[string]string{"custom_flag": "yes", "domain_name": "pbx.example.com"}, nil, nil)

	cases := []struct {
		field, expr string
		want        bool
	}{
		{"destination_number", "^1000$", true},
		{"destination_number", "^2000$", false},
		{"destination_number", "^10..$", true}, // search/regex
		{"caller_id_number", "^\\+?15551234567$", true},
		{"caller_id_name", "Alice", true},
		{"context", "public", true},
		{"${domain_name}", "pbx.example.com", true},
		{"domain_name", "^$", true},               // not a profile field: tests ""
		{"domain_name", "pbx.example.com", false}, // domain_name is a channel var, not a profile field
		{"CALLER_ID_NUMBER", `^15551234567$`, true},
		{"", "", true}, // bare condition always matches
		{"${custom_flag}", "^yes$", true},
		{"custom_flag", "^yes$", false}, // bare non-profile field tests "", not variables
		{"destination_number", "", true},
		{"destination_number", "(", false},               // invalid regex → no match
		{"destination_number", `^(?!2000)\d{4}$`, true},  // PCRE-only syntax
		{"destination_number", `^(?!1000)\d{4}$`, false}, // PCRE-only syntax
		{"no_such_var_anywhere", "^x$", false},
	}
	for _, tc := range cases {
		if got, _ := matchCondition(tc.field, tc.expr, c, v, time.UTC, time.UTC); got != tc.want {
			t.Errorf("matchCondition(%q,%q)=%v want %v", tc.field, tc.expr, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Group ordering + break semantics
// ---------------------------------------------------------------------------

func detail(group, tag, typ, data, brk string) model.DialplanDetail {
	return model.DialplanDetail{Group: group, Tag: tag, Type: typ, Data: data, BreakOn: brk, Enabled: true}
}

func TestGroupDetails_Grouping(t *testing.T) {
	details := []model.DialplanDetail{
		detail("0", "condition", "destination_number", "^1000$", ""),
		detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
		detail("1", "condition", "caller_id_number", "^1555", "on-true"),
		detail("1", "anti-action", "hangup", "", ""),
	}
	groups := groupDetails(details)
	if len(groups) != 2 {
		t.Fatalf("want 2 groups, got %d", len(groups))
	}
	if len(groups[0].conditions) != 1 || len(groups[0].actions) != 1 {
		t.Fatalf("group0 shape wrong: %+v", groups[0])
	}
	if groups[0].breakOn != "on-false" {
		t.Fatalf("group0 default break should be on-false, got %q", groups[0].breakOn)
	}
	if len(groups[1].conditions) != 1 || len(groups[1].antiActions) != 1 {
		t.Fatalf("group1 shape wrong: %+v", groups[1])
	}
	if groups[1].breakOn != "on-true" {
		t.Fatalf("group1 break should be on-true, got %q", groups[1].breakOn)
	}
}

func TestGroupDetails_DisabledSkipped(t *testing.T) {
	d := detail("0", "action", "hangup", "", "")
	d.Enabled = false
	if groups := groupDetails([]model.DialplanDetail{d}); len(groups) != 0 {
		t.Fatalf("disabled detail should be skipped, got %d groups", len(groups))
	}
}

func TestShouldStop(t *testing.T) {
	cases := []struct {
		brk     string
		matched bool
		want    bool
	}{
		{"on-false", true, false},
		{"on-false", false, true},
		{"", true, false}, // default on-false
		{"on-true", true, true},
		{"on-true", false, false},
		{"always", false, true},
		{"always", true, true},
		{"never", true, false},
		{"never", false, false},
	}
	for _, tc := range cases {
		cg := condGroup{breakOn: tc.brk}
		if got := cg.shouldStop(tc.matched); got != tc.want {
			t.Errorf("break %q matched=%v: shouldStop=%v want %v", tc.brk, tc.matched, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// End-to-end golden TwiML
// ---------------------------------------------------------------------------

func interp(cfg *model.Config) *Interpreter {
	in := New(cfg)
	in.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
	in.DefaultLocation = time.UTC // goldens pin wall-clock time in UTC
	return in
}

func TestRunVoice_BridgeGolden(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp1", DomainUUID: "d1", Name: "local", Context: "public",
			Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(call(), ""))
	want := `<?xml version="1.0" encoding="UTF-8"?><Response><Dial timeout="55"><Sip>sip:1000@pbx.example.com</Sip></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("bridge golden:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_PlaybackSleepGolden(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^2000$", ""),
				detail("0", "action", "playback", "http://cdn/a.wav", ""),
				detail("0", "action", "sleep", "1500", ""),
			},
		}},
	}
	c := call()
	c.DestinationNumber = "2000"
	got := string(interp(cfg).RunVoice(c, ""))
	want := `<?xml version="1.0" encoding="UTF-8"?><Response><Play>http://cdn/a.wav</Play><Pause length="2"/><Hangup/></Response>`
	if got != want {
		t.Fatalf("playback/sleep golden:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_NoMatchHangup(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^9999$", ""),
				detail("0", "action", "bridge", "user/9999@pbx.example.com", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(call(), ""))
	if !strings.Contains(got, "<Hangup/>") {
		t.Fatalf("no match should hang up, got %s", got)
	}
}

func TestRunVoice_BridgeHangupAfter(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("0", "action", "set", "hangup_after_bridge=true", ""),
				detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(call(), ""))
	want := `<?xml version="1.0" encoding="UTF-8"?><Response><Dial timeout="55"><Sip>sip:1000@pbx.example.com</Sip></Dial><Hangup/></Response>`
	if got != want {
		t.Fatalf("hangup_after_bridge golden:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_SIPDomainMapping(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("0", "action", "bridge", "user/1000@pbx.example.com", ""),
			},
		}},
	}
	cfg.Provisioned.SIPDomains = map[string]string{"pbx.example.com": "tenant.vml.voice.tel"}
	in := interp(cfg)
	got := string(in.RunVoice(call(), ""))
	if !strings.Contains(got, "sip:1000@tenant.vml.voice.tel") {
		t.Fatalf("SIP domain not mapped: %s", got)
	}
}

func TestRunVoice_TransferReentry(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp-conf", DomainUUID: "d1", Name: "conf", Context: "default",
			Order: "100", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Order: "10", Tag: "condition", Type: "destination_number", Data: "^3000$", Enabled: true},
				{Group: "0", Order: "20", Tag: "action", Type: "conference", Data: "3000@default", Enabled: true},
			},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"
	// A transfer re-entry (?transfer_to=3000&context=default) re-evaluates
	// the dialplan for the new destination instead of redirecting again.
	c := call()
	c.Context = "default"
	got := string(in.RunVoice(c, "3000"))
	want := xmlHeader + `<Response><Dial action="https://rt.example.com/domain/d1/dial?seq=1" method="POST"><Conference>pbx-example-com--3000</Conference></Dial></Response>`
	if got != want {
		t.Fatalf("transfer re-entry should dispatch the destination:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_TransferReentry_NoMatch(t *testing.T) {
	cfg := &model.Config{Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}}}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"
	got := string(in.RunVoice(call(), "3000"))
	want := xmlHeader + `<Response><Hangup/></Response>`
	if got != want {
		t.Fatalf("unmatched re-entry should hang up:\n got %s\nwant %s", got, want)
	}
}

func TestRunVoice_TransferKeepsSessionVars(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{
			{
				UUID: "dp-set", DomainUUID: "d1", Name: "set then transfer", Context: "public",
				Order: "100", Enabled: true,
				Details: []model.DialplanDetail{
					detail("0", "condition", "destination_number", "^7000$", ""),
					detail("0", "action", "set", "transfer_marker=set", ""),
					detail("0", "action", "transfer", "1000 XML default", ""),
				},
			},
			{
				UUID: "dp-marker", DomainUUID: "d1", Name: "marker", Context: "default",
				Order: "100", Enabled: true,
				Details: []model.DialplanDetail{
					detail("0", "condition", "${transfer_marker}", "^set$", ""),
					detail("0", "action", "playback", "http://cdn.example.com/marker.wav", ""),
				},
			},
		},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"

	// First fetch: set + transfer. The Redirect continues the call, so the
	// session (and transfer_marker) must survive to the re-entry.
	c1 := call()
	c1.DestinationNumber = "7000"
	if got := string(in.RunVoice(c1, "")); !strings.Contains(got, "transfer_to=1000") {
		t.Fatalf("first fetch should redirect, got %s", got)
	}
	// Re-entry in the transfer context sees the variable set before the
	// transfer, mirroring a FreeSWITCH channel that keeps its vars.
	c := call()
	c.Context = "default"
	got := string(in.RunVoice(c, "1000"))
	want := xmlHeader + `<Response><Play>http://cdn.example.com/marker.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("transfer should keep session vars:\n got %s\nwant %s", got, want)
	}
}

func TestRunIVRDigits_RetriesAccumulate(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		IVRMenus: []model.IVRMenu{{
			UUID: "ivr1", DomainUUID: "d1", Name: "main", Extension: "5000",
			TimeoutMS: "5000", MaxRetries: "2", InvalidSound: "http://cdn/invalid.wav",
			Options: []model.IVRMenuOption{{Digits: "1", Action: "hangup"}},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"

	// First invalid entry: re-prompt. The re-prompt's Gather continues the
	// call, so the retry counter must survive on the session.
	if got := string(in.RunIVRDigits(call(), "ivr1", "9")); !strings.Contains(got, "<Gather") {
		t.Fatalf("first invalid entry should re-prompt, got %s", got)
	}
	// Second invalid entry exhausts max_failures=2: ivr_menu.lua plays the
	// invalid sound, gives up and returns to the (empty) dialplan.
	got := string(in.RunIVRDigits(call(), "ivr1", "9"))
	want := xmlHeader + `<Response><Play>http://cdn/invalid.wav</Play><Hangup/></Response>`
	if got != want {
		t.Fatalf("retries should accumulate across callbacks:\n got %s\nwant %s", got, want)
	}
}

func TestRunIVRDigits_Option(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		IVRMenus: []model.IVRMenu{{
			UUID: "ivr1", DomainUUID: "d1", Name: "main", Extension: "5000",
			TimeoutMS: "5000", MaxRetries: "3",
			Options: []model.IVRMenuOption{
				{Digits: "1", Action: "transfer", Param: "1000 XML public"},
			},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"
	got := string(in.RunIVRDigits(call(), "ivr1", "1"))
	if !strings.Contains(got, "transfer_to=1000") {
		t.Fatalf("ivr option should transfer, got %s", got)
	}
}

func TestRunIVRDigits_RepromptOnInvalid(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		IVRMenus: []model.IVRMenu{{
			UUID: "ivr1", DomainUUID: "d1", Name: "main", Extension: "5000",
			TimeoutMS: "5000", MaxRetries: "3", Greeting: "http://cdn/g.wav",
			Options: []model.IVRMenuOption{{Digits: "1", Action: "hangup"}},
		}},
	}
	in := interp(cfg)
	in.BaseURL = "https://rt.example.com"
	// First invalid entry: re-prompt with a Gather.
	got := string(in.RunIVRDigits(call(), "ivr1", "9"))
	if !strings.Contains(got, "<Gather") {
		t.Fatalf("invalid digits should re-prompt, got %s", got)
	}
}

// ---------------------------------------------------------------------------
// Bridge leg parsing
// ---------------------------------------------------------------------------

func TestSplitBridgeLegs(t *testing.T) {
	got := splitBridgeLegs("{a=1,b=2}user/1000@d,user/2000@d")
	if len(got) != 2 {
		t.Fatalf("want 2 legs, got %d: %v", len(got), got)
	}
	if !strings.HasPrefix(got[0], "{a=1,b=2}") {
		t.Fatalf("brace prefix should stay with leg 0: %q", got[0])
	}
}

func TestActBridge_MultipleLegsSimultaneous(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^1000$", ""),
				detail("0", "action", "bridge", "user/1000@pbx.example.com,user/1001@pbx.example.com", ""),
			},
		}},
	}
	got := string(interp(cfg).RunVoice(call(), ""))
	if strings.Count(got, "<Sip>") != 2 {
		t.Fatalf("want 2 simultaneous sip legs, got %s", got)
	}
	if !strings.Contains(got, "sip:1000@pbx.example.com") || !strings.Contains(got, "sip:1001@pbx.example.com") {
		t.Fatalf("missing legs: %s", got)
	}
}

// TestActRecord_MapsFreeSWITCHArgs pins the record app's argument mapping
// (data holds the argument string; the app name is the action type):
// limit (optional "+") → maxLength, and the trailing-silence stop — armed
// only by a positive threshold, with silence_hits meaning seconds (FreeSWITCH
// counts samplerate*silence_hits/samples_per_packet 20 ms frames) and a 3 s
// default — against Twilio's <Record timeout> where timeout="0" disables.
func TestActRecord_MapsFreeSWITCHArgs(t *testing.T) {
	cases := []struct {
		data string
		want string
	}{
		// data is the record app's argument string (the app name is the
		// action type): <path> [+<limit>] [<thresh>] [<hits>].
		{"/tmp/x.wav", `<Record timeout="0"`},                          // no threshold: FreeSWITCH records to limit/hangup
		{"/tmp/x.wav 30", `<Record maxLength="30" timeout="0"`},        // limit only
		{"/tmp/x.wav +30", `<Record maxLength="30" timeout="0"`},       // FreeSWITCH allows a +limit
		{"/tmp/x.wav 30 400", `<Record maxLength="30" timeout="3"`},    // threshold arms the 3 s default
		{"/tmp/x.wav 30 400 5", `<Record maxLength="30" timeout="5"`},  // silence_hits = seconds of silence
		{"/tmp/x.wav 30 400 0", `<Record maxLength="30" timeout="3"`},  // hits 0: FreeSWITCH's default
		{"/tmp/x.wav 30 0 5", `<Record maxLength="30" timeout="0"`},    // thresh 0: detection unarmed
		{"/tmp/x.wav 30 x 5", `<Record maxLength="30" timeout="0"`},    // non-numeric thresh: unarmed
		{"/tmp/x.wav 30 400 -1", `<Record maxLength="30" timeout="3"`}, // negative hits: default
	}
	for _, tc := range cases {
		cfg := &model.Config{
			Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
			Dialplans: []model.Dialplan{{
				UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
				Details: []model.DialplanDetail{
					detail("0", "condition", "destination_number", "^1000$", ""),
					detail("0", "action", "record", tc.data, ""),
				},
			}},
		}
		got := string(interp(cfg).RunVoice(call(), ""))
		if !strings.Contains(got, tc.want) {
			t.Errorf("record %q: want %s in %s", tc.data, tc.want, got)
		}
	}
}

// The record app ends on the keys of playback_terminators, "*" by default.
func TestRecordTerminators(t *testing.T) {
	for set, want := range map[string]string{
		"": "*", "#": "#", "any": "1234567890*#", "none": "*", "#*0123456789": "#*0123456789", "AB1": "1",
	} {
		cfg := rcfg(dp("p", "public", "10",
			detail("0", "condition", "destination_number", "^700$", ""),
			detail("0", "action", "set", "playback_terminators="+set, ""),
			detail("0", "action", "record", "/tmp/x.wav 30", "")))
		got := body(rinterp(cfg).RunVoice(destCall("700"), ""))
		if !strings.Contains(got, `finishOnKey="`+want+`" playBeep="false"`) {
			t.Errorf("playback_terminators=%q: got %s, want %q", set, got, want)
		}
	}
}
