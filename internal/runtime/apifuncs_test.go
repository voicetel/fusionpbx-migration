package runtime

import (
	"strings"
	"testing"
	"time"
)

func TestAPIFunctions(t *testing.T) {
	v := NewVars(map[string]string{"n": "18025550102", "word": "sales team"}, nil, nil)
	now := time.Date(2026, time.July, 8, 13, 5, 7, 0, time.UTC)
	v.strftimeTZ = func(args string) string { return apiStrftimeTZ(args, now.In(time.FixedZone("", 7200))) }
	for expr, want := range map[string]string{
		`${regex(${n}|^1(\d{10})$|%1)}`:                "8025550102",
		`${regex(${n}|^1(\d{3})|+%1-%0)}`:              "+802-1802",
		`${regex(${n}|^1\d{10}$)}`:                     "true",
		`${regex(${n}|^2)}`:                            "false",
		`${regex(${n}|^2|%1)}`:                         "18025550102",
		`${regex(${n}|^2|%1|n)}`:                       "",
		`${regex(${n}|^2|%1|b)}`:                       "false",
		`${regex(m:~${n}~^(1|44)~%1)}`:                 "1",
		`${regex(SALES|/^sales$/i)}`:                   "true",
		`${regex(x)}`:                                  "-ERR",
		`${regex(x|(?!y))}`:                            "true",
		`${regex(aa|^(a)\1$)}`:                         "true",
		`${regex(|^$)}`:                                "true",
		`${cond(5 > 3 ? yes : no)}`:                    "yes",
		`${cond(5 < 3 ? yes : no)}`:                    "no",
		`${cond(5 < 3 ? yes)}`:                         "",
		`${cond(05 == 5 ? yes : no)}`:                  "yes",
		`${cond(1.5 >= 1.5 ? 'a : b' : no)}`:           "a : b",
		`${cond(abc == abd ? yes : no)}`:               "no",
		`${cond(abc != abd ? yes : no)}`:               "yes",
		`${cond('${word}' == 'sales team' ? 1 : 2)}`:   "1",
		`${cond('' == '' ? 1 : 2)}`:                    "1",
		`${cond(abc == 3 ? yes : no)}`:                 "yes", // a text counts as its length
		`${cond(5 <= 3 yes : no)}`:                     "-ERR",
		`${cond(5 = 5 ? yes : no)}`:                    "-ERR",
		`${cond(5)}`:                                   "-ERR",
		`${cond('5 == 5 ? 1 : 2)}`:                     "-ERR",
		`${strftime_tz(America/New_York %H%M)}`:        "0905",
		`${strftime_tz(America/New_York 86400|%F %H)}`: "1970-01-01 19",
		`${strftime_tz( %H%M)}`:                        "1305",
		`${strftime_tz(Europe/Berlin)}`:                "2026-07-08 15:05:07",
		`${strftime_tz(Nowhere/Land %H)}`:              "-ERR Invalid timezone/format",
	} {
		if got := v.Expand(expr); got != want {
			t.Errorf("%s = %q, want %q", expr, got, want)
		}
	}
}

func TestSeparate(t *testing.T) {
	for in, want := range map[string]string{
		"a|b|c|d":    "a/b/c|d",
		" a | b ":    "a/b",
		"'a|b'|c":    "a|b/c",
		`a\|b|\d\\n`: `a|b/\d\n`,
		"a||c":       "a//c",
		"it's|b":     "it's/b",
		"a|":         "a",
		"":           "",
	} {
		if got := strings.Join(separate(in, '|', 3), "/"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
