package devices

import (
	"testing"

	"fusionpbx-migration/internal/model"
)

// A phone can register with the number alias of its extension
// (xml_handler.reg_as_number_alias).
func TestLineUserIDIsNumberAlias(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	d.UserUUID, d.Username = "", ""
	d.Lines = []model.DeviceLine{
		{LineNumber: "1", UserID: "100", Enabled: true},
		{LineNumber: "2", UserID: "200", Enabled: true},
		{LineNumber: "3", UserID: "300", Enabled: true},
	}
	cfg := singleIR(d)
	cfg.Extensions = []model.Extension{
		{UUID: "e1", DomainUUID: "dom-1", Extension: "user-100", NumberAlias: "100", Enabled: true},
		{UUID: "e2", DomainUUID: "dom-1", Extension: "user-200", NumberAlias: "200", Enabled: true},
		{UUID: "e3", DomainUUID: "dom-1", Extension: "200", Enabled: true},
		{UUID: "e4", DomainUUID: "dom-1", Extension: "user-300", NumberAlias: "300"},
	}
	doc, err := Translate(cfg, Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("%v %+v", err, doc)
	}
	rec := doc.Devices[0]
	if rec.ExtensionUUID != "e1" {
		t.Errorf("line 1 = %q", rec.ExtensionUUID)
	}
	if len(rec.AdditionalLines) != 1 || rec.AdditionalLines[0].ExtensionUUID != "e3" || !hasFinding(doc, "line_missing_extension", "3") {
		t.Errorf("lines = %+v %+v", rec.AdditionalLines, doc.Findings)
	}
}
