package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

const question = rt + "/domain/d1/confirm?key=1"

// asked posts to the document of a <Dial> target, as VoiceML does on the
// called party's leg.
func asked(t *testing.T, in *Interpreter, query, digits string) string {
	t.Helper()
	q, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"CallSid": {"CA-leg"}, "ParentCallSid": {"CA1"}, "Digits": {digits}}
	out, err := in.Handle(in.Webhook("d1", EndpointConfirm, q, form))
	if err != nil {
		t.Fatal(err)
	}
	if in.sessions.sessions["CA-leg"] != nil {
		t.Error("the called party's leg has a session")
	}
	return body(out)
}

func TestConfirmQuestion(t *testing.T) {
	in := rinterp(rcfg())
	const (
		connects = "<Response/>"
		hangsUp  = "<Response><Hangup/></Response>"
	)
	first := asked(t, in, "key=1", "")
	if strings.Count(first, "<Gather") != 3 || !strings.Contains(first, "To accept, press 1. To reject, press 2.") || !strings.HasSuffix(first, "<Hangup/></Response>") {
		t.Errorf("question: %s", first)
	}
	for _, tc := range []struct{ query, digits, want string }{
		{"key=1&try=1", "1", connects},
		{"key=1&try=3", "1", connects},
		{"key=5&try=1", "5", connects},
		{"key=1&try=1", "2", hangsUp},
		{"key=1&try=1", "", hangsUp},
		{"key=1&try=3", "7", hangsUp},
		{"key=1&try=x", "7", hangsUp},
	} {
		if got := asked(t, in, tc.query, tc.digits); got != tc.want {
			t.Errorf("%s, digits %q: %s", tc.query, tc.digits, got)
		}
	}
	if got := asked(t, in, "key=1&try=1", "7"); !strings.Contains(got, "invalid entry") || !strings.Contains(got, "try=2") || !strings.HasSuffix(got, "<Hangup/></Response>") {
		t.Errorf("another key: %s", got)
	}
	if got := asked(t, in, "key=1&try=2", "7"); strings.Count(got, "<Gather") != 1 || !strings.Contains(got, "try=3") {
		t.Errorf("another key again: %s", got)
	}
	if got := asked(t, in, "key=1&sound=http://cdn/ask.wav", ""); !strings.Contains(got, "<Play>http://cdn/ask.wav</Play>") {
		t.Errorf("own sound: %s", got)
	}
	if got := asked(t, in, "key=1&sound=missing.wav", ""); !strings.Contains(got, "To accept, press 1.") {
		t.Errorf("a sound that is missing: %s", got)
	}
}

func TestRingGroupMemberConfirms(t *testing.T) {
	cfg := rcfg(dp("rg", "public", "1", detail("0", "condition", "destination_number", "^600$", ""), detail("0", "action", "ring_group", "g1", "")))
	rg := model.RingGroup{UUID: "g1", DomainUUID: "d1", Strategy: "sequence", TimeoutApp: "playback", TimeoutData: "http://cdn/nobody.wav",
		Destinations: []model.RingGroupDestination{{Number: "2165550101", Prompt: true}, {Number: "1001"}}}
	cfg.RingGroups = []model.RingGroup{rg}
	in := rinterp(cfg)
	if got := body(in.RunVoice(destCall("600"), "")); !strings.Contains(got, `<Number url="`+question+`">+12165550101</Number>`) {
		t.Errorf("first member: %s", got)
	}
	// Answered, but not accepted: the next member rings, who is not asked.
	declined := func() string {
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: destCall("600"), DialCallStatus: "completed", DialBridged: "false"})
		if err != nil {
			t.Fatal(err)
		}
		return body(out)
	}
	if got := declined(); !strings.Contains(got, "<Sip>sip:1001@pbx.example.com</Sip>") {
		t.Errorf("second member: %s", got)
	}
	if got := declined(); !strings.Contains(got, "nobody.wav") {
		t.Errorf("after the last member: %s", got)
	}

	cfg.RingGroups[0].Strategy = "simultaneous"
	got := body(rinterp(cfg).RunVoice(destCall("600"), ""))
	if strings.Count(got, "url=\""+question) != 1 || !strings.Contains(got, "<Sip>sip:1001@") {
		t.Errorf("together: %s", got)
	}
}

func TestFollowMeDestinationConfirms(t *testing.T) {
	cfg := stockConfig(t)
	cfg.Dialplans = append(cfg.Dialplans, stock(t, "520", stockFollowMe))
	cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1000", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "1001"}, {DestNumber: "2165550101", Prompt: true}}}}
	got := body(rinterp(cfg).RunVoice(pstnCall("1000"), ""))
	if !strings.Contains(got, "<Sip>sip:1001@pbx.example.com</Sip><Number url=\""+question+"\">+12165550101</Number>") {
		t.Errorf("follow-me: %s", got)
	}
}

func TestGroupConfirmVariables(t *testing.T) {
	for _, tc := range []struct{ name, bridge, want string }{
		{"on the leg", "[group_confirm_key=5,group_confirm_file=http://cdn/a.wav]user/1001@pbx.example.com", `<Sip url="` + rt + `/domain/d1/confirm?key=5&amp;sound=http%3A%2F%2Fcdn%2Fa.wav">`},
		{"for all legs", "{group_confirm_key=3}user/1001@pbx.example.com", `<Sip url="` + rt + `/domain/d1/confirm?key=3">`},
		{"confirm.lua", "[group_confirm_key=exec,group_confirm_file=lua /x/confirm.lua]user/1001@pbx.example.com", `<Sip url="` + question + `">`},
		{"another script", "[group_confirm_key=exec,group_confirm_file=lua x.lua]user/1001@pbx.example.com", "<Sip>"},
		{"several keys", "[group_confirm_key=12]user/1001@pbx.example.com", "<Sip>"},
	} {
		cfg := rcfg(dp("b", "public", "1", detail("0", "condition", "destination_number", "^500$", ""), detail("0", "action", "bridge", tc.bridge, "")))
		if got := body(rinterp(cfg).RunVoice(destCall("500"), "")); !strings.Contains(got, tc.want) {
			t.Errorf("%s: want %s in %s", tc.name, tc.want, got)
		}
	}
}

// 495_call_screen.xml: the caller says a name, and the person called hears it
// and presses 1.
func TestCallScreening(t *testing.T) {
	screen := stock(t, "495", `<extension name="call_screen" continue="true">
	<condition field="${call_screen_enabled}" expression="^true$"/>
	<condition field="${call_direction}" expression="^inbound$">
		<action application="set" data="call_screen_file=/tmp/${domain_name}-call_screen-${uuid}.${record_ext}" inline="true"/>
		<action application="answer"/>
		<action application="sleep" data="1000"/>
		<action application="phrase" data="voicemail_record_name"/>
		<action application="playback" data="tone_stream://%(500, 0, 640)"/>
		<action application="set" data="playback_terminators=#*0123456789"/>
		<action application="record" data="${call_screen_file} 7 200 2"/>
		<action application="set" data="group_confirm_key=1"/>
		<action application="set" data="fail_on_single_reject=true"/>
		<action application="set" data="group_confirm_file=phrase:screen_confirm:${call_screen_file}"/>
	</condition>
</extension>`)
	cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "11", `<extension name="screened" continue="true"><condition field="destination_number" expression="^1000$">
		<action application="set" data="call_screen_enabled=true" inline="true"/></condition></extension>`), screen, stock(t, "890", stockLocalExtension))

	in := rinterp(cfg)
	c := pstnCall("1000")
	got := body(in.RunVoice(c, ""))
	for _, want := range []string{"record your name", "<Play>tone_stream://%(500,0,640)</Play>", `<Record maxLength="7" timeout="2" finishOnKey="#*0123456789" playBeep="false"`, "</Redirect>"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %s in %s", want, got)
		}
	}
	for _, tc := range []struct{ recording, asks string }{
		{"https://api.example.com/RE1", "You have a call from</Say><Play>https://api.example.com/RE1</Play>"},
		{"", "To accept, press 1.</Say><Say>To reject, hang up.</Say>"}, // nothing said
	} {
		in = rinterp(cfg)
		in.RunVoice(c, "")
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, RecordingURL: tc.recording})
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(body(out), `<Sip url="`+rt+`/domain/d1/confirm?`)
		query, _, _ := strings.Cut(rest, `"`)
		if !ok {
			t.Fatalf("the extension is not asked: %s", out)
		}
		if got := asked(t, in, strings.ReplaceAll(query, "&amp;", "&"), ""); !strings.Contains(got, tc.asks) {
			t.Errorf("want %s in %s", tc.asks, got)
		}
	}
}

// A follow-me destination that answers and presses 2 has rejected the call:
// index.lua then leaves out the no-answer destination and voicemail.
func TestFollowMeRejected(t *testing.T) {
	for name, tc := range map[string]struct{ first, digits, want string }{
		"rejected":            {"", "2", "<Response><Hangup/></Response>"},
		"rejected at last":    {"7", "2", "<Response><Hangup/></Response>"},
		"nothing pressed":     {"", "", "%2A991000<"},
		"another key, thrice": {"77", "7", "%2A991000<"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := followMeCfg(true)
			cfg.Extensions[0].Vars = map[string]string{"follow_me_enabled": "true"}
			cfg.FollowMes[0].Destinations = []model.FollowMeDestination{{DestNumber: "2165550101", Prompt: true}}
			cfg.Dialplans = []model.Dialplan{dp("fm", "public", "520", detail("0", "condition", "destination_number", "^1000$", ""), detail("0", "action", "lua", "app.lua follow_me", ""))}
			in, c := rinterp(cfg), destCall("1000")
			c.CallSid = "CA1" // asked's ParentCallSid
			next := func(from string) string {
				_, rest, ok := strings.Cut(from, "/confirm?")
				query, _, _ := strings.Cut(rest, `"`)
				if !ok {
					t.Fatalf("no question in %s", from)
				}
				return strings.ReplaceAll(query, "&amp;", "&")
			}
			query := next(asked(t, in, next(body(in.RunVoice(c, ""))), ""))
			for _, key := range tc.first {
				query = next(asked(t, in, query, string(key)))
			}
			asked(t, in, query, tc.digits)
			out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, DialCallStatus: "completed", DialBridged: "false"})
			if got := body(out); err != nil || !strings.Contains(got, tc.want) {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}
