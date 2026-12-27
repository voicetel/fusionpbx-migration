package runtime_test

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

func runTimeCondition(t *testing.T, field, data string, now time.Time) string {
	t.Helper()
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{
			{
				UUID: "dp-time", DomainUUID: "d1", Name: "time", Context: "public", Order: "10", Enabled: true,
				Details: []model.DialplanDetail{
					{Group: "0", Order: "10", Tag: "condition", Type: field, Data: data, Enabled: true},
					{Group: "0", Order: "20", Tag: "action", Type: "playback", Data: "https://cdn.example/time-hit.wav", Enabled: true},
				},
			},
			{
				UUID: "dp-fallback", DomainUUID: "d1", Name: "fallback", Context: "public", Order: "20", Enabled: true,
				Details: []model.DialplanDetail{
					{Group: "0", Order: "10", Tag: "condition", Type: "", Data: "", Enabled: true},
					{Group: "0", Order: "20", Tag: "action", Type: "playback", Data: "https://cdn.example/fallback-hit.wav", Enabled: true},
				},
			},
		},
	}
	in := runtime.New(cfg)
	in.BaseURL = "https://rt.example.com"
	in.DefaultLocation = time.UTC
	c := &runtime.Call{CallSid: "CA-tc", DomainUUID: "d1", DomainName: "pbx.example.com",
		Context: "public", DestinationNumber: "5000", CallerIDNumber: "+18029886911", Now: now}
	return string(in.RunVoice(c, ""))
}

func TestEmptyDatetimeAttributeMatchesSwitch(t *testing.T) {
	// 2026-12-23 is a Wednesday.
	wed1530 := time.Date(2026, 12, 23, 15, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, field, data string
		now               time.Time
		wantFallback      bool
	}{
		// switch_xml.c std_datetime_check passes non-NULL empty strings to the comparators (no zstr check):
		// switch_dow_cmp("") -> 0, switch_tod_cmp("") -> 0, switch_fulldate_cmp("") -> 0,
		// switch_number_cmp("", val) -> (0 == val).
		{"wday empty", "wday", "", wed1530, true},
		{"time-of-day empty", "time-of-day", "", wed1530, true},
		{"date-time empty", "date-time", "", wed1530, true},
		{"hour empty at 15:30", "hour", "", wed1530, true},
		{"year empty", "year", "", wed1530, true},
		// Controls matching C switch_number_cmp("", val) == (0 == val):
		{"hour empty at midnight", "hour", "", time.Date(2026, 12, 23, 0, 30, 0, 0, time.UTC), false},
		{"minute empty at :00", "minute", "", time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC), false},
		// FS checks zstr() for tz-offset and dst only:
		{"tz-offset empty", "tz-offset", "", wed1530, false},
		{"dst empty", "dst", "", wed1530, false},
		// Non-empty controls:
		{"wday 1-5 on Wednesday", "wday", "1-5", wed1530, false},
		{"wday 6-7 on Wednesday", "wday", "6-7", wed1530, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runTimeCondition(t, tc.field, tc.data, tc.now)
			hit := strings.Contains(got, "https://cdn.example/time-hit.wav")
			if tc.wantFallback && hit {
				t.Fatalf("field %q data %q at %s matched the time condition (%s); switch_xml_std_datetime_check returns fail for it", tc.field, tc.data, tc.now, got)
			}
			if !tc.wantFallback && !hit {
				t.Fatalf("field %q data %q at %s did not match the time condition (%s); switch_xml_std_datetime_check returns pass for it", tc.field, tc.data, tc.now, got)
			}
		})
	}
}
