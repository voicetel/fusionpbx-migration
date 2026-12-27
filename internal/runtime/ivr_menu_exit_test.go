package runtime

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestIvrMenuLuaMenuExitOptionDoesNotHangUpCaller(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp-ivr", DomainUUID: "d1", Name: "ivr", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^8200$", Enabled: true},
				{Group: "0", Tag: "action", Type: "set", Data: "ivr_menu_uuid=m1", Enabled: true},
				{Group: "0", Tag: "action", Type: "lua", Data: "ivr_menu.lua", Enabled: true},
			},
		}},
		IVRMenus: []model.IVRMenu{{
			UUID: "m1", DomainUUID: "d1", Name: "main", Extension: "8200",
			Greeting: "https://cdn.example/long.wav", GreetShort: "https://cdn.example/short.wav",
			InvalidSound: "https://cdn.example/invalid.wav",
			MaxRetries:   "3", MaxTimeouts: "3", TimeoutMS: "3000", DigitLen: "4",
			Options: []model.IVRMenuOption{
				{Digits: "0", Action: "menu-exit"}, // FusionPBX editor 'exit' destination row
			},
		}},
	}
	in := New(cfg)
	in.BaseURL = "https://rt.example.com"
	c := &Call{CallSid: "CA-ivexit", DomainUUID: "d1", DomainName: "pbx.example.com", Context: "public", DestinationNumber: "8200", CallerIDNumber: "+18029886911"}
	first := string(in.RunVoice(c, ""))
	if !strings.Contains(first, "<Gather") {
		t.Fatalf("menu did not open with a Gather: %s", first)
	}

	// Extract the Gather's action URL query (carries menu and seq).
	re := regexp.MustCompile(`action="([^"]+)"`)
	m := re.FindStringSubmatch(first)
	if m == nil {
		t.Fatalf("no action URL on Gather: %s", first)
	}
	u, err := url.Parse(strings.ReplaceAll(m[1], "&amp;", "&"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()

	// Press "0", which matches only the menu-exit option row.
	out, err := in.Handle(Request{Endpoint: EndpointIVR, Call: c, Digits: "0", Query: q})
	s := string(out)
	if err != nil {
		t.Fatalf("IVR callback error: %v", err)
	}
	t.Logf("after pressing 0: %s", s)
	if strings.Contains(s, "<Hangup") || !strings.Contains(s, "<Gather") {
		t.Fatalf("ivr_menu.lua should skip unsupported menu-exit option and re-prompt the menu, got: %s", s)
	}
}
