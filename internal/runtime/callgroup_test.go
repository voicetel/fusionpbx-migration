package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestCallGroupDestination(t *testing.T) {
	cfg := soundsCfg()
	cfg.Extensions = []model.Extension{
		{DomainUUID: "d1", Extension: "1000", Enabled: true, CallGroup: "sales"},
		{DomainUUID: "d1", Extension: "1001", Enabled: true, CallGroup: "support, Sales"},
		{DomainUUID: "d1", Extension: "1002", Enabled: true, CallGroup: "presales"},
		{DomainUUID: "d1", Extension: "1003", CallGroup: "sales"},
		{DomainUUID: "d2", Extension: "2000", Enabled: true, CallGroup: "sales"},
	}
	run := func(target string) string {
		cfg.Dialplans = []model.Dialplan{dp("in", "public", "10",
			detail("0", "condition", "destination_number", "^2000$", ""),
			detail("0", "action", "bridge", target, ""))}
		return body(rinterp(cfg).RunVoice(destCall("2000"), ""))
	}
	for target, want := range map[string][]string{
		"group/sales@pbx.example.com":   {"1000", "1001"},
		"group/sales":                   {"1000", "1001"},
		"group/sales@other.example.com": {"2000"},
		"group/nobody@pbx.example.com":  nil,
		"group/sales@gone.example.com":  nil,
		"group/@pbx.example.com":        nil,
	} {
		got := run(target)
		for _, x := range []string{"1000", "1001", "1002", "1003", "2000"} {
			member := false
			for _, w := range want {
				member = member || w == x
			}
			if strings.Contains(got, "sip:"+x+"@") != member {
				t.Errorf("%s: extension %s rings: %v, want %v\n%s", target, x, !member, member, got)
			}
		}
		if n := strings.Count(got, "<Dial"); want != nil && n != 1 {
			t.Errorf("%s: %d <Dial>, want one\n%s", target, n, got)
		}
	}
}
