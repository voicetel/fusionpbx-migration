package runtime

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// ivrMenuLuaCfg is a menu run by ivr_menu.lua with every unsupported menu-*
// option row, plus a phrase and a menu-exec-app row.
func ivrMenuLuaCfg(directDial bool) *model.Config {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "e1001", DomainUUID: "d1", Extension: "1001", Enabled: true}},
		Dialplans: []model.Dialplan{{
			UUID: "dp-ivr", DomainUUID: "d1", Name: "ivr", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^8200$", Enabled: true},
				{Group: "0", Tag: "action", Type: "set", Data: "ivr_menu_uuid=m1", Enabled: true},
				{Group: "0", Tag: "action", Type: "lua", Data: "ivr_menu.lua", Enabled: true},
				{Group: "0", Tag: "action", Type: "transfer", Data: "1001 XML pbx.example.com", Enabled: true},
			},
		}},
		IVRMenus: []model.IVRMenu{{
			UUID: "m1", DomainUUID: "d1", Name: "main", Extension: "8200",
			Greeting: "https://cdn.example/long.wav", GreetShort: "https://cdn.example/short.wav",
			InvalidSound: "https://cdn.example/invalid.wav",
			MaxRetries:   "3", MaxTimeouts: "3", TimeoutMS: "3000", DigitLen: "4",
			DirectDial: map[bool]string{true: "true", false: "false"}[directDial],
			Options: []model.IVRMenuOption{
				{Digits: "0", Action: "menu-top"},
				{Digits: "1", Action: "menu-back"},
				{Digits: "2", Action: "menu-sub", Param: "m2"},
				{Digits: "3", Action: "menu-play-sound", Param: "https://cdn.example/option.wav"},
				{Digits: "1001", Action: "menu-sub", Param: "m2"},
				{Digits: "4", Action: "phrase", Param: "voicemail_fail_auth"},
				{Digits: "5", Action: "menu-exec-app", Param: "playback https://cdn.example/opt.wav"},
			},
		}},
	}
	return cfg
}

func menuQuery(t *testing.T, twiml string) url.Values {
	t.Helper()
	m := regexp.MustCompile(`action="([^"]+)"`).FindStringSubmatch(twiml)
	if m == nil {
		t.Fatalf("no Gather action URL in %s", twiml)
	}
	u, err := url.Parse(strings.ReplaceAll(m[1], "&amp;", "&"))
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestIvrMenuLuaSkipsUnsupportedMenuActions(t *testing.T) {
	newCall := func(sid string) *Call {
		return &Call{CallSid: sid, DomainUUID: "d1", DomainName: "pbx.example.com", Context: "public", DestinationNumber: "8200", CallerIDNumber: "+18029886911"}
	}
	for _, digits := range []string{"0", "1", "2", "3"} {
		in, c := rinterp(ivrMenuLuaCfg(false)), newCall("CA-ivrops-"+digits)
		first := body(in.RunVoice(c, ""))
		if !strings.Contains(first, "<Gather") {
			t.Fatalf("menu did not open: %s", first)
		}
		out, err := in.Handle(Request{Endpoint: EndpointIVR, Call: c, Digits: digits, Query: menuQuery(t, first)})
		got := string(out)
		if err != nil {
			t.Fatalf("digits %s: %v", digits, err)
		}
		if strings.Contains(got, "<Hangup") || strings.Contains(got, "option.wav") || strings.Contains(got, "sub.wav") {
			t.Errorf("digits %s: unsupported menu-* option was carried out: %s", digits, got)
		}
		if !strings.Contains(got, "invalid.wav") || !strings.Contains(got, "<Gather") {
			t.Errorf("digits %s: want invalid sound and re-prompt, got: %s", digits, got)
		}
	}

	// phrase still returns to the menu and menu-exec-app still runs.
	in, c := rinterp(ivrMenuLuaCfg(false)), newCall("CA-ivrops-phrase")
	in.RunVoice(c, "")
	out := body(cb(in, EndpointIVR, c, "menu=m1&seq=1", "4"))
	if !strings.Contains(out, "Authentication failed.") || !strings.Contains(out, "<Gather") {
		t.Errorf("phrase option: %s", out)
	}
	in, c = rinterp(ivrMenuLuaCfg(false)), newCall("CA-ivrops-exec")
	in.RunVoice(c, "")
	out = body(cb(in, EndpointIVR, c, "menu=m1&seq=1", "5"))
	if !strings.Contains(out, "<Play>https://cdn.example/opt.wav</Play>") {
		t.Errorf("menu-exec-app option: %s", out)
	}
}

func TestIvrMenuLuaSkippedOptionFallsToDirectDial(t *testing.T) {
	in, c := rinterp(ivrMenuLuaCfg(true)), &Call{CallSid: "CA-ivrops-dd", DomainUUID: "d1", DomainName: "pbx.example.com", Context: "public", DestinationNumber: "8200", CallerIDNumber: "+18029886911"}
	first := body(in.RunVoice(c, ""))
	out, err := in.Handle(Request{Endpoint: EndpointIVR, Call: c, Digits: "1001", Query: menuQuery(t, first)})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out); !strings.Contains(got, "transfer_to=1001") || strings.Contains(got, "invalid.wav") {
		t.Errorf("skipped menu-sub row should fall through to direct dial, got: %s", got)
	}
}
