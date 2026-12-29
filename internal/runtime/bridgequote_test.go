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
