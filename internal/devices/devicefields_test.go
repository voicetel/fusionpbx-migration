package devices

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestLocationAndFirmwareVersion(t *testing.T) {
	settings := func(ds ...model.Device) map[string]any {
		t.Helper()
		cfg := singleIR(ds[0])
		cfg.Devices = ds
		doc, err := Translate(cfg, Options{})
		if err != nil || len(doc.Devices) == 0 {
			t.Fatalf("%v %+v", err, doc)
		}
		return doc.Devices[0].Settings
	}
	d := baseDevice("000b82aabb01", "grandstream/gxp2170")
	if got := settings(d); got["device_location"] != nil || got["firmware_version"] != nil {
		t.Errorf("empty columns were sent: %v", got)
	}
	d.Location, d.Firmware = "Lobby", "1.0.11"
	if got := settings(d); got["device_location"] != "Lobby" || got["firmware_version"] != "1.0.11" {
		t.Errorf("columns: %v", got)
	}

	// A phone lent out takes them from the other device, if that is enabled.
	alt := baseDevice("000b82aabb02", "grandstream/gxp2170")
	alt.Location, alt.Firmware = "Desk", "1.0.12"
	d.AlternateUUID = alt.UUID
	if got := settings(d, alt); got["device_location"] != "Desk" || got["firmware_version"] != "1.0.12" {
		t.Errorf("alternate: %v", got)
	}
	alt.Enabled = false
	if got := settings(d, alt); got["device_location"] != "Lobby" || got["firmware_version"] != "1.0.11" {
		t.Errorf("disabled alternate: %v", got)
	}

	d.AlternateUUID = ""
	d.Settings = []model.DeviceSetting{{Subcategory: "firmware_version", Value: "2.0", Enabled: true}}
	if got := settings(d); got["firmware_version"] != "2.0" {
		t.Errorf("a setting comes before the column: %v", got)
	}
}
