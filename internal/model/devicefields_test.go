package model

import "testing"

func TestDeviceLocationAndFirmware(t *testing.T) {
	cfg, err := Build(snapshot(t, "", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "a.example"}},
		"v_devices": {
			{"device_uuid": "p", "domain_uuid": "d1", "device_address": "001565aabb01", "device_location": "Lobby", "device_firmware_version": "1.0.11"},
			{"device_uuid": "q", "domain_uuid": "d1", "device_address": "001565aabb02", "phone_firmware_version": "1.0.9"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if d := cfg.Devices[0]; d.Location != "Lobby" || d.Firmware != "1.0.11" {
		t.Errorf("device: %+v", d)
	}
	if d := cfg.Devices[1]; d.Firmware != "1.0.9" {
		t.Errorf("older column name: %+v", d)
	}
}
