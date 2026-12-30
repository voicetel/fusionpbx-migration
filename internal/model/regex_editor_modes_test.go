package model_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/ingest"
	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

func buildEditorRegexConfig(t *testing.T, dialplanXML string, details []map[string]string) *model.Config {
	t.Helper()
	dir := t.TempDir()
	tables := map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "pbx.example.com", "domain_enabled": "true"},
		},
		"v_dialplans": {
			{"dialplan_uuid": "dp-rx", "domain_uuid": "d1", "dialplan_name": "rx", "dialplan_context": "public", "dialplan_order": "10", "dialplan_enabled": "true", "dialplan_xml": dialplanXML},
		},
		"v_dialplan_details": details,
	}
	var names []string
	for name, rows := range tables {
		b, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	mb, err := json.Marshal(ingest.Meta{Version: "5.6.4", Backend: ingest.BackendSQLite, Tables: names, Domains: 1, Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), mb, 0o600); err != nil {
		t.Fatal(err)
	}
	sd, err := ingest.LoadSnapshot(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := model.Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func regexRowsForMode(mode string) []map[string]string {
	return []map[string]string{
		{"dialplan_detail_uuid": "m1", "dialplan_uuid": "dp-rx", "dialplan_detail_group": "0", "dialplan_detail_order": "1", "dialplan_detail_tag": "condition", "dialplan_detail_type": "regex", "dialplan_detail_data": mode, "dialplan_detail_break": "on-false", "dialplan_detail_enabled": "true"},
		{"dialplan_detail_uuid": "m2", "dialplan_uuid": "dp-rx", "dialplan_detail_group": "0", "dialplan_detail_order": "2", "dialplan_detail_tag": "regex", "dialplan_detail_type": "destination_number", "dialplan_detail_data": `^1000$`, "dialplan_detail_enabled": "true"},
		{"dialplan_detail_uuid": "m3", "dialplan_uuid": "dp-rx", "dialplan_detail_group": "0", "dialplan_detail_order": "3", "dialplan_detail_tag": "regex", "dialplan_detail_type": "caller_id_number", "dialplan_detail_data": `^\+180`, "dialplan_detail_enabled": "true"},
		{"dialplan_detail_uuid": "m4", "dialplan_uuid": "dp-rx", "dialplan_detail_group": "0", "dialplan_detail_order": "4", "dialplan_detail_tag": "action", "dialplan_detail_type": "playback", "dialplan_detail_data": "https://cdn.example/hit.wav", "dialplan_detail_enabled": "true"},
	}
}

func runRegexConfig(cfg *model.Config, dest, caller string) string {
	in := runtime.New(cfg)
	in.BaseURL = "https://rt.example.com"
	c := &runtime.Call{
		CallSid: "CA-m", DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: dest, CallerIDNumber: caller,
		Now: time.Date(2026, time.July, 8, 13, 5, 0, 0, time.UTC),
	}
	return string(in.RunVoice(c, ""))
}

func TestEditorRegexModesAnyAllXor(t *testing.T) {
	cases := []struct {
		mode              string
		onlyDest, onlyCID bool
		neither, both     bool
	}{
		{"any", true, true, false, true},
		{"all", false, false, false, true},
		{"xor", true, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			cfg := buildEditorRegexConfig(t, "", regexRowsForMode(tc.mode))
			for _, sub := range []struct {
				name, dest, caller string
				want               bool
			}{
				{"onlyDest", "1000", "+15559990000", tc.onlyDest},
				{"onlyCID", "1001", "+18025550102", tc.onlyCID},
				{"neither", "1001", "+15559990000", tc.neither},
				{"both", "1000", "+18025550102", tc.both},
			} {
				out := runRegexConfig(cfg, sub.dest, sub.caller)
				got := strings.Contains(out, "hit.wav")
				if got != sub.want {
					t.Errorf("%s %s: got %v, want %v (%s)", tc.mode, sub.name, got, sub.want, out)
				}
			}
		})
	}
}

func TestEditorRegexRowsBrokenXMLFallback(t *testing.T) {
	cfg := buildEditorRegexConfig(t, "<extension><condition", regexRowsForMode("any"))
	if len(cfg.Dialplans) != 1 {
		t.Fatalf("expected dialplan from row fallback, got %d", len(cfg.Dialplans))
	}
	out := runRegexConfig(cfg, "1000", "+15559990000")
	if !strings.Contains(out, "hit.wav") {
		t.Fatalf("broken dialplan_xml row fallback did not run regex=any actions: %s", out)
	}
}

func TestEditorRegexMatchesXMLCanonicalDetails(t *testing.T) {
	cfg := buildEditorRegexConfig(t, "", regexRowsForMode("any"))
	fromXML, _, err := model.ParseDialplanXML(`<extension name="rx"><condition regex="any" break="on-false"><regex field="destination_number" expression="^1000$"/><regex field="caller_id_number" expression="^\+180"/><action application="playback" data="https://cdn.example/hit.wav"/></condition></extension>`)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Dialplans[0].Details
	if len(got) != len(fromXML) {
		t.Fatalf("got %d details, want %d: %+v", len(got), len(fromXML), got)
	}
	for i := range got {
		g, w := got[i], fromXML[i]
		if g.Tag != w.Tag || g.Type != w.Type || g.Data != w.Data || g.Regex != w.Regex || g.Group != w.Group || g.BreakOn != w.BreakOn || !g.Enabled {
			t.Errorf("detail %d mismatch:\n got: %+v\nwant: %+v", i, g, w)
		}
	}
}

// Each extension of a dialplan is hunted by itself, with its own continue.
func TestSeveralExtensionsAreHuntedOneByOne(t *testing.T) {
	extension := func(goesOn, number, file string) string {
		return `<extension name="x" continue="` + goesOn + `"><condition field="destination_number" expression="` + number +
			`"><action application="playback" data="https://cdn.example/` + file + `.wav"/></condition></extension>`
	}
	cfg := buildEditorRegexConfig(t, extension("true", "^1$", "a")+extension("false", "^[12]$", "b")+extension("false", "^[123]$", "c"), nil)
	for dest, want := range map[string]string{"1": "a b", "2": "b", "3": "c", "4": ""} {
		out := runRegexConfig(cfg, dest, "+15559990000")
		var got []string
		for _, file := range []string{"a", "b", "c"} {
			if strings.Contains(out, "/"+file+".wav") {
				got = append(got, file)
			}
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%s: played %q, want %q (%s)", dest, s, want, out)
		}
	}
}
