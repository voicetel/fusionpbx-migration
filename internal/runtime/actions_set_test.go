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

func TestTextCallerIDIsNotPresented(t *testing.T) {
	for value, want := range map[string]string{
		"_undef_":      "",
		"Unknown":      "",
		"anonymous":    `callerId="anonymous"`,
		"+12165550101": `callerId="+12165550101"`,
	} {
		t.Run(value, func(t *testing.T) {
			cfg := rcfg(dp("p", "public", "10",
				detail("0", "condition", "destination_number", "^500$", ""),
				detail("0", "action", "set", "effective_caller_id_number="+value, ""),
				detail("0", "action", "bridge", "sofia/gateway/gw/+18025550102", "")))
			got := body(rinterp(cfg).RunVoice(destCall("500"), ""))
			if !strings.Contains(got, "<Dial") || !strings.Contains(got, "18025550102") {
				t.Fatalf("no dial: %s", got)
			}
			if want == "" && strings.Contains(got, "callerId=") || !strings.Contains(got, want) {
				t.Errorf("got %s, want %q", got, want)
			}
		})
	}
}
