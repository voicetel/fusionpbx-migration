package devices

import (
	"maps"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

func TestClockSettings(t *testing.T) {
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	clock := func(offset string, v ...string) map[string]string {
		out := map[string]string{"polycom_gmt_offset": offset}
		for i, name := range []string{"start_month", "start_day", "start_time", "stop_month", "stop_day", "stop_time"} {
			if len(v) > 0 {
				out["daylight_savings_"+name] = v[i]
			}
		}
		return out
	}
	for zone, want := range map[string]map[string]string{
		"America/New_York": clock("-18000", "03", "08", "03", "11", "01", "01"),
		"US/Eastern":       clock("-18000", "03", "08", "03", "11", "01", "01"),
		"Europe/Dublin":    clock("0", "03", "29", "02", "10", "25", "01"),
		"Australia/Sydney": clock("36000", "10", "04", "03", "04", "05", "02"),
		"America/Phoenix":  clock("-25200"),
		"":                 clock("0"),
		"No/Where":         nil,
	} {
		if got := clockSettings(zone, now); !maps.Equal(got, want) {
			t.Errorf("%q: %v, want %v", zone, got, want)
		}
	}
}

func TestPhonesGetTheClockOfTheirDomain(t *testing.T) {
	settings := func(template string, dom map[string]string) (map[string]any, Document) {
		t.Helper()
		d := baseDevice("0004f2aabb01", template)
		d.Settings = []model.DeviceSetting{{Subcategory: "polycom_gmt_offset", Value: "7", Enabled: true}}
		cfg := singleIR(d)
		cfg.Domains = []model.Domain{
			{UUID: "dom-0", Settings: map[string]string{"global.provision/daylight_savings_auto/boolean": "true",
				"global.provision/daylight_savings_start_month/text": "3", "global.domain/time_zone/name": "Europe/Dublin"}},
			{UUID: "dom-1", Settings: dom},
		}
		doc, err := Translate(cfg, Options{Now: time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC)})
		if err != nil || len(doc.Devices) != 1 {
			t.Fatalf("%+v %v", doc, err)
		}
		return doc.Devices[0].Settings, doc
	}
	newYork := map[string]string{"domain/time_zone/text": "America/New_York"}

	got, _ := settings("polycom/vvx450", newYork)
	if got["polycom_gmt_offset"] != "-18000" || got["daylight_savings_start_month"] != "03" || got["daylight_savings_start_day"] != "08" ||
		got["daylight_savings_start_time"] != "03" || got["daylight_savings_stop_month"] != "11" || got["daylight_savings_stop_day"] != "01" || got["daylight_savings_stop_time"] != "01" {
		t.Errorf("calculated values must win over the stored ones: %v", got)
	}
	if got, _ = settings("polycom/vvx450", nil); got["polycom_gmt_offset"] != "0" || got["daylight_savings_start_day"] != "29" {
		t.Errorf("default zone: %v", got)
	}
	if got, _ = settings("yealink/t54w", newYork); got["yealink_time_zone_start_time"] != "03/08/03" || got["yealink_time_zone_end_time"] != "11/01/01" {
		t.Errorf("yealink: %v", got)
	}
	got, _ = settings("yealink/t54w", map[string]string{"provision/yealink_time_zone_start_time/text": "4/1/2"})
	if got["yealink_time_zone_start_time"] != "4/1/2" {
		t.Errorf("a stored Yealink time stays: %v", got)
	}
	got, _ = settings("polycom/vvx450", map[string]string{"provision/daylight_savings_auto/boolean": "false"})
	if got["polycom_gmt_offset"] != "7" || got["daylight_savings_start_month"] != "3" {
		t.Errorf("without the calculation the stored values count: %v", got)
	}
	got, doc := settings("polycom/vvx450", map[string]string{"domain/time_zone/text": "No/Where"})
	if got["polycom_gmt_offset"] != "7" || !hasFinding(doc, "clock_zone_unknown", "No/Where") {
		t.Errorf("unknown zone: %v %+v", got, doc.Findings)
	}
}
