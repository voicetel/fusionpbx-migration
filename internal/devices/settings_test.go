package devices

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestSettingLevels(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.ProfileUUID = "p"
	// v_device_settings: the subcategory is the name, the name is the type.
	d.Settings = []model.DeviceSetting{{Category: "provision", Subcategory: "location", Name: "text", Value: "device", Enabled: true}}
	cfg := singleIR(d)
	cfg.DeviceProfiles = []model.DeviceProfile{{UUID: "p", DomainUUID: "dom-1", Enabled: true, Settings: []model.DeviceSetting{
		{Name: "location", Value: "profile", Enabled: true}, {Name: "admin_name", Value: "profile", Enabled: true},
		{Name: "sip_port", Value: "5070", Enabled: true}}}}
	// The defaults ride on the first domain, which is not the phone's.
	cfg.Domains = []model.Domain{
		{UUID: "dom-0", Settings: map[string]string{
			"global.provision/admin_password/text":     "default",
			"global.provision/ntp_server_primary/text": "default",
			"global.provision/admin_name/text":         "default",
			"global.provision/snom_ntp/text":           "other vendor",
			"global.provision/server_address/text":     "old server",
			"provision/dns_server_primary/text":        "other domain",
		}},
		{UUID: "dom-1", Settings: map[string]string{"provision/ntp_server_primary/text": "domain", "voicemail/x/text": "no"}},
	}
	doc, err := Translate(cfg, Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("%+v %v", doc, err)
	}
	want := map[string]any{"location": "device", "admin_name": "profile", "ntp_server_primary": "domain", "admin_password": "default"}
	got := doc.Devices[0].Settings
	if len(got) != len(want) {
		t.Errorf("settings = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

func TestKeyLabelPlaceholders(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.Keys = []model.DeviceKey{
		{Category: "memory", ID: "1", Value: "1001", Label: "${caller_id_name} (${extension}/${user})"},
		{Category: "memory", ID: "2", Value: "*97", Label: "VM ${caller_id_name}"},
		{Category: "memory", ID: "3", Type: "disabled", Value: "fnc=blf;sub=1001@$PROXY", Label: "${caller_id_name}"},
	}
	cfg := singleIR(d)
	cfg.Extensions[0].EffectiveCIDName = "Alice"
	doc, err := Translate(cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"Alice (1001/1001)", "VM ", "Alice"} {
		if got := doc.Devices[0].Keys["memory"][i].Label; got != want {
			t.Errorf("label %d = %q, want %q", i+1, got, want)
		}
	}
}

func TestPolycomLineKeysAndAuthID(t *testing.T) {
	d := baseDevice("0004f2aabb01", "polycom/vvx450")
	d.Lines = append(d.Lines, model.DeviceLine{LineNumber: "2", ExtensionUUID: "ext-1", AuthID: "someone-else", Enabled: true})
	d.Keys = []model.DeviceKey{
		{Category: "line", ID: "1", Vendor: "polycom", Type: "line", Line: "1", Value: "3"},
		{Category: "line", ID: "2", Vendor: "polycom", Type: "line", Line: "2", Value: "2"},
	}
	doc, err := Translate(singleIR(d), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if lines := doc.Devices[0].AdditionalLines; len(lines) != 1 || lines[0].LineKeys != "2" {
		t.Errorf("lines = %+v", lines)
	}
	if !hasFinding(doc, "line1_override", "line_keys") || !hasFinding(doc, "line_auth_id_dropped", "2") {
		t.Errorf("findings = %+v", doc.Findings)
	}
}

// A profile can have keys for several vendors. Those of the others must not
// take the place of the phone's own, from the profile or from the device.
func TestKeysOfOtherVendorsDoNotReplace(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.ProfileUUID = "prof-1"
	d.Keys = []model.DeviceKey{{ID: "2", Category: "line", Vendor: "snom", Value: "left over"}}
	ir := singleIR(d)
	ir.DeviceProfiles = []model.DeviceProfile{{UUID: "prof-1", DomainUUID: "dom-1", Enabled: true, Keys: []model.DeviceKey{
		{ID: "1", Category: "line", Vendor: "yealink", Value: "first"},
		{ID: "2", Category: "line", Vendor: "yealink", Value: "second"},
		{ID: "1", Category: "line", Vendor: "polycom", Value: "other phone"},
	}}}
	doc, err := Translate(ir, Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("translate: %v %+v", err, doc.Findings)
	}
	got := doc.Devices[0].Keys["line"]
	if len(got) != 2 || got[0].Value != "first" || got[1].Value != "second" {
		t.Errorf("line keys = %+v, want the profile's yealink keys", got)
	}
	if !hasFinding(doc, "foreign_vendor_key", "line/1") || !hasFinding(doc, "foreign_vendor_key", "line/2") {
		t.Errorf("the keys left out are not reported: %+v", doc.Findings)
	}
}
