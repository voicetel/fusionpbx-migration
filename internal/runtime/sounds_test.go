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
	cfg.CallFlows = []model.CallFlow{{UUID: "f", DomainUUID: "d1", Name: "night", Sound: "later.wav"}}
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
			{Function: "play-file", Data: "ivr/ivr-please_try_again.wav"},
		}},
		{UUID: "p2", DomainUUID: "d2", Name: "Other", Actions: []model.PhraseAction{{Function: "play-file", Data: "welcome.wav"}}},
		{UUID: "p3", DomainUUID: "d1", Name: "Partly", Actions: []model.PhraseAction{
			{Function: "play-file", Data: "later.wav"}, {Function: "execute", Data: "system(ls)"}, {Function: "play-file", Data: "phrase:p3"},
			{Function: "play-file", Data: "welcome.wav"}}},
	}
	const welcome = "<Play>https://cdn/welcome.wav</Play>"
	for ref, want := range map[string]string{
		"phrase:p1": welcome + `<Pause length="2"/>` + welcome + "<Say>Please try again.</Say></Gather>",
		"phrase:p2": `method="POST"/><Redirect>`, // another domain's
		"phrase:p3": `method="POST">` + welcome + "</Gather>",
	} {
		cfg.IVRMenus[0].Greeting = ref
		if got := body(rinterp(cfg).RunVoice(destCall("8200"), "")); !strings.Contains(got, want) {
			t.Errorf("%s: %s\nwant %s", ref, got, want)
		}
	}
	cfg.IVRMenus[0].Greeting = "phrase:p3"
	if got := MissingSounds(cfg); len(got) != 1 || !strings.Contains(got[0].Problem, "later.wav") || !strings.Contains(got[0].Problem, "system(ls)") {
		t.Errorf("missing sounds: %+v", got)
	}
}
