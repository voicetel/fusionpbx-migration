package report

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

func TestReportNamesExtensionParamSettings(t *testing.T) {
	cfg := &model.Config{
		Meta:    model.Meta{FusionVersion: "5.6.0"},
		Domains: []model.Domain{{UUID: "d1", Name: "example.com"}},
		Extensions: []model.Extension{
			{UUID: "e1", DomainUUID: "d1", Extension: "1001", Password: "StrongSipPass1", Enabled: true, ParamNames: []string{"register", "voicemail_password"}},
			{UUID: "e2", DomainUUID: "d1", Extension: "1002", Password: "StrongSipPass2", Enabled: true},
		},
	}
	r := Build(cfg, nil, time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	entries := find(t, r, "extensions", StatusManualFollowUp)
	var foundParamRow bool
	for _, e := range entries {
		if e.ObjectID == "1001" && strings.Contains(e.Detail, "register") && strings.Contains(e.Detail, "voicemail_password") && strings.Contains(e.Detail, "param setting") {
			foundParamRow = true
			if strings.Contains(e.Detail, "parampass") {
				t.Fatalf("param value leaked into report: %s", e.Detail)
			}
		}
	}
	if !foundParamRow {
		t.Fatalf("report did not name extension param settings: %+v", entries)
	}
	for _, e := range find(t, r, "extensions", StatusApproximated) {
		if strings.Contains(e.Detail, "v_extension_settings") {
			return
		}
	}
	t.Fatal("extensions summary does not mention v_extension_settings variable rows")
}
