package runtime

import (
	"log"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-strftime"

	"fusionpbx-migration/internal/model"
)

// Time-condition evaluation, ported from FreeSWITCH v1.11.4
// switch_xml_std_datetime_check (src/switch_xml.c) and its helpers
// switch_number_cmp / switch_dow_cmp / switch_tod_cmp / switch_fulldate_cmp
// (src/switch_utils.c). FusionPBX renders time-condition detail rows (types
// year, mon, mday, wday, hour, minute, minute-of-day, mweek, week, yday,
// time-of-day) as attributes on a <condition> element; mod_dialplan_xml ANDs
// every present attribute. Our group model ANDs the rows individually, which
// is equivalent.

// timeFields is the set of condition types FreeSWITCH treats as datetime
// attributes (the list resources/switch.php renders, plus date-time,
// tz-offset and dst which std_datetime_check also accepts).
var timeFields = map[string]bool{
	"year": true, "yday": true, "mon": true, "mday": true,
	"week": true, "mweek": true, "wday": true,
	"hour": true, "minute": true, "minute-of-day": true,
	"time-of-day": true, "date-time": true,
	"tz-offset": true, "dst": true,
}

// isTimeField reports whether a condition type is a FreeSWITCH datetime
// attribute rather than a channel field.
func isTimeField(field string) bool { return timeFields[field] }

// timeFieldMatch evaluates one datetime attribute against now, replicating
// switch_xml_std_datetime_check's per-attribute branches exactly (including
// its quirks: minute-of-day adds 1 to the minute; week is yday/7+1).
func timeFieldMatch(field, data string, now time.Time) bool {
	return timeFieldMatchAt(field, data, now, now)
}

// timeFieldMatchAt is timeFieldMatch with the call's zone (now, already in
// the call's time zone) and the switch server's zone (serverNow) apart:
// FreeSWITCH's switch_str_time reads date-time strings and dst in the
// server's zone while the other attributes follow the call's.
func timeFieldMatchAt(field, data string, now, serverNow time.Time) bool {
	switch field {
	case "year":
		return numberCmp(data, now.Year())
	case "yday":
		return numberCmp(data, now.YearDay())
	case "mon":
		return numberCmp(data, int(now.Month()))
	case "mday":
		return numberCmp(data, now.Day())
	case "week":
		// FS: tm_yday is 0-based; Go YearDay() is 1-based.
		return numberCmp(data, (now.YearDay()-1)/7+1)
	case "mweek":
		// FS: firstdow = (7 - (mday - (wday+1)) % 7) % 7; test = ceil((mday+firstdow)/7).
		// Go's % truncates toward zero like C's, so the expression ports directly.
		wday := int(now.Weekday()) // 0 = Sunday, same as tm_wday
		mday := now.Day()
		firstdow := (7 - (mday-(wday+1))%7) % 7
		return numberCmp(data, int(math.Ceil(float64(mday+firstdow)/7.0)))
	case "wday":
		// FS: test = tm_wday + 1 (sun=1 … sat=7), matched by switch_dow_cmp.
		return dowCmp(data, int(now.Weekday())+1)
	case "hour":
		return numberCmp(data, now.Hour())
	case "minute":
		return numberCmp(data, now.Minute())
	case "minute-of-day":
		// FS quirk: test = (tm_hour * 60) + (tm_min + 1).
		return numberCmp(data, now.Hour()*60+now.Minute()+1)
	case "time-of-day":
		// FS: seconds since midnight, compared by switch_tod_cmp.
		return todCmp(data, now.Hour()*3600+now.Minute()*60+now.Second())
	case "date-time":
		return fulldateCmp(data, serverNow)
	case "tz-offset":
		// Only tz-offset and dst are guarded by zstr() in switch_xml_std_datetime_check.
		// An empty or unparsable value leaves loffset at eoffset and therefore
		// passes; a number is truncated by atoi and compared with the call's
		// current offset in whole hours.
		if data == "" || !fsIsNumber(data) {
			return true
		}
		n, _ := strtolPrefix(data)
		_, off := now.Zone()
		return n == off/3600
	case "dst":
		if data == "" {
			return true // ignored by zstr() in switch_xml_std_datetime_check
		}
		// FS: tm_isdst > 0 && switch_true(attr), so dst="false" never matches.
		// FS reads tm_isdst in the switch's server zone (--default-tz guesses
		// it; without it the call's zone is used, as before).
		return serverNow.IsDST() && fsTrue(data)
	}
	// Every other attribute reaches its comparator even when data is "" (the C
	// check tests only that the attribute is non-NULL, not !zstr()).
	log.Printf("[fusion-runtime] unhandled time field %q; treating as no-match", field)
	return false
}

// fsIsNumber ports switch_is_number: an optional leading sign followed only
// by digits and dots. (A sign or dot with no digits still counts as a number
// there; atoi reads it as 0.)
func fsIsNumber(s string) bool {
	if s != "" && (s[0] == '-' || s[0] == '+') {
		s = s[1:]
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '.' && (s[i] < '0' || s[i] > '9') {
			return false
		}
	}
	return true
}

// fsTrue is FreeSWITCH's switch_true.
func fsTrue(s string) bool {
	switch strings.ToLower(s) {
	case "yes", "on", "true", "t", "enabled", "active", "allow":
		return true
	}
	n, err := strconv.ParseFloat(s, 64)
	return err == nil && int(n) != 0
}

// numberCmp ports switch_number_cmp (src/switch_utils.c): exp is a
// comma-separated list of numbers or ranges ("a-b") read with strtol, so a
// token with no leading number is a = 0 (e.g. "" and "abc" match val 0, and an
// empty token after a trailing comma is also compared). A reversed range
// (a > b) wraps, e.g. "22-6" matches 22,23,0..6. After each token, a non-comma
// ends the loop with no match.
func numberCmp(exp string, val int) bool {
	for {
		a, rest := strtolPrefix(exp)
		if strings.HasPrefix(rest, "-") {
			b, rest2 := strtolPrefix(rest[1:])
			rest = rest2
			if a <= b {
				if val >= a && val <= b {
					return true
				}
			} else if val >= a || val <= b {
				return true
			}
		} else if a == val {
			return true
		}
		if !strings.HasPrefix(rest, ",") {
			return false
		}
		exp = rest[1:]
	}
}

// strtolPrefix reads C's `int a = strtol(s, &s, 10)` on 64-bit Linux: strtol reads a
// 64-bit long (saturating to LONG_MAX/LONG_MIN on overflow) and stores it in a
// 32-bit int (no digits → 0 and rest = s).
func strtolPrefix(s string) (int, string) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == '\v' || s[i] == '\f') {
		i++
	}
	j := i
	if j < len(s) && (s[j] == '-' || s[j] == '+') {
		j++
	}
	k := j
	for k < len(s) && s[k] >= '0' && s[k] <= '9' {
		k++
	}
	if k == j {
		return 0, s
	}
	n, _ := strconv.ParseInt(s[i:k], 10, 64) // on ErrRange ParseInt returns LONG_MAX/LONG_MIN
	return int(int32(n)), s[k:]              // #nosec G115 -- deliberate C int truncation of strtol's 64-bit long
}

// dowNames mirrors FreeSWITCH's DOW table: sun=1 … sat=7.
var dowNames = [7]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// dowCmp ports switch_dow_cmp: exp is a comma-separated list of day tokens
// (single digits 1-7 or three-letter names, case-insensitive) and ranges
// joined by "-". Ranges wrap (fri-mon). val is sun=1 … sat=7.
func dowCmp(exp string, val int) bool {
	const (
		dowEOF    = -1
		dowHyphen = -3
		dowComma  = -4
		dowErr    = -5
	)
	readToken := func(s string) (tok int, rest string) {
		if s == "" {
			return dowEOF, s
		}
		switch s[0] {
		case '-':
			return dowHyphen, s[1:]
		case ',':
			return dowComma, s[1:]
		}
		if s[0] >= '1' && s[0] <= '7' {
			return int(s[0] - '0'), s[1:]
		}
		// Three-letter name match, case-insensitive (strncasecmp 3 chars).
		if len(s) >= 3 {
			pre := strings.ToLower(s[:3])
			for x, name := range dowNames {
				if name == pre {
					return x + 1, s[3:]
				}
			}
		}
		return dowErr, s
	}

	prev, rangeStart := dowEOF, dowEOF
	p := exp
	for {
		cur, rest := readToken(p)
		if cur == dowEOF {
			break
		}
		p = rest
		switch cur {
		case dowComma:
			cur = dowEOF // reset state, as in FS
		case dowHyphen:
			rangeStart = prev
		case dowErr:
			log.Printf("[fusion-runtime] parse error in wday expression %q at %q; treating as no-match", exp, p)
			return false
		default:
			if rangeStart != dowEOF {
				if rangeStart <= cur {
					if val >= rangeStart && val <= cur {
						return true
					}
				} else if val >= rangeStart || val <= cur {
					return true
				}
				rangeStart = dowEOF
			} else if val == cur {
				return true
			}
		}
		prev = cur
	}
	return false
}

// todCmp ports switch_tod_cmp: exp is a comma-separated list of
// "HH:MM[:SS]-HH:MM[:SS]" ranges; val is seconds since midnight. Ranges are
// inclusive on both ends and wrap when start > end.
func todCmp(exp string, val int) bool {
	for _, part := range strings.Split(exp, ",") {
		start, end, ok := splitTodRange(part)
		if !ok {
			continue // FS: malformed ranges are skipped
		}
		if start <= end {
			if val >= start && val <= end {
				return true
			}
		} else if val >= start || val <= end {
			return true
		}
	}
	return false
}

func splitTodRange(part string) (int, int, bool) {
	dash := strings.Index(part, "-")
	if dash < 0 {
		return 0, 0, false
	}
	start, ok := todSeconds(part[:dash])
	if !ok {
		return 0, 0, false
	}
	end, ok := todSeconds(part[dash+1:])
	if !ok {
		return 0, 0, false
	}
	return start, end, true
}

// todSeconds parses "HH:MM" or "HH:MM:SS" into seconds since midnight.
func todSeconds(s string) (int, bool) {
	f := strings.Split(strings.TrimSpace(s), ":")
	if len(f) < 2 || len(f) > 3 {
		return 0, false
	}
	h, err1 := strconv.Atoi(f[0])
	m, err2 := strconv.Atoi(f[1])
	sec := 0
	if len(f) == 3 {
		sec, err2 = strconv.Atoi(f[2])
	}
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return h*3600 + m*60 + sec, true
}

// fulldateCmp ports switch_fulldate_cmp: exp is a comma-separated list of
// "start~end" datetime pairs; matches when start <= ts && end > ts.
func fulldateCmp(exp string, ts time.Time) bool {
	for _, part := range strings.Split(exp, ",") {
		startS, endS, ok := strings.Cut(part, "~")
		if !ok {
			continue
		}
		start, ok := parseFSDateAt(startS, ts)
		if !ok {
			log.Printf("[fusion-runtime] parse error for date time range start %q", startS)
			continue
		}
		end, ok := parseFSDateAt(endS, ts)
		if !ok {
			log.Printf("[fusion-runtime] parse error for date time range end %q", endS)
			continue
		}
		if !start.IsZero() && !end.IsZero() &&
			(start.Before(ts) || start.Equal(ts)) && end.After(ts) {
			return true
		}
	}
	return false
}

// switch_str_time's three patterns (src/switch_utils.c in FreeSWITCH
// v1.11.4): a hyphenated date with optional time, the compact
// YYYYMMDDHHMMSS form, and a time-only form based on the current server date.
var (
	fsHyphenDatePattern  = regexp.MustCompile(`^(\d+)-(\d+)-(\d+)\s*(\d*):?(\d*):?(\d*)`)
	fsCompactDatePattern = regexp.MustCompile(`^(\d{4})(\d{2})(\d{2})(\d{2})(\d{2})(\d{2})`)
	fsTimeOnlyPattern    = regexp.MustCompile(`^(\d*):?(\d*):?(\d*)$`)
)

// parseFSDate parses a date-time condition value against the current server
// date, for callers that have only a location.
func parseFSDate(s string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.Local
	}
	return parseFSDateAt(s, time.Now().In(loc))
}

// parseFSDateAt parses a date-time condition value using base's date for the
// time-only form. It reproduces switch_str_time: hyphenated dates use any
// digit width and optional time, compact values are 14 digits, and a bare
// time (including "9" and ":30") takes the current server date and midnight by
// default. Slash dates are not accepted.
func parseFSDateAt(s string, base time.Time) (time.Time, bool) {
	s = strings.TrimSpace(s)
	loc := base.Location()

	// A bare 14-digit run also matches the time-only pattern; in this
	// runtime it is the compact date form, not an enormous hour.
	if len(s) == 14 && allDigits(s) {
		if match := fsCompactDatePattern.FindStringSubmatch(s); match != nil {
			return fsDateParts(match, loc)
		}
	}

	if match := fsTimeOnlyPattern.FindStringSubmatch(s); match != nil {
		hour, okHour := fsAtoi(match[1])
		minute, okMinute := fsAtoi(match[2])
		second, okSecond := fsAtoi(match[3])
		if !okHour || !okMinute || !okSecond {
			return time.Time{}, false
		}
		year, month, day := base.Date()

		return time.Date(year, month, day, hour, minute, second, 0, loc), true
	}

	if match := fsHyphenDatePattern.FindStringSubmatch(s); match != nil {
		return fsDateParts(match, loc)
	}
	if match := fsCompactDatePattern.FindStringSubmatch(s); match != nil {
		return fsDateParts(match, loc)
	}

	return time.Time{}, false
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func fsAtoi(s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

// fsDateParts builds a date from the six capture groups year, month, day,
// hour, minute and second, in the server's time zone (like switch_str_time's
// tm conversion).
func fsDateParts(match []string, loc *time.Location) (time.Time, bool) {
	parts := make([]int, 6)
	for i := range parts {
		n, ok := fsAtoi(match[i+1])
		if !ok {
			return time.Time{}, false
		}
		parts[i] = n
	}

	return time.Date(parts[0], time.Month(parts[1]), parts[2], parts[3], parts[4], parts[5], 0, loc), true
}

// ServerZoneDialplans returns the names of enabled dialplans, sorted, whose
// time conditions FreeSWITCH reads in the switch server's zone, which
// --default-tz stands in for: date-time, dst and ${strftime} always, the
// others when no dialplan gives the call a zone. The runtime warns and the report names them
// when the zone was not given.
func ServerZoneDialplans(cfg *model.Config) []string {
	seen := map[string]bool{}
	var names []string
	for i := range cfg.Dialplans {
		dp := &cfg.Dialplans[i]
		if !dp.Enabled || !needsServerZone(cfg, dp) {
			continue
		}
		name := dp.Name
		if name == "" {
			name = dp.UUID
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// ServerZoneConferences returns the names of enabled conference centers,
// sorted, with a room that opens or closes at a set time, which FusionPBX
// compares with the server's clock.
func ServerZoneConferences(cfg *model.Config) []string {
	var names []string
	for _, c := range cfg.Conferences {
		if c.Enabled && slices.ContainsFunc(c.Rooms, func(r model.ConferenceRoom) bool {
			return r.Enabled && (r.StartDateTime != "" || r.StopDateTime != "")
		}) {
			names = append(names, c.Name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func needsServerZone(cfg *model.Config, dp *model.Dialplan) bool {
	timed := false
	for _, d := range dp.Details {
		if !d.Enabled || d.Tag != "condition" {
			continue
		}
		if strings.Contains(d.Type, "${strftime(") || strings.Contains(d.Type, "${strftime ") {
			return true
		}
		switch field := strings.ToLower(strings.TrimSpace(d.Type)); field {
		case "date-time", "dst":
			return true
		default:
			timed = timed || isTimeField(field)
		}
	}
	return timed && !zoneSet(cfg, dp)
}

// zoneSet reports whether a dialplan gives calls that reach dp a time zone, as
// FusionPBX writes it when the time zone setting is saved: an inline set in
// dp's own context or in one that is served with it.
func zoneSet(cfg *model.Config, dp *model.Dialplan) bool {
	for i := range cfg.Dialplans {
		by := &cfg.Dialplans[i]
		if !by.Enabled || (by.DomainUUID != "" && by.DomainUUID != dp.DomainUUID) || !servedIn(by.Context, dp.Context) {
			continue
		}
		for _, d := range by.Details {
			if !d.Enabled || !d.Inline || d.Tag != "action" || (d.Type != "set" && d.Type != "export") {
				continue
			}
			name, value, _ := strings.Cut(d.Data, "=")
			switch strings.TrimSpace(name) {
			case "timezone", "tod_tz_offset":
				if strings.TrimSpace(value) != "" {
					return true
				}
			}
		}
	}
	return false
}

// apiStrftime is the strftime API: "[<epoch>|]<format>". Like the switch it
// passes over one character after the bar, unless the format starts there.
func apiStrftime(args string, now time.Time) string {
	format := args
	if epoch, rest, ok := strings.Cut(args, "|"); ok {
		now = time.Unix(int64(atoiOr(strings.TrimSpace(epoch), 0)), 0).In(now.Location())
		if format = rest; rest != "" && rest[0] != '%' {
			format = rest[1:]
		}
	}
	if format == "" {
		format = "%Y-%m-%d %T"
	}
	return strftime.Format(format, now)
}
