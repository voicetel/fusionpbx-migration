package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// The phone's final SIP response becomes the FreeSWITCH hangup cause, as
// sofia_glue_sip_cause_to_freeswitch maps it (v1.11.4).
func TestDialCauseFromSipResponse(t *testing.T) {
	for _, tc := range []struct{ status, sip, want string }{
		{"completed", "", "SUCCESS"},
		{"answered", "200", "SUCCESS"},
		{"canceled", "", "ORIGINATOR_CANCEL"},
		{"busy", "", "USER_BUSY"},
		{"busy", "486", "USER_BUSY"},
		{"busy", "600", "USER_BUSY"},
		{"busy", "603", "CALL_REJECTED"},
		{"busy", "403", "CALL_REJECTED"},
		{"busy", "407", "CALL_REJECTED"},
		{"failed", "", "NORMAL_TEMPORARY_FAILURE"},
		{"failed", "404", "UNALLOCATED_NUMBER"},
		{"failed", "484", "INVALID_NUMBER_FORMAT"},
		{"failed", "408", "RECOVERY_ON_TIMER_EXPIRE"},
		{"failed", "504", "RECOVERY_ON_TIMER_EXPIRE"},
		{"failed", "488", "INCOMPATIBLE_DESTINATION"},
		{"failed", "503", "NORMAL_TEMPORARY_FAILURE"},
		{"failed", "502", "NETWORK_OUT_OF_ORDER"},
		{"failed", "405", "SERVICE_UNAVAILABLE"},
		{"failed", "476", "NORMAL_UNSPECIFIED"},
		{"no-answer", "", "NO_ANSWER"},
		{"no-answer", "480", "NO_USER_RESPONSE"},
		{"no-answer", "487", "NO_ANSWER"},
	} {
		if got := dialCause(tc.status, tc.sip); got != tc.want {
			t.Errorf("dialCause(%q, %q) = %q, want %q", tc.status, tc.sip, got, tc.want)
		}
	}
}

// continue_on_fail names causes by name or by their FreeSWITCH enum number;
// whether nothing was set, a no-answer continues on NO_ANSWER, NO_USER_RESPONSE
// and ORIGINATOR_CANCEL (switch_channel_handle_cause).
func TestContinueOnFailCauseNumbers(t *testing.T) {
	for _, tc := range []struct {
		list, status, sip string
		goesOn            bool
	}{
		{"1,2", "failed", "404", true},
		{"1,2", "failed", "484", false},
		{"28,31", "failed", "484", true},
		{"102,504", "failed", "408", true},
		{"88,127", "failed", "488", true},
		{"41,42", "failed", "503", true},
		{"", "no-answer", "480", true},
		{"", "failed", "503", false},
	} {
		actions := []model.DialplanDetail{detail("0", "condition", "destination_number", "^1000$", "")}
		if tc.list != "" {
			actions = append(actions, detail("0", "action", "set", "continue_on_fail="+tc.list, ""))
		}
		actions = append(actions,
			detail("0", "action", "bridge", "sip:alice@pbx.example.com", ""),
			detail("0", "action", "playback", "http://cdn/after.wav", ""))
		in := rinterp(rcfg(dp("p", "public", "10", actions...)))
		c := destCall("1000")
		if got := body(in.RunVoice(c, "")); !strings.Contains(got, "<Sip>") {
			t.Fatalf("continue_on_fail=%s: did not bridge: %s", tc.list, got)
		}
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c,
			DialCallStatus: tc.status, DialSipResponseCode: tc.sip})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out), "after.wav"); got != tc.goesOn {
			t.Errorf("continue_on_fail=%s, %s/%s: continued = %v, want %v (%s)", tc.list, tc.status, tc.sip, got, tc.goesOn, out)
		}
	}
}

// app/ring_groups/index.lua runs ring_group_timeout_app only for the causes
// its list names; UNALLOCATED_NUMBER is not one of them.
func TestRingGroupTimeoutSkippedForUnallocatedNumber(t *testing.T) {
	cfg := rcfg(dp("rg", "public", "1",
		detail("0", "condition", "destination_number", "^600$", ""),
		detail("0", "action", "ring_group", "g1", "")))
	cfg.RingGroups = []model.RingGroup{{
		UUID: "g1", DomainUUID: "d1", Name: "g", Extension: "600", Enabled: true,
		Strategy: "sequence", TimeoutSec: "30", TimeoutApp: "playback", TimeoutData: "http://cdn/nobody.wav",
		Destinations: []model.RingGroupDestination{{Number: "sip:alice@example.net"}},
	}}
	in := rinterp(cfg)
	c := destCall("600")
	if got := body(in.RunVoice(c, "")); !strings.Contains(got, "<Dial") {
		t.Fatalf("did not ring: %s", got)
	}
	out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c,
		DialCallStatus: "failed", DialSipResponseCode: "404"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "nobody.wav") {
		t.Errorf("timeout destination ran on UNALLOCATED_NUMBER: %s", out)
	}
	// 403 is CALL_REJECTED, which the script does list.
	cfg2 := *cfg
	cfg2.RingGroups = append([]model.RingGroup(nil), cfg.RingGroups...)
	cfg2.RingGroups[0].Destinations = []model.RingGroupDestination{{Number: "sip:alice@example.net"}}
	in2 := rinterp(&cfg2)
	c2 := destCall("600")
	in2.RunVoice(c2, "")
	out, err = in2.Handle(Request{Endpoint: EndpointDial, Call: c2,
		DialCallStatus: "busy", DialSipResponseCode: "403"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "nobody.wav") {
		t.Errorf("timeout destination did not run on CALL_REJECTED: %s", out)
	}
}
