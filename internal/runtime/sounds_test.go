package runtime

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func soundsCfg() *model.Config {
	cfg := ivrCfg()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d2", Name: "other.example.com"})
	cfg.Recordings = []model.Recording{
		{UUID: "r2", DomainUUID: "d2", Filename: "welcome.wav", MigratedURL: "https://cdn/other.wav"},
		{UUID: "r1", DomainUUID: "d1", Filename: "welcome.wav", MigratedURL: "https://cdn/welcome.wav"},
		{UUID: "r3", DomainUUID: "d1", Filename: "later.wav"},
	}
	return cfg
}

func TestResolveSound(t *testing.T) {
	cfg := soundsCfg()
	for f, want := range map[string]string{
		"welcome.wav": "<Play>https://cdn/welcome.wav</Play>",
		"/var/lib/freeswitch/recordings/pbx.example.com/welcome.wav":   "<Play>https://cdn/welcome.wav</Play>",
		"/var/lib/freeswitch/recordings/other.example.com/welcome.wav": "<Play>https://cdn/other.wav</Play>",
		"/tmp/welcome.wav":                      "",
		"later.wav":                             "",
		"unknown.wav":                           "",
		"ivr/ivr-that_was_an_invalid_entry.wav": "<Say>That was an invalid entry.</Say>",
		"/usr/share/freeswitch/sounds/en/us/callie/voicemail/vm-goodbye.wav": "<Say>Goodbye.</Say>",
		"https://cdn/x.wav":                  "<Play>https://cdn/x.wav</Play>",
		"http_cache://https://cdn/x.wav":     "<Play>https://cdn/x.wav</Play>",
		"shout://radio.example.com/x.mp3":    "",
		"tone_stream://%(200,0,500);loops=2": "<Play>tone_stream://%(200,0,500);loops=2</Play>",
		"tone_stream://path=/etc/passwd":     "",
		"silence_stream://1500":              `<Pause length="2"/>`,
		"local_stream://default":             "",
	} {
		verbs, problem := resolveSound(cfg, "d1", f)
		got := ""
		if verbs != nil {
			got = strings.TrimSuffix(strings.TrimPrefix(body(Render(Response(verbs...))), "<Response>"), "</Response>")
		}
		if got != want || (want == "") != (problem != "") {
			t.Errorf("%s: got %q (%s), want %q", f, got, problem, want)
		}
	}
}

func TestIVRGreetingFromRecordingLibrary(t *testing.T) {
	cfg := soundsCfg()
	cfg.IVRMenus[0].Greeting = "welcome.wav"
	if got := body(rinterp(cfg).RunVoice(destCall("8200"), "")); !strings.Contains(got, "<Play>https://cdn/welcome.wav</Play></Gather>") {
		t.Errorf("uploaded: %s", got)
	}
	cfg.IVRMenus[0].Greeting = "later.wav"
	if got := body(rinterp(cfg).RunVoice(destCall("8200"), "")); strings.Contains(got, "<Play>") || !strings.Contains(got, "<Gather") {
		t.Errorf("not uploaded: %s", got)
	}
}

func TestMissingSounds(t *testing.T) {
	cfg := soundsCfg()
	cfg.IVRMenus[0].Greeting, cfg.IVRMenus[0].GreetShort = "later.wav", "welcome.wav"
	cfg.CallFlows = []model.CallFlow{{UUID: "f", DomainUUID: "d1", Name: "night", Enabled: true, Sound: "later.wav"}}
	closed := dp("closed", "public", "20",
		detail("0", "action", "playback", "${recordings_dir}/${domain_name}/welcome.wav", ""),
		detail("0", "action", "playback", "${recordings_dir}/${domain_name}/closed.wav", ""),
		detail("0", "action", "playback", "${hold_music}", ""),
		detail("0", "action", "playback", "local_stream://default", ""),
	)
	closed.Name = "closed"
	cfg.Dialplans = append(cfg.Dialplans, closed)
	var got []string
	for _, m := range MissingSounds(cfg) {
		got = append(got, m.Sound+": "+strings.Join(m.UsedBy, ", "))
	}
	want := []string{`/recordings/pbx.example.com/closed.wav: dialplan "closed"`, `later.wav: IVR menu "main", call flow "night"`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestMissingSoundsOfOptionsAndDestinations(t *testing.T) {
	cfg := soundsCfg()
	cfg.IVRMenus[0].Options = []model.IVRMenuOption{
		{Digits: "1", Action: "menu-exec-app", Param: "playback opt1.wav"},
		{Digits: "2", Action: "menu-exec-app", Param: "lua streamfile.lua opt2.wav"},
		{Digits: "3", Action: "menu-play-sound", Param: "opt3.wav"},
		{Digits: "4", Action: "phrase", Param: "nosuch"},
		{Digits: "5", Action: "menu-exec-app", Param: "lua streamfile.lua welcome.wav"},
		{Digits: "^(6)$", Action: "menu-play-sound", Param: "$1.wav"},
		{Digits: "7", Action: "menu-exec-app", Param: "transfer 1000 XML pbx.example.com"},
	}
	cfg.CallFlows = []model.CallFlow{{UUID: "f", DomainUUID: "d1", Name: "night", Enabled: true,
		FirstDestApp: "playback", FirstDestData: "${recordings_dir}/${domain_name}/flow1.wav",
		AltDestApp: "lua", AltDestData: "streamfile.lua flow2.wav"}}
	cfg.RingGroups = []model.RingGroup{{UUID: "rg1", DomainUUID: "d1", Name: "sales", TimeoutApp: "lua", TimeoutData: "streamfile.lua later.wav"}}
	cfg.Voicemails = []model.Voicemail{{UUID: "vm1", DomainUUID: "d1", Extension: "1000", Enabled: true,
		Options: []model.VoicemailOption{{Digits: "1", Action: "menu-exec-app", Param: "lua streamfile.lua box.wav"}}}}
	closed := dp("closed", "public", "20", detail("0", "anti-action", "lua", "streamfile.lua closed.wav", ""))
	closed.Name = "closed"
	cfg.Dialplans = []model.Dialplan{closed}
	var got []string
	for _, m := range MissingSounds(cfg) {
		got = append(got, m.Sound+": "+strings.Join(m.UsedBy, ", "))
	}
	want := []string{
		`/recordings/pbx.example.com/flow1.wav: call flow "night" destination`,
		`box.wav: voicemail "1000" option "1"`,
		`closed.wav: dialplan "closed"`,
		`flow2.wav: call flow "night" destination`,
		`later.wav: ring group "sales" timeout destination`,
		`opt1.wav: IVR menu "main" option "1"`,
		`opt2.wav: IVR menu "main" option "2"`,
		`opt3.wav: IVR menu "main" option "3"`,
		`phrase:nosuch: IVR menu "main" option "4"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestRingGroupGreeting(t *testing.T) {
	cfg := soundsCfg()
	cfg.Dialplans = []model.Dialplan{dp("rg", "public", "10",
		detail("0", "condition", "destination_number", "^2000$", ""),
		detail("0", "action", "set", "ring_group_uuid=rg1", ""),
		detail("0", "action", "lua", "app.lua ring_groups", ""))}
	cfg.RingGroups = []model.RingGroup{{UUID: "rg1", DomainUUID: "d1", Name: "sales", Greeting: "welcome.wav",
		Destinations: []model.RingGroupDestination{{Number: "8029886911"}}}}
	got := body(rinterp(cfg).RunVoice(destCall("2000"), ""))
	if !strings.HasPrefix(got, `<Response><Pause length="1"/><Play>https://cdn/welcome.wav</Play><Pause length="1"/><Dial`) {
		t.Errorf("greeting: %s", got)
	}
}

func TestPhraseGreeting(t *testing.T) {
	cfg := soundsCfg()
	const dir = "/var/lib/freeswitch/recordings/pbx.example.com/"
	cfg.Phrases = []model.Phrase{
		{UUID: "p1", DomainUUID: "d1", Name: "Welcome", Actions: []model.PhraseAction{
			{Function: "play-file", Data: dir + "welcome.wav"},
			{Function: "execute", Data: "sleep(100)"},
			{Function: "execute", Data: "sleep(1500)"},
			{Function: "play-file", Data: "${lua streamfile.lua welcome.wav}"},
			{Function: "execute", Data: "lua(streamfile.lua welcome.wav)"},
			{Function: "play-file", Data: "ivr/ivr-please_try_again.wav"},
		}},
		{UUID: "p2", DomainUUID: "d2", Name: "Other", Actions: []model.PhraseAction{{Function: "play-file", Data: "welcome.wav"}}},
		{UUID: "p3", DomainUUID: "d1", Name: "Partly", Actions: []model.PhraseAction{
			{Function: "play-file", Data: "later.wav"}, {Function: "execute", Data: "system(ls)"}, {Function: "play-file", Data: "phrase:p3"},
			{Function: "play-file", Data: "welcome.wav"}}},
	}
	const welcome = "<Play>https://cdn/welcome.wav</Play>"
	for ref, want := range map[string]string{
		"phrase:p1": welcome + `<Pause length="2"/>` + welcome + welcome + "<Say>Please try again.</Say></Gather>",
		"phrase:p2": `method="POST"/><Redirect>`, // another domain's
		"phrase:p3": `method="POST">` + welcome + "</Gather>",
	} {
		cfg.IVRMenus[0].Greeting = ref
		if got := body(rinterp(cfg).RunVoice(destCall("8200"), "")); !strings.Contains(got, want) {
			t.Errorf("%s: %s\nwant %s", ref, got, want)
		}
	}
	cfg.Phrases = append(cfg.Phrases, model.Phrase{UUID: "p4", DomainUUID: "d1", Name: "Database",
		Actions: []model.PhraseAction{{Function: "execute", Data: "lua(streamfile.lua later.wav)"}}})
	cfg.IVRMenus[0].Greeting = "phrase:p4"
	if got := MissingSounds(cfg); len(got) != 1 || !strings.Contains(got[0].Problem, `"later.wav" is a recording that was not uploaded`) {
		t.Errorf("not uploaded: %+v", got)
	}
	cfg.IVRMenus[0].Greeting = "phrase:p3"
	if got := MissingSounds(cfg); len(got) != 1 || !strings.Contains(got[0].Problem, "later.wav") || !strings.Contains(got[0].Problem, "system(ls)") {
		t.Errorf("missing sounds: %+v", got)
	}
}

// A recording as the destination of a route, call flow or ring group.
func TestRecordingAsDestination(t *testing.T) {
	const played = `<Pause length="1"/><Play>https://cdn/welcome.wav</Play>`
	cfg := soundsCfg()
	cfg.Dialplans = []model.Dialplan{dp("closed", "public", "10",
		detail("0", "condition", "destination_number", "^2000$", ""),
		detail("0", "action", "lua", "streamfile.lua welcome.wav", ""),
		detail("0", "action", "lua", "streamfile.lua later.wav", ""),
		detail("0", "action", "hangup", "", ""))}
	if got := body(rinterp(cfg).RunVoice(destCall("2000"), "")); got != "<Response>"+played+`<Pause length="1"/><Hangup/></Response>` {
		t.Errorf("dialplan: %s", got)
	}
	if got := SkippedActions(cfg); len(got) != 0 {
		t.Errorf("reported as skipped: %+v", got)
	}

	cfg.CallFlows = []model.CallFlow{{UUID: "f1", DomainUUID: "d1", Name: "night", Enabled: true, Status: "false",
		AltDestApp: "lua", AltDestData: "streamfile.lua welcome.wav"}}
	cfg.Dialplans[0].Details = []model.DialplanDetail{
		detail("0", "condition", "destination_number", "^2000$", ""),
		detail("0", "action", "set", "slept=false", ""),
		detail("0", "action", "set", "call_flow_uuid=f1", ""),
		detail("0", "action", "lua", "call_flow.lua", "")}
	if got := body(rinterp(cfg).RunVoice(destCall("2000"), "")); !strings.Contains(got, played) {
		t.Errorf("call flow: %s", got)
	}
}

func TestStreamedFile(t *testing.T) {
	for data, want := range map[string]string{
		"streamfile.lua a.wav":           "a.wav",
		"lua streamfile.lua a b (1).wav": "a b (1).wav",
		"${lua streamfile.lua a.wav}":    "a.wav",
		"lua(streamfile.lua a.wav)":      "a.wav",
		"streamfile.lua":                 "",
		"sleep(100)":                     "",
		"other.lua streamfile.lua x":     "",
	} {
		if got, ok := streamedFile(data); got != want || ok != (want != "") {
			t.Errorf("%s: %q, %v", data, got, ok)
		}
	}
}

// Disabled call flows (actCallFlow hangs up on them) and disabled conference
// centers (actConferenceCenter hangs up on them) never play their sounds, so
// MissingSounds leaves them out while naming the sounds of enabled ones.
func TestMissingSoundsSkipsDisabledCallFlowsAndConferences(t *testing.T) {
	cfg := soundsCfg()
	cfg.CallFlows = []model.CallFlow{
		{UUID: "f-off", DomainUUID: "d1", Name: "off flow", Enabled: false,
			Sound:        "off-sound.wav",
			FirstDestApp: "playback", FirstDestData: "off-dest.wav"},
		{UUID: "f-on", DomainUUID: "d1", Name: "on flow", Enabled: true,
			Sound: "on-sound.wav"},
	}
	cfg.Conferences = []model.Conference{
		{UUID: "c-off", DomainUUID: "d1", Name: "off conf", Enabled: false, Greeting: "off-conf.wav"},
		{UUID: "c-on", DomainUUID: "d1", Name: "on conf", Enabled: true, Greeting: "on-conf.wav"},
	}
	got := map[string]string{}
	for _, m := range MissingSounds(cfg) {
		got[m.Sound] = strings.Join(m.UsedBy, ", ")
	}
	for _, absent := range []string{"off-sound.wav", "off-dest.wav", "off-conf.wav"} {
		if _, ok := got[absent]; ok {
			t.Errorf("disabled config's sound %q reported in MissingSounds: %v", absent, got)
		}
	}
	for _, present := range []string{"on-sound.wav", "on-conf.wav"} {
		if _, ok := got[present]; !ok {
			t.Errorf("enabled config's sound %q missing from MissingSounds: %v", present, got)
		}
	}
}
