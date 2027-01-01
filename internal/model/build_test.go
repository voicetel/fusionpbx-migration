package model

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/ingest"
)

// snapshot writes a synthetic ingest snapshot directory (meta.json + one JSON
// file per table) and returns it loaded through ingest.LoadSnapshot, exactly
// the shape Build consumes in production.
func snapshot(t *testing.T, version string, tables map[string][]map[string]string) *ingest.SnapshotDir {
	t.Helper()
	dir := t.TempDir()
	names := make([]string, 0, len(tables))
	for name, rows := range tables {
		b, err := json.Marshal(rows)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	meta := ingest.Meta{
		Version: version,
		Backend: ingest.BackendSQLite,
		Tables:  names,
		Source:  "test.db",
	}
	if rows := tables["v_domains"]; rows != nil {
		meta.Domains = len(rows)
	}
	mb, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	sd, err := ingest.LoadSnapshot(dir)
	if err != nil {
		t.Fatalf("load snapshot: %v", err)
	}
	return sd
}

func TestVersionInRange(t *testing.T) {
	cases := map[string]bool{
		"4.4.0":     false, // the release of 2018, not the 4.4.0-baseline
		"4.4.1":     false,
		"4.5.10":    false,
		"4.5.11":    true, // what the baseline software class reports
		"5.6.4-dev": true, // master
		"4.5.12":    true,
		"4.5":       false,
		"5.0":       true,
		"4.3.9":     false,
		"3.9":       false,
		"":          false, // never guess when the version is absent
		"garbage":   false,
	}
	for v, want := range cases {
		if got := versionInRange(v); got != want {
			t.Errorf("versionInRange(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestParseVersion(t *testing.T) {
	if got := parseVersion("4.4.0"); len(got) != 3 || got[0] != 4 || got[2] != 0 {
		t.Errorf("parseVersion(4.4.0) = %v", got)
	}
	if got := parseVersion("5.6.4-dev"); len(got) != 3 || got[2] != 4 {
		t.Errorf("parseVersion(5.6.4-dev) = %v", got)
	}
	if got := parseVersion(""); len(got) != 0 {
		t.Errorf("parseVersion(\"\") = %v", got)
	}
}

func TestBuildMetaGating(t *testing.T) {
	sd := snapshot(t, "5.6.4-dev", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com", "domain_enabled": "true"}},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Meta.BaselineOK {
		t.Error("5.6.4-dev should be in range")
	}
	if cfg.Meta.FusionVersion != "5.6.4-dev" || cfg.Meta.Source != "test.db" {
		t.Errorf("meta provenance wrong: %+v", cfg.Meta)
	}
	if len(cfg.Domains) != 1 || cfg.Domains[0].Name != "example.com" {
		t.Errorf("domain not built: %+v", cfg.Domains)
	}

	sdOld := snapshot(t, "3.9", nil)
	cfgOld, _ := Build(sdOld)
	if cfgOld.Meta.BaselineOK {
		t.Error("3.9 should be out of range")
	}
	sdNone := snapshot(t, "", nil)
	cfgNone, _ := Build(sdNone)
	if cfgNone.Meta.BaselineOK {
		t.Error("empty version should be out of range (never guess)")
	}
}

func TestBuildDisabledDomainSkipped(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "on.com", "domain_enabled": "true"},
			{"domain_uuid": "d2", "domain_name": "off.com", "domain_enabled": "false"},
			{"domain_name": "no-uuid.com", "domain_enabled": "true"}, // unmapped
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.Domains) != 1 || cfg.Domains[0].Name != "on.com" {
		t.Errorf("want only the enabled domain, got %+v", cfg.Domains)
	}
	if len(cfg.Unmapped) != 1 || cfg.Unmapped[0].Table != "v_domains" {
		t.Errorf("missing-uuid domain should be unmapped, got %+v", cfg.Unmapped)
	}
}

func TestBuildDomainSettings(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_domain_settings": {
			{"domain_uuid": "d1", "domain_setting_category": "theme",
				"domain_setting_subcategory": "default", "domain_setting_name": "color",
				"domain_setting_value": "blue", "domain_setting_enabled": "true"},
			{"domain_uuid": "d1", "domain_setting_category": "theme",
				"domain_setting_subcategory": "default", "domain_setting_name": "disabled",
				"domain_setting_value": "x", "domain_setting_enabled": "false"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.Domains) != 1 {
		t.Fatalf("want 1 domain, got %d", len(cfg.Domains))
	}
	got := cfg.Domains[0].Settings["theme/default/color"]
	if got != "blue" {
		t.Errorf("setting theme/default/color = %q, want blue", got)
	}
	if _, ok := cfg.Domains[0].Settings["theme/default/disabled"]; ok {
		t.Error("disabled setting should be dropped")
	}
}

func TestBuildSettingsOrderAndArrays(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_domain_settings": {
			// Out of order in the snapshot, one row without an order: FusionPBX
			// keeps all of an array and provision.php uses [0], the first one.
			{"domain_uuid": "d1", "domain_setting_category": "provision",
				"domain_setting_subcategory": "http_auth_password", "domain_setting_name": "array",
				"domain_setting_value": "Domain-Unordered", "domain_setting_enabled": "true"},
			{"domain_uuid": "d1", "domain_setting_category": "provision",
				"domain_setting_subcategory": "http_auth_password", "domain_setting_name": "array",
				"domain_setting_value": "Domain-Second-2", "domain_setting_order": "20", "domain_setting_enabled": "true"},
			{"domain_uuid": "d1", "domain_setting_category": "provision",
				"domain_setting_subcategory": "http_auth_password", "domain_setting_name": "array",
				"domain_setting_value": "Domain-First-1", "domain_setting_order": "10", "domain_setting_enabled": "true"},
			// A scalar: the row with the highest order wins.
			{"domain_uuid": "d1", "domain_setting_category": "voicemail",
				"domain_setting_subcategory": "message_order", "domain_setting_name": "text",
				"domain_setting_value": "desc", "domain_setting_order": "20", "domain_setting_enabled": "true"},
			{"domain_uuid": "d1", "domain_setting_category": "voicemail",
				"domain_setting_subcategory": "message_order", "domain_setting_name": "text",
				"domain_setting_value": "asc", "domain_setting_order": "10", "domain_setting_enabled": "true"},
		},
		"v_default_settings": {
			// Out of order in the snapshot: default_setting_order asc applies
			// order 10 before order 20.
			{"default_setting_category": "provision", "default_setting_subcategory": "http_auth_password",
				"default_setting_name": "array", "default_setting_value": "Default-Order20",
				"default_setting_order": "20", "default_setting_enabled": "true"},
			{"default_setting_category": "provision", "default_setting_subcategory": "http_auth_password",
				"default_setting_name": "array", "default_setting_value": "Default-Order10",
				"default_setting_order": "10", "default_setting_enabled": "true"},
			// A scalar applied in order: the later row wins.
			{"default_setting_category": "voicemail", "default_setting_subcategory": "message_order",
				"default_setting_name": "text", "default_setting_value": "desc",
				"default_setting_order": "20", "default_setting_enabled": "true"},
			{"default_setting_category": "voicemail", "default_setting_subcategory": "message_order",
				"default_setting_name": "text", "default_setting_value": "asc",
				"default_setting_order": "10", "default_setting_enabled": "true"},
		},
	})
	cfg, _ := Build(sd)
	settings := cfg.Domains[0].Settings
	if got := settings["provision/http_auth_password/array"]; got != "Domain-First-1" {
		t.Errorf("domain array setting = %q, want Domain-First-1", got)
	}
	if got := settings["voicemail/message_order/text"]; got != "desc" {
		t.Errorf("domain scalar setting = %q, want desc (later order wins)", got)
	}
	if got := settings["global.provision/http_auth_password/array"]; got != "Default-Order10" {
		t.Errorf("default array setting = %q, want Default-Order10", got)
	}
	if got := settings["global.voicemail/message_order/text"]; got != "desc" {
		t.Errorf("default scalar setting = %q, want desc (later order wins)", got)
	}
}

func TestBuildHasVoicemail(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "on", "domain_uuid": "d1", "extension": "1000"},
			{"extension_uuid": "off", "domain_uuid": "d1", "extension": "1001"},
			{"extension_uuid": "none", "domain_uuid": "d1", "extension": "1002"},
			{"extension_uuid": "alias", "domain_uuid": "d1", "extension": "alice", "number_alias": "1003", "mwi_account": "1000@example.com"},
		},
		"v_voicemails": {
			{"voicemail_uuid": "v0", "domain_uuid": "d1", "voicemail_id": "1000", "voicemail_enabled": "true"},
			{"voicemail_uuid": "v1", "domain_uuid": "d1", "voicemail_id": "1001", "voicemail_enabled": "false"},
			{"voicemail_uuid": "v3", "domain_uuid": "d1", "voicemail_id": "1003", "voicemail_enabled": "true"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		box string
		has bool
	}{"on": {"v0", true}, "off": {"v1", false}, "none": {"", false}, "alias": {"v3", true}}
	for _, x := range cfg.Extensions {
		if w := want[x.UUID]; x.VoicemailUUID != w.box || x.HasVoicemail != w.has {
			t.Errorf("%s: mailbox %q, has voicemail %v; want %+v", x.UUID, x.VoicemailUUID, x.HasVoicemail, w)
		}
		if x.UUID == "alias" && x.MWIAccount != "1000@example.com" {
			t.Errorf("MWI account = %q", x.MWIAccount)
		}
	}
}

func TestBuildExtensionVoicemailMatch(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000",
				"password": "pw", "effective_caller_id_name": "Alice",
				"effective_caller_id_number": "1000", "call_group": "sales,support",
				"extension_language": "fr", "extension_dialect": "fr", "extension_voice": "amelie",
				"auth_acl": "providers", "cidr": "192.0.2.0/24"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001"},
		},
		"v_voicemails": {
			{"voicemail_uuid": "v1", "domain_uuid": "d1", "voicemail_id": "1000"},
		},
	})
	cfg, _ := Build(sd)
	if got := cfg.Extensions[0].CallGroup; got != "sales,support" {
		t.Errorf("call group %q", got)
	}
	if e := cfg.Extensions[0]; e.Language != "fr" || e.Dialect != "fr" || e.Voice != "amelie" {
		t.Errorf("extension language %q/%q %q", e.Language, e.Dialect, e.Voice)
	}
	if e := cfg.Extensions[0]; e.AuthACL != "providers" || e.CIDR != "192.0.2.0/24" {
		t.Errorf("extension network restriction %q %q", e.AuthACL, e.CIDR)
	}
	if len(cfg.Extensions) != 2 {
		t.Fatalf("want 2 extensions, got %d", len(cfg.Extensions))
	}
	e1 := cfg.Extensions[0]
	if e1.Extension != "1000" || e1.EffectiveCIDName != "Alice" || !e1.HasVoicemail {
		t.Errorf("extension 1000 wrong: %+v", e1)
	}
	if e1.VoicemailUUID != "v1" {
		t.Errorf("voicemail not matched by domain+id: %q", e1.VoicemailUUID)
	}
	if !cfg.Extensions[1].Enabled {
		t.Error("extension with no enabled column should default enabled")
	}
	if cfg.Extensions[1].VoicemailUUID != "" {
		t.Error("extension 1001 should have no voicemail")
	}
}

func TestBuildDialplanOrderingAndTimeCondition(t *testing.T) {
	// A time-condition dialplan: destination_number + a time field condition,
	// a preset set-action, a true action and the false destination stored the
	// way time_condition_edit.php writes it (plain action in group 999).
	// Details are given out of order to prove the (group, order) sort.
	details := []map[string]string{
		{"dialplan_detail_uuid": "dd3", "dialplan_uuid": "dp1", "dialplan_detail_group": "0",
			"dialplan_detail_order": "20", "dialplan_detail_tag": "action",
			"dialplan_detail_type": "transfer", "dialplan_detail_data": "1000 XML default"},
		{"dialplan_detail_uuid": "dd1", "dialplan_uuid": "dp1", "dialplan_detail_group": "0",
			"dialplan_detail_order": "0", "dialplan_detail_tag": "condition",
			"dialplan_detail_type": "destination_number", "dialplan_detail_data": "^7001$"},
		{"dialplan_detail_uuid": "dd2", "dialplan_uuid": "dp1", "dialplan_detail_group": "0",
			"dialplan_detail_order": "10", "dialplan_detail_tag": "condition",
			"dialplan_detail_type": "minute-of-day", "dialplan_detail_data": "480-1020"},
		{"dialplan_detail_uuid": "dd4", "dialplan_uuid": "dp1", "dialplan_detail_group": "0",
			"dialplan_detail_order": "15", "dialplan_detail_tag": "action",
			"dialplan_detail_type": "set", "dialplan_detail_data": "preset=business-hours"},
		{"dialplan_detail_uuid": "dd5", "dialplan_uuid": "dp1", "dialplan_detail_group": "999",
			"dialplan_detail_order": "20", "dialplan_detail_tag": "action",
			"dialplan_detail_type": "transfer", "dialplan_detail_data": "1001 XML default"},
	}
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_dialplans": {
			{"dialplan_uuid": "dp1", "domain_uuid": "d1", "dialplan_name": "Business Hours",
				"dialplan_context": "default", "dialplan_order": "10",
				"dialplan_continue": "true", "dialplan_enabled": "true"},
		},
		"v_dialplan_details": details,
	})
	cfg, _ := Build(sd)
	if len(cfg.Dialplans) != 1 {
		t.Fatalf("want 1 dialplan, got %d", len(cfg.Dialplans))
	}
	dp := cfg.Dialplans[0]
	if !dp.Continue {
		t.Error("dialplan_continue=true should set Continue")
	}
	// Order must be by (group, order): dd1(0), dd2(10), dd4(15), dd3(20), dd5(30).
	wantOrder := []string{"dd1", "dd2", "dd4", "dd3", "dd5"}
	if len(dp.Details) != len(wantOrder) {
		t.Fatalf("want %d details, got %d", len(wantOrder), len(dp.Details))
	}
	for i, w := range wantOrder {
		if dp.Details[i].UUID != w {
			t.Errorf("detail[%d] = %s, want %s", i, dp.Details[i].UUID, w)
		}
	}
	if !dp.Details[0].Enabled {
		t.Error("details default enabled (no column at baseline)")
	}

	// Derived time condition.
	if len(cfg.TimeConds) != 1 {
		t.Fatalf("want 1 derived time condition, got %d", len(cfg.TimeConds))
	}
	tc := cfg.TimeConds[0]
	if tc.UUID != "dp1" || tc.Name != "Business Hours" {
		t.Errorf("time condition identity wrong: %+v", tc)
	}
	if tc.Preset != "business-hours" {
		t.Errorf("preset = %q, want business-hours", tc.Preset)
	}
	// True destination = first action that is not the preset set.
	if tc.TrueDestApp != "transfer" || tc.TrueDestData != "1000 XML default" {
		t.Errorf("true dest wrong: %+v", tc)
	}
	if tc.FalseDestApp != "transfer" || tc.FalseDestData != "1001 XML default" {
		t.Errorf("false (anti) dest wrong: %+v", tc)
	}
}

func TestBuildNoTimeFieldNoTimeCondition(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_dialplans": {
			{"dialplan_uuid": "dp1", "dialplan_name": "Plain", "dialplan_context": "default"},
		},
		"v_dialplan_details": {
			{"dialplan_detail_uuid": "dd1", "dialplan_uuid": "dp1", "dialplan_detail_group": "0",
				"dialplan_detail_order": "0", "dialplan_detail_tag": "condition",
				"dialplan_detail_type": "destination_number", "dialplan_detail_data": "^1000$"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.TimeConds) != 0 {
		t.Errorf("a dialplan with no datetime field should not derive a time condition: %+v", cfg.TimeConds)
	}
}

func TestBuildCallFlowStatus(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_call_flows": {
			{"call_flow_uuid": "cf1", "domain_uuid": "d1", "call_flow_name": "Main",
				"call_flow_extension": "7000", "call_flow_feature_code": "*7000",
				"call_flow_app": "transfer", "call_flow_data": "1000 XML default",
				"call_flow_alternate_app": "transfer", "call_flow_alternate_data": "1001 XML default",
				"call_flow_status": "false"},
			{"call_flow_uuid": "cf2", "domain_uuid": "d1", "call_flow_name": "Empty"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.CallFlows) != 2 {
		t.Fatalf("want 2 call flows, got %d", len(cfg.CallFlows))
	}
	cf1 := cfg.CallFlows[0]
	if cf1.Status != "false" || !cf1.Enabled {
		t.Errorf("call flow status/enabled wrong: %+v", cf1)
	}
	if cf1.FirstDestApp != "transfer" || cf1.AltDestData != "1001 XML default" {
		t.Errorf("call flow destinations wrong: %+v", cf1)
	}
	// Empty status defaults to "true" and always enabled.
	if cfg.CallFlows[1].Status != "true" || !cfg.CallFlows[1].Enabled {
		t.Errorf("empty-status call flow should default true/enabled: %+v", cfg.CallFlows[1])
	}
}

func TestBuildCallBlockTypeFromApp(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_call_block": {
			{"call_block_uuid": "cb1", "domain_uuid": "d1", "call_block_name": "Telemarketer",
				"call_block_number": "+15551234567", "call_block_app": "busy",
				"call_block_data": "", "call_block_enabled": "true"},
			{"call_block_uuid": "cb2", "domain_uuid": "d1", "call_block_name": "Hold",
				"call_block_app": "extension", "call_block_data": "1000",
				"call_block_direction": "outbound", "extension_uuid": "e1", "call_block_country_code": "1",
				"call_block_enabled": "true"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.CallBlocks) != 2 {
		t.Fatalf("want 2 call blocks, got %d", len(cfg.CallBlocks))
	}
	if cfg.CallBlocks[0].BlockType != "busy" || cfg.CallBlocks[0].Number != "+15551234567" {
		t.Errorf("busy block wrong: %+v", cfg.CallBlocks[0])
	}
	want := CallBlock{UUID: "cb2", DomainUUID: "d1", ExtensionUUID: "e1", Direction: "outbound",
		Name: "Hold", CountryCode: "1", BlockType: "extension", Action: "1000", Enabled: true}
	if cfg.CallBlocks[1] != want {
		t.Errorf("extension block wrong: %+v", cfg.CallBlocks[1])
	}
}

func TestBuildRingGroupOrdering(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_ring_groups": {
			{"ring_group_uuid": "rg1", "domain_uuid": "d1", "ring_group_name": "Sales",
				"ring_group_extension": "8000", "ring_group_strategy": "simultaneous",
				"ring_group_call_timeout": "30", "ring_group_call_forward_enabled": "true",
				"ring_group_follow_me_enabled": "true", "ring_group_enabled": "true",
				"ring_group_greeting": "sales.wav", "ring_group_exit_key": "0",
				"ring_group_missed_call_app": "email", "ring_group_missed_call_data": "x@example.com",
				"ring_group_call_screen_enabled": "true", "ring_group_wait_announcement": "wait.wav"},
		},
		"v_ring_group_destinations": {
			{"ring_group_destination_uuid": "rd3", "ring_group_uuid": "rg1",
				"destination_number": "1002", "destination_delay": "20"},
			{"ring_group_destination_uuid": "rd1", "ring_group_uuid": "rg1",
				"destination_number": "1000", "destination_delay": "0"},
			{"ring_group_destination_uuid": "rd2", "ring_group_uuid": "rg1",
				"destination_number": "1001", "destination_delay": "10"},
			{"ring_group_destination_uuid": "rd4", "ring_group_uuid": "rg1",
				"destination_number": "1003", "destination_delay": "0", "destination_enabled": "false"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.RingGroups) != 1 {
		t.Fatalf("want 1 ring group, got %d", len(cfg.RingGroups))
	}
	want := []string{"1000", "1001", "1002"}
	if rg := cfg.RingGroups[0]; !rg.FollowForwards || !rg.FollowFollowMe {
		t.Errorf("following of member settings lost: %+v", rg)
	}
	leftOut := []string{"exit key 0", "missed-call email", "call screening", "wait announcement"}
	if rg := cfg.RingGroups[0]; rg.Greeting != "sales.wav" || !slices.Equal(rg.NotCarriedOut, leftOut) {
		t.Errorf("greeting %q, not carried out %q", rg.Greeting, rg.NotCarriedOut)
	}
	got := cfg.RingGroups[0].Destinations
	if len(got) != 3 {
		t.Fatalf("want 3 destinations, got %d", len(got))
	}
	for i := range want {
		if got[i].Number != want[i] {
			t.Errorf("destinations[%d] = %s, want %s (delay order)", i, got[i].Number, want[i])
		}
	}
}

func TestBuildIVROptionOrdering(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_ivr_menus": {
			{"ivr_menu_uuid": "m1", "domain_uuid": "d1", "ivr_menu_name": "Main",
				"ivr_menu_extension": "7100", "ivr_menu_enabled": "true", "ivr_menu_pin_number": "4321",
				"ivr_menu_language": "fr", "ivr_menu_dialect": "fr", "ivr_menu_voice": "amelie"},
		},
		"v_ivr_menu_options": {
			{"ivr_menu_option_uuid": "o2", "ivr_menu_uuid": "m1", "ivr_menu_option_digits": "2",
				"ivr_menu_option_action": "menu-exec-app", "ivr_menu_option_param": "transfer 1001",
				"ivr_menu_option_order": "2"},
			{"ivr_menu_option_uuid": "o1", "ivr_menu_uuid": "m1", "ivr_menu_option_digits": "1",
				"ivr_menu_option_action": "menu-exec-app", "ivr_menu_option_param": "transfer 1000",
				"ivr_menu_option_order": "1", "ivr_menu_option_enabled": "true"},
			{"ivr_menu_option_uuid": "o3", "ivr_menu_uuid": "m1", "ivr_menu_option_digits": "3",
				"ivr_menu_option_action": "menu-exec-app", "ivr_menu_option_param": "transfer 1002",
				"ivr_menu_option_order": "3", "ivr_menu_option_enabled": "false"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.IVRMenus) != 1 {
		t.Fatalf("want 1 IVR menu, got %d", len(cfg.IVRMenus))
	}
	if cfg.IVRMenus[0].PIN != "4321" || cfg.IVRMenus[0].Language != "fr" || cfg.IVRMenus[0].Dialect != "fr" || cfg.IVRMenus[0].Voice != "amelie" {
		t.Errorf("IVR fields: %+v", cfg.IVRMenus[0])
	}
	opts := cfg.IVRMenus[0].Options
	if len(opts) != 2 || opts[0].Digits != "1" || opts[1].Digits != "2" {
		t.Errorf("IVR options not ordered by ivr_menu_option_order: %+v", opts)
	}
}

func TestBuildFollowMeOrderingAndLink(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000",
				"follow_me_uuid": "fm1"},
		},
		"v_follow_me": {
			{"follow_me_uuid": "fm1", "domain_uuid": "d1", "follow_me_enabled": "true"},
		},
		"v_follow_me_destinations": {
			{"follow_me_destination_uuid": "fd2", "follow_me_uuid": "fm1",
				"follow_me_destination": "+15559990001", "follow_me_delay": "10",
				"follow_me_timeout": "20", "follow_me_prompt": "true", "follow_me_order": "2"},
			{"follow_me_destination_uuid": "fd1", "follow_me_uuid": "fm1",
				"follow_me_destination": "1000", "follow_me_delay": "0",
				"follow_me_timeout": "20", "follow_me_order": "1"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.FollowMes) != 1 {
		t.Fatalf("want 1 follow-me, got %d", len(cfg.FollowMes))
	}
	fm := cfg.FollowMes[0]
	if fm.Extension != "1000" {
		t.Errorf("follow-me extension link wrong: %q (want 1000)", fm.Extension)
	}
	if !fm.Enabled {
		t.Error("follow_me_enabled=true should set Enabled")
	}
	if len(fm.Destinations) != 2 || fm.Destinations[0].DestNumber != "1000" {
		t.Errorf("follow-me destinations not ordered by follow_me_order: %+v", fm.Destinations)
	}
	if !fm.Destinations[1].Prompt {
		t.Error("second destination prompt=true should be set")
	}
}

func TestBuildConferencePrefersEnabledRoom(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_conference_centers": {
			{"conference_center_uuid": "cc1", "domain_uuid": "d1",
				"conference_center_name": "Main", "conference_center_extension": "9000",
				"conference_center_enabled": "true"},
		},
		"v_conference_rooms": {
			{"conference_room_uuid": "cr-disabled", "conference_center_uuid": "cc1",
				"profile": "disabled-profile", "enabled": "false"},
			{"conference_room_uuid": "cr1", "conference_center_uuid": "cc1",
				"profile": "default", "max_members": "50", "enabled": "true"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.Conferences) != 1 {
		t.Fatalf("want 1 conference, got %d", len(cfg.Conferences))
	}
	if cfg.Conferences[0].Profile != "default" {
		t.Errorf("conference should take the enabled room profile, got %q", cfg.Conferences[0].Profile)
	}
	if cfg.Conferences[0].MaxMembers != "50" {
		t.Errorf("max members wrong: %q", cfg.Conferences[0].MaxMembers)
	}
}

func TestBuildUnmappedTableRecorded(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains":        {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_some_new_thing": {{"id": "1"}, {"id": "2"}}, // not modeled, non-empty
		"v_empty_table":    {},                         // empty → not reported
	})
	cfg, _ := Build(sd)
	found := false
	for _, u := range cfg.Unmapped {
		if u.Table == "v_some_new_thing" {
			found = true
			if u.Reason == "" {
				t.Error("unmapped table should carry a reason")
			}
		}
		if u.Table == "v_empty_table" {
			t.Error("empty unmodeled table should not be reported")
		}
	}
	if !found {
		t.Errorf("non-empty unmodeled table not recorded in Unmapped: %+v", cfg.Unmapped)
	}
}

func TestBuildACLNodes(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_access_controls": {
			{"access_control_uuid": "acl1", "access_control_name": "domains",
				"access_control_default": "deny"},
		},
		// v_access_control_nodes has no order column (4.4.0-baseline schema):
		// nodes keep ingest order and render as "<type> <cidr>".
		"v_access_control_nodes": {
			{"access_control_node_uuid": "n1", "access_control_uuid": "acl1",
				"node_type": "cidr", "node_cidr": "192.168.0.0/16"},
			{"access_control_node_uuid": "n2", "access_control_uuid": "acl1",
				"node_type": "cidr", "node_cidr": "10.0.0.0/8"},
		},
	})
	cfg, _ := Build(sd)
	if len(cfg.ACLs) != 1 {
		t.Fatalf("want 1 ACL, got %d", len(cfg.ACLs))
	}
	acl := cfg.ACLs[0]
	if len(acl.Nodes) != 2 {
		t.Fatalf("want 2 nodes, got %d", len(acl.Nodes))
	}
	if acl.Nodes[0] != "cidr 192.168.0.0/16" || acl.Nodes[1] != "cidr 10.0.0.0/8" {
		t.Errorf("ACL nodes wrong: %+v", acl.Nodes)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000", "password": "pw"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ir.json")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Extensions) != 1 || got.Extensions[0].Extension != "1000" {
		t.Errorf("round-trip lost data: %+v", got.Extensions)
	}
	if got.Meta.FusionVersion != "5.0" || !got.Meta.BaselineOK {
		t.Errorf("round-trip lost meta: %+v", got.Meta)
	}
}

func TestBuildVoicemailDataCopy(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_voicemails": {{
			"voicemail_uuid": "v1", "domain_uuid": "d1", "voicemail_id": "1000",
			"voicemail_password": "1234", "greeting_id": "g1",
			"voicemail_mail_to":               "alice@example.com",
			"voicemail_transcription_enabled": "true",
			"voicemail_attach_file":           "true",
			"voicemail_alternate_greet_id":    "g2",
			"voicemail_local_after_forward":   "false", "voicemail_recording_instructions": "false", "alternate_voicemail_enabled": "true", "alternate_voicemail_destination": "*991001",
			"voicemail_tutorial": "true",
		}},
		"v_voicemail_messages": {{
			"voicemail_message_uuid": "m1", "voicemail_uuid": "v1",
			"created_epoch": "1700000000", "caller_id_number": "+12165550101",
			"message_status": "saved", "message_base64": "media/v_voicemail_messages/ab.wav",
			"message_transcription": "hi this is a test",
		}},
		"v_voicemail_greetings": {{
			"voicemail_greeting_uuid": "vg1", "voicemail_id": "1000", "greeting_id": "1", "domain_uuid": "d1", "greeting_name": "default",
			"greeting_filename": "greeting.wav", "greeting_base64": "media/v_voicemail_greetings/cd.wav",
		}},
		"v_voicemail_options": {{
			"voicemail_uuid": "v1", "voicemail_option_digits": "0",
			"voicemail_option_action": "menu", "voicemail_option_param": "main",
		}},
		"v_voicemail_destinations": {{
			"voicemail_uuid": "v1", "voicemail_uuid_copy": "v2",
		}},
	})
	cfg, _ := Build(sd)
	if len(cfg.Voicemails) != 1 {
		t.Fatalf("voicemails = %d", len(cfg.Voicemails))
	}
	v := cfg.Voicemails[0]
	if v.Extension != "1000" || v.MailTo != "alice@example.com" || !v.Transcription || v.AttachFile != "true" || !v.Tutorial {
		t.Errorf("mailbox = %+v", v)
	}
	if v.GreetingID != "g1" || v.AltGreetingID != "g2" {
		t.Errorf("greetings = %+v", v)
	}
	if len(v.Messages) != 1 {
		t.Fatalf("messages = %+v", v.Messages)
	}
	m := v.Messages[0]
	if m.CallerNumber != "+12165550101" || m.Status != "saved" || m.MediaFile != "media/v_voicemail_messages/ab.wav" || m.Transcription != "hi this is a test" {
		t.Errorf("message = %+v", m)
	}
	if len(v.Options) != 1 || v.Options[0].Digits != "0" || v.Options[0].Action != "menu" {
		t.Errorf("options = %+v", v.Options)
	}
	if len(v.Copies) != 1 || v.Copies[0] != "v2" {
		t.Errorf("copies = %+v", v.Copies)
	}
	if g := cfg.VoicemailGreetings; len(g) == 1 && (g[0].UUID != "vg1" || g[0].GreetingID != "1" || g[0].Mailbox != "1000") {
		t.Errorf("greeting = %+v", g[0])
	}
	if !v.DropAfterForward || !v.SkipInstructions || v.SkipOptions || v.AlternateDestination != "*991001" {
		t.Errorf("recording settings = %+v", v)
	}
	if len(cfg.VoicemailGreetings) != 1 || cfg.VoicemailGreetings[0].MediaFile != "media/v_voicemail_greetings/cd.wav" {
		t.Errorf("greetings = %+v", cfg.VoicemailGreetings)
	}
}

// TestBuildBooleanSpellings: FusionPBX master declares flag columns boolean,
// so a data-only pg_dump carries t/f (no column types to convert from) and
// SQLite carries 0/1 — flag() must treat them as the true/false spellings
// they are (task #51).
func TestBuildBooleanSpellings(t *testing.T) {
	sd := snapshot(t, "5.3", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000", "enabled": "t"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001", "enabled": "1"},
			{"extension_uuid": "e3", "domain_uuid": "d1", "extension": "1002", "enabled": "true"},
			{"extension_uuid": "e4", "domain_uuid": "d1", "extension": "1003", "enabled": "f"},
			{"extension_uuid": "e5", "domain_uuid": "d1", "extension": "1004", "enabled": "0"},
			{"extension_uuid": "e6", "domain_uuid": "d1", "extension": "1005", "enabled": "false"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	got := map[string]bool{}
	for _, x := range cfg.Extensions {
		got[x.Extension] = x.Enabled
	}
	for _, ext := range []string{"1000", "1001", "1002"} {
		if !got[ext] {
			t.Errorf("extension %s with truthy spelling should be enabled", ext)
		}
	}
	for _, ext := range []string{"1003", "1004", "1005"} {
		if got[ext] {
			t.Errorf("extension %s with falsy spelling should be disabled", ext)
		}
	}
}

// Version 4.4 has neither moderator_endconf nor the announce_* columns.
func TestBuildConferenceRoomSettings(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_conference_centers": {{"conference_center_uuid": "c1", "domain_uuid": "d1", "conference_center_extension": "3000"}},
		"v_conference_rooms": {
			{"conference_room_uuid": "old", "conference_center_uuid": "c1", "record": "true", "sounds": "false", "announce": "true"},
			{"conference_room_uuid": "new", "conference_center_uuid": "c1", "record": "true", "sounds": "", "announce": "true",
				"announce_name": "false", "announce_recording": "false", "moderator_endconf": "true"},
			{"conference_room_uuid": "sounds", "conference_center_uuid": "c1", "record": "true", "sounds": "true",
				"announce_name": "true", "announce_recording": "true", "moderator_endconf": "false"},
		},
	})
	cfg, _ := Build(sd)
	want := []ConferenceRoom{
		{UUID: "old", Record: true, Announce: true, AnnounceRecording: true, Enabled: true},
		{UUID: "new", Record: true, ModeratorEnds: true, Silent: true, Enabled: true},
		{UUID: "sounds", Record: true, Announce: true, AnnounceRecording: true, Enabled: true},
	}
	if len(cfg.Conferences) != 1 || !slices.Equal(cfg.Conferences[0].Rooms, want) {
		t.Errorf("rooms:\n got %+v\nwant %+v", cfg.Conferences, want)
	}
}

// The calls of a conference run from its dialplan; the row only feeds the editor.
func TestConferencesAreNotUnmapped(t *testing.T) {
	cfg, _ := Build(snapshot(t, "5.0", map[string][]map[string]string{
		"v_conferences":         {{"conference_uuid": "c1", "domain_uuid": "d1", "conference_name": "all hands"}},
		"v_conference_profiles": {{"conference_profile_uuid": "p1", "profile_name": "default"}},
	}))
	if len(cfg.Unmapped) != 1 || cfg.Unmapped[0].Table != "v_conference_profiles" {
		t.Errorf("unmapped: %+v", cfg.Unmapped)
	}
}

func TestBuildPhrases(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_phrases": {
			{"phrase_uuid": "p1", "domain_uuid": "d1", "phrase_name": "Welcome", "phrase_enabled": "true"},
			{"phrase_uuid": "p2", "domain_uuid": "d1", "phrase_name": "Off", "phrase_enabled": "false"},
		},
		"v_phrase_details": {
			{"phrase_uuid": "p1", "phrase_detail_function": "execute", "phrase_detail_data": "sleep(1000)", "phrase_detail_order": "10"},
			{"phrase_uuid": "p1", "phrase_detail_function": "play-file", "phrase_detail_data": "a.wav", "phrase_detail_order": "9"},
		},
	})
	cfg, _ := Build(sd)
	want := []PhraseAction{{"play-file", "a.wav"}, {"execute", "sleep(1000)"}}
	if len(cfg.Phrases) != 1 || cfg.Phrases[0].Name != "Welcome" || !slices.Equal(cfg.Phrases[0].Actions, want) {
		t.Errorf("phrases = %+v", cfg.Phrases)
	}
}

func TestBuildQueueWaits(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_call_center_queues": {
			{"call_center_queue_uuid": "q1", "domain_uuid": "d1", "queue_name": "a", "queue_max_wait_time": "600",
				"queue_max_wait_time_with_no_agent": "90", "queue_max_wait_time_with_no_agent_time_reached": "30"},
			{"call_center_queue_uuid": "q2", "domain_uuid": "d1", "queue_name": "b"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Queues) != 2 {
		t.Fatalf("queues: %+v", cfg.Queues)
	}
	if q := cfg.Queues[0]; q.MaxWaitSec != "600" || q.NoAgentWaitSec != "90" || q.NoAgentGraceSec != "30" {
		t.Errorf("limits: %+v", q)
	}
	// Without a value mod_callcenter has no such limit.
	if q := cfg.Queues[1]; q.MaxWaitSec != "" || q.NoAgentWaitSec != "0" || q.NoAgentGraceSec != "" {
		t.Errorf("no limits: %+v", q)
	}
}

func TestBuildWarnsOfDroppedRouting(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "own", "domain_uuid": "d1", "extension": "1000", "dial_string": "{sip_auth_password=hunter2}sofia/gateway/g/100"},
			{"extension_uuid": "busy", "domain_uuid": "d1", "extension": "1001", "dial_string": "error/user_busy"},
			{"extension_uuid": "dnd", "domain_uuid": "d1", "extension": "1002", "dial_string": "error/user_busy", "do_not_disturb": "true"},
			{"extension_uuid": "off", "domain_uuid": "d1", "extension": "1003", "dial_string": "loopback/1", "enabled": "false"},
			{"extension_uuid": "plain", "domain_uuid": "d1", "extension": "1004"},
		},
		"v_dialplans": {
			{"dialplan_uuid": "host", "domain_uuid": "d1", "dialplan_name": "night", "hostname": "pbx2"},
			{"dialplan_uuid": "hostoff", "domain_uuid": "d1", "dialplan_name": "old", "hostname": "pbx2", "dialplan_enabled": "false"},
			{"dialplan_uuid": "all", "domain_uuid": "d1", "dialplan_name": "day"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, w := range cfg.Warnings {
		got[w.ObjectID] = w.Detail
	}
	if len(got) != 3 || !strings.Contains(got["own"], "extension 1000 ") || got["busy"] == "" || !strings.Contains(got["host"], `"night" ran on the server "pbx2" only`) {
		t.Errorf("warnings: %v", got)
	}
	if strings.Contains(got["own"], "hunter2") {
		t.Errorf("the dial string is repeated: %s", got["own"])
	}
}

func TestBuildWarnsOfChangedDomainDialString(t *testing.T) {
	setting := func(kind, domain, value string, more ...string) map[string]string {
		row := map[string]string{"domain_uuid": domain, kind + "_setting_category": "domain", kind + "_setting_subcategory": "dial_string",
			kind + "_setting_name": "text", kind + "_setting_value": value, kind + "_setting_enabled": "true"}
		for i := 0; i < len(more); i += 2 {
			row[kind+more[i]] = more[i+1]
		}
		return row
	}
	const own = "{sip_auth_password=hunter2}sofia/gateway/g/100"
	old := strings.Replace(shippedDialString, "*", `\*`, 1)
	for _, tc := range []struct {
		name           string
		global, domain map[string]string
		want           string // uuids of the domains named
	}{
		{name: "no setting"},
		{name: "shipped", global: setting("default", "", shippedDialString)},
		{name: "shipped in 2017", global: setting("default", "", old)},
		{name: "off", global: setting("default", "", own, "_setting_enabled", "false")},
		{name: "global", global: setting("default", "", own), want: "d1 d2"},
		{name: "one domain", global: setting("default", "", shippedDialString), domain: setting("domain", "d2", own), want: "d2"},
		{name: "one domain has the shipped one", global: setting("default", "", own), domain: setting("domain", "d1", shippedDialString), want: "d2"},
	} {
		tables := map[string][]map[string]string{"v_domains": {
			{"domain_uuid": "d1", "domain_name": "a.example.com"},
			{"domain_uuid": "d2", "domain_name": "b.example.com"},
		}}
		if tc.global != nil {
			tables["v_default_settings"] = []map[string]string{tc.global}
		}
		if tc.domain != nil {
			tables["v_domain_settings"] = []map[string]string{tc.domain}
		}
		cfg, err := Build(snapshot(t, "5.0", tables))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, w := range cfg.Warnings {
			got = append(got, w.ObjectID)
			if strings.Contains(w.Detail, "hunter2") {
				t.Errorf("%s: the dial string is repeated", tc.name)
			}
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: warnings %+v, want %q", tc.name, cfg.Warnings, tc.want)
		}
		// The IR of one customer does not name the domains of others.
		one, err := SelectDomains(cfg, []string{"a.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range one.Warnings {
			if strings.Contains(w.Detail, "b.example.com") {
				t.Errorf("%s: --domain a.example.com keeps %+v", tc.name, w)
			}
		}
	}
}

func TestBuildVariables(t *testing.T) {
	v := func(name, value string, more ...string) map[string]string {
		row := map[string]string{"var_uuid": name, "var_name": name, "var_value": value, "var_category": "Defaults", "var_command": "set", "var_enabled": "true"}
		for i := 0; i < len(more); i += 2 {
			row[more[i]] = more[i+1]
		}
		return row
	}
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_vars": {
			v("later", "2", "var_order", "20"), v("later", "1", "var_order", "3"),
			v("areacode", "802", "var_command", ""), v("off", "x", "var_enabled", "false"),
			v("areacode", "999", "var_hostname", "pbx2"), v("site", "north", "var_hostname", "pbx2"),
			v("phone", "x", "var_category", "Provision"), v("ip", "curl x", "var_command", "exec-set"),
			v("default_password", "hunter2"),
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	// Global areacode row and host areacode row share category/order, so stable
	// emission keeps global first and host ("999") last: the later set wins.
	want := map[string]string{"later": "2", "areacode": "999", "site": "north", "default_password": "hunter2"}
	if !maps.Equal(cfg.Variables, want) {
		t.Errorf("variables = %v, want %v", cfg.Variables, want)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0].Detail, `"ip"`) || strings.Contains(cfg.Warnings[0].Detail, "curl") {
		t.Errorf("warnings: %+v", cfg.Warnings)
	}
	if len(cfg.Unmapped) != 0 {
		t.Errorf("unmapped: %+v", cfg.Unmapped)
	}
	out := StripSecrets(cfg)
	if _, kept := out.Variables["default_password"]; kept || len(out.Variables) != 3 || len(cfg.Variables) != 4 || !HasSecrets(cfg) || HasSecrets(out) {
		t.Errorf("stripped: %v", out.Variables)
	}
}

func TestBuildVariablesHostPrecedence(t *testing.T) {
	row := func(name, value, order, host string) map[string]string {
		return map[string]string{
			"var_uuid": name + "/" + host + "/" + order, "var_name": name, "var_value": value,
			"var_category": "Defaults", "var_order": order, "var_hostname": host, "var_command": "set", "var_enabled": "true",
		}
	}
	buildWith := func(rows []map[string]string) *Config {
		cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
			"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
			"v_vars":    rows,
		}))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	// (a) Host row sorted after global row -> host value wins.
	if got := buildWith([]map[string]string{
		row("areacode", "802", "1", ""), row("areacode", "999", "2", "pbx-a"),
	}).Variables; got["areacode"] != "999" {
		t.Errorf("(a) host after global: variables = %v, want areacode 999", got)
	}

	// (b) Global row sorted after host row -> global value wins.
	if got := buildWith([]map[string]string{
		row("areacode", "999", "1", "pbx-a"), row("areacode", "802", "2", ""),
	}).Variables; got["areacode"] != "802" {
		t.Errorf("(b) global after host: variables = %v, want areacode 802", got)
	}

	// Category also orders emission (category comes before var_order).
	if got := buildWith([]map[string]string{
		row("areacode", "802", "99", ""), // category Defaults (D) sorts before ZHost (Z)
		{"var_uuid": "h1", "var_name": "areacode", "var_value": "999", "var_category": "ZHost", "var_order": "1", "var_hostname": "pbx-a", "var_command": "set", "var_enabled": "true"},
	}).Variables; got["areacode"] != "999" {
		t.Errorf("category order: variables = %v, want later-category host row 999", got)
	}

	// (c) Several hostnames in one snapshot: deterministic lexicographically
	// smallest host chosen, other hosts' exclusive rows excluded, warning
	// names chosen and omitted hosts, independent of input row order.
	multi := []map[string]string{
		row("areacode", "802", "1", ""), row("areacode", "999", "2", "pbx-b"),
		row("areacode", "555", "2", "pbx-a"), row("only-b", "b-only", "3", "pbx-b"),
	}
	cfg1 := buildWith(multi)
	if cfg1.Variables["areacode"] != "555" {
		t.Errorf("(c) expected chosen host pbx-a value 555, got %v", cfg1.Variables)
	}
	if _, leaked := cfg1.Variables["only-b"]; leaked {
		t.Errorf("(c) other host's exclusive variable leaked: %v", cfg1.Variables)
	}
	foundHostWarning := false
	for _, w := range cfg1.Warnings {
		if w.Feature == "variables" && strings.Contains(w.Detail, "pbx-a") && strings.Contains(w.Detail, "pbx-b") {
			foundHostWarning = true
		}
	}
	if !foundHostWarning {
		t.Errorf("(c) expected multi-host selection warning, got %+v", cfg1.Warnings)
	}
	reversed := slices.Clone(multi)
	slices.Reverse(reversed)
	if cfg2 := buildWith(reversed); !maps.Equal(cfg1.Variables, cfg2.Variables) {
		t.Errorf("(c) variables depend on row order: %v vs %v", cfg1.Variables, cfg2.Variables)
	}
}

func TestDestinationAreaCodeAndE164(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_destinations": {
			{"destination_uuid": "dst-1", "domain_uuid": "d1", "destination_prefix": "1", "destination_area_code": "216",
				"destination_number": "5550101", "destination_type": "inbound", "destination_enabled": "true"},
			{"destination_uuid": "dst-2", "domain_uuid": "d1", "destination_area_code": "216",
				"destination_number": "5550101", "destination_type": "inbound", "destination_enabled": "true"},
			{"destination_uuid": "dst-3", "domain_uuid": "d1", "destination_prefix": "1", "destination_area_code": "",
				"destination_number": "2165550101", "destination_type": "inbound", "destination_enabled": "true"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Destinations) != 3 || cfg.Destinations[0].AreaCode != "216" || cfg.Destinations[2].AreaCode != "" {
		t.Fatalf("AreaCode not read into IR: %+v", cfg.Destinations)
	}
	if got := cfg.Destinations[0].E164(); got != "+12165550101" {
		t.Errorf("prefix + area + number E164 = %q, want +12165550101", got)
	}
	if got := cfg.Destinations[1].E164(); got != "+12165550101" {
		t.Errorf("area without prefix (NANP) E164 = %q, want +12165550101", got)
	}
	if got := cfg.Destinations[2].E164(); got != "+12165550101" {
		t.Errorf("empty area E164 = %q, want +12165550101", got)
	}

	for _, tc := range []struct {
		name string
		d    Destination
		want string
	}{
		{"number already starts with area and prefix", Destination{Prefix: "1", AreaCode: "216", Number: "+12165550101"}, "+12165550101"},
		{"number already starts with area", Destination{AreaCode: "216", Number: "2165550101"}, "+12165550101"},
		{"exchange like the area code", Destination{Prefix: "1", AreaCode: "216", Number: "2165550"}, "+12162165550"},
		{"exchange like the area code, no prefix", Destination{AreaCode: "216", Number: "2165550"}, "+12162165550"},
		{"area code beginning like the prefix", Destination{Prefix: "7", AreaCode: "72", Number: "12345"}, "+77212345"},
		{"national number beginning like the prefix", Destination{Prefix: "7", Number: "7212345678"}, "+77212345678"},
		{"whole number with the prefix", Destination{Prefix: "7", Number: "77212345678"}, "+77212345678"},
		{"international number in full", Destination{Prefix: "49", AreaCode: "30", Number: "4930123456"}, "+4930123456"},
		{"another country's number in full", Destination{Prefix: "1", Number: "+442079460000"}, "+442079460000"},
		{"plus prefix", Destination{Prefix: "+1", AreaCode: "216", Number: "5550101"}, "+12165550101"},
		{"international prefix and area", Destination{Prefix: "49", AreaCode: "30", Number: "123456"}, "+4930123456"},
		{"non-numeric area code refused", Destination{Prefix: "1", AreaCode: "NPA", Number: "5550101"}, ""},
		{"regex number refused with area", Destination{Prefix: "1", AreaCode: "216", Number: "NXX5550101"}, ""},
	} {
		if got := tc.d.E164(); got != tc.want {
			t.Errorf("%s: E164(%+v) = %q, want %q", tc.name, tc.d, got, tc.want)
		}
	}
}

func TestBuildWarnsOfUnmodeledGatewayFields(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_gateways": {
			// As FusionPBX's form saves a gateway with nothing special.
			{"gateway_uuid": "g1", "domain_uuid": "d1", "gateway": "clean", "proxy": "carrier.example", "enabled": "true",
				"expire_seconds": "800", "retry_seconds": "30", "channels": "0", "distinct_to": "false",
				"caller_id_in_from": "false", "supress_cng": "f", "contact_in_ping": "false"},
			{"gateway_uuid": "g3", "domain_uuid": "d1", "gateway": "off", "proxy": "carrier.example", "enabled": "false", "from_user": "user1"},
			{"gateway_uuid": "g2", "domain_uuid": "d1", "gateway": "carrier", "proxy": "carrier.example", "enabled": "true",
				"auth_username": "user2", "from_user": "user1", "from_domain": "carrier.example", "codec_prefs": "PCMU,PCMA",
				"caller_id_in_from": "true", "channels": "0"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	var warnings []Warning
	for _, w := range cfg.Warnings {
		if w.Feature == "gateways" {
			warnings = append(warnings, w)
		}
	}
	if len(warnings) != 1 || warnings[0].ObjectID != "g2" || !strings.Contains(warnings[0].Detail, `"carrier"`) {
		t.Fatalf("warnings = %+v", warnings)
	}
	if strings.Contains(warnings[0].Detail, "channels") {
		t.Errorf("warning names a default: %q", warnings[0].Detail)
	}
	for _, field := range []string{"auth_username", "from_user", "from_domain", "codec_prefs", "caller_id_in_from"} {
		if !strings.Contains(warnings[0].Detail, field) {
			t.Errorf("warning lacks %s: %q", field, warnings[0].Detail)
		}
	}
}

func TestRegexWarningsSkipDisabledDialplansAndRows(t *testing.T) {
	invalid := `<extension name="x"><condition field="destination_number" expression="(?!x)("><action application="playback" data="a.wav"/></condition></extension>`
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_dialplans": {
			{"dialplan_uuid": "dp-off", "domain_uuid": "d1", "dialplan_name": "off", "dialplan_context": "public", "dialplan_enabled": "false", "dialplan_xml": invalid},
			{"dialplan_uuid": "dp-detail", "domain_uuid": "d1", "dialplan_name": "detail", "dialplan_context": "public"},
			{"dialplan_uuid": "dp-on", "domain_uuid": "d1", "dialplan_name": "on", "dialplan_context": "public", "dialplan_xml": invalid},
		},
		"v_dialplan_details": {
			{"dialplan_detail_uuid": "d1", "dialplan_uuid": "dp-detail", "dialplan_detail_group": "0", "dialplan_detail_order": "1",
				"dialplan_detail_tag": "condition", "dialplan_detail_type": "destination_number", "dialplan_detail_data": "(?!y)(", "dialplan_detail_enabled": "false"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	var warnings []Warning
	for _, w := range cfg.Warnings {
		if w.Feature == "dialplans" {
			warnings = append(warnings, w)
		}
	}
	if len(warnings) != 1 || warnings[0].ObjectID != "dp-on" || !strings.Contains(warnings[0].Detail, "(?!x)(") {
		t.Errorf("warnings = %+v", warnings)
	}
}

func TestBuildWarnsOfUnmodeledExtensionSettings(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000",
				"max_registrations": "1", "sip_force_contact": "contact", "force_ping": "true",
				"sip_bypass_media": "bypass-media", "absolute_codec_string": "PCMU"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001",
				"force_ping": "false", "max_registrations": "0", "sip_bypass_media": "none"},
			{"extension_uuid": "e3", "domain_uuid": "d1", "extension": "1002", "enabled": "false",
				"max_registrations": "1", "sip_force_contact": "contact"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	var warnings []Warning
	for _, w := range cfg.Warnings {
		if w.Feature == "extensions" {
			warnings = append(warnings, w)
		}
	}
	if len(warnings) != 1 || warnings[0].ObjectID != "e1" || !strings.Contains(warnings[0].Detail, "extension 1000") {
		t.Fatalf("warnings = %+v", warnings)
	}
	for _, field := range []string{"max_registrations", "sip_force_contact", "force_ping", "sip_bypass_media", "absolute_codec_string"} {
		if !strings.Contains(warnings[0].Detail, field) {
			t.Errorf("warning lacks %s: %q", field, warnings[0].Detail)
		}
	}
}

func TestBuildWarnsOfNibbleAccount(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000", "nibble_account": "42"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001", "nibble_account": ""},
			{"extension_uuid": "e3", "domain_uuid": "d1", "extension": "1002", "nibble_account": "43", "enabled": "false"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	var details []string
	for _, w := range cfg.Warnings {
		if w.Feature == "extensions" {
			details = append(details, w.Detail)
		}
	}
	if len(details) != 1 || !strings.Contains(details[0], "extension 1000 has a nibble_account") ||
		strings.Contains(details[0], "registration") {
		t.Fatalf("warnings = %q", details)
	}
}

func TestExtensionDirectoryVariables(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000", "number_alias": "5000",
				"call_group": "sales,support", "extension_language": "fr", "extension_dialect": "fr", "extension_voice": "amelie"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001"},
		},
		"v_extension_settings": {
			{"extension_setting_uuid": "s1", "extension_uuid": "e1", "extension_setting_name": "caller_id_name",
				"extension_setting_value": "Desk", "extension_setting_type": "variable", "extension_setting_enabled": "true"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		uuid, name, number, cidName string
	}{
		{"e1", "1000", "5000", "Desk"},
		{"e2", "1001", "1001", "1001"},
	} {
		var e *Extension
		for i := range cfg.Extensions {
			if cfg.Extensions[i].UUID == tc.uuid {
				e = &cfg.Extensions[i]
			}
		}
		if e == nil {
			t.Fatalf("%s missing", tc.uuid)
		}
		want := map[string]string{
			"domain_uuid": "d1", "domain_name": "example.com", "extension_uuid": tc.uuid,
			"caller_id_name": tc.cidName, "caller_id_number": tc.number,
		}
		if tc.uuid == "e1" {
			want["call_group"], want["default_language"], want["default_dialect"], want["default_voice"] = "sales,support", "fr", "fr", "amelie"
		}
		for k, v := range want {
			if got := e.Vars[k]; got != v {
				t.Errorf("%s Vars[%s] = %q, want %q", tc.uuid, k, got, v)
			}
		}
		if tc.uuid == "e2" {
			for _, k := range []string{"call_group", "default_language", "default_dialect", "default_voice"} {
				if _, ok := e.Vars[k]; ok {
					t.Errorf("e2 unexpected %s in Vars", k)
				}
			}
		}
	}
}

func TestExtensionDirectoryNameAndVisibilityVariables(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000",
				"directory_first_name": "Alice", "directory_last_name": "Smith",
				"directory_visible": "true", "directory_exten_visible": "true"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001",
				"directory_first_name": "Bob", "directory_visible": "false"},
			{"extension_uuid": "e3", "domain_uuid": "d1", "extension": "1002",
				"directory_last_name": "Doe", "effective_caller_id_name": "  Carol  Jones  ",
				"directory_exten_visible": "true"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range cfg.Extensions {
		switch x.Extension {
		case "1000":
			if x.Vars["directory_full_name"] != "Alice Smith" || x.DirectoryName != "Alice Smith" || x.Vars["directory-visible"] != "true" || x.Vars["directory-exten-visible"] != "true" {
				t.Errorf("1000 vars = %v name = %q", x.Vars, x.DirectoryName)
			}
		case "1001":
			if x.Vars["directory_full_name"] != "Bob" || x.DirectoryName != "Bob" {
				t.Errorf("1001 directory_full_name = %q name = %q", x.Vars["directory_full_name"], x.DirectoryName)
			}
			for _, k := range []string{"directory-visible", "directory-exten-visible"} {
				if _, ok := x.Vars[k]; ok {
					t.Errorf("1001 unexpected %s in Vars", k)
				}
			}
		case "1002":
			if _, ok := x.Vars["directory_full_name"]; ok {
				t.Errorf("1002 directory_full_name should be absent: %v", x.Vars)
			}
			if x.DirectoryName != "Carol Jones" {
				t.Errorf("1002 directory name = %q, want effective_caller_id_name fallback", x.DirectoryName)
			}
			if x.Vars["directory-exten-visible"] != "true" {
				t.Errorf("1002 directory-exten-visible = %q", x.Vars["directory-exten-visible"])
			}
			if _, ok := x.Vars["directory-visible"]; ok {
				t.Errorf("1002 unexpected directory-visible")
			}
		}
	}
}

func TestExtensionDirectoryFixedVariables(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1001", "limit_max": "9"},
		},
		"v_extension_settings": {
			{"extension_setting_uuid": "s1", "extension_uuid": "e1", "extension_setting_name": "record_stereo",
				"extension_setting_value": "false", "extension_setting_type": "variable", "extension_setting_enabled": "true"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range cfg.Extensions {
		for _, tc := range []struct{ name, want string }{
			{"transfer_fallback_extension", "operator"},
			{"export_vars", "domain_name,domain_uuid"},
		} {
			if got := x.Vars[tc.name]; got != tc.want {
				t.Errorf("%s Vars[%s] = %q, want %q", x.Extension, tc.name, got, tc.want)
			}
		}
		switch x.Extension {
		case "1000":
			if x.Vars["record_stereo"] != "false" {
				t.Errorf("extension setting did not override record_stereo: %q", x.Vars["record_stereo"])
			}
			if x.Vars["limit_max"] != "5" {
				t.Errorf("default limit_max = %q, want 5", x.Vars["limit_max"])
			}
		case "1001":
			if x.Vars["record_stereo"] != "true" {
				t.Errorf("record_stereo = %q, want true", x.Vars["record_stereo"])
			}
			if x.Vars["limit_max"] != "9" {
				t.Errorf("limit_max = %q, want 9", x.Vars["limit_max"])
			}
		}
	}
}

func TestExtensionType(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "a", "domain_uuid": "d1", "extension": "700", "extension_type": "virtual"},
			{"extension_uuid": "b", "domain_uuid": "d1", "extension": "701", "extension_type": "default"},
			{"extension_uuid": "c", "domain_uuid": "d1", "extension": "702"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range cfg.Extensions {
		if x.Virtual != (x.Extension == "700") {
			t.Errorf("extension %s: Virtual = %v", x.Extension, x.Virtual)
		}
	}
}

// Switches that the IR keeps as text are compared with "true" by dialplans and
// by the runtime, so every spelling of a source has to become that.
func TestBuildTextSwitchSpellings(t *testing.T) {
	for in, want := range map[string]string{"t": "true", "1": "true", "true": "true", "f": "false", "0": "false", "": ""} {
		sd := snapshot(t, "5.3", map[string][]map[string]string{
			"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
			"v_extensions": {{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000",
				"do_not_disturb": in, "forward_busy_enabled": in, "forward_busy_destination": "1001", "user_record": "all"}},
			"v_ivr_menus": {{"ivr_menu_uuid": "m1", "domain_uuid": "d1", "ivr_menu_direct_dial": in}},
			"v_gateways":  {{"gateway_uuid": "g1", "gateway": "carrier", "register": in}},
		})
		cfg, err := Build(sd)
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		vars := cfg.Extensions[0].Vars
		if vars["user_record"] != "all" || vars["forward_busy_destination"] != "1001" {
			t.Errorf("%q: other variables changed: %v", in, vars)
		}
		for name, got := range map[string]string{
			"do_not_disturb": vars["do_not_disturb"], "forward_busy_enabled": vars["forward_busy_enabled"],
			"ivr_menu_direct_dial": cfg.IVRMenus[0].DirectDial, "register": cfg.Gateways[0].Register,
		} {
			if got != want {
				t.Errorf("%s = %q in the source, %q in the IR, want %q", name, in, got, want)
			}
		}
	}
}

// FusionPBX loads a gateway with a hostname on that server only.
func TestBuildWarnsOfGatewayOfOneServer(t *testing.T) {
	sd := snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "a"}},
		"v_gateways": {
			{"gateway_uuid": "g1", "domain_uuid": "d1", "gateway": "one", "hostname": "pbx2", "enabled": "true"},
			{"gateway_uuid": "g2", "domain_uuid": "d1", "gateway": "off", "hostname": "pbx2", "enabled": "false"},
			{"gateway_uuid": "g3", "domain_uuid": "d1", "gateway": "all", "hostname": "", "enabled": "true"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	var got []Warning
	for _, w := range cfg.Warnings {
		if w.Feature == "gateways" {
			got = append(got, w)
		}
	}
	if len(got) != 1 || got[0].ObjectID != "g1" || !strings.Contains(got[0].Detail, `"pbx2"`) {
		t.Errorf("warnings = %+v, want one for g1", got)
	}
}

func TestBuildWarnsOfAudioIngestDoesNotKnow(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}}})
	sd.Meta.DroppedMedia = []string{"v_voicemail_messages.message_data_base64"}
	sd.Meta.MissingMedia = []string{"v_voicemail_messages.message_base64"}
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) != 2 || !strings.Contains(cfg.Warnings[0].Detail, "message_data_base64") || !strings.Contains(cfg.Warnings[1].Detail, "has no v_voicemail_messages.message_base64") {
		t.Errorf("warnings: %+v", cfg.Warnings)
	}
}
