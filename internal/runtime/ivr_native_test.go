package runtime

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// nativeCfg is a menu m1, and m2 which its key 7 opens, for the ivr
// application. The dialplan transfers to 1001 after it.
func nativeCfg() *model.Config {
	cfg := ivrCfg()
	cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "x7", DomainUUID: "d1", Extension: "7001234", Enabled: true})
	cfg.Dialplans[0].Details[2] = detail("0", "action", "ivr", "m1", "")
	m := &cfg.IVRMenus[0]
	m.MaxRetries, m.MaxTimeouts, m.DigitLen, m.ConfirmKey = "3", "2", "7", "*"
	m.Options = []model.IVRMenuOption{
		{Digits: "1", Action: "menu-exec-app", Param: "transfer 1000 XML pbx.example.com"},
		{Digits: "2", Action: "menu-exec-app", Param: "playback http://cdn/hours.wav"},
		{Digits: "3", Action: "menu-exec-app", Param: "bridge user/1000@pbx.example.com"},
		{Digits: `/^8(\d)$/`, Action: "menu-exec-app", Param: "transfer 100$1 XML pbx.example.com"},
		{Digits: "7", Action: "menu-sub", Param: "m2"},
		{Digits: "9", Action: "menu-exit"},
	}
	cfg.IVRMenus = append(cfg.IVRMenus, model.IVRMenu{
		UUID: "m2", DomainUUID: "d1", Name: "sub", Greeting: "http://cdn/sub.wav", ExitSound: "http://cdn/subexit.wav",
		MaxRetries: "1", MaxTimeouts: "1", TimeoutMS: "3000", DigitLen: "1",
		Options: []model.IVRMenuOption{
			{Digits: "0", Action: "menu-back"}, {Digits: "8", Action: "menu-top"}, {Digits: "9", Action: "menu-exit"},
			{Digits: "7", Action: "menu-sub", Param: "m1"},
		},
	})
	return cfg
}

// menuCall enters each of digits at the prompt before it and returns the last
// document.
func menuCall(t *testing.T, in *Interpreter, digits ...string) string {
	t.Helper()
	got := body(in.RunVoice(destCall("8200"), ""))
	for _, d := range digits {
		sess := in.sessions.sessions[destCall("8200").CallSid]
		if sess == nil || sess.Pending == nil || sess.Pending.Kind != "ivr" {
			t.Fatalf("no menu before %q: %s", d, got)
		}
		got = body(cb(in, EndpointIVR, destCall("8200"), "menu="+sess.Pending.Ref+"&seq="+strconv.Itoa(sess.Pending.Seq), d))
	}
	return got
}

func TestIVRApplication(t *testing.T) {
	const (
		long, short = `<Play>http://cdn/long.wav</Play></Gather>`, `<Play>http://cdn/short.wav</Play></Gather>`
		sub         = `<Play>http://cdn/sub.wav</Play></Gather>`
		invalid     = `<Response><Play>http://cdn/invalid.wav</Play><Gather`
		exit        = `<Response><Play>http://cdn/exit.wav</Play><Redirect>` + rt + `/domain/d1/voice?context=pbx.example.com&amp;transfer_to=1001<`
	)
	for name, tc := range map[string]struct {
		digits []string
		want   string
	}{
		"first":                    {nil, `<Response><Gather numDigits="7" timeout="3" finishOnKey="#"`},
		"greeting":                 {nil, long},
		"one silence":              {[]string{""}, short},
		"two silences":             {[]string{"", ""}, exit},
		"wrong":                    {[]string{"4"}, invalid},
		"wrong and silent":         {[]string{"4", "4", ""}, short},
		"three wrong":              {[]string{"4", "4", "4"}, `<Response><Play>http://cdn/invalid.wav</Play>` + strings.TrimPrefix(exit, "<Response>")},
		"a match forgives":         {[]string{"4", "4", "2", "4", "4"}, short},
		"transfer":                 {[]string{"1"}, `<Response><Redirect>` + rt + `/domain/d1/voice?context=pbx.example.com&amp;transfer_to=1000<`},
		"regex":                    {[]string{"81"}, "transfer_to=1001<"},
		"sound, then menu":         {[]string{"2"}, `<Response><Play>http://cdn/hours.wav</Play><Gather`},
		"direct dial":              {[]string{"7001234"}, `<Response><Say>Your call is being transferred.</Say><Redirect>` + rt + `/domain/d1/voice?context=pbx.example.com&amp;transfer_to=7001234<`},
		"no such extension":        {[]string{"7009999"}, `<Response><Say>That was an invalid entry.</Say><Gather`},
		"that is no failure":       {[]string{"55", "55", "55", "55"}, short},
		"exit":                     {[]string{"9"}, exit},
		"sub-menu":                 {[]string{"7"}, sub},
		"back":                     {[]string{"7", "0"}, long},
		"top":                      {[]string{"7", "7", "7", "8"}, long},
		"sub-menu times out":       {[]string{"7", ""}, `<Response><Gather numDigits="7"`},
		"timeouts are the menu's":  {[]string{"", "7", "", ""}, exit},
		"exit from the sub-menu":   {[]string{"7", "9"}, exit},
		"exit from the third menu": {[]string{"7", "7", "9"}, exit},
	} {
		t.Run(name, func(t *testing.T) {
			if got := menuCall(t, rinterp(nativeCfg()), tc.digits...); !strings.Contains(got, tc.want) {
				t.Errorf("got %s\nwant %s", got, tc.want)
			}
		})
	}
}

// A call that fails with continue_on_fail returns to the menu, one that was
// answered ends.
func TestIVRApplicationAfterCall(t *testing.T) {
	for status, want := range map[string]string{"no-answer": "<Play>http://cdn/short.wav</Play></Gather>", "completed": "<Response><Hangup/></Response>"} {
		cfg := nativeCfg()
		d := cfg.Dialplans[0].Details
		cfg.Dialplans[0].Details = []model.DialplanDetail{d[0], detail("0", "action", "set", "continue_on_fail=true", ""), detail("0", "action", "set", "hangup_after_bridge=true", ""), d[2], d[3]}
		in := rinterp(cfg)
		if got := menuCall(t, in, "3"); !strings.Contains(got, "sip:1000@") {
			t.Fatalf("no call: %s", got)
		}
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: destCall("8200"), DialCallStatus: status})
		if got := body(out); err != nil || !strings.Contains(got, want) {
			t.Errorf("%s: got %s, want %s", status, got, want)
		}
	}
}

// The third wrong PIN of a sub-menu leaves the menus.
func TestIVRApplicationSubMenuPIN(t *testing.T) {
	cfg := nativeCfg()
	cfg.IVRMenus[1].PIN = "55"
	for pin, want := range map[string]string{"55": "http://cdn/sub.wav", "56": "<Play>http://cdn/exit.wav</Play><Redirect>"} {
		in := rinterp(cfg)
		got := menuCall(t, in, "7")
		for seq := 2; seq <= 4 && strings.Contains(got, "/read?seq="); seq++ {
			got = body(cb(in, EndpointRead, destCall("8200"), "seq="+strconv.Itoa(seq), pin))
		}
		if !strings.Contains(got, want) {
			t.Errorf("PIN %s: got %s, want %s", pin, got, want)
		}
	}
}

// ivr.conf.lua's placeholders; ivr_menu.lua has none.
func TestIVROptionPlaceholders(t *testing.T) {
	const transfer = "transfer_to="
	for param, want := range map[string]string{
		"transfer 1{caller_id_number} XML pbx.example.com":    "115551234567",
		"transfer 1${caller_id_number} XML pbx.example.com":   "115551234567",
		"transfer $1{accountcode}{other} XML pbx.example.com": "5a1{other}",
	} {
		cfg := nativeCfg()
		cfg.Dialplans[0].Details = slices.Insert(cfg.Dialplans[0].Details, 1, detail("0", "action", "set", "accountcode=a1", ""))
		cfg.IVRMenus[0].Options = []model.IVRMenuOption{{Digits: `/^(5)$/`, Action: "menu-exec-app", Param: param}}
		got := menuCall(t, rinterp(cfg), "5")
		if want = transfer + url.QueryEscape(want) + "<"; !strings.Contains(got, want) {
			t.Errorf("%s: got %s, want %s", param, got, want)
		}
	}
}

// optionParam is ivr.conf.lua's transform: xml.sanitize strips every $ except
// the protected $1..$3 captures, then only the four placeholders gain one.
func TestIVROptionParamSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"transfer 1{caller_id_number} XML pbx.example.com":                "transfer 1${caller_id_number} XML pbx.example.com",
		"transfer 1${caller_id_number} XML pbx.example.com":               "transfer 1${caller_id_number} XML pbx.example.com",
		"playback http://cdn/${domain_name}/x-$5-$-$1-{group.2}.wav":      "playback http://cdn/{domain_name}/x-5--$1-$2.wav",
		"say {accountcode} ${unknown} $9 $3 $12 ${uuid} {caller_id_name}": "say ${accountcode} {unknown} 9 $3 $12 ${uuid} ${caller_id_name}",
	} {
		if got := optionParam(in); got != want {
			t.Errorf("optionParam(%q) = %q, want %q", in, got, want)
		}
	}
}

// ivr.conf.lua transforms the param before FreeSWITCH substitutes captures:
// $0 and $4 lose their $, while {group.1} becomes $1 and substitutes.
func TestIVROptionCaptureOrder(t *testing.T) {
	cfg := nativeCfg()
	cfg.IVRMenus[0].Options = []model.IVRMenuOption{{Digits: `/^(5)$/`, Action: "menu-exec-app", Param: "playback http://cdn/x-$0-$4-{group.1}-$1.wav"}}
	got := menuCall(t, rinterp(cfg), "5")
	if !strings.Contains(got, "<Play>http://cdn/x-0-4-5-5.wav</Play>") {
		t.Errorf("got %s, want 0-4-5-5", got)
	}
}

// A reference that is not one of the four placeholders stays literal after
// its $ is dropped; it must not expand through the runtime's variable table.
func TestIVROptionSanitizeInMenu(t *testing.T) {
	cfg := nativeCfg()
	cfg.IVRMenus[0].Options = []model.IVRMenuOption{{Digits: "5", Action: "menu-exec-app", Param: "playback http://cdn/${domain_name}-$5.wav"}}
	got := menuCall(t, rinterp(cfg), "5")
	if !strings.Contains(got, "<Play>http://cdn/{domain_name}-5.wav</Play>") {
		t.Errorf("got %s, want the literal {domain_name} and no $", got)
	}
}

func TestIVRDirectDialLength(t *testing.T) {
	const minimum, maximum = "ivr_menu/direct_dial_digits_min/numeric", "ivr_menu/direct_dial_digits_max/numeric"
	for _, tc := range []struct {
		settings map[string]string
		digits   string
		dials    bool
	}{
		{nil, "7001234", true},
		{nil, "80255501021", true},
		{map[string]string{"global." + maximum: "8"}, "7001234", true},
		{map[string]string{"global." + maximum: "8"}, "80255501021", false},
		{map[string]string{"global." + maximum: "8", maximum: "11"}, "80255501021", true}, // the domain's own
		{map[string]string{maximum: "4"}, "7001234", false},
		{map[string]string{minimum: "5"}, "1001", false},
		{map[string]string{minimum: "4"}, "1001", true},
		{map[string]string{maximum: "many"}, "7001234", true},
	} {
		cfg := nativeCfg()
		cfg.IVRMenus[0].DigitLen = "11"
		cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "x11", DomainUUID: "d1", Extension: "80255501021", Enabled: true})
		cfg.Domains[0].Settings = tc.settings
		got := menuCall(t, rinterp(cfg), tc.digits)
		if strings.Contains(got, "transfer_to="+tc.digits) != tc.dials {
			t.Errorf("%v, %s: %s", tc.settings, tc.digits, got)
		}
	}

	// An option the runtime cannot carry out is still no direct dial.
	cfg := nativeCfg()
	cfg.IVRMenus[0].Options = append(cfg.IVRMenus[0].Options, model.IVRMenuOption{Digits: "1001", Action: "menu-say-phrase-x"})
	if got := menuCall(t, rinterp(cfg), "1001"); strings.Contains(got, "transfer_to=1001") {
		t.Errorf("option taken for an extension: %s", got)
	}
}

// An option on the key that ends the entry, for the ivr application and for
// ivr_menu.lua.
func TestIVROptionOnFinishKey(t *testing.T) {
	press := func(cfg *model.Config, key string) (menu, after string) {
		in, c := rinterp(cfg), destCall("8200")
		menu = body(in.RunVoice(c, ""))
		p := in.sessions.sessions[c.CallSid].Pending
		out, err := in.Handle(Request{Endpoint: EndpointIVR, Call: c, FinishedOnKey: key,
			Query: url.Values{"menu": {p.Ref}, "seq": {strconv.Itoa(p.Seq)}}})
		if err != nil {
			t.Fatal(err)
		}
		return menu, body(out)
	}
	for name, cfg := range map[string]*model.Config{"ivr": nativeCfg(), "ivr_menu.lua": ivrCfg()} {
		t.Run(name, func(t *testing.T) {
			m := &cfg.IVRMenus[0]
			m.ConfirmKey = ""
			if menu, after := press(cfg, "#"); strings.Contains(menu, "actionOnEmptyResult") || !strings.Contains(after, "http://cdn/short.wav") {
				t.Errorf("without the option: %s, then %s", menu, after)
			}
			m.Options = append(m.Options, model.IVRMenuOption{Digits: "#", Action: "menu-exec-app", Param: "transfer 1000 XML pbx.example.com"})
			menu, after := press(cfg, "#")
			if !strings.Contains(menu, `actionOnEmptyResult="true"`) || !strings.Contains(after, "transfer_to=1000<") {
				t.Errorf("# = %s, then %s", menu, after)
			}
			if _, after := press(cfg, ""); !strings.Contains(after, "http://cdn/short.wav") {
				t.Errorf("silence = %s", after)
			}
		})
	}
}
