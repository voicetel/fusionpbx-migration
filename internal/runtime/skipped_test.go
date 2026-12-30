package runtime

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestSkippedAppLuaCommandsAreNamed(t *testing.T) {
	got := SkippedActions(&model.Config{Dialplans: []model.Dialplan{dp("911", "d", "1",
		detail("0", "action", "lua", "app.lua emergency 1", ""),
		detail("0", "action", "lua", "app.lua custom_one x", ""),
		detail("0", "action", "lua", "app.lua custom_two", ""),
		detail("0", "action", "lua", "own.lua x", ""))}})
	want := []string{"lua app.lua custom_one", "lua app.lua custom_two", "lua app.lua emergency", "lua own.lua"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, w := range want {
		if got[i].Name != w || (got[i].Missing == "a script the runtime does not know") == (w == "lua app.lua emergency") {
			t.Errorf("%d: %+v, want %s", i, got[i], w)
		}
	}
}

func TestSkippedActionsOfOptionsAndDestinations(t *testing.T) {
	cfg := &model.Config{
		IVRMenus: []model.IVRMenu{{Name: "main", Options: []model.IVRMenuOption{
			{Digits: "1", Action: "menu-exec-app", Param: "fifo sales in"},
			{Digits: "2", Action: "menu-exec-app", Param: "transfer 1000 XML d"},
			{Digits: "3", Action: "menu-top"},
			{Digits: "4", Action: "menu-say-phrase", Param: "x"},
			{Digits: "5"},
			{Digits: "6", Action: "phrase", Param: "x"},
		}}},
		CallFlows: []model.CallFlow{{Name: "night", Enabled: true, FirstDestApp: "lua", FirstDestData: "own.lua x",
			AltDestApp: "bridge", AltDestData: "group/sales"}},
		Voicemails: []model.Voicemail{
			{Extension: "1000", Enabled: true, Options: []model.VoicemailOption{
				{Digits: "0", Action: "menu-exec-app", Param: "transfer 1001 XML d"},
				{Digits: "1", Action: "menu-exec-app", Param: "fifo sales in"},
				{Digits: "2", Action: "phrase", Param: "x"}, // record_message.lua does nothing with it
			}},
			{Extension: "1002", Options: []model.VoicemailOption{{Digits: "1", Action: "menu-exec-app", Param: "park"}}},
		},
		RingGroups: []model.RingGroup{{Name: "all"}, {Name: "sales", TimeoutApp: "fifo", TimeoutData: "x in"}},
	}
	var got []string
	for _, s := range SkippedActions(cfg) {
		got = append(got, s.Name+": "+strings.Join(s.UsedBy, ", "))
	}
	want := []string{
		`fifo: IVR menu "main" option "1", ring group "sales" timeout destination, voicemail "1000" option "1"`,
		`lua own.lua: call flow "night" destination`,
		`menu-say-phrase: IVR menu "main" option "4"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestUnresolvedCalls(t *testing.T) {
	first := dp("a", "public", "10",
		detail("0", "condition", "${sofia_contact */${destination_number}@${domain_name}}", "^error", ""),
		detail("0", "condition", "${user_exists id 1 d}", "${group_call(x@y)}", ""),
		detail("0", "action", "set", "x=${regex(${db(select/r/k)}|a|b)} ${strftime(%H)} ${caller_id_number:-10}", ""),
		detail("0", "action", "set", "y=${unclosed(", ""),
		detail("0", "action", "bridge", "${sofia_contact(1000@${domain_name})}", ""),
		detail("0", "action", "fifo", "${fifo_member(x)}", ""))
	off := dp("off", "public", "20", detail("0", "action", "set", "x=${curl(x)}", ""))
	off.Enabled = false
	first.Name = "a"
	cfg := &model.Config{Dialplans: []model.Dialplan{first, off},
		IVRMenus: []model.IVRMenu{{Name: "main", Options: []model.IVRMenuOption{
			{Digits: "1", Action: "menu-exec-app", Param: "transfer ${db(select/r/k)} XML d"}}}}}
	var got []string
	for _, s := range UnresolvedCalls(cfg) {
		got = append(got, s.Name+": "+strings.Join(s.UsedBy, ", "))
	}
	want := []string{`db: IVR menu "main" option "1", dialplan "a"`, `group_call: dialplan "a"`, `sofia_contact: dialplan "a"`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// What the report calls evaluated is.
func TestEvaluatedAPIs(t *testing.T) {
	in := rinterp(rcfg())
	e := in.newExec(in.snap(), &Session{sessionState: sessionState{CallSid: "CA1"}}, destCall("1"), true)
	for name := range evaluatedAPIs {
		args := "a b c"
		switch name {
		case "strepoch":
			args = ""
		case "uuid_record":
			args = "CA1 start x"
		}
		if _, ok := e.vars.api(name, args); !ok {
			t.Errorf("%s is not evaluated", name)
		}
	}
	if _, ok := e.vars.api("db", "1"); ok {
		t.Error("db is evaluated: add it to evaluatedAPIs")
	}
}

// A call flow with Enabled=false never runs its destination (model keeps it
// in Config.CallFlows with Enabled=false; fusion-runtime hangs up in
// actCallFlow), so its skipped apps and unresolved API calls are not
// reported as used by that flow — while an enabled call flow's destination
// still is (#76). StreamedRecordings goes through the same eachAction walk.
func TestDisabledCallFlowDestinationsAreNotReportedAsUsed(t *testing.T) {
	cfg := &model.Config{
		CallFlows: []model.CallFlow{
			{UUID: "cf-off", Name: "night off", Enabled: false,
				FirstDestApp: "fifo", FirstDestData: "offq in",
				AltDestApp: "bridge", AltDestData: "${db(select/r/k)}"},
			{UUID: "cf-stream-off", Name: "stream off", Enabled: false,
				FirstDestApp: "lua", FirstDestData: "streamfile.lua off-prompt.wav"},
			{UUID: "cf-on", Name: "day on", Enabled: true,
				FirstDestApp: "fifo", FirstDestData: "onq in",
				AltDestApp: "lua", AltDestData: "streamfile.lua on-prompt.wav"},
		},
	}

	var fifoUsed []string
	for _, s := range SkippedActions(cfg) {
		if s.Name == "fifo" {
			fifoUsed = append(fifoUsed, s.UsedBy...)
		}
	}
	wantFifo := []string{`call flow "day on" destination`}
	if !slices.Equal(fifoUsed, wantFifo) {
		t.Errorf("SkippedActions fifo UsedBy = %q, want %q (disabled call flow's fifo must not appear)", fifoUsed, wantFifo)
	}

	for _, s := range UnresolvedCalls(cfg) {
		if s.Name == "db" {
			t.Errorf("UnresolvedCalls reported db from disabled call flow: %+v", s)
		}
	}

	streamUsed := StreamedRecordings(cfg)
	wantStream := []string{`call flow "day on" destination`}
	if !slices.Equal(streamUsed, wantStream) {
		t.Errorf("StreamedRecordings = %q, want %q (only the enabled flow plays its prompt)", streamUsed, wantStream)
	}
}

// FusionPBX writes an inbound destination's distinctive ring into its dialplan
// as sip_h_Alert-Info (destination_edit.php).
func TestLostHeaders(t *testing.T) {
	disabled := dp("off", "public", "110", detail("0", "action", "set", "sip_h_X-Off=1", ""))
	disabled.Enabled = false
	cfg := &model.Config{Dialplans: []model.Dialplan{
		dp("did", "public", "100",
			detail("0", "action", "export", "sip_h_Alert-Info=<http://127.0.0.1>;info=ring3", ""),
			detail("0", "action", "export", "nolocal:sip_h_X-Dept=sales", ""),
			detail("0", "action", "set", "SIP_H_Call-Info=answer-after=0", "")),
		dp("local ring", "global", "130",
			detail("0", "anti-action", "set", "sip_h_alert-info=3", ""),
			detail("0", "action", "set", "sip_h_Alert-Info=3", "")),
		dp("nothing lost", "pbx.example.com", "140",
			detail("0", "condition", "${sip_h_X-Seen}", "^1$", ""),
			detail("0", "action", "export", "sip_h_Call-Info=", ""),
			detail("0", "action", "unset", "sip_h_Identity", ""),
			detail("0", "action", "set", "sip_h_Privacy=id", ""),
			detail("0", "action", "set", "sip_h_accountcode=${accountcode}", ""),
			detail("0", "action", "set", "sip_h_=x", ""),
			detail("0", "action", "set", "ringback=${us-ring}", "")),
		disabled,
	}}
	for i := range cfg.Dialplans {
		cfg.Dialplans[i].Name = cfg.Dialplans[i].UUID
	}
	var got []string
	for _, h := range LostHeaders(cfg) {
		got = append(got, h.Name+": "+strings.Join(h.UsedBy, ", "))
	}
	want := []string{
		`Alert-Info: dialplan "did", dialplan "local ring"`,
		`Call-Info: dialplan "did"`,
		`X-Dept: dialplan "did"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// FusionPBX's page-extension dialplan (*8 and an extension): the runtime
// cannot page, and the call ends. docs/mapping-matrix.md says so.
func TestPagingEndsTheCall(t *testing.T) {
	cfg := rcfg(dp("p", "pbx.example.com", "250",
		detail("0", "condition", "destination_number", `^\*8(\d{2,7})$`, ""),
		detail("0", "action", "set", "destinations=$1", ""),
		detail("0", "action", "set", "mute=true", ""),
		detail("0", "action", "lua", "page.lua", "")))
	c := destCall("*81001")
	c.Context = "pbx.example.com"
	if got := body(rinterp(cfg).RunVoice(c, "")); got != "<Response><Hangup/></Response>" {
		t.Errorf("*8: %s", got)
	}
}
