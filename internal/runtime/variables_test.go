package runtime

import (
	"strings"
	"testing"
)

func TestSwitchVariables(t *testing.T) {
	cfg := settingsConfig(t)
	cfg.Variables = map[string]string{"default_outbound_caller_id_number": "$${main_number}", "main_number": "+12165550101", "domain_name": "other"}
	cfg.Dialplans = append(cfg.Dialplans[:0:0],
		// FusionPBX's default_caller_id.
		dp("default_caller_id", "pbx.example.com", "80",
			detail("0", "condition", "${outbound_caller_id_number}", "^$", "never"),
			detail("0", "action", "set", "outbound_caller_id_number=${default_outbound_caller_id_number}", "")),
		dp("out", "pbx.example.com", "100",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "set", "effective_caller_id_number=${outbound_caller_id_number}", ""),
			detail("0", "action", "playback", "http://cdn/${domain_name}.wav", ""),
			detail("0", "action", "bridge", "sofia/gateway/g/18025550102", "")))
	cfg.Dialplans[0].Continue = true
	call := func() string { return body(rinterp(cfg).RunVoice(deviceCall(cfg, "500"), "")) }

	cfg.Extensions[0].Vars = nil
	if got := call(); !strings.Contains(got, `callerId="+12165550101"`) || !strings.Contains(got, "/pbx.example.com.wav") {
		t.Errorf("site default, and the channel's own domain_name: %s", got)
	}
	cfg.Extensions[0].Vars = map[string]string{"outbound_caller_id_number": "+18025550106"}
	if got := call(); !strings.Contains(got, `callerId="+18025550106"`) {
		t.Errorf("the extension's own: %s", got)
	}
}
