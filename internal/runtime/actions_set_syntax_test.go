package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// setSyntaxConfig sets a domain fallback for foo and applies actions before
// playing ${foo}.
func setSyntaxConfig(actions ...string) *model.Config {
	rows := []model.DialplanDetail{detail("0", "condition", "destination_number", "^500$", "")}
	for _, a := range actions {
		app := "set"
		if rest, ok := strings.CutPrefix(a, "export "); ok {
			app, a = "export", rest
		}
		rows = append(rows, detail("0", "action", app, a, ""))
	}
	rows = append(rows, detail("0", "action", "playback", "http://cdn/${foo}.wav", ""))
	cfg := rcfg(dp("p", "public", "10", rows...))
	cfg.Domains[0].Settings = map[string]string{"foo": "domainval"}
	return cfg
}

func TestSetSeparatorSyntaxMatchesFreeSWITCH(t *testing.T) {
	for name, tc := range map[string]struct {
		actions []string
		want    string
	}{
		"set comma":                   {[]string{"foo,bar"}, "bar"},
		"set bare name removes":       {[]string{"foo=hello", "foo"}, "domainval"},
		"set empty name is a no-op":   {[]string{"foo=hello", "=bar"}, "hello"},
		"export comma does not split": {[]string{"export foo,bar"}, "domainval"},
		"export bare name removes":    {[]string{"foo=hello", "export foo"}, "domainval"},
		"export nolocal: keeps foo":   {[]string{"foo=hello", "export nolocal:foo=bar"}, "hello"},
		"export _nolocal_ keeps foo":  {[]string{"foo=hello", "export _nolocal_foo=bar"}, "hello"},
	} {
		t.Run(name, func(t *testing.T) {
			got := body(rinterp(setSyntaxConfig(tc.actions...)).RunVoice(destCall("500"), ""))
			if want := "http://cdn/" + tc.want + ".wav"; !strings.Contains(got, want) {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}
