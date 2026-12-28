package runtime

import (
	"os"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// recordConfig has FusionPBX's own user_record dialplan. Extension 1000
// records as given.
func recordConfig(t *testing.T, userRecord string) *model.Config {
	t.Helper()
	xml, err := os.ReadFile("testdata/050_user_record.xml")
	if err != nil {
		t.Fatal(err)
	}
	cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "35", stockCallDirection), stock(t, "50", string(xml)), stock(t, "890", stockLocalExtension))
	cfg.Extensions[0].Vars["user_record"] = userRecord
	return cfg
}

func recordOf(twiml string) string {
	_, rest, ok := strings.Cut(twiml, ` record="`)
	if !ok {
		return ""
	}
	mode, _, _ := strings.Cut(rest, `"`)
	return mode
}

// The direction does not matter, whatever the FusionPBX page says: every
// condition of the stock dialplan has break="never", so in FreeSWITCH
// (parse_exten) the one on user_record sets record_session by itself.
func TestUserRecord(t *testing.T) {
	const dual = "record-from-answer-dual"
	cfg := recordConfig(t, "all")
	for _, tc := range []struct {
		name, userRecord string
		call             *Call
		want             string
	}{
		{"called, all, from outside", "all", pstnCall("1000"), dual},
		{"called, inbound", "inbound", pstnCall("1000"), dual},
		{"called, outbound only", "outbound", pstnCall("1000"), dual},
		{"called, local only", "local", pstnCall("1000"), dual},
		{"called, not recorded", "", pstnCall("1000"), ""},
		{"calling, local", "local", deviceCall(cfg, "1001"), dual},
		{"calling, inbound only", "inbound", deviceCall(cfg, "1001"), dual},
		{"neither party", "all", pstnCall("1001"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := recordConfig(t, tc.userRecord)
			got := body(rinterp(c).RunVoice(tc.call, ""))
			if !strings.Contains(got, "<Dial") || recordOf(got) != tc.want {
				t.Errorf("record = %q, want %q: %s", recordOf(got), tc.want, got)
			}
		})
	}
}

func TestRecordSessionActions(t *testing.T) {
	const bridge = "sofia/gateway/gw/12165285911"
	for _, tc := range []struct {
		name string
		acts [][2]string
		want string
	}{
		{"mono", [][2]string{{"record_session", "/r/a.wav"}, {"bridge", bridge}}, "record-from-answer"},
		{"stereo", [][2]string{{"set", "record_stereo_swap=true"}, {"record_session", "/r/a.wav"}, {"bridge", bridge}}, "record-from-answer-dual"},
		{"stopped", [][2]string{{"record_session", "/r/a.wav"}, {"stop_record_session", "/r/a.wav"}, {"bridge", bridge}}, ""},
		{"api with parentheses", [][2]string{{"set", "x=${uuid_record(${uuid} start /r/a.wav)}"}, {"bridge", bridge}}, "record-from-answer"},
		{"api stopped", [][2]string{{"record_session", "/r/a.wav"}, {"set", "x=${uuid_record ${uuid} stop all}"}, {"bridge", bridge}}, ""},
		{"another call", [][2]string{{"set", "x=${uuid_record other start /r/a.wav}"}, {"bridge", bridge}}, ""},
		{"the variable alone", [][2]string{{"set", "record_session=true"}, {"bridge", bridge}}, ""},
		{"conference", [][2]string{{"record_session", "/r/a.wav"}, {"conference", "room"}}, "record-from-start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []model.DialplanDetail{detail("0", "condition", "destination_number", "^500$", "")}
			for _, a := range tc.acts {
				rows = append(rows, detail("0", "action", a[0], a[1], ""))
			}
			got := body(rinterp(rcfg(dp("p", "public", "1", rows...))).RunVoice(destCall("500"), ""))
			if !strings.Contains(got, "<Dial") || recordOf(got) != tc.want {
				t.Errorf("record = %q, want %q: %s", recordOf(got), tc.want, got)
			}
		})
	}
}

// directory.lua sets record_stereo=true on a phone's channel, so a recording
// a dialplan starts on a call from a phone writes both parties separately.
func TestPhoneCallRecordsStereoFromDirectory(t *testing.T) {
	const bridge = "sofia/gateway/gw/12165285911"
	cfg := rcfg(dp("p", "pbx.example.com", "1",
		detail("0", "condition", "destination_number", "^500$", ""),
		detail("0", "action", "record_session", "/r/a.wav", ""),
		detail("0", "action", "bridge", bridge, "")))
	cfg.Extensions[0].Vars["record_stereo"] = "true"
	got := body(rinterp(cfg).RunVoice(deviceCall(cfg, "500"), ""))
	if !strings.Contains(got, "<Dial") || recordOf(got) != "record-from-answer-dual" {
		t.Errorf("phone call recording = %q: %s", recordOf(got), got)
	}
}

// The recorder stays on the channel through a transfer, and the user_record
// dialplan does not start a second one.
func TestRecordingFollowsATransfer(t *testing.T) {
	cfg := recordConfig(t, "all")
	in := rinterp(cfg)
	in.RunVoice(pstnCall("1000"), "")
	if got := body(in.RunVoice(pstnCall("1000"), "1001")); recordOf(got) != "record-from-answer-dual" {
		t.Errorf("after the transfer: %s", got)
	}
}

func TestRingGroupAndFollowMeRecordTheirMembers(t *testing.T) {
	for _, tc := range []struct{ userRecord, group, followMe string }{
		{"all", "record-from-answer-dual", "record-from-answer"},
		{"outbound", "", ""},
	} {
		cfg := rcfg(
			dp("rg", "public", "1", detail("0", "condition", "destination_number", "^600$", ""), detail("0", "action", "ring_group", "g1", "")),
			dp("fm", "public", "2", detail("0", "condition", "destination_number", "^1001$", ""), detail("0", "action", "lua", "app.lua follow_me", "")))
		cfg.Extensions[0].Vars["user_record"] = tc.userRecord
		cfg.RingGroups = []model.RingGroup{{UUID: "g1", DomainUUID: "d1", Destinations: []model.RingGroupDestination{{Number: "1001"}, {Number: "1000"}}}}
		cfg.FollowMes = []model.FollowMe{{UUID: "f1", DomainUUID: "d1", Extension: "1001", Enabled: true, Destinations: []model.FollowMeDestination{{DestNumber: "1000"}}}}
		if got := body(rinterp(cfg).RunVoice(destCall("600"), "")); recordOf(got) != tc.group {
			t.Errorf("ring group, %s: %s", tc.userRecord, got)
		}
		if got := body(rinterp(cfg).RunVoice(destCall("1001"), "")); !strings.Contains(got, "<Dial") || recordOf(got) != tc.followMe {
			t.Errorf("follow-me, %s: %s", tc.userRecord, got)
		}
	}
}

func TestQueueRecording(t *testing.T) {
	run := func(template string) (first, second string) {
		cfg := rcfg(dp("q", "public", "1", detail("0", "condition", "destination_number", "^700$", ""), detail("0", "action", "callcenter", "700@pbx.example.com", "")))
		cfg.Queues = []model.Queue{{UUID: "q1", DomainUUID: "d1", Extension: "700", Strategy: "top-down", RecordTemplate: template, Agents: []model.QueueAgent{
			{UUID: "a1", Contact: "user/1000@pbx.example.com", Record: true}, {UUID: "a2", Contact: "user/1001@pbx.example.com"},
		}}}
		in := rinterp(cfg)
		first = body(in.RunVoice(destCall("700"), ""))
		return recordOf(first), recordOf(body(in.RunDialResult(destCall("700"), "no-answer")))
	}
	if a, b := run(""); a != "record-from-answer" || b != "" {
		t.Errorf("agent_record: first %q, second %q", a, b)
	}
	if a, b := run("/r/${uuid}.wav"); a != "record-from-answer" || b != "record-from-answer" {
		t.Errorf("queue_record_template: first %q, second %q", a, b)
	}
}
