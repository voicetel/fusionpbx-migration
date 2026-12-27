package runtime

import (
	"log"
	"os"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// Follow-me is a matter of the dialplan (520_follow-me-destinations.xml).
// directory.lua's dial string does not follow it, so a user/ target, a call
// group and a queue agent ring the phone. loopback/ runs the dialplan again.
func TestFollowMeOnlyThroughTheDialplan(t *testing.T) {
	const phone, followed = "<Sip>sip:1001@pbx.example.com</Sip>", "<Number>+12165550101</Number>"
	for target, tc := range map[string]struct{ want, forward, destination string }{
		"user/1001@pbx.example.com":                              {want: phone},
		"sofia/internal/1001@pbx.example.com":                    {want: phone},
		"sofia/internal/1001@pbx.example.com;transport=tcp":      {want: phone},
		"sofia/internal/1001@pbx.example.com:5060;transport=tcp": {want: phone},
		"sips:1001@pbx.example.com":                              {want: phone},
		"1001":                                                   {want: phone},
		"group/sales@pbx.example.com":                            {want: phone},
		"loopback/1001":                                          {want: followed},
		"loopback/1001/pbx.example.com":                          {want: followed},
		"loopback/1001/XML":                                      {want: "<Number>+18025550102</Number>", forward: "18025550102"},
		"LOOPBACK/1001":                                          {want: phone, destination: "loopback/1001"}, // does not go round
	} {
		for _, app := range []string{"bridge", "callcenter"} {
			data := target
			if app == "callcenter" {
				data = "700@pbx.example.com"
			}
			cfg := rcfg(dp("in", "public", "10", detail("0", "condition", "destination_number", "^500$", ""), detail("0", "action", app, data, "")))
			x := &cfg.Extensions[1]
			x.CallGroup, x.ForwardEnabled, x.ForwardDest = "sales", tc.forward != "", tc.forward
			if tc.destination == "" {
				tc.destination = "12165550101"
			}
			cfg.FollowMes = []model.FollowMe{{UUID: "f", DomainUUID: "d1", Extension: "1001", Enabled: true,
				Destinations: []model.FollowMeDestination{{DestNumber: tc.destination}}}}
			cfg.Queues = []model.Queue{{UUID: "q", DomainUUID: "d1", Extension: "700", Strategy: "ring-all",
				Agents: []model.QueueAgent{{UUID: "a", Contact: target, Status: "Available"}}}}
			got := body(rinterp(cfg).RunVoice(destCall("500"), ""))
			if !strings.Contains(got, tc.want) || strings.Count(got, "</Sip>")+strings.Count(got, "</Number>") != 1 {
				t.Errorf("%s %s: got %s, want %s", app, target, got, tc.want)
			}
		}
	}
}

// The rows that decide on follow-me ask ${user_data}, and directory.lua
// answers from the follow-me rule, and "off" in do not disturb and while all
// calls are forwarded: such a call goes on to the extension's own row.
func TestFollowMeEnabledInTheDirectory(t *testing.T) {
	const followed = "<Number>+12165550101</Number>"
	for name, tc := range map[string]struct {
		column  string
		rule    bool
		set     map[string]string
		forward string
		want    string
	}{
		"on":                           {"true", true, nil, "", followed},
		"on, the column is behind":     {"false", true, nil, "", followed},
		"no column":                    {"", true, nil, "", followed},
		"off, the column is behind":    {"true", false, nil, "", "<Sip>sip:1001@"},
		"do not disturb":               {"true", true, map[string]string{"do_not_disturb": "true"}, "", "USER_BUSY.wav"},
		"forwarded, no forwarding row": {"true", true, nil, "18025550102", "<Sip>sip:1001@"},
	} {
		cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "520", stockFollowMe), stock(t, "890", stockLocalExtension), stock(t, "900", afterBridge))
		x := &cfg.Extensions[1]
		x.Vars, x.ForwardEnabled, x.ForwardDest = map[string]string{"follow_me_enabled": tc.column}, tc.forward != "", tc.forward
		for k, v := range tc.set {
			x.Vars[k] = v
		}
		cfg.FollowMes = []model.FollowMe{{UUID: "f", DomainUUID: "d1", Extension: "1001", Enabled: tc.rule,
			Destinations: []model.FollowMeDestination{{DestNumber: "12165550101"}}}}
		if got := body(rinterp(cfg).RunVoice(pstnCall("1001"), "")); !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}

// A foreign address keeps its parameters. sips: is dialled as sip: over TLS,
// which VoiceML cannot do yet: the log says so.
func TestForeignSIPAddress(t *testing.T) {
	for target, want := range map[string]string{
		"sofia/external/bob@sip.example.net;transport=tcp": "<Sip>sip:bob@sip.example.net;transport=tcp</Sip>",
		"SIP:bob@sip.example.net":                          "<Sip>sip:bob@sip.example.net</Sip>",
		"sips:bob@sip.example.net":                         "<Sip>sip:bob@sip.example.net;transport=tls</Sip>",
	} {
		var logged strings.Builder
		log.SetOutput(&logged)
		cfg := rcfg(dp("in", "public", "10", detail("0", "condition", "destination_number", "^500$", ""), detail("0", "action", "bridge", target, "")))
		got := body(rinterp(cfg).RunVoice(destCall("500"), ""))
		log.SetOutput(os.Stderr)
		if !strings.Contains(got, want) {
			t.Errorf("%s: got %s, want %s", target, got, want)
		}
		if tls := strings.Contains(want, "tls"); strings.Contains(logged.String(), "cannot dial yet") != tls {
			t.Errorf("%s: logged %q", target, logged.String())
		}
	}
}
