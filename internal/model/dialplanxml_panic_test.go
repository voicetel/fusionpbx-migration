package model

import (
	"testing"
)

func TestParseDialplanXMLStrayExpressionDoesNotPanic(t *testing.T) {
	for _, raw := range []string{
		`<expression>^1$</expression>`,
		`<extension><expression>^1$</expression><condition field="a" expression="b"/></extension>`,
	} {
		t.Run(raw, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("ParseDialplanXML(%q) panicked: %v", raw, r)
				}
			}()
			_, _, err := ParseDialplanXML(raw)
			if err == nil {
				t.Fatalf("ParseDialplanXML(%q) returned nil error, want an error for <expression> outside a condition", raw)
			}
		})
	}
}

func TestBuildSurvivesStrayExpressionInDialplanXML(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("model Build panicked on dialplan_xml with stray <expression> instead of falling back to detail rows: %v", r)
		}
	}()
	cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
		"v_dialplans": {{
			"dialplan_uuid": "dp1", "dialplan_name": "d", "dialplan_xml": `<extension><expression>^1$</expression><condition field="a" expression="b"/></extension>`,
		}},
		"v_dialplan_details": {{
			"dialplan_detail_uuid": "x1", "dialplan_uuid": "dp1", "dialplan_detail_tag": "condition",
			"dialplan_detail_type": "destination_number", "dialplan_detail_data": "^9$", "dialplan_detail_group": "0",
		}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Dialplans) != 1 || len(cfg.Dialplans[0].Details) == 0 || cfg.Dialplans[0].Details[0].Data != "^9$" {
		t.Fatalf("expected fallback to v_dialplan_details rows, got %+v", cfg.Dialplans)
	}
}

func TestNestedOrDuplicateExpressionDoesNotRewriteCondition(t *testing.T) {
	t.Run("inside action", func(t *testing.T) {
		d, _, err := ParseDialplanXML(`<extension><condition field="destination_number" expression="^orig$"><action application="set" data="x=1"><expression>^evil$</expression></action></condition></extension>`)
		if err == nil && (len(d) == 0 || d[0].Data != "^orig$") {
			t.Fatalf("condition regex rewritten by <expression> inside <action>: details=%+v (switch_xml_child only reads direct children)", d)
		}
	})
	t.Run("duplicate child", func(t *testing.T) {
		d, _, err := ParseDialplanXML(`<extension><condition field="destination_number" expression="^attr$"><expression>^first$</expression><expression>^second$</expression></condition></extension>`)
		if err == nil && (len(d) == 0 || d[0].Data != "^first$") {
			t.Fatalf("second <expression> overwrote first: details=%+v (switch_xml_child returns the first child)", d)
		}
	})
}
