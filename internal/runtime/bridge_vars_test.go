package runtime

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestBridgeVariables(t *testing.T) {
	attr := func(doc, name string) string {
		if m := regexp.MustCompile(`<Dial[^>]* ` + name + `="([^"]*)"`).FindStringSubmatch(doc); m != nil {
			return m[1]
		}
		return ""
	}
	const user = "user/1001@pbx.example.com"
	for _, tc := range []struct{ name, bridge, ring, callerID string }{
		{"none", user, "30", "+12165550101"},
		{"shorter leg", "[leg_timeout=10]" + user, "10", "+12165550101"},
		{"longer leg", "[leg_timeout=50]" + user, "30", "+12165550101"},
		{"the longest of two", "[leg_timeout=10]user/1000@pbx.example.com,[leg_timeout=20]" + user, "20", "+12165550101"},
		{"one without", "[leg_timeout=10]user/1000@pbx.example.com," + user, "30", "+12165550101"},
		{"every leg", "{leg_timeout=12}" + user, "12", "+12165550101"},
		{"whole bridge", "{originate_timeout=45}" + user, "45", "+12165550101"},
		{"both", "{originate_timeout=45}[leg_timeout=50]" + user, "45", "+12165550101"},
		{"enterprise", "{originate_timeout=15}user/1000@pbx.example.com:_:{originate_timeout=25}" + user, "25", "+12165550101"},
		{"delay", "[leg_delay_start=5,leg_timeout=10]" + user, "15", "+12165550101"},
		{"never", "[leg_delay_start=30]user/1000@pbx.example.com,[leg_timeout=10]" + user, "10", "+12165550101"},
		{"caller ID", "{origination_caller_id_number=2165550105}" + user, "30", "+12165550105"},
		{"caller ID of a leg", "{origination_caller_id_number=2165550105}[origination_caller_id_number=2085550103]" + user, "30", "+12085550103"},
		{"other delimiter", "{^^:origination_caller_id_number=2165550105:leg_timeout=11}" + user, "11", "+12165550105"},
	} {
		in := rinterp(rcfg(dp("b", "public", "1", detail("0", "condition", "destination_number", "^600$", ""),
			detail("0", "action", "set", "call_timeout=30", ""),
			detail("0", "action", "set", "effective_caller_id_number=2165550101", ""),
			detail("0", "action", "bridge", tc.bridge, ""))))
		got := body(in.RunVoice(destCall("600"), ""))
		if want := strconv.Itoa(clampTimeout(atoiOr(tc.ring, 0))); attr(got, "timeout") != want || attr(got, "callerId") != tc.callerID {
			t.Errorf("%s: %s, want timeout %s, caller ID %s", tc.name, got, want, tc.callerID)
		}
		if tc.name == "never" && strings.Contains(got, "sip:1000@") {
			t.Errorf("rings a target whose delay outlasts the bridge: %s", got)
		}
	}
}

func TestExportedCallerID(t *testing.T) {
	for app, want := range map[string]string{"export": "+12165550105", "set": "+12165550101"} {
		in := rinterp(rcfg(dp("b", "public", "1", detail("0", "condition", "destination_number", "^600$", ""),
			detail("0", "action", "set", "effective_caller_id_number=2165550101", ""),
			detail("0", "action", app, "origination_caller_id_number=2165550105", ""),
			detail("0", "action", "bridge", "user/1001@pbx.example.com", ""))))
		if got := body(in.RunVoice(destCall("600"), "")); !strings.Contains(got, `callerId="`+want+`"`) {
			t.Errorf("%s: %s", app, got)
		}
	}
}

// FreeSWITCH's export list holds the variable's name, so a set or unset after
// export changes what the dialed leg gets.
func TestExportedCallerIDFollowsLaterChanges(t *testing.T) {
	for _, tc := range []struct {
		name, second, want string
	}{
		{"set after export", "set origination_caller_id_number=2085550103", "+12085550103"},
		{"unset after export", "unset origination_caller_id_number", "+12165550101"},
		{"empty export clears it", "export origination_caller_id_number=", "+12165550101"},
	} {
		details := []model.DialplanDetail{
			detail("0", "condition", "destination_number", "^600$", ""),
			detail("0", "action", "set", "effective_caller_id_number=2165550101", ""),
			detail("0", "action", "export", "origination_caller_id_number=2165550105", ""),
			detail("0", "action", strings.Fields(tc.second)[0], strings.TrimPrefix(tc.second, strings.Fields(tc.second)[0]+" "), ""),
			detail("0", "action", "bridge", "user/1001@pbx.example.com", ""),
		}
		in := rinterp(rcfg(dp("b", "public", "1", details...)))
		if got := body(in.RunVoice(destCall("600"), "")); !strings.Contains(got, `callerId="`+tc.want+`"`) {
			t.Errorf("%s: %s", tc.name, got)
		}
	}
}

// A "nolocal:" or "_nolocal_" export reaches the called leg only, without the
// prefix. A later export replaces an earlier one.
func TestExportedCallerIDNolocal(t *testing.T) {
	const first, second = "2165550105", "2085550103"
	for _, tc := range []struct {
		name    string
		exports []string
		want    string
	}{
		{"nolocal:", []string{"nolocal:origination_caller_id_number=" + first}, "+1" + first},
		{"_nolocal_", []string{"_nolocal_origination_caller_id_number=" + first}, "+1" + first},
		{"any case", []string{"NoLocal:origination_caller_id_number=" + first}, "+1" + first},
		{"nolocal: last", []string{"origination_caller_id_number=" + first, "nolocal:origination_caller_id_number=" + second}, "+1" + second},
		{"nolocal: first", []string{"nolocal:origination_caller_id_number=" + first, "origination_caller_id_number=" + second}, "+1" + second},
		{"other variable", []string{"nolocal:foo=" + first}, "+12165550101"},
	} {
		details := []model.DialplanDetail{
			detail("0", "condition", "destination_number", "^600$", ""),
			detail("0", "action", "set", "effective_caller_id_number=2165550101", ""),
		}
		for _, e := range tc.exports {
			details = append(details, detail("0", "action", "export", e, ""))
		}
		details = append(details, detail("0", "action", "bridge", "user/1001@pbx.example.com", ""))
		in := rinterp(rcfg(dp("b", "public", "1", details...)))
		if got := body(in.RunVoice(destCall("600"), "")); !strings.Contains(got, `callerId="`+tc.want+`"`) {
			t.Errorf("%s: %s", tc.name, got)
		}
	}
}

// What a bridge has in braces is over with it.
func TestBridgeVariablesDoNotStay(t *testing.T) {
	in := rinterp(rcfg(dp("b", "public", "1", detail("0", "condition", "destination_number", "^600$", ""),
		detail("0", "action", "set", "continue_on_fail=true", ""),
		detail("0", "action", "bridge", "{group_confirm_key=3,origination_caller_id_number=2165550105,leg_timeout=9}user/1000@pbx.example.com|user/1001@pbx.example.com", ""),
		detail("0", "action", "bridge", "user/1001@pbx.example.com", ""))))
	for i, want := range []bool{true, true, false} {
		var got string
		if i == 0 {
			got = body(in.RunVoice(destCall("600"), ""))
		} else {
			got = body(in.RunDialResult(destCall("600"), "no-answer"))
		}
		for _, s := range []string{"confirm?key=3", "+12165550105", `timeout="4"`} {
			if strings.Contains(got, s) != want {
				t.Errorf("bridge %d: %s in %s, want %v", i, s, got, want)
			}
		}
	}
}
