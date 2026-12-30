package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A caller's name must not add targets to a dial string, however the dialplan
// gets it there.
func TestCallerNameAddsNoTarget(t *testing.T) {
	const ring = "user/1001@pbx.example.com"
	names := []string{
		"x]user/1000@pbx.example.com,sofia/gateway/g1/12165550105,[a=b",
		"x'}sofia/gateway/g1/12165550105," + ring + ",{a='",
		"x'],sofia/gateway/g1/12165550105,[a='",
		"x|12165550105",
		"],12165550105,[",
		"x],sofia/gateway/g1/12165550105,[a=b and more",
		"Zoë], sofia/gateway/g1/12165550105, [a=b",
	}
	short := detail("0", "condition", "caller_id_name", "^(.{1,40})", "")
	name := detail("0", "condition", "caller_id_name", "^(.*)$", "")
	for title, app := range map[string][]model.DialplanDetail{
		"bracket":      actions("bridge [origination_caller_id_name=${caller_id_name}]" + ring),
		"quoted":       actions("bridge {origination_caller_id_name='${caller_id_name}'}" + ring),
		"copy":         actions("set shown=Sales ${caller_id_name}", "bridge [origination_caller_id_name=${shown}]"+ring),
		"part":         actions("bridge [origination_caller_id_name=${caller_id_name:0:16}]" + ring),
		"copied part":  actions("set shown=${caller_id_name:0:16}", "bridge [origination_caller_id_name=${shown}]"+ring),
		"labeled part": actions("set shown=Sales ${caller_id_name:0:40} (1)", "bridge [origination_caller_id_name=${shown}]"+ring),
		"labeled capture": {short, detail("0", "action", "set", "shown=Sales $1", ""),
			detail("0", "action", "bridge", "[origination_caller_id_name=${shown}]"+ring, "")},
		"labeled regex": actions("set shown=Sales ${regex(${caller_id_name}|^(.{1,40})|%1)}", "bridge [origination_caller_id_name=${shown}]"+ring),
		"capture":       {name, detail("0", "action", "bridge", "[origination_caller_id_name=$1]"+ring, "")},
		"after a prompt": actions("set shown=${caller_id_name}", "read 1 1 http://cdn/ask.wav key 5000 #",
			"bridge [origination_caller_id_name=${shown}]"+ring),
	} {
		t.Run(title, func(t *testing.T) {
			for _, n := range names {
				in := rinterp(rcfg(dp("p", "public", "10", app...)))
				form := url.Values{"CallSid": {"CA1"}, "From": {"+18025550102"}, "To": {"700"}, "CallerName": {n}}
				handle := func(endpoint string, query url.Values) string {
					out, err := in.Handle(in.Webhook("d1", endpoint, query, form))
					if err != nil {
						t.Fatal(err)
					}
					return body(out)
				}
				got := handle(EndpointVoice, nil)
				if strings.Contains(got, "<Gather") {
					form.Del("CallerName") // a callback may come without it
					form.Set("Digits", "5")
					got = handle(EndpointRead, url.Values{"seq": {"1"}})
				}
				if !strings.Contains(got, "<Dial") || strings.Count(got, "<Sip>") != 1 || strings.Contains(got, "<Number>") {
					t.Errorf("%q: %s", n, got)
				}
			}
		})
	}
}

func TestCallerTextInDialStrings(t *testing.T) {
	for in, want := range map[string]string{
		"Zoë O'Brien": "Zoë OBrien", "SMITH, JOHN": "SMITH JOHN", "a:_:b": "ab", "Sales: (1) #2 & co.": "Sales: (1) #2 & co.",
	} {
		if got := dialStringName(in); got != want {
			t.Errorf("dialStringName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"18025550102": "18025550102", "*97": "*97", "client:alice": "client:alice", "1 XML public": "1XMLpublic", "1:_:2": "12", "john.d-e_f": "john.d-e_f",
	} {
		if got := callerNumber(in); got != want {
			t.Errorf("callerNumber(%q) = %q, want %q", in, got, want)
		}
	}
	// What a name shares with the dialplan by chance stays.
	if got := inDialString("[a=b]user/1001,user/1000", ","); got != "[a=b]user/1001,user/1000" {
		t.Errorf("a short name changed the dial string: %q", got)
	}
	if got := inDialString("[a=b]user/1001,user/1000", "SMITH, JOHN"); got != "[a=b]user/1001,user/1000" {
		t.Errorf("a name changed the dial string: %q", got)
	}
	// Three characters are enough to add a target of one digit.
	if got := inDialString("Sales }0, (1)", "}0,"); got != "Sales 0 (1)" {
		t.Errorf("a name of three characters stays: %q", got)
	}
	// Outside a dial string the name is as it was sent.
	in := rinterp(rcfg(dp("p", "pbx.example.com", "10", actions("set effective_caller_id_name=${caller_id_name}", "bridge user/1001@pbx.example.com")...)))
	c := pstnCall("700")
	c.CallerIDName = "SMITH, JOHN"
	if got := nameOf(t, body(in.RunVoice(c, ""))); got != "SMITH, JOHN" {
		t.Errorf("name = %q", got)
	}
}
