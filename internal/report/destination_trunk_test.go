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
			if e.ObjectID != "2079460000" {
				t.Errorf("unprefixed ObjectID = %q, want 2079460000 (national form for operator reference, not E164)", e.ObjectID)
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

func TestReportSaysWhyADestinationHasNoNumber(t *testing.T) {
	const country, trunk = "destination_prefix (country code) is empty", "destination_trunk_prefix"
	for name, tc := range map[string]struct {
		d         model.Destination
		id        string
		want, not []string
	}{
		"short code": {model.Destination{Number: "1234"}, "1234",
			[]string{"1234 is too short"}, []string{country, trunk, "area code"}},
		"plus, too short": {model.Destination{Number: "+123456"}, "+123456",
			[]string{"123456 is too short"}, []string{country, "area code"}},
		"too long with prefix and area": {model.Destination{Number: "7946000012345", Prefix: "44", AreaCode: "20"}, "44207946000012345",
			[]string{"44207946000012345 is too long"}, []string{country}},
		"zero as country code": {model.Destination{Number: "79460000", Prefix: "0", TrunkPrefix: "0"}, "079460000",
			[]string{"destination_prefix 0 is not a country code", trunk + ` "0" is a national dialing prefix`}, []string{country}},
		"national number with its zero": {model.Destination{Number: "02079460000"}, "02079460000",
			[]string{"begins with 0"}, []string{country, "destination_prefix"}},
		"national number, no country code": {model.Destination{Number: "79460000", AreaCode: "20", TrunkPrefix: "0"}, "2079460000",
			[]string{country, "area code 20 is not a NANP", trunk}, []string{"short"}},
	} {
		tc.d.Enabled, tc.d.Type = true, "inbound"
		cfg := &model.Config{Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}}, Destinations: []model.Destination{tc.d}}
		entries := find(t, Build(cfg, nil, time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)), "destinations", StatusManualFollowUp)
		if len(entries) != 1 || entries[0].ObjectID != tc.id {
			t.Errorf("%s: %+v", name, entries)
			continue
		}
		for _, want := range append(tc.want, "map --assign-phone") {
			if !strings.Contains(entries[0].Detail, want) {
				t.Errorf("%s: %q lacks %q", name, entries[0].Detail, want)
			}
		}
		for _, not := range tc.not {
			if strings.Contains(entries[0].Detail, not) {
				t.Errorf("%s: %q must not say %q", name, entries[0].Detail, not)
			}
		}
	}
}

func TestReportNamesANumberOfTwoDomains(t *testing.T) {
	const number = "+12165550101"
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "a", Name: "a.example.com"}, {UUID: "b", Name: "b.example.com"}},
		Destinations: []model.Destination{
			{DomainUUID: "a", Number: "2165550101", Prefix: "1", Enabled: true},
			{DomainUUID: "b", Number: number, Enabled: true},
			{DomainUUID: "b", Number: "8025550102", Enabled: true},
			{DomainUUID: "b", Number: "+18025550102", Enabled: true},
		},
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	entries := find(t, Build(cfg, nil, now), "destinations", StatusManualFollowUp)
	if len(entries) != 2 || !strings.HasPrefix(entries[0].Detail, "1 inbound number(s)") ||
		entries[1].ObjectID != number || !strings.Contains(entries[1].Detail, "a.example.com, b.example.com") {
		t.Errorf("entries = %+v", entries)
	}
	cfg.Provisioned.PhoneNumbers = map[string]string{number: "PN1"} // assigned with --assign-phone
	entries = find(t, Build(cfg, nil, now), "destinations", StatusManualFollowUp)
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Detail, "2 inbound number(s)") {
		t.Errorf("once assigned: %+v", entries)
	}
}

func TestReportNamesANumberOfNoDomain(t *testing.T) {
	const global, both = "+12165550101", "+18025550102"
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "a", Name: "a.example.com"}},
		Destinations: []model.Destination{
			{Number: global, Enabled: true},
			{Number: both, Enabled: true},
			{DomainUUID: "a", Number: both, Enabled: true},
		},
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	entries := find(t, Build(cfg, nil, now), "destinations", StatusManualFollowUp)
	if len(entries) != 2 || entries[0].ObjectID != global || !strings.Contains(entries[0].Detail, "of all domains (Global), so") ||
		entries[1].ObjectID != both || !strings.Contains(entries[1].Detail, "several domains (a.example.com, Global)") {
		t.Errorf("entries = %+v", entries)
	}
}
