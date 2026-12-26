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
	stockLocalExtension = `<extension name="local_extension" continue="true">
	<condition field="${user_exists}" expression="true">
		<action application="export" data="dialed_extension=${destination_number}" inline="true"/>
		<action application="limit" data="hash ${domain_name} ${destination_number} ${limit_max} ${limit_destination}" inline="false" />
	</condition>
	<condition>
		<action application="set" data="hangup_after_bridge=true"/>
		<action application="set" data="continue_on_fail=true"/>
		<action application="set" data="called_party_call_group=${user_data(${dialed_extension}@${domain_name} var call_group)}"/>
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
	c.Context, c.From, c.CallerIDNumber = "pbx.example.com", "+18029886911", "18029886911"
	return c
}

func TestStockLocalExtension(t *testing.T) {
	cfg := stockConfig(t)
	for name, c := range map[string]*Call{"device": deviceCall(cfg, "1000"), "PSTN": pstnCall("1000")} {
		got := body(rinterp(cfg).RunVoice(c, ""))
		if !strings.Contains(got, "<Sip>sip:1000@pbx.example.com</Sip>") || !strings.Contains(got, `timeout="25"`) {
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
		"dest": "1000", "domain_name": "pbx.example.com", "num": "18029886911",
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
		"${num:1}/${num:0:4}/${num:-4}/${num:1:3}/${num:20}":      "8029886911/1802/6911/802/",
		"${hash(select/${domain_name}/x)}":                        "${hash(select/pbx.example.com/x)}",
		"${sofia_contact ${dest}@${domain_name}}":                 "${sofia_contact 1000@pbx.example.com}",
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
		"PSTN":    {pstnCall("1001"), "false--18029886911---1001"},
		"foreign": {foreign, "false--1000--elsewhere.example.net-1001"},
	} {
		if got := body(rinterp(cfg).RunVoice(tc.call, "")); !strings.Contains(got, "http://cdn/"+tc.want+".wav") {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}
