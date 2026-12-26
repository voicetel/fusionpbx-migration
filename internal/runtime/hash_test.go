package runtime

import (
	"path/filepath"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

const (
	stockRedial = `<extension name="redial" continue="true">
		<condition field="destination_number" expression="^(redial|\*870)$" break="on-true">
			<action application="transfer" data="${hash(select/${domain_name}-last_dial/${caller_id_number})}"/>
		</condition>
		<condition field="" expression="" break="never">
			<action application="hash" data="insert/${domain_name}-last_dial/${caller_id_number}/${destination_number}"/>
		</condition>
	</extension>`
	stockCallReturn = `<extension name="call_return" continue="false">
		<condition field="destination_number" expression="^\*69$">
			<action application="transfer" data="${hash(select/${domain_name}-call_return/${caller_id_number})}"/>
		</condition>
	</extension>`
)

func TestRedialAndCallReturn(t *testing.T) {
	cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "60", stockRedial),
		stock(t, "280", stockCallReturn), stock(t, "890", stockLocalExtension))
	state := filepath.Join(t.TempDir(), "state.json")
	in := rinterp(cfg)
	if err := in.toggles.load(state); err != nil {
		t.Fatal(err)
	}
	run := func(c *Call, sid string) string {
		c.CallSid = sid
		return body(in.RunVoice(c, ""))
	}
	if got := run(deviceCall(cfg, "*69"), "CA1"); strings.Contains(got, "<Redirect") {
		t.Errorf("*69 without a caller: %s", got)
	}
	run(pstnCall("1000"), "CA2")        // from outside to 1000
	run(deviceCall(cfg, "1001"), "CA3") // 1000 dials 1001
	in = rinterp(cfg)                   // a restart
	if err := in.toggles.load(state); err != nil {
		t.Fatal(err)
	}
	if got := run(deviceCall(cfg, "*69"), "CA4"); !strings.Contains(got, "transfer_to=18029886911") {
		t.Errorf("*69: %s", got)
	}
	run(deviceCall(cfg, "1001"), "CA5")
	if got := run(deviceCall(cfg, "*870"), "CA6"); !strings.Contains(got, "transfer_to=1001") {
		t.Errorf("*870: %s", got)
	}
	want := map[string]string{
		"pbx.example.com-last_dial_1000":   "1001",
		"pbx.example.com-call_return_1000": "18029886911",
		"pbx.example.com-call_return_1001": "1000",
	}
	if len(in.toggles.Hash) != len(want) {
		t.Errorf("table %v, want %v", in.toggles.Hash, want)
	}
	for k, v := range want {
		if in.toggles.Hash[k] != v {
			t.Errorf("%s = %q, want %q", k, in.toggles.Hash[k], v)
		}
	}
	if got := SkippedActions(&model.Config{Dialplans: cfg.Dialplans[1:2]}); len(got) != 0 {
		t.Errorf("skipped: %+v", got)
	}
}

func TestHashOperations(t *testing.T) {
	in := rinterp(rcfg())
	e := in.newExec(in.snap(), &Session{}, destCall("1"), true)
	for _, step := range []struct{ args, want string }{
		{"select/r/k", ""},
		{"insert/r/k/a/b", "+OK"},
		{"select/r/k", "a/b"},
		{"insert_ifempty/r/k/c", "-ERR key already exists"},
		{"insert/r/k/", "-ERR Usage: hash insert/realm/key/value"},
		{"delete_ifmatch/r/k/c", "-ERR Doesn't match"},
		{"select/r/k", "a/b"},
		{"delete/r/k", "+OK"},
		{"delete/r/k", "-ERR Not found"},
		{"insert_ifempty/r/k/c", "+OK"},
		{"delete_ifmatch/r/k/c", "+OK"},
		{"select/r/k", ""},
		{"frob/r/k", `-ERR unknown operation "frob"`},
	} {
		if got := e.hash(step.args); got != step.want {
			t.Errorf("%s: %q, want %q", step.args, got, step.want)
		}
	}
	if got := e.hash("select"); !strings.HasPrefix(got, "-ERR Usage") {
		t.Errorf("no realm: %q", got)
	}
}
