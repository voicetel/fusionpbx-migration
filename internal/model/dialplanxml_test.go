package model

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// callFlowXML is the exact dialplan_xml shape call_flow_edit.php generates at
// the baseline commit (4.4.0-baseline, lines 171-183): two conditions, no
// v_dialplan_details rows. Values substituted: name "After Hours Flow",
// feature code *7000, extension 9000, uuid cf-dp-1.
const callFlowXML = `<extension name="After Hours Flow" continue="" uuid="cf-dp-1">
	<condition field="destination_number" expression="^(?:flow\+)?\*7000$" break="on-true">
		<action application="answer" data=""/>
		<action application="sleep" data="200"/>
		<action application="set" data="feature_code=true"/>
		<action application="set" data="call_flow_uuid=cf-1"/>
		<action application="lua" data="call_flow.lua"/>
	</condition>
	<condition field="destination_number" expression="^9000$">
		<action application="set" data="call_flow_uuid=cf-1"/>
		<action application="lua" data="call_flow.lua"/>
	</condition>
</extension>
`

func TestParseDialplanXML_CallFlowGenerated(t *testing.T) {
	details, cont, err := ParseDialplanXML(callFlowXML)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cont {
		t.Fatal(`continue="" must not set the continue flag`)
	}
	want := []DialplanDetail{
		{Group: "0", Order: "10", Tag: "condition", Type: "destination_number", Data: `^(?:flow\+)?\*7000$`, BreakOn: "on-true", Enabled: true},
		{Group: "0", Order: "20", Tag: "action", Type: "answer", Data: "", Enabled: true},
		{Group: "0", Order: "30", Tag: "action", Type: "sleep", Data: "200", Enabled: true},
		{Group: "0", Order: "40", Tag: "action", Type: "set", Data: "feature_code=true", Enabled: true},
		{Group: "0", Order: "50", Tag: "action", Type: "set", Data: "call_flow_uuid=cf-1", Enabled: true},
		{Group: "0", Order: "60", Tag: "action", Type: "lua", Data: "call_flow.lua", Enabled: true},
		{Group: "1", Order: "10", Tag: "condition", Type: "destination_number", Data: `^9000$`, Enabled: true},
		{Group: "1", Order: "20", Tag: "action", Type: "set", Data: "call_flow_uuid=cf-1", Enabled: true},
		{Group: "1", Order: "30", Tag: "action", Type: "lua", Data: "call_flow.lua", Enabled: true},
	}
	if len(details) != len(want) {
		t.Fatalf("got %d details, want %d: %+v", len(details), len(want), details)
	}
	for i := range want {
		if details[i] != want[i] {
			t.Errorf("detail %d:\n got %+v\nwant %+v", i, details[i], want[i])
		}
	}
}

func TestParseDialplanXML_ContinueAndDefaults(t *testing.T) {
	raw := `<extension name="x" continue="true">
	<condition expression="^1$">
		<action application="set" data="inline_var=1" inline="true"/>
		<anti-action application="hangup" data=""/>
	</condition>
</extension>`
	details, cont, err := ParseDialplanXML(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !cont {
		t.Fatal(`continue="true" must set the continue flag`)
	}
	if len(details) != 3 {
		t.Fatalf("got %d details: %+v", len(details), details)
	}
	// A condition with no field attribute passes, whatever its expression
	// (mod_dialplan_xml's "Absolute Condition").
	if details[0].Tag != "condition" || details[0].Type != "" || details[0].Data != "" {
		t.Errorf("condition without a field: %+v", details[0])
	}
	if details[0].BreakOn != "" {
		t.Errorf("no break attribute must stay empty, got %q", details[0].BreakOn)
	}
	if !details[1].Inline || details[1].Tag != "action" {
		t.Errorf("inline attr lost: %+v", details[1])
	}
	if details[2].Tag != "anti-action" || details[2].Type != "hangup" {
		t.Errorf("anti-action row: %+v", details[2])
	}
}

func TestParseDialplanXML_Errors(t *testing.T) {
	if _, _, err := ParseDialplanXML(`<extension><action application="answer"/></extension>`); err == nil {
		t.Error("action outside condition must error")
	}
	if _, _, err := ParseDialplanXML(`<extension name="empty"></extension>`); err == nil {
		t.Error("extension with no condition must error")
	}
	if _, _, err := ParseDialplanXML(`<extension><condition expression="^1$"`); err == nil {
		t.Error("malformed XML must error")
	}
}

func TestParseDialplanXML_BlankFieldAndEnabledAttribute(t *testing.T) {
	details, _, err := ParseDialplanXML(`<extension enabled="false"><condition field="" expression="^$" enabled="false">` +
		`<action application="set" data="a=b" enabled="false"/></condition></extension>`)
	if err != nil {
		t.Fatal(err)
	}
	if len(details) != 2 || details[0].Type != blankField || details[0].Data != "^$" {
		t.Fatalf("details = %+v", details)
	}
	for _, d := range details {
		if !d.Enabled {
			t.Errorf("FreeSWITCH runs %+v", d)
		}
	}
}

// FusionPBX's XML editor changes dialplan_xml and not the detail rows; the
// switch follows the XML.
func TestBuildPrefersDialplanXML(t *testing.T) {
	const xml = `<extension name="x" continue="true"><condition field="destination_number" expression="^200$"><action application="transfer" data="201 XML default"/></condition></extension>`
	detail := func(dp, tag, typ, data, group string) map[string]string {
		return map[string]string{"dialplan_detail_uuid": dp + tag, "dialplan_uuid": dp, "dialplan_detail_tag": tag,
			"dialplan_detail_type": typ, "dialplan_detail_data": data, "dialplan_detail_group": group}
	}
	cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
		"v_dialplans": {
			{"dialplan_uuid": "edited", "dialplan_name": "edited", "dialplan_continue": "false", "dialplan_xml": xml},
			{"dialplan_uuid": "broken", "dialplan_name": "broken", "dialplan_xml": "<extension><condition"},
			{"dialplan_uuid": "empty", "dialplan_name": "empty"},
			{"dialplan_uuid": "tc", "dialplan_name": "tc", "dialplan_xml": `<extension><condition wday="2-6"><action application="transfer" data="1 XML d"/></condition><condition field="" expression=""><action application="transfer" data="2 XML d"/></condition></extension>`},
		},
		"v_dialplan_details": {
			detail("edited", "condition", "destination_number", "^100$", "0"),
			detail("broken", "condition", "destination_number", "^300$", "0"),
			detail("empty", "condition", "destination_number", "^400$", "0"),
			detail("tc", "condition", "wday", "2-6", "500"),
			detail("tc", "action", "transfer", "2 XML d", "999"),
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Dialplan{}
	for _, dp := range cfg.Dialplans {
		got[dp.Name] = dp
	}
	for name, want := range map[string]string{"edited": "^200$", "broken": "^300$", "empty": "^400$"} {
		if ds := got[name].Details; len(ds) == 0 || ds[0].Data != want {
			t.Errorf("%s: details = %+v, want %s first", name, ds, want)
		}
	}
	if !got["edited"].Continue {
		t.Error("the XML's continue attribute was not used")
	}
	if len(cfg.Warnings) != 1 || cfg.Warnings[0].ObjectID != "broken" {
		t.Errorf("warnings = %+v", cfg.Warnings)
	}
	if len(cfg.TimeConds) != 1 || cfg.TimeConds[0].FalseDestData != "2 XML d" {
		t.Errorf("time conditions = %+v", cfg.TimeConds)
	}
}

// What mod_dialplan_xml reads besides the attributes FusionPBX writes.
func TestParseDialplanXML_HandWritten(t *testing.T) {
	details, cont, err := ParseDialplanXML(`<extension continue="yes">
  <condition field="destination_number" expression="^1$">
    <expression><![CDATA[^(100)$]]></expression>
    <action application="set" data="a=0">a=$1</action>
    <action application="playback" data="beep.wav" loop="2"/>
    <action application="answer" loop="0"/>
    <condition field="caller_id_number" expression="^200$">
      <action application="set" data="b=1" inline="1"/>
    </condition>
    <action application="hangup"/>
  </condition>
  <condition regex="any">
    <regex field="caller_id_name"><expression>Bob</expression></regex>
    <regex wday="2-6"/>
  </condition>
</extension>`)
	if err != nil || !cont {
		t.Fatalf("continue %v, err %v", cont, err)
	}
	var got []string
	for _, d := range details {
		got = append(got, strings.Join([]string{d.Group, d.Tag, d.Type, d.Data}, " "))
	}
	want := []string{
		"0 condition destination_number ^(100)$",
		"0 action set a=$1",
		"0 action playback beep.wav",
		"0 action playback beep.wav",
		"1 condition caller_id_number ^200$",
		"1 action set b=1",
		"0 action hangup ",
		"2 condition  ",
		"2 condition caller_id_name Bob",
		"2 condition wday 2-6",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if !details[5].Inline {
		t.Error(`inline="1" is true for the switch`)
	}
}

func TestParseDialplanXML_Unsupported(t *testing.T) {
	for _, raw := range []string{
		`<extension><condition break="never"><condition field="a" expression="b"/></condition></extension>`,
		`<extension><condition><condition field="a" expression="b" break="never"/></condition></extension>`,
		`<extension><condition><condition field="a" expression="b"><anti-action application="hangup"/></condition></condition></extension>`,
		`<extension><condition><condition require-nested="false"/></condition></extension>`,
		`<extension><condition regex="any"><regex expression="b"/></condition></extension>`,
	} {
		if _, _, err := ParseDialplanXML(raw); err == nil {
			t.Errorf("%s: the rows cannot hold it, want an error", raw)
		}
	}
}

func TestBuildSeveralExtensionsInOneDialplan(t *testing.T) {
	const first = `<extension name="a" continue="true"><condition field="destination_number" expression="^1$"><action application="answer"/></condition></extension>`
	const second = "\n<!-- <extension> --><extension name=\"é\"><condition field=\"destination_number\" expression=\"^2$\"><action application=\"hangup\"/></condition></extension>"
	const never = `<extension name="none"/>`
	for name, tc := range map[string]struct {
		xml  string
		want string // expression and continue of each dialplan
	}{
		"one":               {first, "^1$ true"},
		"two":               {first + second, "^1$ true, ^2$ false"},
		"wrapped":           {"<include>" + second + first + "</include>", "^2$ false, ^1$ true"},
		"without condition": {never + second, "^2$ false"},
	} {
		cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
			"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
			"v_dialplans": {
				{"dialplan_uuid": "dp", "domain_uuid": "d1", "dialplan_name": "x", "dialplan_context": "example.com", "dialplan_order": "100", "hostname": "pbx1", "dialplan_xml": tc.xml},
			},
		}))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, dp := range cfg.Dialplans {
			if dp.UUID != "dp" || dp.Context != "example.com" || dp.Order != "100" || !dp.Enabled || len(dp.Details) != 2 {
				t.Errorf("%s: %+v", name, dp)
				continue
			}
			got = append(got, dp.Details[0].Data+" "+strconv.FormatBool(dp.Continue))
		}
		if s := strings.Join(got, ", "); s != tc.want {
			t.Errorf("%s: %q, want %q", name, s, tc.want)
		}
		if len(cfg.Warnings) != 1 {
			t.Errorf("%s: warnings %+v, want the one about the server", name, cfg.Warnings)
		}
	}

	// Nothing that can match, or one that cannot be read, is no dialplan.
	for _, raw := range []string{never + never, first + `<extension><action application="answer"/></extension>`, first + "<extension>"} {
		cfg, err := Build(snapshot(t, "5.0", map[string][]map[string]string{
			"v_domains":   {{"domain_uuid": "d1", "domain_name": "example.com"}},
			"v_dialplans": {{"dialplan_uuid": "dp", "domain_uuid": "d1", "dialplan_xml": raw}},
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Dialplans) != 0 || len(cfg.Unmapped) != 1 {
			t.Errorf("%s: %+v, unmapped %+v", raw, cfg.Dialplans, cfg.Unmapped)
		}
	}
}
