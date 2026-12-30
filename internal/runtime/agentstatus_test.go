package runtime

import (
	"path/filepath"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func agentConfig(t *testing.T, vars ...string) *model.Config {
	t.Helper()
	details := []model.DialplanDetail{detail("0", "condition", "destination_number", "^\\*22$", "")}
	for _, v := range vars {
		details = append(details, detail("0", "action", "set", v, ""))
	}
	details = append(details, detail("0", "action", "lua", "app.lua agent_status", ""),
		detail("0", "action", "playback", "http://cdn/after.wav", ""))
	cfg := settingsConfig(t)
	cfg.Dialplans = append(cfg.Dialplans, dp("agent", "pbx.example.com", "200", details...),
		dp("queue", "pbx.example.com", "210", detail("0", "condition", "destination_number", "^700$", ""),
			detail("0", "action", "callcenter", "700@pbx.example.com", "")))
	cfg.Queues = []model.Queue{
		{UUID: "other", DomainUUID: "d2", Extension: "700", Agents: []model.QueueAgent{{UUID: "x", Name: "x", AgentID: "77", PIN: "2580"}}},
		{UUID: "q", DomainUUID: "d1", Extension: "700", Strategy: "ring-all", Agents: []model.QueueAgent{
			{UUID: "a", Name: "alice", AgentID: "1000", PIN: "2580", Status: "Available", Contact: "user/1000@pbx.example.com"},
			{UUID: "b", Name: "bob", AgentID: "1001", Status: "On Break", Contact: "user/1001@pbx.example.com"}}},
	}
	return cfg
}

func queueRings(in *Interpreter, sid string) string {
	c := pstnCall("700")
	c.CallSid = "CA-queue-" + sid
	return body(in.RunVoice(c, ""))
}

func TestAgentStatus_Toggles(t *testing.T) {
	for _, tt := range []struct{ action, from, want, says string }{
		{"", "Available", "Logged Out", "logged out"},
		{"", "Logged Out", "Available", "logged in"},
		{"", "On Break", "Available", "logged in"},
		{"break", "Available", "On Break", "Thank you"},
		{"break", "On Break", "Available", "logged in"},
		{"login", "Available", "Available", "logged in"},
		{"logout", "On Break", "Logged Out", "logged out"},
		{"lunch", "Available", "Available", "after.wav"},
	} {
		cfg := agentConfig(t, "agent_id=${sip_from_user}", "agent_authorized=true", "agent_action="+tt.action)
		cfg.Queues[1].Agents[0].Status = tt.from
		in := rinterp(cfg)
		got, _ := fromPhone(in, cfg, "*22")
		if now := in.agentStatus(&cfg.Queues[1].Agents[0]); now != tt.want || !strings.Contains(got, tt.says) || !strings.Contains(got, "after.wav") {
			t.Errorf("%q from %q: now %q, %s", tt.action, tt.from, now, got)
		}
		if rings := strings.Contains(queueRings(in, "q"), "sip:1000@"); rings != (tt.want == "Available") {
			t.Errorf("%q from %q: queue rings the agent: %v", tt.action, tt.from, rings)
		}
	}
}

func TestAgentStatus_Restart(t *testing.T) {
	cfg := agentConfig(t, "agent_id=alice", "agent_password=2580")
	path := filepath.Join(t.TempDir(), "state.json")
	for i, want := range []string{"Logged Out", "Available"} {
		in := rinterp(cfg)
		if err := in.UseStateFile(path); err != nil {
			t.Fatal(err)
		}
		fromPhone(in, cfg, "*22")
		if got := in.agentStatus(&cfg.Queues[1].Agents[0]); got != want {
			t.Errorf("run %d: %q, want %q", i, got, want)
		}
	}
}

func TestAgentStatus_Refused(t *testing.T) {
	enter := func(in *Interpreter, c *Call, digits ...string) string {
		got := body(in.RunVoice(c, ""))
		for i, d := range digits {
			got = body(cb(in, EndpointRead, c, "seq="+string(rune('1'+i)), d))
		}
		return got
	}
	for name, tt := range map[string]struct {
		vars   []string
		digits []string
		pstn   bool
	}{
		"wrong PIN":                    {[]string{"agent_id=1000"}, []string{"1111"}, false},
		"no PIN in three tries":        {[]string{"agent_id=1000"}, []string{"", "25", ""}, false},
		"unknown id":                   {nil, []string{"4444", "2580"}, false},
		"no id in three tries":         {nil, []string{"", "1", ""}, false},
		"agent without a PIN":          {[]string{"agent_id=1001"}, []string{"000"}, false},
		"agent of another domain":      {[]string{"agent_id=77"}, []string{"2580"}, false},
		"authorized, but from outside": {[]string{"agent_id=1000", "agent_authorized=true"}, []string{"1111"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := agentConfig(t, tt.vars...)
			in := rinterp(cfg)
			c := deviceCall(cfg, "*22")
			if tt.pstn {
				c = pstnCall("*22")
			}
			got := enter(in, c, tt.digits...)
			if !strings.Contains(got, "Authentication failed.") || !strings.Contains(got, "after.wav") {
				t.Errorf("not refused: %s", got)
			}
			if len(in.toggles.Agents) != 0 {
				t.Errorf("status changed: %v", in.toggles.Agents)
			}
		})
	}
}

func TestAgentStatus_Unstored(t *testing.T) {
	cfg := agentConfig(t, "agent_id=alice", "agent_password=2580")
	in := rinterp(cfg)
	unwritableState(t, in)
	got, _ := fromPhone(in, cfg, "*22")
	if now := in.agentStatus(&cfg.Queues[1].Agents[0]); now != "Logged Out" || !strings.Contains(got, "logged out") || !strings.Contains(got, "after.wav") {
		t.Errorf("now %q, %s", now, got)
	}
}
