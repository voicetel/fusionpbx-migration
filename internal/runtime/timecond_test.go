package runtime

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// at builds a fixed local time for the semantic checks below.
func at(y int, mo time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, mo, d, h, mi, s, 0, time.Local)
}

func TestIsTimeField(t *testing.T) {
	for _, f := range []string{"year", "mon", "mday", "wday", "hour", "minute",
		"minute-of-day", "date-time", "yday", "week", "mweek", "time-of-day",
		"tz-offset", "dst"} {
		if !isTimeField(f) {
			t.Errorf("isTimeField(%q) = false, want true", f)
		}
	}
	for _, f := range []string{"destination_number", "context", "caller_id_number", "weekday"} {
		if isTimeField(f) {
			t.Errorf("isTimeField(%q) = true, want false", f)
		}
	}
}

func TestNumberCmp(t *testing.T) {
	cases := []struct {
		exp  string
		val  int
		want bool
	}{
		{"5", 5, true},
		{"5", 6, false},
		{"1,3,5", 3, true},
		{"1,3,5", 4, false},
		{"10-20", 15, true},
		{"10-20", 10, true},
		{"10-20", 20, true},
		{"10-20", 21, false},
		// Reversed range wraps (FS switch_number_cmp).
		{"22-6", 23, true},
		{"22-6", 0, true},
		{"22-6", 6, true},
		{"22-6", 22, true},
		{"22-6", 7, false},
		{"22-6", 21, false},
		// Mixed list.
		{"3,10-12", 11, true},
		{"3,10-12", 4, false},
		// C strtol semantics (verified against switch_number_cmp in switch_utils.c):
		// a token with no digits is a = 0, and the loop ends only on a non-comma.
		{"abc", 1, false},
		{"abc", 0, true},
		{"5-", 5, true},  // range 5-0 (reversed, wraps): val >= 5 || val <= 0
		{"5-", 6, true},  // same range, 6 >= 5
		{"5-", 2, false}, // same range, 2 is outside 5..0 and 0 != 2
		{"5-", 0, true},  // val <= b (0 <= 0)
		{"", 5, false},
		{"", 0, true},
		{" ", 0, true},
		{"1,abc", 0, true},
		{"1,abc", 1, true},
		{"1,abc", 2, false},
		{"1,,2", 0, true},
		{"1,,2", 3, false},
		{"-5", -5, true},
		{"-5", 5, false},
	}
	for _, c := range cases {
		if got := numberCmp(c.exp, c.val); got != c.want {
			t.Errorf("numberCmp(%q, %d) = %v, want %v", c.exp, c.val, got, c.want)
		}
	}
}

func TestTimeFieldMinuteOfDayQuirk(t *testing.T) {
	// FS: test = (tm_hour * 60) + (tm_min + 1). At 09:30 that is 571, not 570.
	now := at(2026, time.December, 8, 9, 30, 0)
	if !timeFieldMatch("minute-of-day", "571", now) {
		t.Error("minute-of-day 571 should match 09:30 (FS +1 quirk)")
	}
	if timeFieldMatch("minute-of-day", "570", now) {
		t.Error("minute-of-day 570 should NOT match 09:30 (FS +1 quirk)")
	}
	// The range form used by FusionPBX presets (start/stop × 60):
	// 08:00-17:00 stored as 480-1020 contains 571.
	if !timeFieldMatch("minute-of-day", "480-1020", now) {
		t.Error("minute-of-day 480-1020 should contain 09:30")
	}
}

func TestTimeFieldSimple(t *testing.T) {
	now := at(2026, time.March, 15, 14, 45, 30) // a Sunday; YearDay = 74
	cases := []struct {
		field, data string
		want        bool
	}{
		{"year", "2026", true},
		{"year", "2025", false},
		{"mon", "3", true},
		{"mon", "1-6", true},
		{"mday", "15", true},
		{"mday", "16", false},
		{"yday", "74", true},
		{"hour", "14", true},
		{"hour", "9-17", true},
		{"hour", "15-23", false},
		{"minute", "45", true},
		// week = (yday-1)/7 + 1 = 73/7+1 = 11.
		{"week", "11", true},
		{"week", "10", false},
		// wday: Sunday → FS val 1.
		{"wday", "1", true},
		{"wday", "sun", true},
		{"wday", "7", false},
		{"wday", "mon-fri", false},
		{"wday", "fri-mon", true}, // wrap
		// mon="" is NOT zstr-ignored by FS (only tz-offset and dst are):
		// switch_number_cmp("", month) tests 0 == month, which never matches.
		{"mon", "", false},
		{"tz-offset", "", true},
		{"dst", "", true},
	}
	for _, c := range cases {
		if got := timeFieldMatch(c.field, c.data, now); got != c.want {
			t.Errorf("timeFieldMatch(%q, %q) = %v, want %v", c.field, c.data, got, c.want)
		}
	}
}

func TestTimeFieldMWeek(t *testing.T) {
	// FS: firstdow = (7 - (mday - (wday+1)) % 7) % 7; mweek = ceil((mday+firstdow)/7).
	// 2026-12-08 is a Tuesday (wday=2), mday=8:
	//   firstdow = (7 - (8 - 3) % 7) % 7 = (7 - 5) % 7 = 2
	//   mweek    = ceil((8 + 2) / 7)    = ceil(1.43)   = 2
	now := at(2026, time.December, 8, 12, 0, 0)
	if now.Weekday() != time.Tuesday {
		t.Fatalf("fixture drifted: 2026-12-08 is %s, want Tuesday", now.Weekday())
	}
	if !timeFieldMatch("mweek", "2", now) {
		t.Error("mweek 2 should match 2026-12-08")
	}
	if timeFieldMatch("mweek", "1", now) {
		t.Error("mweek 1 should not match 2026-12-08")
	}
}

func TestDowCmp(t *testing.T) {
	cases := []struct {
		exp  string
		val  int // sun=1 … sat=7
		want bool
	}{
		{"1", 1, true},
		{"1", 2, false},
		{"sun", 1, true},
		{"SUN", 1, true},
		{"sat", 7, true},
		{"2-6", 3, true},  // mon-fri
		{"2-6", 1, false}, // sunday outside
		{"2-6", 7, false}, // saturday outside
		{"6-2", 7, true},  // fri-mon wraps: 6,7,1,2
		{"6-2", 3, false},
		{"2,4,6", 4, true},
		{"2,4,6", 5, false},
		{"mon-fri", 2, true},
		{"mon-fri", 1, false},
		{"bogus", 1, false},
	}
	for _, c := range cases {
		if got := dowCmp(c.exp, c.val); got != c.want {
			t.Errorf("dowCmp(%q, %d) = %v, want %v", c.exp, c.val, got, c.want)
		}
	}
}

func TestTodCmp(t *testing.T) {
	cases := []struct {
		exp  string
		val  int // seconds since midnight
		want bool
	}{
		{"08:00:00-17:00:00", 9 * 3600, true},
		{"08:00:00-17:00:00", 18 * 3600, false},
		// Inclusive on both ends.
		{"08:00:00-17:00:00", 8 * 3600, true},
		{"08:00:00-17:00:00", 17 * 3600, true},
		// HH:MM without seconds.
		{"08:00-17:00", 9*3600 + 30*60, true},
		// Wrapping range (overnight).
		{"22:00:00-06:00:00", 23 * 3600, true},
		{"22:00:00-06:00:00", 2 * 3600, true},
		{"22:00:00-06:00:00", 12 * 3600, false},
		// Comma list; malformed parts skipped.
		{"08:00:00-12:00:00,13:00:00-17:00:00", 14 * 3600, true},
		{"08:00:00-12:00:00,13:00:00-17:00:00", 12*3600 + 30*60, false},
		{"junk,08:00:00-17:00:00", 9 * 3600, true},
		{"junk", 9 * 3600, false},
	}
	for _, c := range cases {
		if got := todCmp(c.exp, c.val); got != c.want {
			t.Errorf("todCmp(%q, %d) = %v, want %v", c.exp, c.val, got, c.want)
		}
	}
}

func TestFulldateCmp(t *testing.T) {
	now := at(2026, time.December, 8, 12, 0, 0)
	cases := []struct {
		exp  string
		want bool
	}{
		// Match iff start <= ts && end > ts.
		{"2026-12-01 00:00:00~2026-12-31 23:59:59", true},
		{"2026-12-08 12:00:00~2026-12-09 00:00:00", true},  // start == ts
		{"2026-12-07 00:00:00~2026-12-08 12:00:00", false}, // end == ts (exclusive)
		{"2027-01-01 00:00:00~2027-12-31 00:00:00", false},
		// Unpadded hyphenated dates, compact dates and time-only ranges.
		{"2026-12-8 11:59~2026-12-8 12:01", true},
		{"2026-12-7 0:00~2026-12-8 0:00", false},
		{"20261208000000~20261209000000", true},
		{"20261207000000~20261208000000", false},
		{"11:00~13:00", true},
		{"11:00~12:00", false},
		{"12:00~12:01", true},
		{"9~10", false},
		{"2026/12/01~2026/12/31", false},
		{"2026/12/08 00:00:00~2026/12/09 00:00:00", false},
		// Comma-separated pairs; malformed skipped.
		{"junk~junk,2026-12-08 00:00:00~2026-12-09 00:00:00", true},
		{"junk", false},
	}
	for _, c := range cases {
		if got := fulldateCmp(c.exp, now); got != c.want {
			t.Errorf("fulldateCmp(%q) = %v, want %v", c.exp, got, c.want)
		}
	}
}

func TestParseFSDateForms(t *testing.T) {
	base := at(2026, time.December, 8, 12, 0, 0)
	cases := []struct {
		name string
		in   string
		want time.Time
		ok   bool
	}{
		{"hyphen full", "2026-07-01 12:30:45", at(2026, time.July, 1, 12, 30, 45), true},
		{"hyphen unpadded", "2026-7-1 8:05", at(2026, time.July, 1, 8, 5, 0), true},
		{"hyphen date only", "2026-07-01", at(2026, time.July, 1, 0, 0, 0), true},
		{"compact", "20260701123045", at(2026, time.July, 1, 12, 30, 45), true},
		{"time with minutes", "12:30", at(2026, time.December, 8, 12, 30, 0), true},
		{"time hour only", "9", at(2026, time.December, 8, 9, 0, 0), true},
		{"time leading colon", ":30", at(2026, time.December, 8, 0, 30, 0), true},
		{"time full", "12:30:45", at(2026, time.December, 8, 12, 30, 45), true},
		{"slash date rejected", "2026/07/01", time.Time{}, false},
		{"slash date time rejected", "2026/07/01 12:00:00", time.Time{}, false},
		{"fourteen non-digits rejected", "2026/07/011200", time.Time{}, false},
		{"overflow date rejected", "9999999999999999999999-1-1", time.Time{}, false},
		{"overflow time rejected", "9999999999999999999999", time.Time{}, false},
		{"unparseable rejected", "junk", time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseFSDateAt(tc.in, base)
			if ok != tc.ok {
				t.Fatalf("parseFSDateAt(%q) ok=%v, want %v (got %v)", tc.in, ok, tc.ok, got)
			}
			if ok && !got.Equal(tc.want) {
				t.Errorf("parseFSDateAt(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	if got, ok := parseFSDate("2026-07-01", time.UTC); !ok || !got.Equal(time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("parseFSDate valid = %v, %v", got, ok)
	}
	if _, ok := parseFSDate("2026/07/01", time.UTC); ok {
		t.Error("parseFSDate accepted a slash date")
	}
}

func TestFsTrue(t *testing.T) {
	for _, s := range []string{"true", "TRUE", "yes", "on", "enabled", "1", "t", "Active", "allow", "12"} {
		if !fsTrue(s) {
			t.Errorf("fsTrue(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"false", "no", "off", "0", "", "yessir"} {
		if fsTrue(s) {
			t.Errorf("fsTrue(%q) = true, want false", s)
		}
	}
}

func TestStrftime(t *testing.T) {
	now := time.Date(2026, time.February, 8, 9, 5, 7, 0, time.UTC) // a Sunday
	for args, want := range map[string]string{
		"%H":                "09",
		"%Y-%m-%d":          "2026-02-08",
		"%w%u":              "07",
		"%j":                "039",
		"%e":                " 8",
		"%F %T":             "2026-02-08 09:05:07",
		"%D %R":             "02/08/26 09:05",
		"%U %W %V":          "06 05 06",
		"%k%l":              " 9 9",
		"%%":                "%",
		"":                  "2026-02-08 09:05:07",
		"86400|%Y-%m-%d":    "1970-01-02",
		"86400| %Y-%m-%d":   "1970-01-02",
		"0|":                "1970-01-01 00:00:00",
		"no specifier here": "no specifier here",
	} {
		if got := apiStrftime(args, now); got != want {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}

// Conditions on the time, in the forms that are not datetime attributes.
func TestStrftimeConditions(t *testing.T) {
	for _, field := range []string{"${strftime(%H)}${strftime(%M)}", "${strftime(%H%M)}", "${strftime %H%M}"} {
		cfg := rcfg(dp("p", "public", "10", detail("0", "condition", field, "^0905$", ""),
			detail("0", "action", "bridge", "user/1001@pbx.example.com", "")))
		cfg.Domains[0].Settings = map[string]string{"timezone": "America/New_York"}
		c := destCall("500")
		c.Now = time.Date(2026, time.February, 8, 14, 5, 7, 0, time.UTC)
		if got := body(rinterp(cfg).RunVoice(c, "")); !strings.Contains(got, "sip:1001@") {
			t.Errorf("%s does not match: %s", field, got)
		}
	}
}

func TestTimeFieldTZAndDST(t *testing.T) {
	ny := func() *time.Location {
		l, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Skipf("no tzdata: %v", err)
		}
		return l
	}()
	summer := time.Date(2026, time.July, 1, 12, 0, 0, 0, ny)
	winter := time.Date(2026, time.January, 1, 12, 0, 0, 0, ny)

	if !timeFieldMatch("tz-offset", "-4", summer) {
		t.Error("tz-offset -4 should match NY in July")
	}
	if timeFieldMatch("tz-offset", "-5", summer) {
		t.Error("tz-offset -5 should not match NY in July")
	}
	if !timeFieldMatch("tz-offset", "-5", winter) {
		t.Error("tz-offset -5 should match NY in January")
	}
	for _, tc := range []struct {
		data string
		want bool
	}{
		// switch_is_number rejects these, so switch_xml_std_datetime_check
		// leaves loffset at eoffset and the attribute passes.
		{"bogus", true},
		{" 1", true},
		{"1 ", true},
		{"-4x", true},
		// Valid switch_is_number tokens are truncated by atoi.
		{"-4.5", true},
		{"-4.9", true},
		{"-.5", false}, // 0 != -4
		{"-0", false},
		{"+-4", true}, // not a number -> ignored
	} {
		if got := timeFieldMatch("tz-offset", tc.data, summer); got != tc.want {
			t.Errorf("tz-offset %q in NY summer = %v, want %v", tc.data, got, tc.want)
		}
	}
	// atoi reads a sign or dot without digits as 0, which matches UTC.
	utc := time.Date(2026, time.July, 1, 12, 0, 0, 0, time.UTC)
	for _, data := range []string{".", "+", "-", ".5", "+0", "0.9"} {
		if !timeFieldMatch("tz-offset", data, utc) {
			t.Errorf("tz-offset %q in UTC should match (atoi -> 0)", data)
		}
	}
	if timeFieldMatch("tz-offset", "1.5", utc) {
		t.Error("tz-offset 1.5 in UTC should be atoi 1, not match")
	}
}

func TestTimeFieldDST(t *testing.T) {
	for zone, dst := range map[string]struct{ january, july bool }{
		"America/New_York": {july: true},
		"Australia/Sydney": {january: true},
		"Pacific/Auckland": {january: true},
		"America/Phoenix":  {},
		"UTC":              {},
	} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Skipf("no tzdata: %v", err)
		}
		for month, want := range map[time.Month]bool{time.January: dst.january, time.July: dst.july} {
			now := time.Date(2026, month, 1, 12, 0, 0, 0, loc)
			if got := timeFieldMatch("dst", "true", now); got != want {
				t.Errorf("dst=true in %s, %s: %v, want %v", zone, month, got, want)
			}
			if timeFieldMatch("dst", "false", now) {
				t.Errorf("dst=false matched in %s, %s; FreeSWITCH never matches it", zone, month)
			}
		}
	}
	// The hour on both sides of a change: Sydney's clocks go back at 03:00
	// on 5 April 2026.
	sydney, _ := time.LoadLocation("Australia/Sydney")
	change := time.Date(2026, time.April, 4, 16, 0, 0, 0, time.UTC)
	if !timeFieldMatch("dst", "true", change.Add(-time.Second).In(sydney)) || timeFieldMatch("dst", "true", change.In(sydney)) {
		t.Error("dst does not follow the change of the clocks in Sydney")
	}
}

// FreeSWITCH reads date-time (holiday) and dst attributes in the server's
// zone, which --default-tz stands in for; other fields follow the call's.
func TestDateTimeUsesServerZone(t *testing.T) {
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skipf("no tzdata: %v", err)
	}
	cfg := rcfg(dp("holiday", "public", "10",
		detail("0", "condition", "destination_number", "^500$", ""),
		detail("0", "condition", "date-time", "2026-12-25 05:00:00~2026-12-26 05:00:00", ""),
		detail("0", "action", "playback", "http://cdn/holiday.wav", "")))
	cfg.Domains[0].Settings = map[string]string{"domain/time_zone/name": "America/New_York"}
	run := func(now time.Time, server *time.Location) bool {
		in := rinterp(cfg)
		in.ServerLocation = server
		c := destCall("500")
		c.Now = now
		return strings.Contains(body(in.RunVoice(c, "")), "holiday.wav")
	}
	// 06:00Z is 01:00 in New York on the 25th: inside the holiday as written
	// in UTC (FusionPBX saved it converted to the server's zone), outside it
	// when the call's New York zone is used.
	morning := time.Date(2026, time.December, 25, 6, 0, 0, 0, time.UTC)
	if !run(morning, time.UTC) {
		t.Error("--default-tz UTC: 2026-12-25T06:00Z should match the UTC holiday")
	}
	if run(morning, nil) {
		t.Error("without --default-tz the call's New York zone must stay in use")
	}
	// 06:00Z on the 26th is 01:00 on the 26th in New York: outside in UTC,
	// inside when the call's New York zone is used.
	next := time.Date(2026, time.December, 26, 6, 0, 0, 0, time.UTC)
	if run(next, time.UTC) {
		t.Error("--default-tz UTC: 2026-12-26T06:00Z should not match the UTC holiday")
	}
	if !run(next, nil) {
		t.Error("without --default-tz the call's New York zone should match the holiday on the 26th at 01:00")
	}
}

func TestDSTUsesServerZone(t *testing.T) {
	cfg := rcfg(dp("dst", "public", "10",
		detail("0", "condition", "destination_number", "^500$", ""),
		detail("0", "condition", "dst", "true", ""),
		detail("0", "action", "playback", "http://cdn/dst.wav", "")))
	cfg.Domains[0].Settings = map[string]string{"domain/time_zone/name": "America/New_York"}
	c := destCall("500")
	c.Now = time.Date(2026, time.July, 1, 12, 0, 0, 0, time.UTC)
	in := rinterp(cfg)
	// New York is on DST in July; UTC is not. With --default-tz UTC the
	// server's zone says no DST.
	in.ServerLocation = time.UTC
	if strings.Contains(body(in.RunVoice(c, "")), "dst.wav") {
		t.Error("--default-tz UTC: New York's July DST must not match")
	}
	in2 := rinterp(cfg)
	in2.ServerLocation = nil
	if !strings.Contains(body(in2.RunVoice(c, "")), "dst.wav") {
		t.Error("without --default-tz the call's New York zone should match")
	}
}

// FreeSWITCH never sees the time zone setting, which FusionPBX ships as UTC:
// a call whose dialplan sets no timezone follows the server's clock.
func TestHoursUseServerZone(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	set := func(data string) *model.DialplanDetail {
		d := detail("0", "action", "set", data, "")
		d.Inline = true
		return &d
	}
	for _, tc := range []struct {
		name    string
		setting string
		value   string
		set     *model.DialplanDetail
		server  *time.Location
		open    string // of 07:00, 10:00 and 15:00 in New York
	}{
		{"shipped setting, server zone known", "name", "UTC", nil, ny, "-++"},
		{"shipped setting, server zone unknown", "name", "UTC", nil, nil, "++-"},
		{"setting of the new type, server zone unknown", "text", "America/New_York", nil, nil, "-++"},
		{"dialplan zone wins over the server's", "name", "UTC", set("timezone=America/New_York"), time.UTC, "-++"},
		{"offset wins over the server's", "name", "UTC", set("tod_tz_offset=-5"), time.UTC, "-++"},
	} {
		vars := dp("variables", "public", "10")
		vars.Continue = true
		if tc.set != nil {
			vars.Details = append(vars.Details, *tc.set)
		}
		cfg := rcfg(vars, dp("hours", "public", "20",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "condition", "hour", "9-16", ""),
			detail("0", "action", "playback", "http://cdn/open.wav", "")))
		cfg.Domains[0].Settings = map[string]string{"global.domain/time_zone/" + tc.setting: tc.value}
		in := rinterp(cfg)
		in.ServerLocation = tc.server
		got := ""
		for _, hour := range []int{7, 10, 15} {
			c := destCall("500")
			c.Now = time.Date(2026, time.December, 29, hour, 0, 0, 0, ny)
			if strings.Contains(body(in.RunVoice(c, "")), "open.wav") {
				got += "+"
			} else {
				got += "-"
			}
		}
		if got != tc.open {
			t.Errorf("%s: open at 7, 10, 15 = %s, want %s", tc.name, got, tc.open)
		}
	}
}

// mod_dialplan_xml tests tod_tz_offset before timezone.
func TestOffsetBeforeTimezone(t *testing.T) {
	both := dp("variables", "public", "10", detail("0", "action", "set", "timezone=UTC", ""), detail("0", "action", "set", "tod_tz_offset=-5", ""))
	both.Continue = true
	both.Details[0].Inline, both.Details[1].Inline = true, true
	cfg := rcfg(both, dp("hours", "public", "20",
		detail("0", "condition", "hour", "7", ""), detail("0", "action", "playback", "http://cdn/seven.wav", "")))
	c := destCall("500")
	c.Now = time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC)
	if got := body(rinterp(cfg).RunVoice(c, "")); !strings.Contains(got, "seven.wav") {
		t.Errorf("12:00Z with offset -5 is not hour 7: %s", got)
	}
}

func TestServerZoneDialplans(t *testing.T) {
	cfg := rcfg(
		dp("holiday", "public", "10", detail("0", "condition", "date-time", "x", "")),
		dp("legacy-dst", "public", "20", detail("0", "condition", "dst", "true", "")),
		dp("hours", "pbx.example.com", "30", detail("0", "condition", "hour", "9-17", "")),
		dp("off", "public", "40", detail("0", "condition", "date-time", "x", "")),
		dp("plain", "public", "50", detail("0", "condition", "destination_number", "x", "")))
	cfg.Dialplans[3].Enabled = false
	check := func(why, want string) {
		t.Helper()
		if got := strings.Join(ServerZoneDialplans(cfg), " "); got != want {
			t.Errorf("%s: %s, want %s", why, got, want)
		}
	}
	check("no dialplan sets a zone", "holiday hours legacy-dst")
	zone := dp("variables", "${domain_name}", "5", detail("0", "action", "set", "timezone=America/New_York", ""))
	cfg.Dialplans = append(cfg.Dialplans, zone)
	last := &cfg.Dialplans[len(cfg.Dialplans)-1]
	check("set only when the actions run", "holiday hours legacy-dst")
	last.Details[0].Inline = true
	check("zone set", "holiday legacy-dst")
	last.Details[0].Data = "timezone="
	check("empty zone", "holiday hours legacy-dst")
	last.Details[0].Data = "timezone=America/New_York"
	last.DomainUUID = "another"
	check("zone of another domain", "holiday hours legacy-dst")
}

// Room schedules and ${strftime} follow the server's clock, whatever zone the
// dialplan gives the call.
func TestRoomsAndStrftimeUseServerZone(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, zone string
		server     *time.Location
		open       bool // at 09:30 in New York, 14:30 UTC
	}{
		{"server's zone", "", ny, true},
		{"server's zone, not the call's", "UTC", ny, true},
		{"server in UTC, not the call's", "America/New_York", time.UTC, false},
		{"server unknown", "America/New_York", nil, true},
	} {
		vars := dp("variables", "public", "10")
		vars.Continue = true
		if tc.zone != "" {
			set := detail("0", "action", "set", "timezone="+tc.zone, "")
			set.Inline = true
			vars.Details = append(vars.Details, set)
		}
		cfg := rcfg(vars, dp("nine", "public", "20",
			detail("0", "condition", "${strftime(%H)}", "^09$", ""),
			detail("0", "action", "playback", "http://cdn/nine.wav", "")))
		in := rinterp(cfg)
		in.ServerLocation = tc.server
		c := destCall("500")
		c.Now = time.Date(2026, time.December, 29, 9, 30, 0, 0, ny)
		if got := strings.Contains(body(in.RunVoice(c, "")), "nine.wav"); got != tc.open {
			t.Errorf("%s: strftime matches = %v, want %v", tc.name, got, tc.open)
		}

		cfg = rcfg(vars, dp("rooms", "public", "20",
			detail("0", "condition", "destination_number", "^(500)$", ""),
			detail("0", "action", "set", "destination_number=$1", ""),
			detail("0", "action", "set", "pin_number=4321", ""),
			detail("0", "action", "lua", "app.lua conference_center", "")))
		cfg.Conferences = []model.Conference{{UUID: "cc", DomainUUID: cfg.Domains[0].UUID, Name: "rooms", Extension: "500", Enabled: true,
			Rooms: []model.ConferenceRoom{{UUID: "r1", ParticipantPIN: "4321", Enabled: true,
				StartDateTime: "2026-12-29 09:00:00", StopDateTime: "2026-12-29 10:00:00"}}}}
		in = rinterp(cfg)
		in.ServerLocation = tc.server
		if got := strings.Contains(body(in.RunVoice(c, "")), "<Conference"); got != tc.open {
			t.Errorf("%s: room open = %v, want %v", tc.name, got, tc.open)
		}
	}
}

func TestServerZoneConferences(t *testing.T) {
	room := model.ConferenceRoom{Enabled: true, StopDateTime: "2026-12-29 10:00:00"}
	off := room
	off.Enabled = false
	cfg := rcfg(dp("nine", "public", "20", detail("0", "condition", "${strftime(%H)}", "^09$", "")),
		dp("zoned", "public", "30", detail("0", "condition", "${strftime_tz(UTC %H)}", "^09$", "")))
	cfg.Conferences = []model.Conference{
		{Name: "timed", Enabled: true, Rooms: []model.ConferenceRoom{{Enabled: true}, room}},
		{Name: "always", Enabled: true, Rooms: []model.ConferenceRoom{{Enabled: true}, off}},
		{Name: "disabled", Rooms: []model.ConferenceRoom{room}},
	}
	if got := strings.Join(ServerZoneConferences(cfg), " "); got != "timed" {
		t.Errorf("conferences: %s", got)
	}
	if got := strings.Join(ServerZoneDialplans(cfg), " "); got != "nine" {
		t.Errorf("dialplans: %s", got)
	}
}
