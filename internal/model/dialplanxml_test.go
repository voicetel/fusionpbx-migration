package model

import "testing"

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
	// A condition with no field attribute defaults to destination_number
	// (mod_dialplan_xml's default).
	if details[0].Type != "destination_number" || details[0].Data != "^1$" {
		t.Errorf("condition default field: %+v", details[0])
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
