package runtime_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

func setGlobalCfg() *model.Config {
	playbackPlan := func(uuid, name, dest string, order string, details []model.DialplanDetail) model.Dialplan {
		return model.Dialplan{
			UUID: uuid, DomainUUID: "d1", Name: name, Context: "public", Order: order, Enabled: true, Details: details,
		}
	}
	cond := func(group, field, data string) model.DialplanDetail {
		return model.DialplanDetail{Group: group, Tag: "condition", Type: field, Data: data, Enabled: true}
	}
	act := func(group, app, data string) model.DialplanDetail {
		return model.DialplanDetail{Group: group, Tag: "action", Type: app, Data: data, Enabled: true}
	}
	return &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Variables: map[string]string{"seeded_global": "fromvars"},
		Dialplans: []model.Dialplan{
			playbackPlan("dp-set", "set", "", "10", []model.DialplanDetail{
				cond("0", "destination_number", "^set$"),
				act("0", "set_global", "live_flag=on"),
				act("0", "playback", "https://cdn.example/set-done.wav"),
			}),
			playbackPlan("dp-clear", "clear", "", "20", []model.DialplanDetail{
				cond("0", "destination_number", "^clear$"),
				act("0", "set_global", "live_flag="),
				act("0", "playback", "https://cdn.example/clear-done.wav"),
			}),
			playbackPlan("dp-read", "read", "", "30", []model.DialplanDetail{
				cond("0", "destination_number", "^read$"),
				act("0", "playback", "https://cdn.example/read-${live_flag}.wav"),
			}),
			playbackPlan("dp-cond-read", "condread", "", "40", []model.DialplanDetail{
				cond("0", "destination_number", "^condread$"),
				cond("0", "${live_flag}", "^on$"),
				act("0", "playback", "https://cdn.example/cond-saw-on.wav"),
			}),
			playbackPlan("dp-seed", "seed", "", "50", []model.DialplanDetail{
				cond("0", "destination_number", "^seed$"),
				act("0", "playback", "https://cdn.example/seed-${seeded_global}.wav"),
			}),
			playbackPlan("dp-seed-set", "seedset", "", "60", []model.DialplanDetail{
				cond("0", "destination_number", "^seedset$"),
				act("0", "set_global", "seeded_global=override"),
				act("0", "playback", "https://cdn.example/seedset-done.wav"),
			}),
			playbackPlan("dp-seed-del", "seeddel", "", "70", []model.DialplanDetail{
				cond("0", "destination_number", "^seeddel$"),
				act("0", "set_global", "seeded_global"),
				act("0", "playback", "https://cdn.example/seeddel-done.wav"),
			}),
		},
	}
}

func runSG(t *testing.T, in *runtime.Interpreter, dest, sid string) string {
	t.Helper()
	c := &runtime.Call{CallSid: sid, DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: dest, CallerIDNumber: "+18029886911"}
	return string(in.RunVoice(c, ""))
}

func TestSetGlobalSharedAcrossCalls(t *testing.T) {
	in := runtime.New(setGlobalCfg())
	in.BaseURL = "https://rt.example.com"

	// Different CallSids: no session or channel state is shared between them.
	if got := runSG(t, in, "read", "CA-1"); !strings.Contains(got, "https://cdn.example/read-.wav") {
		t.Fatalf("before set_global call 1 expected empty live_flag, got %s", got)
	}
	runSG(t, in, "set", "CA-set")
	if got := runSG(t, in, "read", "CA-2"); !strings.Contains(got, "https://cdn.example/read-on.wav") {
		t.Fatalf("call 2 did not see set_global from call 1: %s", got)
	}
	if got := runSG(t, in, "condread", "CA-3"); !strings.Contains(got, "https://cdn.example/cond-saw-on.wav") {
		t.Fatalf("condition on ${live_flag} in a later call did not match set_global value: %s", got)
	}
	// set_global live_flag= (empty value) deletes the global variable in FreeSWITCH.
	runSG(t, in, "clear", "CA-clear")
	if got := runSG(t, in, "read", "CA-4"); !strings.Contains(got, "https://cdn.example/read-.wav") {
		t.Fatalf("after clearing set_global variable expected empty value, got %s", got)
	}
}

func TestSetGlobalOverridesAndDeletesSeededGlobal(t *testing.T) {
	in := runtime.New(setGlobalCfg())
	in.BaseURL = "https://rt.example.com"
	if got := runSG(t, in, "seed", "CA-s0"); !strings.Contains(got, "https://cdn.example/seed-fromvars.wav") {
		t.Fatalf("initial seeded global expected fromvars, got %s", got)
	}
	runSG(t, in, "seedset", "CA-s1")
	if got := runSG(t, in, "seed", "CA-s2"); !strings.Contains(got, "https://cdn.example/seed-override.wav") {
		t.Fatalf("set_global did not override seeded global for another call: %s", got)
	}
	// switch_core_set_variable(name, NULL) deletes from core variables, so "" (not the old v_vars value).
	runSG(t, in, "seeddel", "CA-s3")
	if got := runSG(t, in, "seed", "CA-s4"); !strings.Contains(got, "https://cdn.example/seed-.wav") {
		t.Fatalf("after unsetting seeded global expected empty expansion, got %s", got)
	}
}

func TestSetGlobalInlineRunsDuringHunt(t *testing.T) {
	cfg := setGlobalCfg()
	cfg.Dialplans = append(cfg.Dialplans,
		model.Dialplan{
			UUID: "dp-inline-set", DomainUUID: "d1", Name: "iset", Context: "public", Order: "80", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^iset$", Enabled: true},
				{Group: "0", Tag: "action", Type: "set_global", Data: "inline_flag=fast", Inline: true, Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/iset-done.wav", Enabled: true},
			},
		},
		model.Dialplan{
			UUID: "dp-inline-check", DomainUUID: "d1", Name: "icheck", Context: "public", Order: "5", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^icheck$", Enabled: true},
				{Group: "0", Tag: "condition", Type: "${inline_flag}", Data: "^fast$", Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/icheck-pass.wav", Enabled: true},
			},
		})
	in := runtime.New(cfg)
	in.BaseURL = "https://rt.example.com"
	runSG(t, in, "iset", "CA-i1")
	if got := runSG(t, in, "icheck", "CA-i2"); !strings.Contains(got, "https://cdn.example/icheck-pass.wav") {
		t.Fatalf("inline set_global not visible to later call condition on inline_flag: %s", got)
	}
}

func TestSetGlobalConcurrentCalls(t *testing.T) {
	in := runtime.New(setGlobalCfg())
	in.BaseURL = "https://rt.example.com"
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(2)
		go func(i int) { defer wg.Done(); runSG(t, in, "set", fmt.Sprintf("CA-cs%d", i)) }(i)
		go func(i int) { defer wg.Done(); runSG(t, in, "read", fmt.Sprintf("CA-cr%d", i)) }(i)
	}
	wg.Wait()
	// After all writes completed (every writer set live_flag=on), a new call sees it.
	if got := runSG(t, in, "read", "CA-after"); !strings.Contains(got, "https://cdn.example/read-on.wav") {
		t.Fatalf("expected live_flag=on after concurrent writers finished, got %s", got)
	}
}

func TestSetGlobalInlineVisibleLaterInSameHunt(t *testing.T) {
	cfg := setGlobalCfg()
	cfg.Dialplans = append(cfg.Dialplans,
		model.Dialplan{
			UUID: "dp-hunt-set", DomainUUID: "d1", Name: "hset", Context: "public", Order: "5", Enabled: true, Continue: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^hset$", Enabled: true},
				{Group: "0", Tag: "action", Type: "set_global", Data: "hunt_flag=seen", Inline: true, Enabled: true},
			},
		},
		model.Dialplan{
			UUID: "dp-hunt-check", DomainUUID: "d1", Name: "hcheck", Context: "public", Order: "6", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^hset$", Enabled: true},
				{Group: "0", Tag: "condition", Type: "${hunt_flag}", Data: "^seen$", Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example/hunt-saw-it.wav", Enabled: true},
			},
		})
	in := runtime.New(cfg)
	in.BaseURL = "https://rt.example.com"
	got := runSG(t, in, "hset", "CA-h1")
	if !strings.Contains(got, "https://cdn.example/hunt-saw-it.wav") {
		t.Fatalf("inline set_global was not visible to a later dialplan condition in the same hunt: %s", got)
	}
}

// A reload brings the variables of the new config into effect, as reloadxml
// does, and keeps those that only set_global made.
func TestReloadUpdatesGlobals(t *testing.T) {
	in := runtime.New(setGlobalCfg())
	in.BaseURL = "https://rt.example.com"
	seed := func(sid, want string) {
		t.Helper()
		if got := runSG(t, in, "seed", sid); !strings.Contains(got, "https://cdn.example/seed-"+want+".wav") {
			t.Fatalf("want seeded_global %q, got %s", want, got)
		}
	}
	runSG(t, in, "set", "CA-r1")
	runSG(t, in, "seedset", "CA-r2")
	seed("CA-r3", "override")

	next := setGlobalCfg()
	next.Variables["seeded_global"] = "edited"
	in.Reload(next)
	seed("CA-r4", "edited")
	if got := runSG(t, in, "read", "CA-r5"); !strings.Contains(got, "https://cdn.example/read-on.wav") {
		t.Fatalf("the reload dropped a variable made by set_global: %s", got)
	}

	next = setGlobalCfg()
	next.Variables = nil
	in.Reload(next)
	seed("CA-r6", "")
}
