package report

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

func TestReportNamesUnprefixedNonNANDestinationsSeparatelyFromPatterns(t *testing.T) {
	cfg := &model.Config{
		Meta:    model.Meta{FusionVersion: "5.6.0"},
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Destinations: []model.Destination{
			{UUID: "d1", DomainUUID: "d1", Number: "8025550102", Prefix: "1", Type: "inbound", Enabled: true},
			{UUID: "d2", DomainUUID: "d1", Number: "79460000", AreaCode: "20", TrunkPrefix: "0", Type: "inbound", Enabled: true},
			{UUID: "d3", DomainUUID: "d1", Number: `^\+?1?(8025550102)$`, Type: "inbound", Enabled: true},
			{UUID: "d4", DomainUUID: "d1", Number: "7000000", AreaCode: "20", Type: "inbound", Enabled: false}, // disabled: not reported
		},
	}
	r := Build(cfg, nil, time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	entries := find(t, r, "destinations", StatusManualFollowUp)
	// 1 summary DID entry + 1 pattern entry + 1 unprefixed numeric entry.
	if len(entries) != 3 {
		t.Fatalf("want 3 destinations entries, got %d: %+v", len(entries), entries)
	}
	if !strings.Contains(entries[0].Detail, "+18025550102") {
		t.Errorf("first entry should remain the DID summary, got: %+v", entries[0])
	}
	var sawPattern, sawUnprefixed bool
	for _, e := range entries[1:] {
		if strings.Contains(e.Detail, "matches a pattern") {
			sawPattern = true
			if e.ObjectID != cfg.Destinations[2].Number {
				t.Errorf("pattern entry ObjectID = %q, want pattern string", e.ObjectID)
			}
		}
		if strings.Contains(e.Detail, "destination_trunk_prefix") {
			sawUnprefixed = true
			if e.ObjectID != "+2079460000" {
				t.Errorf("unprefixed ObjectID = %q, want +2079460000 (national form for operator reference, not E164)", e.ObjectID)
			}
			for _, want := range []string{"destination_prefix", "national dialing prefix", "map --assign-phone"} {
				if !strings.Contains(e.Detail, want) {
					t.Errorf("unprefixed detail %q missing %q", e.Detail, want)
				}
			}
			if strings.Contains(e.Detail, "+12079460000") || strings.Contains(e.ObjectID, "+12079460000") || strings.Contains(e.Detail, "+020") {
				t.Errorf("unprefixed report fabricated an E.164-looking number: %+v", e)
			}
		}
	}
	if !sawPattern || !sawUnprefixed {
		t.Errorf("sawPattern=%v sawUnprefixed=%v entries=%+v", sawPattern, sawUnprefixed, entries)
	}
}

func TestReportOnlyUnprefixedNonNANDestinationStillReported(t *testing.T) {
	cfg := &model.Config{
		Meta:    model.Meta{FusionVersion: "5.6.0"},
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Destinations: []model.Destination{
			{UUID: "d1", DomainUUID: "d1", Number: "79460000", AreaCode: "20", Type: "inbound", Enabled: true},
		},
	}
	r := Build(cfg, nil, time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	entries := find(t, r, "destinations", StatusManualFollowUp)
	if len(entries) != 1 || !strings.Contains(entries[0].Detail, "map --assign-phone") || strings.Contains(entries[0].Detail, "matches a pattern") {
		t.Fatalf("site with only an unprefixed non-NANP destination did not get specific report entry: %+v", entries)
	}
}
