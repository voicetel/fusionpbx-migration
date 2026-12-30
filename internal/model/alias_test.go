package model

import "testing"

func TestDeviceLineByNumberAlias(t *testing.T) {
	cfg, err := Build(snapshot(t, "", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "a.example"}},
		"v_extensions": {
			{"extension_uuid": "off", "domain_uuid": "d1", "extension": "user-99", "number_alias": "100", "enabled": "false"},
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "user-100", "number_alias": "100", "enabled": "true"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "user-200", "number_alias": "200", "enabled": "true"},
			{"extension_uuid": "e3", "domain_uuid": "d1", "extension": "200", "enabled": "true"},
		},
		"v_devices": {{"device_uuid": "p", "domain_uuid": "d1", "device_address": "001565aabb01"}},
		"v_device_lines": {
			{"device_line_uuid": "l1", "device_uuid": "p", "line_number": "1", "user_id": "100"},
			{"device_line_uuid": "l2", "device_uuid": "p", "line_number": "2", "user_id": "200"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	lines := cfg.Devices[0].Lines
	if lines[0].ExtensionUUID != "e1" || lines[0].Extension != "user-100" {
		t.Errorf("alias: %+v", lines[0])
	}
	if lines[1].ExtensionUUID != "e3" {
		t.Errorf("an alias came before the extension of that number: %+v", lines[1])
	}
}
