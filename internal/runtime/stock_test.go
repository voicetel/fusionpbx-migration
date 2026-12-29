package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// The rows below are FusionPBX's own (app/dialplans/resources/switch/conf/
// dialplan), so that these tests see the syntax real installations have.
const (
	stockUserExists = `<extension name="user_exists" continue="true">
	<condition field="${loopback_leg}" expression="^B$" break="never">
		<action application="set" data="domain_name=${context}" inline="true"/>
	</condition>
	<condition field="" expression="" break="">
		<action application="set" data="user_exists=${user_exists id ${destination_number} ${domain_name}}" inline="true"/>
		<action application="set" data="from_user_exists=${user_exists id ${sip_from_user} ${sip_from_host}}" inline="true"/>
	</condition>
	<condition field="${user_exists}" expression="^true$" break="">
		<action application="set" data="extension_uuid=${user_data ${destination_number}@${domain_name} var extension_uuid}" inline="true"/>
		<action application="set" data="forward_no_answer_enabled=${user_data ${destination_number}@${domain_name} var forward_no_answer_enabled}" inline="true"/>
		<action application="set" data="call_timeout=${user_data ${destination_number}@${domain_name} var call_timeout}" inline="true"/>
		<action application="set" data="user_record=${user_data ${destination_number}@${domain_name} var user_record}" inline="true"/>
	</condition>
</extension>`
	stockFollowMe = `<extension name="follow-me-destinations" continue="false">
	<condition field="${user_exists}" expression="^true$"/>
	<condition field="${user_data ${destination_number}@${domain_name} var follow_me_enabled}" expression="^true$">
		<action application="unset" data="call_timeout" inline="true"/>
		<action application="lua" data="app.lua follow_me"/>
	</condition>
</extension>`
	stockLocalExtension = `<extension name="local_extension" continue="true">
	<condition field="${user_exists}" expression="true">
		<action application="export" data="dialed_extension=${destination_number}" inline="true"/>
		<action application="limit" data="hash ${domain_name} ${destination_number} ${limit_max} ${limit_destination}" inline="false" />
	</condition>
	<condition>
		<action application="set" data="hangup_after_bridge=true"/>
		<action application="set" data="continue_on_fail=true"/>
		<action application="hash" data="insert/${domain_name}-call_return/${dialed_extension}/${caller_id_number}"/>
		<action application="hash" data="insert/${domain_name}-last_dial_ext/${dialed_extension}/${uuid}"/>
		<action application="set" data="called_party_call_group=${user_data(${dialed_extension}@${domain_name} var call_group)}"/>
		<action application="hash" data="insert/${domain_name}-last_dial/${called_party_call_group}/${uuid}"/>
		<action application="export" data="domain_name=${domain_name}"/>
		<action application="bridge" data="user/${destination_number}@${domain_name}"/>
		<action application="lua" data="app.lua failure_handler"/>
	</condition>
</extension>`
)

// stock parses a dialplan as the ingest does.
func stock(t *testing.T, order, xml string) model.Dialplan {
	t.Helper()
	details, cont, err := model.ParseDialplanXML(xml)
	if err != nil {
		t.Fatal(err)
	}
	return model.Dialplan{UUID: "stock-" + order, Context: "global", Order: order, Enabled: true, Continue: cont, Details: details}
}

// stockCallDirection is 035_call_direction.xml.
const stockCallDirection = `<extension name="call-direction" context="global" continue="true" order="35">
	<condition field="${call_direction}" expression="^$" break="never">
		<action application="export" data="call_direction=local" inline="true"/>
	</condition>
</extension>`

// inbound is what FusionPBX puts before the first action of a public dialplan.
func inbound() model.DialplanDetail {
	return model.DialplanDetail{Group: "0", Tag: "action", Type: "export", Data: "call_direction=inbound", Inline: true, Enabled: true}
}

func stockConfig(t *testing.T) *model.Config {
	cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "890", stockLocalExtension))
	cfg.Extensions[0].Vars["call_timeout"] = "25"
	return cfg
}

// deviceCall is a call from the SIP device of extension 1000, pstnCall one
// from outside that reached the domain's own context.
func deviceCall(cfg *model.Config, dest string) *Call {
	c := destCall(dest)
	c.Context, c.Caller, c.CallerIDNumber = "pbx.example.com", &cfg.Extensions[0], "1000"
	return c
}

func pstnCall(dest string) *Call {
	c := destCall(dest)
	c.Context, c.From, c.CallerIDNumber = "pbx.example.com", "+18025550102", "18025550102"
	return c
}

func TestStockLocalExtension(t *testing.T) {
	cfg := stockConfig(t)
	for name, c := range map[string]*Call{"device": deviceCall(cfg, "1000"), "PSTN": pstnCall("1000")} {
		got := body(rinterp(cfg).RunVoice(c, ""))
		if !strings.Contains(got, "<Sip>sip:1000@pbx.example.com</Sip>") || !strings.Contains(got, `timeout="20"`) {
			t.Errorf("%s: extension not rung with its call_timeout: %s", name, got)
		}
	}
	if got := body(rinterp(cfg).RunVoice(pstnCall("4000"), "")); strings.Contains(got, "<Dial") {
		t.Errorf("an extension that does not exist was dialed: %s", got)
	}
}

func TestVarsExpandForms(t *testing.T) {
	x := &model.Extension{UUID: "x-1", Extension: "1000", NumberAlias: "5000", Vars: map[string]string{"call_timeout": "25"}}
	v := NewVars(map[string]string{
		"dest": "1000", "domain_name": "pbx.example.com", "num": "18025550102",
		"outer": "<${dest}>", "loop": "${loop}", "which": "dest",
	}, nil, nil)
	v.directory = func(user, domain string) *model.Extension {
		if domain == "pbx.example.com" && (user == "1000" || user == "5000") {
			return x
		}
		return nil
	}
	for in, want := range map[string]string{
		"${user_exists id ${dest} ${domain_name}}":              "true",
		"${user_exists(id ${dest} ${domain_name})}":             "true",
		"${user_exists id 1009 ${domain_name}}":                 "false",
		"${user_exists id ${dest} ${unset}}":                    "false",
		"${user_data ${dest}@${domain_name} var call_timeout}s": "25s",
		"${user_data(${dest}@${domain_name} var Call_Timeout)}": "25",
		"${user_data ${dest} var extension_uuid}":               "x-1",
		"${user_data 5000@${domain_name} attr id}":              "1000",
		"${user_data 1000@${domain_name} attr number-alias}":    "5000",
		"${user_data 1000@${domain_name} param password}":       "",
		"${user_data 1009@${domain_name} var call_timeout}":     "",
		"a ${outer} b": "a <1000> b",
		"${${which}}":  "1000",
		"${num:1}/${num:0:4}/${num:-4}/${num:1:3}/${num:20}":      "8025550102/1802/0102/802/",
		"${hash(select/${domain_name}/x)}":                        "${hash(select/pbx.example.com/x)}",
		"${sofia_contact */${dest}@${domain_name}}":               "sofia/internal/1000%pbx.example.com",
		"${sofia_contact(1009@${domain_name})}":                   "error/user_not_registered",
		"${group_call(sales)}":                                    "group/sales@pbx.example.com",
		"${unset}|$${dest}|cost $5|${open":                        "|1000|cost $5|${open",
		"{absolute_codec_string=PCMU}user/${dest}@${domain_name}": "{absolute_codec_string=PCMU}user/1000@pbx.example.com",
	} {
		if got := v.Expand(in); got != want {
			t.Errorf("Expand(%q) = %q, want %q", in, got, want)
		}
	}
	v.Expand("${loop}") // must return
}

func TestVariablesInConditionExpressions(t *testing.T) {
	cfg := rcfg(dp("p", "pbx.example.com", "10",
		detail("0", "condition", "destination_number", `^\Q${caller_id_number}\E$`, ""),
		detail("0", "action", "playback", "http://cdn/own.wav", "")))
	if got := body(rinterp(cfg).RunVoice(deviceCall(cfg, "1000"), "")); !strings.Contains(got, "own.wav") {
		t.Errorf("own number: %s", got)
	}
	if got := body(rinterp(cfg).RunVoice(deviceCall(cfg, "1001"), "")); strings.Contains(got, "own.wav") {
		t.Errorf("another number: %s", got)
	}
}

func TestCallerVariables(t *testing.T) {
	cfg := rcfg(stock(t, "10", stockUserExists), stock(t, "50", `<extension name="user_record">
	<condition field="${from_user_exists}" expression="^true$" break="never">
		<action application="set" data="from_user_record=${user_data ${sip_from_user}@${sip_from_host} var user_record}" inline="true"/>
	</condition>
	<condition field="destination_number" expression="^(.*)$">
		<action application="playback" data="http://cdn/${from_user_exists}-${from_user_record}-${username}-${user_name}-${sip_from_host}-${sip_req_user}.wav"/>
	</condition>
</extension>`))
	cfg.Extensions[0].Vars["user_record"] = "all"
	foreign := pstnCall("1001")
	foreign.From = "sip:1000@elsewhere.example.net" // same user, not ours
	foreign.CallerIDNumber = "1000"
	for name, tc := range map[string]struct {
		call *Call
		want string
	}{
		"device":  {deviceCall(cfg, "1001"), "true-all-1000-1000-pbx.example.com-1001"},
		"PSTN":    {pstnCall("1001"), "false--18025550102---1001"},
		"foreign": {foreign, "false--1000--elsewhere.example.net-1001"},
	} {
		if got := body(rinterp(cfg).RunVoice(tc.call, "")); !strings.Contains(got, "http://cdn/"+tc.want+".wav") {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

const (
	stockExtensionToVoicemail = `<extension name="extension-to-voicemail">
	<condition field="${user_exists}" expression="^true$" />
	<condition field="username" expression="^\Q${caller_id_number}\E$" />
	<condition field="destination_number" expression="^\Q${caller_id_number}\E$">
		<action application="answer"/>
		<action application="set" data="voicemail_action=check"/>
		<action application="set" data="voicemail_id=${caller_id_number}"/>
		<action application="set" data="voicemail_profile=default"/>
		<action application="lua" data="app.lua voicemail"/>
	</condition>
</extension>`
	stockSendToVoicemail = `<extension name="send_to_voicemail">
	<condition field="destination_number" expression="^\*99(\d{2,10})$">
		<action application="answer"/>
		<action application="set" data="voicemail_action=save"/>
		<action application="set" data="voicemail_id=$1"/>
		<action application="set" data="send_to_voicemail=true" />
		<action application="lua" data="app.lua voicemail"/>
	</condition>
</extension>`
	stockVmain = `<extension name="vmain">
	<condition field="destination_number" expression="^vmain$|^\*4000$|^\*98$" break="never">
		<action application="set" data="voicemail_action=check"/>
		<action application="set" data="voicemail_authorized=false"/>
		<action application="lua" data="app.lua voicemail"/>
	</condition>
	<condition field="destination_number" expression="^(vmain$|^\*4000$|^\*98|voicemail\+)(\d{2,12})$">
		<action application="set" data="voicemail_action=check"/>
		<action application="set" data="voicemail_id=$2"/>
		<action application="set" data="voicemail_authorized=false"/>
		<action application="lua" data="app.lua voicemail"/>
	</condition>
</extension>`
	stockVmainUser = `<extension name="vmain_user">
	<condition field="destination_number" expression="^\*97$">
		<action application="set" data="voicemail_action=check"/>
		<action application="set" data="voicemail_id=${user_name}"/>
		<action application="lua" data="app.lua voicemail"/>
	</condition>
</extension>`
	stockVoicemail = `<extension name="voicemail">
	<condition field="${user_exists}" expression="true">
		<action application="set" data="voicemail_action=save" inline="true"/>
		<action application="set" data="voicemail_id=${destination_number}" inline="true"/>
		<action application="set" data="voicemail_profile=default" inline="true"/>
		<action application="lua" data="app.lua voicemail"/>
	</condition>
</extension>`
)

func TestStockVoicemailDialplans(t *testing.T) {
	config := func(t *testing.T) *model.Config {
		cfg := stockConfig(t)
		cfg.Dialplans = append(cfg.Dialplans, stock(t, "310", stockExtensionToVoicemail), stock(t, "311", stockSendToVoicemail),
			stock(t, "320", stockVmain), stock(t, "330", stockVmainUser), stock(t, "900", stockVoicemail))
		cfg.Voicemails = []model.Voicemail{
			{UUID: "v1000", DomainUUID: "d1", Extension: "1000", Password: "1234", Enabled: true},
			{UUID: "v1001", DomainUUID: "d1", Extension: "1001", Password: "5678", Enabled: true},
		}
		return cfg
	}
	const id, pin, menu, message, hangup = "enter your extension", "enter your pin", "You have 0 new messages", "<Record", "<Hangup/>"

	for name, tc := range map[string]struct {
		device bool
		dest   string
		change func(*model.Config)
		want   string
		box    string // the mailbox opened or recorded for
	}{
		"*97 from a device":                 {true, "*97", nil, pin, "v1000"},
		"*97 from outside":                  {false, "*97", nil, id, ""},
		"*98 asks for the mailbox":          {true, "*98", nil, id, ""},
		"*98 with a mailbox":                {false, "*981001", nil, pin, "v1001"},
		"own number":                        {true, "1000", nil, pin, "v1000"},
		"*99 leaves a message":              {true, "*991001", nil, message, "v1001"},
		"*99 without a mailbox":             {true, "*991777", nil, hangup, ""},
		"*97 with the mailbox switched off": {true, "*97", func(c *model.Config) { c.Voicemails[0].Enabled = false }, hangup, ""},
		"*97 authorized": {true, "*97", func(c *model.Config) {
			c.Extensions[0].Vars["voicemail_authorized"] = "true"
		}, menu, "v1000"},
		"authorized for another mailbox": {true, "*981001", func(c *model.Config) {
			c.Dialplans = append(c.Dialplans, stock(t, "5", `<extension name="x"><condition field="destination_number" expression="^\*981001$">
				<action application="set" data="voicemail_action=check"/><action application="set" data="voicemail_id=1001"/>
				<action application="set" data="voicemail_authorized=true"/><action application="lua" data="app.lua voicemail"/></condition></extension>`))
		}, pin, "v1001"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config(t)
			if tc.change != nil {
				tc.change(cfg)
			}
			c := pstnCall(tc.dest)
			if tc.device {
				c = deviceCall(cfg, tc.dest)
			}
			in := rinterp(cfg)
			if got := body(in.RunVoice(c, "")); !strings.Contains(got, tc.want) {
				t.Fatalf("got %s, want %q", got, tc.want)
			}
			if tc.box != "" {
				if p := in.sessions.sessions[c.CallSid].Pending; p.Ref+p.RecordBox != tc.box {
					t.Errorf("mailbox %q, want %q", p.Ref+p.RecordBox, tc.box)
				}
			}
		})
	}

	t.Run("no answer", func(t *testing.T) {
		cfg := config(t)
		in := rinterp(cfg)
		c := pstnCall("1001")
		if got := body(in.RunVoice(c, "")); !strings.Contains(got, "sip:1001@") {
			t.Fatalf("the extension was not rung: %s", got)
		}
		if got := body(in.RunDialResult(c, "no-answer")); !strings.Contains(got, message) {
			t.Errorf("no message taken: %s", got)
		}
	})
}
