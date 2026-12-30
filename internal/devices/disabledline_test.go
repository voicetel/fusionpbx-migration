package devices

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

// provision.php reads a phone's lines with "enabled = true or enabled is null".
func TestDisabledLines(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.Lines = []model.DeviceLine{
		{LineNumber: "1", ExtensionUUID: "ext-2"},
		{LineNumber: "1", ExtensionUUID: "ext-1", Enabled: true},
		{LineNumber: "1", ExtensionUUID: "ext-2"},
		{LineNumber: "2", ExtensionUUID: "ext-1"},
		{LineNumber: "2", ExtensionUUID: "ext-2", Enabled: true},
		{LineNumber: "3", ExtensionUUID: "ext-2"},
	}
	cfg := singleIR(d)
	cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "ext-2", DomainUUID: "dom-1", Extension: "1002", Enabled: true})
	doc, err := Translate(cfg, Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("%v %+v", err, doc)
	}
	rec := doc.Devices[0]
	if rec.ExtensionUUID != "ext-1" {
		t.Errorf("line 1 = %q", rec.ExtensionUUID)
	}
	if len(rec.AdditionalLines) != 1 || rec.AdditionalLines[0].Number != 2 || rec.AdditionalLines[0].ExtensionUUID != "ext-2" {
		t.Errorf("lines = %+v", rec.AdditionalLines)
	}
	if !hasFinding(doc, "line_disabled", "3") || hasFinding(doc, "duplicate_line_number", "") || hasFinding(doc, "line1_override", "") {
		t.Errorf("findings = %+v", doc.Findings)
	}
}
