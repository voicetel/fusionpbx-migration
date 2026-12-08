package runtime

import (
	"log"
	"math"
	"strconv"
	"strings"
	"time"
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
	if data == "" {
		// An empty attribute is ignored by FS (zstr check) → treated as pass.
		return true
	}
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
		return fulldateCmp(data, now)
	case "tz-offset":
		// FS: attribute matches when tz-offset == the current gmtoff in hours.
		n, err := strconv.Atoi(strings.TrimSpace(data))
		if err != nil {
			log.Printf("[fusion-runtime] tz-offset %q is not a number; treating as no-match", data)
			return false
		}
		_, off := now.Zone()
		return n == off/3600
	case "dst":
		// FS: tm_isdst > 0 && switch_true(attr). Go exposes no tm_isdst; the
		// best portable equivalent is comparing the current offset with the
		// standard-time offset observed in January for the same location.
		want := fsTrue(data)
		_, janOff := time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, now.Location()).Zone()
		_, curOff := now.Zone()
		isDST := curOff > janOff
		return isDST == want
	}
	log.Printf("[fusion-runtime] unhandled time field %q; treating as no-match", field)
	return false
}

// fsTrue mirrors FreeSWITCH's switch_true: "true", "yes", "on", "enabled",
// "1" (and any leading prefix thereof, case-insensitive) are true.
func fsTrue(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, t := range []string{"true", "yes", "on", "enabled", "1"} {
		if strings.HasPrefix(t, s) && s != "" {
			return true
		}
	}
	return false
}

// numberCmp ports switch_number_cmp: exp is a comma-separated list of numbers
// or ranges ("a-b"). A reversed range (a > b) wraps, e.g. "22-6" matches
// 22,23,0..6. Matching stops at the first malformed token (returns false).
func numberCmp(exp string, val int) bool {
	for exp != "" {
		a, rest, ok := parseLeadingInt(exp)
		if !ok {
			return false
		}
		if strings.HasPrefix(rest, "-") {
			b, rest2, ok := parseLeadingInt(rest[1:])
			if !ok {
				return false
			}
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
	return false
}

// parseLeadingInt mirrors strtol's leading-integer behavior: optional
// whitespace, optional sign, digits. Reports ok=false when no digits.
func parseLeadingInt(s string) (int, string, bool) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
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
		return 0, s, false
	}
	n, err := strconv.Atoi(s[i:k])
	if err != nil {
		return 0, s, false
	}
	return n, s[k:], true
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
		start, ok := parseFSDate(startS, ts.Location())
		if !ok {
			log.Printf("[fusion-runtime] parse error for date time range start %q", startS)
			continue
		}
		end, ok := parseFSDate(endS, ts.Location())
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

// fsDateLayouts are the datetime string forms switch_str_time accepts in
// practice (FusionPBX stores "YYYY-MM-DD HH:MM:SS").
var fsDateLayouts = []string{
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
	"2006-01-02",
	"2006/01/02 15:04:05",
	"2006/01/02",
}

func parseFSDate(s string, loc *time.Location) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range fsDateLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// strftimeFieldPattern recognizes the legacy hand-written condition field
// ${strftime(FMT)} (FreeSWITCH expands it to the formatted current time and
// then regex-matches the expression against it).
func expandStrftimeField(field string, now time.Time) (string, bool) {
	if !strings.HasPrefix(field, "${strftime(") || !strings.HasSuffix(field, ")}") {
		return "", false
	}
	fmtStr := field[len("${strftime(") : len(field)-2]
	return cStrftime(now, fmtStr), true
}

// cStrftime formats t with the common C strftime specifiers. Only the
// specifiers seen in FusionPBX dialplans are supported; unknown ones are left
// verbatim (FS would substitute them, but they do not occur in practice).
func cStrftime(t time.Time, format string) string {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		if format[i] != '%' || i+1 >= len(format) {
			b.WriteByte(format[i])
			continue
		}
		i++
		switch format[i] {
		case 'Y':
			b.WriteString(t.Format("2006"))
		case 'y':
			b.WriteString(t.Format("06"))
		case 'm':
			b.WriteString(t.Format("01"))
		case 'd':
			b.WriteString(t.Format("02"))
		case 'e':
			b.WriteString(strconv.Itoa(t.Day()))
		case 'H':
			b.WriteString(t.Format("15"))
		case 'I':
			b.WriteString(t.Format("03"))
		case 'M':
			b.WriteString(t.Format("04"))
		case 'S':
			b.WriteString(t.Format("05"))
		case 'p':
			b.WriteString(t.Format("PM"))
		case 'j':
			b.WriteString(strconv.Itoa(t.YearDay()))
		case 'w':
			b.WriteString(strconv.Itoa(int(t.Weekday()))) // 0 = Sunday
		case 'u':
			wd := int(t.Weekday())
			if wd == 0 {
				wd = 7
			}
			b.WriteString(strconv.Itoa(wd))
		case 'a':
			b.WriteString(t.Format("Mon"))
		case 'A':
			b.WriteString(t.Format("Monday"))
		case 'b', 'h':
			b.WriteString(t.Format("Jan"))
		case 'B':
			b.WriteString(t.Format("January"))
		case 'Z':
			name, _ := t.Zone()
			b.WriteString(name)
		case 's':
			b.WriteString(strconv.FormatInt(t.Unix(), 10))
		case '%':
			b.WriteByte('%')
		default:
			b.WriteByte('%')
			b.WriteByte(format[i])
		}
	}
	return b.String()
}
