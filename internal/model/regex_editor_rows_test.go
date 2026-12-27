package model_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fusionpbx-migration/internal/ingest"
	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

func TestEditorRegexRowsBuildAndRun(t *testing.T) {
	dir := t.TempDir()
	tables := map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "pbx.example.com", "domain_enabled": "true"},
		},
		"v_dialplans": {
			// dialplan_xml empty: editor rows are what Build turns into the dialplan.
			{"dialplan_uuid": "dp-regex", "domain_uuid": "d1", "dialplan_name": "re", "dialplan_context": "public", "dialplan_order": "10", "dialplan_enabled": "true", "dialplan_xml": ""},
		},
		// Rows as FusionPBX's editor stores them for:
		// <condition regex="any" break="on-false">
		//   <regex field="destination_number" expression="^1000$"/>
		//   <regex field="caller_id_number" expression="^\+180"/>
		//   <action application="playback" data="https://cdn.example/regex-any.wav"/>
		// </condition>
		// (dialplan.php xml(): tag='condition' type='regex' is the <condition regex=...> marker;
		// tag='regex' rows are <regex field=... expression=.../> children.)
		"v_dialplan_details": {
			{"dialplan_detail_uuid": "u1", "dialplan_uuid": "dp-regex", "dialplan_detail_group": "0", "dialplan_detail_order": "1", "dialplan_detail_tag": "condition", "dialplan_detail_type": "regex", "dialplan_detail_data": "any", "dialplan_detail_break": "on-false", "dialplan_detail_enabled": "true"},
			{"dialplan_detail_uuid": "u2", "dialplan_uuid": "dp-regex", "dialplan_detail_group": "0", "dialplan_detail_order": "2", "dialplan_detail_tag": "regex", "dialplan_detail_type": "destination_number", "dialplan_detail_data": `^1000$`, "dialplan_detail_enabled": "true"},
			{"dialplan_detail_uuid": "u3", "dialplan_uuid": "dp-regex", "dialplan_detail_group": "0", "dialplan_detail_order": "3", "dialplan_detail_tag": "regex", "dialplan_detail_type": "caller_id_number", "dialplan_detail_data": `^\+180`, "dialplan_detail_enabled": "true"},
			{"dialplan_detail_uuid": "u4", "dialplan_uuid": "dp-regex", "dialplan_detail_group": "0", "dialplan_detail_order": "4", "dialplan_detail_tag": "action", "dialplan_detail_type": "playback", "dialplan_detail_data": "https://cdn.example/regex-any.wav", "dialplan_detail_enabled": "true"},
		},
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

	cases := []struct {
		name, dest, caller string
		wantMatch          bool
	}{
		{"first regex matches", "1000", "+15559990000", true},
		{"second regex matches", "1001", "+18025550102", true},
		{"neither regex matches", "1001", "+15559990000", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := runtime.New(cfg)
			in.BaseURL = "https://rt.example.com"
			c := &runtime.Call{
				CallSid: "CA-rx", DomainUUID: "d1", DomainName: "pbx.example.com",
				Context: "public", DestinationNumber: tc.dest, CallerIDNumber: tc.caller,
			}
			out := string(in.RunVoice(c, ""))
			got := strings.Contains(out, "regex-any.wav")
			if got != tc.wantMatch {
				t.Fatalf("dest=%q caller=%q: matched=%v, want %v (TwiML: %s)", tc.dest, tc.caller, got, tc.wantMatch, out)
			}
		})
	}
}
