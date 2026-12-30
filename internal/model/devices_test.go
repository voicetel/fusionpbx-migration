package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildDevicesProfilesAndLineResolution(t *testing.T) {
	sd := snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "one.example"},
			{"domain_uuid": "d2", "domain_name": "two.example"},
		},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000"},
			{"extension_uuid": "e2", "domain_uuid": "d2", "extension": "2000"},
		},
		"v_device_profiles": {
			{"device_profile_uuid": "p1", "domain_uuid": "d1", "device_profile_name": "Sales", "device_profile_enabled": "true"},
		},
		"v_device_profile_keys": {
			{"device_profile_key_uuid": "pk1", "device_profile_uuid": "p1", "profile_key_id": "3",
				"profile_key_category": "speed_dial", "profile_key_vendor": "yealink", "profile_key_type": "speed_dial",
				"profile_key_value": "1001", "profile_key_protected": "true", "profile_key_label": "Sales"},
		},
		"v_device_profile_settings": {
			{"device_profile_setting_uuid": "ps1", "device_profile_uuid": "p1", "profile_setting_name": "line1_display_name",
				"profile_setting_value": "Sales", "profile_setting_enabled": "true"},
		},
		"v_devices": {
			{"device_uuid": "d-yealink", "domain_uuid": "d1", "device_profile_uuid": "p1",
				"device_address": "AA:BB:CC:00:00:01", "device_template": "yealink/t54w", "device_vendor": "yealink",
				"device_label": "Yealink", "device_description": "Desk phone", "device_enabled": "true",
				"device_user_uuid": "u1", "device_username": "device-user", "device_password": "device-secret"},
			// Deprecated column names from the older schema must still build.
			{"hardware_device_uuid": "d-poly", "domain_uuid": "d1", "device_mac_address": "AA:BB:CC:00:00:02",
				"phone_template": "polycom/vvx450", "phone_vendor": "polycom", "phone_label": "Polycom",
				"phone_description": "Legacy phone", "device_provision_enable": "false"},
			{"device_uuid": "d-grand", "domain_uuid": "d2", "device_address": "AA:BB:CC:00:00:03",
				"device_template": "grandstream/gxp1620", "device_vendor": "grandstream", "device_label": "Grandstream"},
		},
		"v_device_lines": {
			{"device_line_uuid": "l1", "device_uuid": "d-yealink", "line_number": "1", "server_address": "old.example",
				"outbound_proxy": "proxy.example", "display_name": "Alice", "user_id": "1000", "auth_id": "1000",
				"password": "line-secret", "sip_port": "5060", "sip_transport": "tcp", "register_expires": "120",
				"shared_line": "shared", "enabled": "true"},
			{"device_line_uuid": "l2", "device_uuid": "d-yealink", "line_number": "2", "user_id": "e1", "password": "second-secret"},
			{"device_line_uuid": "l3", "device_uuid": "d-yealink", "line_number": "3", "user_id": "9999"},
			{"device_line_uuid": "l4", "device_uuid": "d-poly", "line_number": "1", "user_id": "2000"},
			{"device_line_uuid": "l5", "device_uuid": "d-grand", "line_number": "1", "user_id": "1000"},
		},
		"v_device_keys": {
			{"device_key_uuid": "k1", "device_uuid": "d-yealink", "device_key_id": "1", "device_key_category": "line",
				"device_key_vendor": "yealink", "device_key_type": "line", "device_key_line": "1", "device_key_value": "1000",
				"device_key_extension": "1000", "device_key_protected": "false", "device_key_label": "Main", "device_key_icon": "line"},
			// A deprecated profile parent on a device-key row is retained on the profile.
			{"device_key_uuid": "k2", "device_profile_uuid": "p1", "device_key_id": "4", "device_key_category": "memory", "device_key_value": "1002"},
		},
		"v_device_settings": {
			{"device_setting_uuid": "s1", "device_uuid": "d-yealink", "device_setting_category": "line",
				"device_setting_subcategory": "1", "device_setting_name": "display_name", "device_setting_value": "Alice",
				"device_setting_enabled": "true"},
			{"device_setting_uuid": "s2", "device_profile_uuid": "p1", "device_setting_name": "old_profile_setting",
				"device_setting_value": "yes", "device_setting_enabled": "false"},
		},
	})

	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Devices) != 3 || len(cfg.DeviceProfiles) != 1 {
		t.Fatalf("devices/profiles = %d/%d, want 3/1", len(cfg.Devices), len(cfg.DeviceProfiles))
	}

	devices := map[string]Device{}
	for _, device := range cfg.Devices {
		devices[device.UUID] = device
	}
	yealink := devices["d-yealink"]
	if yealink.MAC != "AA:BB:CC:00:00:01" || yealink.Template != "yealink/t54w" || yealink.ProfileUUID != "p1" {
		t.Errorf("Yealink identity/profile wrong: %+v", yealink)
	}
	if len(yealink.Lines) != 3 || len(yealink.Keys) != 1 || len(yealink.Settings) != 1 {
		t.Errorf("Yealink children = %d lines, %d keys, %d settings", len(yealink.Lines), len(yealink.Keys), len(yealink.Settings))
	}
	line := yealink.Lines[0]
	if line.OutboundProxyPrimary != "proxy.example" || line.SharedLine != "shared" || line.ExtensionUUID != "e1" || line.Extension != "1000" {
		t.Errorf("first line not built/resolved correctly: %+v", line)
	}
	if yealink.Lines[1].ExtensionUUID != "e1" {
		t.Errorf("UUID user_id was not resolved: %+v", yealink.Lines[1])
	}

	polycom := devices["d-poly"]
	if polycom.MAC != "AA:BB:CC:00:00:02" || polycom.Template != "polycom/vvx450" || polycom.Enabled {
		t.Errorf("deprecated Polycom columns not honored: %+v", polycom)
	}
	if devices["d-grand"].DomainUUID != "d2" {
		t.Errorf("Grandstream domain wrong: %+v", devices["d-grand"])
	}

	profile := cfg.DeviceProfiles[0]
	if profile.Name != "Sales" || len(profile.Keys) != 2 || len(profile.Settings) != 2 {
		t.Errorf("profile children = %+v", profile)
	}
	if profile.Keys[0].ID != "3" || !profile.Keys[0].Protected || profile.Settings[0].Name != "line1_display_name" {
		t.Errorf("profile key/settings not preserved: %+v", profile)
	}

	var missing, otherDomain int
	for _, warning := range cfg.Warnings {
		switch {
		case strings.Contains(warning.Detail, "does not resolve"):
			missing++
		case strings.Contains(warning.Detail, "another domain"):
			otherDomain++
		}
	}
	if missing != 1 || otherDomain != 2 {
		t.Errorf("line warnings = missing %d, other-domain %d; want 1 and 2: %+v", missing, otherDomain, cfg.Warnings)
	}

	modeled := map[string]bool{
		"v_devices": true, "v_device_lines": true, "v_device_keys": true, "v_device_settings": true,
		"v_device_profiles": true, "v_device_profile_keys": true, "v_device_profile_settings": true,
	}
	for _, row := range cfg.Unmapped {
		if modeled[row.Table] {
			t.Errorf("valid device table row was left unmapped: %+v", row)
		}
	}
}

// server_address says in which domain a line registers.
func TestDeviceLineOfAnotherDomain(t *testing.T) {
	for _, tc := range []struct{ server, user, domain, extension, warning string }{
		{"two.example", "1000", "d2", "e2", ""},
		{" Two.Example ", "e2", "d2", "e2", ""},
		{"one.example", "1000", "d1", "e1", ""},
		{"192.0.2.1", "1000", "", "e1", ""},
		{"", "1000", "", "e1", ""},
		{"two.example", "1001", "d2", "", "another domain, not domain d2"},
		{"two.example", "e1", "d2", "", "another domain, not domain d2"},
		{"two.example", "9999", "d2", "", "does not resolve to an extension in domain d2"},
	} {
		cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
			"v_domains": {{"domain_uuid": "d1", "domain_name": "one.example"}, {"domain_uuid": "d2", "domain_name": "two.example"}},
			"v_extensions": {{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1000"},
				{"extension_uuid": "e3", "domain_uuid": "d1", "extension": "1001"},
				{"extension_uuid": "e2", "domain_uuid": "d2", "extension": "1000"}},
			"v_devices":      {{"device_uuid": "p1", "domain_uuid": "d1"}},
			"v_device_lines": {{"device_uuid": "p1", "line_number": "2", "server_address": tc.server, "user_id": tc.user}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		line, warned := cfg.Devices[0].Lines[0], ""
		for _, w := range cfg.Warnings {
			if w.Feature == "devices" {
				warned += w.Detail
			}
		}
		if line.DomainUUID != tc.domain || line.ExtensionUUID != tc.extension || !strings.Contains(warned, tc.warning) || (warned == "") != (tc.warning == "") {
			t.Errorf("%s at %q: domain %q, extension %q, warnings %q", tc.user, tc.server, line.DomainUUID, line.ExtensionUUID, warned)
		}
	}
}

func TestDeviceSecretsAreStrippedWithoutMutatingInput(t *testing.T) {
	cfg := &Config{Devices: []Device{{
		UUID: "d1", Password: "device-secret",
		Lines: []DeviceLine{{UUID: "l1", Password: "line-secret"}},
	}}}
	if !HasSecrets(cfg) {
		t.Fatal("device credentials should be reported before stripping")
	}
	stripped := StripSecrets(cfg)
	if HasSecrets(stripped) {
		t.Fatal("device credentials remain after stripping")
	}
	if stripped.Devices[0].Password != "" || stripped.Devices[0].Lines[0].Password != "" {
		t.Errorf("stripped device still has passwords: %+v", stripped.Devices[0])
	}
	if cfg.Devices[0].Password != "device-secret" || cfg.Devices[0].Lines[0].Password != "line-secret" {
		t.Fatal("StripSecrets mutated its input")
	}
	encoded, err := json.Marshal(stripped)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"device-secret", "line-secret"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("stripped JSON contains %q", secret)
		}
	}
}

func TestBuildDeviceAlternate(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "one.example"}},
		"v_devices": {{"device_uuid": "p1", "domain_uuid": "d1", "device_uuid_alternate": "p2"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Devices[0].AlternateUUID; got != "p2" {
		t.Errorf("alternate = %q", got)
	}
}

// Postgres boolean columns reach model as "t"/"f" when pg_dump omits
// CREATE TABLE (pg_dump --data-only, #252), or when a column is text holding
// Postgres' t/f spelling. Every device boolean must read them like flag does.
func TestDeviceBoolReadsPostgresTF(t *testing.T) {
	for _, tc := range []struct {
		v    string
		def  bool
		want bool
	}{
		{"t", false, true}, {"T", false, true}, {"true", false, true}, {"1", false, true},
		{"f", true, false}, {"F", true, false}, {"false", true, false}, {"0", true, false},
		{" t ", false, true}, {" f ", true, false},
	} {
		if got := deviceBool(map[string]string{"enabled": tc.v}, tc.def, "enabled"); got != tc.want {
			t.Errorf("deviceBool(%q, def=%v) = %v, want %v", tc.v, tc.def, got, tc.want)
		}
	}
	// Unset and unrecognized values still use def.
	for _, def := range []bool{false, true} {
		if got := deviceBool(map[string]string{"enabled": ""}, def, "enabled"); got != def {
			t.Errorf("empty value: got %v, want def %v", got, def)
		}
		if got := deviceBool(map[string]string{}, def, "enabled"); got != def {
			t.Errorf("absent key: got %v, want def %v", got, def)
		}
	}

	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com", "domain_enabled": "true"}},
		"v_device_profiles": {
			{"device_profile_uuid": "p-off", "domain_uuid": "d1", "device_profile_name": "Off", "device_profile_enabled": "f"},
			{"device_profile_uuid": "p-on", "domain_uuid": "d1", "device_profile_name": "On", "device_profile_enabled": "t"},
		},
		"v_device_profile_keys": {
			{"device_profile_key_uuid": "pk1", "device_profile_uuid": "p-off", "profile_key_id": "1", "profile_key_category": "line", "profile_key_protected": "t"},
		},
		"v_device_profile_settings": {
			{"device_profile_setting_uuid": "ps1", "device_profile_uuid": "p-off", "profile_setting_name": "a", "profile_setting_enabled": "f"},
			{"device_profile_setting_uuid": "ps2", "device_profile_uuid": "p-off", "profile_setting_name": "b", "profile_setting_enabled": "t"},
		},
		"v_devices": {
			{"device_uuid": "d-off", "domain_uuid": "d1", "device_address": "001565aabb01", "device_enabled": "f"},
			{"device_uuid": "d-on", "domain_uuid": "d1", "device_address": "001565aabb02", "device_enabled": "t"},
			{"device_uuid": "d-prov-off", "domain_uuid": "d1", "device_address": "001565aabb03", "device_provision_enable": "f"},
		},
		"v_device_lines": {
			{"device_line_uuid": "l1", "device_uuid": "d-on", "line_number": "1", "enabled": "f", "shared_line": "1"},
			{"device_line_uuid": "l2", "device_uuid": "d-on", "line_number": "2", "enabled": "t", "shared_line": ""},
		},
		"v_device_keys": {
			{"device_key_uuid": "k1", "device_uuid": "d-on", "device_key_id": "1", "device_key_category": "line", "device_key_protected": "f"},
			{"device_key_uuid": "k2", "device_uuid": "d-on", "device_key_id": "2", "device_key_category": "line", "device_key_protected": "t"},
		},
		"v_device_settings": {
			{"device_setting_uuid": "s1", "device_uuid": "d-on", "device_setting_name": "text", "device_setting_subcategory": "line1_label", "device_setting_enabled": "f"},
			{"device_setting_uuid": "s2", "device_uuid": "d-on", "device_setting_name": "text", "device_setting_subcategory": "line2_label", "device_setting_enabled": "t"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.DeviceProfiles) != 2 || cfg.DeviceProfiles[0].Enabled || !cfg.DeviceProfiles[1].Enabled {
		t.Errorf("profile Enabled = %+v, want off then on", cfg.DeviceProfiles)
	}
	if len(cfg.DeviceProfiles[0].Keys) != 1 || !cfg.DeviceProfiles[0].Keys[0].Protected {
		t.Errorf("profile key Protected: %+v", cfg.DeviceProfiles[0].Keys)
	}
	if len(cfg.DeviceProfiles[0].Settings) != 2 || cfg.DeviceProfiles[0].Settings[0].Enabled || !cfg.DeviceProfiles[0].Settings[1].Enabled {
		t.Errorf("profile settings Enabled: %+v", cfg.DeviceProfiles[0].Settings)
	}
	if len(cfg.Devices) != 3 || cfg.Devices[0].Enabled || !cfg.Devices[1].Enabled || cfg.Devices[2].Enabled {
		t.Errorf("device Enabled = %+v, want false, true, false", cfg.Devices)
	}
	d := cfg.Devices[1]
	if len(d.Lines) != 2 || d.Lines[0].Enabled || d.Lines[0].SharedLine != "1" || !d.Lines[1].Enabled || d.Lines[1].SharedLine != "" {
		t.Errorf("line booleans: %+v", d.Lines)
	}
	if len(d.Keys) != 2 || d.Keys[0].Protected || !d.Keys[1].Protected {
		t.Errorf("device keys Protected: %+v", d.Keys)
	}
	if len(d.Settings) != 2 || d.Settings[0].Enabled || !d.Settings[1].Enabled {
		t.Errorf("device settings Enabled: %+v", d.Settings)
	}
}
