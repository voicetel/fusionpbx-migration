package runtime

import (
	"strings"
	"testing"
)

// separate_string_char_delim: an apostrophe opens a quote only when another
// one follows it.
func TestBridgeWithApostropheInName(t *testing.T) {
	for data, want := range map[string]struct {
		sips    int
		timeout string
	}{
		`[origination_caller_id_name=Joe's]user/1000,user/1001`:                      {2, `timeout="55"`},
		`{origination_caller_id_name=Joe's,call_timeout=30,leg_timeout=20}user/1000`: {1, `timeout="15"`},
		`{origination_caller_id_name='Joe, Al',leg_timeout=20}user/1000`:             {1, `timeout="15"`},
	} {
		in := rinterp(rcfg(dp("a", "public", "1",
			detail("0", "condition", "destination_number", "^1$", ""),
			detail("0", "action", "bridge", data, ""),
		)))
		got := body(in.RunVoice(destCall("1"), ""))
		if strings.Count(got, "</Sip>") != want.sips || !strings.Contains(got, want.timeout) || !strings.Contains(got, `callerDisplayName="Jo`) {
			t.Errorf("bridge %s: %s", data, got)
		}
	}
}

// cleanup_separated_string: a backslash takes the meaning from a separator, an
// apostrophe and a backslash; of the apostrophes only pairs are dropped.
func TestBridgeVariableEscapesAndQuotes(t *testing.T) {
	for list, want := range map[string]string{
		`{n=Joe\, Jr,x=1}`:        `Joe, Jr`,
		`[n=Joe\, Jr,x=1]`:        `Joe, Jr`,
		`[^^:n=Joe\: Jr:x=1]`:     `Joe: Jr`,
		`[n=Joe\'s, m=Al's,x=1]`:  `Joe's`,
		`{n='Joe\'s, Al',x=1}`:    `Joe's, Al`,
		`{n=a\\\\b,x=1}`:          `a\b`,
		`{n=^\d+$,x=1}`:           `^\d+$`,
		`{n='Joe,x=1}`:            `'Joe`,
		`{n=O''Brien,x=1}`:        `OBrien`,
		`{n='Joe, Jr' , x = '1'}`: `Joe, Jr`,
		`{n=,x=1}`:                ``,
	} {
		rest, vars := stripVars(list+"user/1000", "{[")
		if rest != "user/1000" || vars["n"] != want || vars["x"] != "1" {
			t.Errorf("%s: %q, %q", list, rest, vars)
		}
	}
	for data, want := range map[string]int{
		`[n=Joe\, Jr]user/1000`:             1,
		`[n=Joe\'s]user/1000,[n=\'x]user/1`: 2,
		`[n=a\\],user/1000`:                 2,
		`[n=a\]user/1000,user/1001`:         2,
	} {
		if got := splitLegs(data); len(got) != want {
			t.Errorf("%s: %q, want %d targets", data, got, want)
		}
	}
}
