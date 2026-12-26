package model

import (
	"encoding/json"
	"testing"
)

func TestDestinationTrunkPrefixModelledAndE164NoFakePrefix(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "pbx.example.com", "domain_enabled": "true"}},
		"v_destinations": {
			{"destination_uuid": "dst1", "domain_uuid": "d1", "destination_number": "79460000", "destination_prefix": "", "destination_trunk_prefix": "0", "destination_area_code": "20", "destination_enabled": "true"},
			{"destination_uuid": "dst2", "domain_uuid": "d1", "destination_number": "79460000", "destination_prefix": "44", "destination_trunk_prefix": "0", "destination_area_code": "20", "destination_enabled": "true"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Destinations) != 2 {
		t.Fatalf("destinations = %+v", cfg.Destinations)
	}
	if cfg.Destinations[0].TrunkPrefix != "0" || cfg.Destinations[1].TrunkPrefix != "0" {
		t.Fatalf("destination_trunk_prefix not read into TrunkPrefix: %+v", cfg.Destinations)
	}
	// JSON round-trip keeps TrunkPrefix.
	raw, err := json.Marshal(cfg.Destinations[0])
	if err != nil {
		t.Fatal(err)
	}
	var rt Destination
	if err := json.Unmarshal(raw, &rt); err != nil {
		t.Fatal(err)
	}
	if rt.TrunkPrefix != "0" {
		t.Fatalf("TrunkPrefix lost in JSON round-trip: %+v", rt)
	}
	if got := cfg.Destinations[0].E164(); got != "" {
		t.Errorf("unprefixed non-NANP trunk-prefixed E164 = %q, want \"\" (no fabricated country code)", got)
	}
	if got := cfg.Destinations[1].E164(); got != "+442079460000" {
		t.Errorf("prefix 44 + area 20 + number E164 = %q, want +442079460000 (trunk 0 never used as E.164 country code)", got)
	}
}

func TestE164NonNANPAndNANPContracts(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    Destination
		want string
	}{
		{"UK area 20 empty prefix 10-digit area+number (was +12079460000)", Destination{AreaCode: "20", Number: "79460000"}, ""},
		{"UK area 20 empty prefix with trunk 0", Destination{AreaCode: "20", TrunkPrefix: "0", Number: "79460000"}, ""},
		{"3-digit area code with leading zero not NANP", Destination{AreaCode: "030", Number: "1234567"}, ""},
		{"3-digit area code with leading one not NANP", Destination{AreaCode: "123", Number: "5550101"}, ""},
		{"leading-zero country prefix never produces +0 E.164", Destination{Prefix: "0", AreaCode: "20", Number: "79460000"}, ""},
		{"NANP area without prefix still +1 national form", Destination{AreaCode: "216", Number: "5550101"}, "+12165550101"},
		{"NANP trunk 1 and area without prefix", Destination{TrunkPrefix: "1", AreaCode: "216", Number: "5550101"}, "+12165550101"},
		{"NANP 10-digit number already starting with area without prefix", Destination{AreaCode: "216", Number: "2165550101"}, "+12165550101"},
		{"bare 10-digit NANP number without prefix unchanged", Destination{Number: "8025550102"}, "+18025550102"},
		{"plus international Number keeps its country code despite other Prefix/AreaCode", Destination{Number: "+442079460000", Prefix: "1", AreaCode: "20", TrunkPrefix: "0"}, "+442079460000"},
		{"full international non-NANP with prefix unchanged", Destination{Prefix: "49", AreaCode: "30", Number: "123456"}, "+4930123456"},
	} {
		if got := tc.d.E164(); got != tc.want {
			t.Errorf("%s: E164(%+v) = %q, want %q", tc.name, tc.d, got, tc.want)
		}
	}
}
