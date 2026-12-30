package model

import (
	"reflect"
	"strings"
	"testing"
)

func TestNumberTranslations(t *testing.T) {
	sd := snapshot(t, "5.3.0", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "a.example.com"}},
		"v_number_translations": {
			{"number_translation_uuid": "t1", "number_translation_name": "local", "number_translation_enabled": "true"},
			{"number_translation_uuid": "t2", "number_translation_name": "off", "number_translation_enabled": "false"},
			{"number_translation_name": "broken"},
		},
		"v_number_translation_details": {
			{"number_translation_uuid": "t1", "number_translation_detail_regex": "^(\\d{10})$", "number_translation_detail_replace": "1$1", "number_translation_detail_order": "10"},
			{"number_translation_uuid": "t1", "number_translation_detail_regex": "^(?!1)(", "number_translation_detail_replace": "x", "number_translation_detail_order": "5"},
			{"number_translation_uuid": "t1", "number_translation_detail_regex": "", "number_translation_detail_order": "1"},
			{"number_translation_uuid": "t2", "number_translation_detail_regex": "(?!1)", "number_translation_detail_order": "1"},
		},
	})
	cfg, err := Build(sd)
	if err != nil {
		t.Fatal(err)
	}
	want := []NumberTranslation{
		{UUID: "t1", Name: "local", Enabled: true, Rules: []TranslationRule{{Regex: "^(?!1)(", Replace: "x"}, {Regex: `^(\d{10})$`, Replace: "1$1"}}},
		{UUID: "t2", Name: "off", Rules: []TranslationRule{{Regex: "(?!1)"}}},
	}
	if !reflect.DeepEqual(cfg.NumberTranslations, want) {
		t.Errorf("translations = %+v", cfg.NumberTranslations)
	}
	var warned []string
	for _, w := range cfg.Warnings {
		if w.Feature == "number_translations" {
			warned = append(warned, w.Detail)
		}
	}
	if len(warned) != 1 || !strings.Contains(warned[0], `"local"`) { // not for a disabled one
		t.Errorf("warnings = %q", warned)
	}
	if len(cfg.Unmapped) != 1 || cfg.Unmapped[0].Table != "v_number_translations" {
		t.Errorf("unmapped = %+v", cfg.Unmapped)
	}
}
