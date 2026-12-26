package runtime

import (
	"strings"
	"testing"
)

func TestSubstituteCaptures(t *testing.T) {
	caps := []string{"0", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for data, want := range map[string]string{
		"$1 XML ${domain_name}": "a XML ${domain_name}",
		"${1}5":                 "a5",
		"$10":                   "j",
		"$11x":                  "x",
		"$$1":                   "$a",
		"$${1x} ${a} $":         "$${1x} ${a} $",
	} {
		if got := substituteCaptures(data, caps); got != want {
			t.Errorf("%s: %q, want %q", data, got, want)
		}
	}
	if got := substituteCaptures("x$1", nil); got != "x" {
		t.Errorf("without captures: %q", got)
	}
}

func TestExpressionForms(t *testing.T) {
	for _, expr := range []string{`/^SALES$/i`, `_sa[a-z]es`, `/^${wanted}$/i`} {
		cfg := rcfg(dp("p", "public", "10",
			detail("0", "action", "set", "wanted=Sales", ""),
			detail("1", "condition", "destination_number", expr, ""),
			detail("1", "action", "bridge", "user/1001@pbx.example.com", "")))
		cfg.Dialplans[0].Details[0].Inline = true
		if got := body(rinterp(cfg).RunVoice(destCall("sales"), "")); !strings.Contains(got, "sip:1001@") {
			t.Errorf("%s does not match: %s", expr, got)
		}
	}
}
