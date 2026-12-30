package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func translations() []model.NumberTranslation {
	return []model.NumberTranslation{
		{Name: "US", Enabled: true, Rules: []model.TranslationRule{
			{Regex: `^(?=x).$`, Replace: "matched"}, // PCRE lookahead
			{Regex: `^(\d{7})$`, Replace: "1${areacode}$1"},
			{Regex: `^(\d{3})(\d{7})$`, Replace: "1$1$2"},
			{Regex: `^(\d+)$`, Replace: "last"},
			{Regex: `^\+$`, Replace: ""},
		}},
		{Name: "off", Rules: []model.TranslationRule{{Regex: `.*`, Replace: "1"}}},
	}
}

func TestTranslateAPI(t *testing.T) {
	sn := buildSnapshot(&model.Config{NumberTranslations: translations()})
	v := NewVars(map[string]string{"areacode": "216", "n": "5550101"}, nil, nil)
	v.translations = sn.translations
	for in, want := range map[string]string{
		"${translate(${n} US)}":        "12165550101",
		"${translate 2165550101 US}":   "12165550101",
		"${translate(5550101)}":        "12165550101", // US is the default profile
		"${translate(911 US)}":         "last",
		"${translate(x US)}":           "matched",
		"x${translate(abc US)}":        "x", // no rule matches
		"x${translate(5550101 off)}":   "x", // disabled
		"x${translate(5550101 other)}": "x",
	} {
		if got := v.Expand(in); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
	if got, ok := v.translate("+ US"); got != "" || !ok {
		t.Errorf("an empty replacement is a result: %q, %v", got, ok)
	}
}

func TestTranslateApplication(t *testing.T) {
	run := func(number string) string {
		cfg := rcfg(dp("out", "public", "10",
			detail("0", "condition", "destination_number", "^9(.+)$", ""),
			detail("0", "action", "set", "translated=stale", ""),
			detail("0", "action", "translate", "$1 US", ""),
			detail("0", "action", "playback", "http://cdn/got-${translated}.wav", "")))
		cfg.NumberTranslations = translations()
		out, err := rinterp(cfg).Handle(Request{Endpoint: EndpointVoice, Call: destCall(number)})
		if err != nil {
			t.Fatal(err)
		}
		return body(out)
	}
	if got := run("92165550101"); !strings.Contains(got, "got-12165550101.wav") {
		t.Errorf("translated: %s", got)
	}
	if got := run("9abc"); !strings.Contains(got, "got-.wav") {
		t.Errorf("without a result the variable is removed: %s", got)
	}
}
