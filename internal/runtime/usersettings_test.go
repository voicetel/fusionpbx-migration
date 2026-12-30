package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

const (
	stockCallForward = `<extension name="call-forward">
	<condition field="destination_number" expression="^\*72(\d{2,20})$" break="on-true">
		<action application="set" data="request_id=false"/>
		<action application="set" data="enabled=true"/>
		<action application="lua" data="call_forward.lua $1"/>
	</condition>
	<condition field="destination_number" expression="^\*72$" break="on-true">
		<action application="set" data="request_id=false"/>
		<action application="set" data="enabled=true"/>
		<action application="lua" data="call_forward.lua"/>
	</condition>
	<condition field="destination_number" expression="^\*73$" break="on-true">
		<action application="set" data="request_id=false"/>
		<action application="set" data="enabled=false"/>
		<action application="lua" data="call_forward.lua"/>
	</condition>
	<condition field="destination_number" expression="^\*74$" break="on-true">
		<action application="set" data="request_id=false"/>
		<action application="set" data="enabled=toggle"/>
		<action application="lua" data="call_forward.lua"/>
	</condition>
</extension>`
	stockDoNotDisturb = `<extension name="do-not-disturb">
	<condition field="destination_number" expression="^\*77$" break="on-true">
		<action application="set" data="enabled=toggle"/>
		<action application="lua" data="do_not_disturb.lua"/>
	</condition>
	<condition field="destination_number" expression="^\*78$|\*363$" break="on-true">
		<action application="set" data="enabled=true"/>
		<action application="lua" data="do_not_disturb.lua"/>
	</condition>
	<condition field="destination_number" expression="^\*79$" break="on-true">
		<action application="set" data="enabled=false"/>
		<action application="lua" data="do_not_disturb.lua"/>
	</condition>
</extension>`
	stockForwardAll = `<extension name="call-forward-all">
	<condition field="${user_exists}" expression="true"/>
	<condition field="${user_data ${destination_number}@${domain_name} var forward_all_enabled}" expression="true">
		<action application="transfer" data="${user_data ${destination_number}@${domain_name} var forward_all_destination} XML ${domain_name}"/>
	</condition>
</extension>`
	afterBridge = `<extension name="after">
	<condition field="destination_number" expression="^10">
		<action application="playback" data="http://cdn/${originate_disposition}.wav"/>
	</condition>
</extension>`
)

func settingsConfig(t *testing.T) *model.Config {
	cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "490", stockDoNotDisturb), stock(t, "500", stockCallForward),
		stock(t, "515", stockForwardAll), stock(t, "890", stockLocalExtension), stock(t, "900", afterBridge))
	cfg.Extensions[0].Vars = nil
	return cfg
}

// fromPhone places a call of its own from extension 1000's phone.
func fromPhone(in *Interpreter, cfg *model.Config, dest string) (string, *Call) {
	c := deviceCall(cfg, dest)
	c.CallSid = "CA-" + dest
	return body(in.RunVoice(c, "")), c
}

func reaches(t *testing.T, in *Interpreter, step, want string) {
	t.Helper()
	c := pstnCall("1000")
	c.CallSid = "CA-in-" + step
	if got := body(in.RunVoice(c, "")); !strings.Contains(got, want) {
		t.Errorf("%s: a call to 1000 gets %s, want %s", step, got, want)
	}
}

func TestCallForwardByPhone(t *testing.T) {
	cfg := settingsConfig(t)
	in := rinterp(cfg)
	path := filepath.Join(t.TempDir(), "state.json")
	if err := in.UseStateFile(path); err != nil {
		t.Fatal(err)
	}
	reaches(t, in, "before", "sip:1000@")
	got, _ := fromPhone(in, cfg, "*721001")
	if !strings.Contains(got, ">1 0 0 1</Say><Say>Call forwarding has been set.</Say><Hangup") {
		t.Fatalf("*721001: %s", got)
	}
	reaches(t, in, "forwarded", "transfer_to=1001<")

	// A restart keeps it.
	in = rinterp(cfg)
	if err := in.UseStateFile(path); err != nil {
		t.Fatal(err)
	}
	reaches(t, in, "restarted", "transfer_to=1001<")

	if got, _ = fromPhone(in, cfg, "*74"); !strings.Contains(got, "has been cancelled") {
		t.Fatalf("*74: %s", got)
	}
	reaches(t, in, "toggled off", "sip:1000@")

	// Without a number the phone is asked, three times at most.
	got, c := fromPhone(in, cfg, "*72")
	if !strings.Contains(got, "enter the destination") || !strings.Contains(got, `numDigits="17"`) {
		t.Fatalf("*72: %s", got)
	}
	if got = body(cb(in, EndpointRead, c, "seq=1", "")); !strings.Contains(got, "enter the destination") {
		t.Fatalf("no digits: %s", got)
	}
	if got = body(cb(in, EndpointRead, c, "seq=2", "18025550102")); !strings.Contains(got, "has been set") {
		t.Fatalf("digits: %s", got)
	}
	reaches(t, in, "asked", "transfer_to=18025550102<")
	if got, _ = fromPhone(in, cfg, "*73"); !strings.Contains(got, "has been cancelled") {
		t.Fatalf("*73: %s", got)
	}
	reaches(t, in, "off", "sip:1000@")

	_, c = fromPhone(in, cfg, "*74")
	cb(in, EndpointRead, c, "seq=1", "")
	cb(in, EndpointRead, c, "seq=2", "")
	if got = body(cb(in, EndpointRead, c, "seq=3", "")); strings.Contains(got, "<Gather") || !strings.Contains(got, "<Hangup") {
		t.Errorf("asked for ever: %s", got)
	}
	if cfg.Extensions[0].ForwardEnabled || cfg.Extensions[0].Vars != nil {
		t.Error("the migrated extension was changed")
	}
}

func TestDoNotDisturbByPhone(t *testing.T) {
	cfg := settingsConfig(t)
	in := rinterp(cfg)
	fromPhone(in, cfg, "*721001")
	if got, _ := fromPhone(in, cfg, "*78"); !strings.Contains(got, "Do not disturb activated.") {
		t.Fatalf("*78: %s", got)
	}
	// Forwarding went off with it, and the bridge is busy.
	reaches(t, in, "on", "http://cdn/USER_BUSY.wav")
	if got, _ := fromPhone(in, cfg, "*77"); !strings.Contains(got, "Do not disturb cancelled.") {
		t.Fatalf("*77: %s", got)
	}
	reaches(t, in, "off", "sip:1000@")
	fromPhone(in, cfg, "*78")
	c := deviceCall(cfg, "*721001")
	c.CallSid = "CA-again"
	in.RunVoice(c, "")
	reaches(t, in, "forwarding ends it", "transfer_to=1001<")
}

func TestSettingsNeedAnExtension(t *testing.T) {
	in := rinterp(settingsConfig(t))
	for _, dest := range []string{"*78", "*721001"} {
		c := pstnCall(dest)
		c.CallSid = "CA" + dest
		if got := body(in.RunVoice(c, "")); !strings.Contains(got, "Authentication failed.") {
			t.Errorf("%s from outside: %s", dest, got)
		}
	}
	reaches(t, in, "refused", "sip:1000@")
}

func TestMigratedDoNotDisturb(t *testing.T) {
	dnd := func(cfg *model.Config) { cfg.Extensions[0].Vars = map[string]string{"do_not_disturb": "true"} }
	action := func(app, data string) *model.Config {
		cfg := rcfg(dp("p", "public", "10", detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "set", "continue_on_fail=true", ""),
			detail("0", "action", app, data, ""),
			detail("0", "action", "playback", "http://cdn/${originate_disposition}.wav", "")))
		dnd(cfg)
		return cfg
	}
	members := []model.RingGroupDestination{{Number: "1000"}, {Number: "1001"}}
	ring := action("ring_group", "rg")
	ring.RingGroups = []model.RingGroup{{UUID: "rg", DomainUUID: "d1", Name: "rg", Enabled: true, Destinations: members}}
	queue := action("callcenter", "q@pbx.example.com")
	queue.Queues = []model.Queue{{UUID: "q", DomainUUID: "d1", Name: "q", Strategy: "ring-all", Agents: []model.QueueAgent{
		{Contact: "user/1000@pbx.example.com", Status: "Available"}, {Contact: "user/1001@pbx.example.com", Status: "Available"}}}}
	follow := action("bridge", "loopback/1001")
	follow.FollowMes = []model.FollowMe{{UUID: "f", DomainUUID: "d1", Extension: "1001", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "1000"}, {DestNumber: "1001"}}}}
	own := action("bridge", "loopback/1000")
	own.FollowMes = []model.FollowMe{{UUID: "f", DomainUUID: "d1", Extension: "1000", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "1001"}}}}

	group := action("bridge", "group/sales@pbx.example.com")
	group.Extensions[0].CallGroup, group.Extensions[1].CallGroup = "sales", "support, Sales"

	for name, tc := range map[string]struct {
		cfg  *model.Config
		want string
	}{
		"call group":        {group, "sip:1001@"},
		"bridge":            {action("bridge", "user/1000@pbx.example.com"), "USER_BUSY.wav"},
		"next step":         {action("bridge", "user/1000@pbx.example.com|user/1001@pbx.example.com"), "sip:1001@"},
		"error/user_busy":   {action("bridge", "error/user_busy"), "USER_BUSY.wav"},
		"unknown target":    {action("bridge", "group/sales"), "NO_ROUTE_DESTINATION.wav"},
		"ring group":        {ring, "sip:1001@"},
		"queue":             {queue, "sip:1001@"},
		"follow-me member":  {follow, "sip:1001@"},
		"own follow-me off": {own, "USER_BUSY.wav"},
	} {
		got := body(rinterp(tc.cfg).RunVoice(destCall("500"), ""))
		if !strings.Contains(got, tc.want) || strings.Contains(got, "sip:1000@") {
			t.Errorf("%s: %s, want %s and not 1000", name, got, tc.want)
		}
	}
}

func TestForwardAllTurnsFollowMeOff(t *testing.T) {
	cfg := settingsConfig(t)
	cfg.Dialplans = slices.Insert(cfg.Dialplans, 4, stock(t, "520", stockFollowMe))
	cfg.FollowMes = []model.FollowMe{{UUID: "f", DomainUUID: "d1", Extension: "1000", Enabled: true,
		Destinations: []model.FollowMeDestination{{DestNumber: "1001"}}}}
	in := rinterp(cfg)
	reaches(t, in, "follow-me", "sip:1001@")
	fromPhone(in, cfg, "*7218025550102")
	reaches(t, in, "forwarded", "transfer_to=18025550102<")
	// Without the forwarding dialplan the phone rings, as with FusionPBX.
	cfg.Dialplans = slices.Delete(cfg.Dialplans, 3, 4)
	in.Reload(cfg)
	reaches(t, in, "phone", "sip:1000@")
}

func TestRingGroupFollowsMembers(t *testing.T) {
	ext := func(id, name, forward string) model.Extension {
		return model.Extension{UUID: id, DomainUUID: "d1", Extension: name, Enabled: true, ForwardEnabled: forward != "", ForwardDest: forward}
	}
	cfg := rcfg()
	cfg.Extensions = []model.Extension{
		ext("a", "1000", ""), ext("b", "1001", "1002"), ext("c", "1002", ""), ext("d", "1003", ""), ext("e", "1004", ""),
		ext("f", "1010", "1011"), ext("g", "1011", "1012"), ext("h", "1012", "1013"), ext("i", "1013", "1014"), ext("j", "1014", ""),
	}
	cfg.FollowMes = []model.FollowMe{
		{UUID: "fm3", DomainUUID: "d1", Extension: "1003", Enabled: true, Destinations: []model.FollowMeDestination{
			{DestNumber: "1004", TimeoutSec: "10"}, {DestNumber: "1000", TimeoutSec: "0"}, {DestNumber: "12165550101", TimeoutSec: "50"}}},
		// Not followed from 1003's rule.
		{UUID: "fm4", DomainUUID: "d1", Extension: "1004", Enabled: true, Destinations: []model.FollowMeDestination{{DestNumber: "1014"}}},
	}
	for _, tt := range []struct {
		name               string
		forwards, followMe bool
		members, want      string
	}{
		{"neither", false, false, "1001 1003 1000", "1001/20 1003/20 1000/20"},
		{"forwards", true, false, "1001 1003 1000", "1002/20 1003/20 1000/20"},
		{"follow-me", false, true, "1001 1003 1000", "1001/20 1004/10 1000/20 12165550101/20"},
		{"both", true, true, "1001 1003 1000", "1002/20 1004/10 1000/20 12165550101/20"},
		{"three forwards at most", true, false, "1010", "1013/20"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var dests []model.RingGroupDestination
			for _, n := range strings.Fields(tt.members) {
				dests = append(dests, model.RingGroupDestination{Number: n, TimeoutSec: "20"})
			}
			rg := &model.RingGroup{UUID: "rg", DomainUUID: "d1", Enabled: true, FollowForwards: tt.forwards, FollowFollowMe: tt.followMe, Destinations: dests}
			in := rinterp(cfg)
			var got []string
			e := in.newExec(in.snap(), &Session{sessionState: sessionState{Vars: map[string]string{}}}, pstnCall("8300"), true)
			for _, d := range e.ringGroupMembers(rg, dests) {
				got = append(got, d.Number+"/"+d.TimeoutSec)
			}
			if s := strings.Join(got, " "); s != tt.want {
				t.Errorf("rings %s, want %s", s, tt.want)
			}
		})
	}

	// Set by phone, over the whole path.
	live := settingsConfig(t)
	live.Dialplans = append(live.Dialplans, dp("ring", "pbx.example.com", "1100",
		detail("0", "condition", "destination_number", "^8300$", ""),
		detail("0", "action", "set", "ring_group_uuid=rg", ""),
		detail("0", "action", "lua", "app.lua ring_groups", "")))
	live.RingGroups = []model.RingGroup{{UUID: "rg", DomainUUID: "d1", Enabled: true, FollowForwards: true,
		Destinations: []model.RingGroupDestination{{Number: "1000"}}}}
	in := rinterp(live)
	fromPhone(in, live, "*721001")
	if got := body(in.RunVoice(pstnCall("8300"), "")); !strings.Contains(got, "sip:1001@") || strings.Contains(got, "sip:1000@") {
		t.Errorf("forwarded by phone: %s", got)
	}
}

// unwritableState gives the runtime a state file that cannot be written.
func unwritableState(t *testing.T, in *Interpreter) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := in.UseStateFile(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
}

// A change that cannot be stored is in effect, so the caller is told (#417).
func TestSettingsByPhone_Unstored(t *testing.T) {
	cfg := settingsConfig(t)
	in := rinterp(cfg)
	unwritableState(t, in)
	for _, tt := range []struct{ dest, says, reaches string }{
		{"*77", phraseText["ivr-dnd_activated"], "USER_BUSY"},
		{"*79", phraseText["ivr-dnd_cancelled"], "sip:1000@"},
		{"*721001", phraseText["ivr-call_forwarding_has_been_set"], "transfer_to=1001<"},
		{"*73", phraseText["ivr-call_forwarding_has_been_cancelled"], "sip:1000@"},
	} {
		if got, _ := fromPhone(in, cfg, tt.dest); !strings.Contains(got, tt.says) {
			t.Errorf("%s: %s, want %q", tt.dest, got, tt.says)
		}
		reaches(t, in, "after "+tt.dest, tt.reaches)
	}
}
