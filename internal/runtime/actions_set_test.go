package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func setTestConfig(actions ...string) *model.Config {
	rows := []model.DialplanDetail{detail("0", "condition", "destination_number", "^500$", "")}
	for _, a := range actions {
		rows = append(rows, detail("0", "action", "set", a, ""))
	}
	rows = append(rows, detail("0", "action", "playback", "http://cdn/${foo}.wav", ""))
	cfg := rcfg(dp("p", "public", "10", rows...))
	cfg.Domains[0].Settings = map[string]string{"foo": "domainval"}
	return cfg
}

func TestSetEmptyClearsAndUndefIsLiteral(t *testing.T) {
	for name, tc := range map[string]struct {
		actions []string
		want    string
	}{
		"empty removes the channel variable": {[]string{"foo=hello", "foo="}, "domainval"},
		"undef is a literal value":           {[]string{"foo=hello", "foo=_undef_"}, "_undef_"},
	} {
		t.Run(name, func(t *testing.T) {
			got := body(rinterp(setTestConfig(tc.actions...)).RunVoice(destCall("500"), ""))
			if want := "http://cdn/" + tc.want + ".wav"; !strings.Contains(got, want) {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}
