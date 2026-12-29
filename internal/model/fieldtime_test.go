package model_test

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

const fieldAndTime = `<extension name="x"><condition field="destination_number" expression="^100$" hour="9-17" wday="2-6">` +
	`<action application="hangup"/></condition></extension>`

func TestFieldAndTimeWarning(t *testing.T) {
	for raw, want := range map[string]int{
		fieldAndTime: 1,
		`<extension name="x"><condition field="destination_number" expression="^100$"/><condition hour="9-17"><action application="hangup"/></condition></extension>`: 0,
	} {
		n := 0
		for _, w := range buildEditorRegexConfig(t, raw, nil).Warnings {
			if strings.Contains(w.Detail, "both a field and a time") {
				n++
			}
		}
		if n != want {
			t.Errorf("%d warnings, want %d, for %s", n, want, raw)
		}
	}
}

func TestFieldAndTimeRows(t *testing.T) {
	details, _, err := model.ParseDialplanXML(fieldAndTime)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range details[:3] {
		if d.Tag != "condition" || d.Regex != model.FieldOrTime {
			t.Errorf("row %+v is not marked %q", d, model.FieldOrTime)
		}
	}
	for _, raw := range []string{
		`<extension><condition field="a" expression="b" hour="9"><condition field="c" expression="d"/></condition></extension>`,
		`<extension><condition field="a" expression="b"><condition field="c" expression="d" hour="9"/></condition></extension>`,
		`<extension><condition field="a" expression="b" hour="9"><regex field="c" expression="d"/></condition></extension>`,
	} {
		if _, _, err := model.ParseDialplanXML(raw); err == nil {
			t.Errorf("no error for %s", raw)
		}
	}
}
