package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// directionConfig has the dialplans by which FusionPBX finds a call's
// direction, and two that need it before the outbound route: call_block and
// default_caller_id.
func directionConfig(t *testing.T) *model.Config {
	t.Helper()
	// What dialplan_outbound_add.php writes next to each outbound route.
	outbound := stock(t, "22", `<extension name="call_direction-outbound" continue="true">
	<condition field="${user_exists}" expression="false"/>
	<condition field="${call_direction}" expression="^$"/>
	<condition field="destination_number" expression="^(\d{10})$">
		<action application="export" data="call_direction=outbound" inline="true"/>
	</condition>
</extension>`)
	block := stock(t, "40", `<extension name="call_block" continue="true">
	<condition field="${call_direction}" expression="^(inbound|outbound)$">
		<action application="lua" data="app.lua call_block"/>
	</condition>
</extension>`)
	callerID := stock(t, "80", `<extension name="default_caller_id" continue="true">
	<condition field="${call_direction}" expression="outbound"/>
	<condition field="${outbound_caller_id_number}" expression="^$" break="never">
		<action application="set" data="outbound_caller_id_number=${default_outbound_caller_id_number}" inline="true"/>
	</condition>
</extension>`)
	route := stock(t, "300", `<extension name="outbound">
	<condition field="destination_number" expression="^\d{10}$">
		<action application="set" data="effective_caller_id_number=${outbound_caller_id_number}"/>
		<action application="bridge" data="sofia/gateway/gw/${destination_number}"/>
	</condition>
</extension>`)
	cfg := rcfg(stock(t, "10", stockUserExists), outbound, stock(t, "35", stockCallDirection), block, callerID,
		dp("did", "public", "100", detail("0", "condition", "destination_number", "^500$", ""), inbound(),
			detail("0", "action", "transfer", "say XML pbx.example.com", "")),
		dp("say", "pbx.example.com", "200", detail("0", "condition", "destination_number", "^(say|1001)$", ""),
			detail("0", "action", "playback", "http://cdn/${call_direction}.wav", "")),
		route)
	cfg.Variables = map[string]string{"default_outbound_caller_id_number": "18025550106"}
	delete(cfg.Extensions[0].Vars, "outbound_caller_id_number")
	return cfg
}

func TestCallDirection(t *testing.T) {
	cfg := directionConfig(t)
	blocked := directionConfig(t)
	blocked.CallBlocks = []model.CallBlock{{UUID: "cb", DomainUUID: "d1", Direction: "outbound", Number: "216555", BlockType: "busy", Enabled: true}}
	inDomain := pstnCall("say")
	for name, tc := range map[string]struct {
		cfg  *model.Config
		call *Call
		want string
	}{
		"outbound, default caller ID":        {cfg, deviceCall(cfg, "2165550101"), `callerId="+18025550106"`},
		"outbound, blocked":                  {blocked, deviceCall(blocked, "2165550101"), `<Reject reason="busy"`},
		"between extensions":                 {cfg, deviceCall(cfg, "1001"), "cdn/local.wav"},
		"from outside, in the domain":        {cfg, inDomain, "cdn/inbound.wav"},
		"from outside, forwarded to outside": {blocked, pstnCall("2165550101"), "<Number>+12165550101"},
	} {
		if got := body(rinterp(tc.cfg).RunVoice(tc.call, "")); !strings.Contains(got, tc.want) {
			t.Errorf("%s: want %s in %s", name, tc.want, got)
		}
	}

	in := rinterp(cfg)
	c := destCall("500")
	in.RunVoice(c, "")
	c.Context = "pbx.example.com"
	if got := body(in.RunVoice(c, "say")); !strings.Contains(got, "cdn/inbound.wav") {
		t.Errorf("through a public dialplan: %s", got)
	}
}
