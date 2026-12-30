package runtime

import (
	"strings"
	"testing"
)

// FreeSWITCH puts the directory variables on a phone's channel once, so what
// a dialplan removes does not come back for a later bridge.
func TestRemovedDirectoryVariableStaysRemoved(t *testing.T) {
	const (
		context = "pbx.example.com"
		bridge  = "{origination_caller_id_number=${outbound_caller_id_number}}user/1001@pbx.example.com"
		ring    = `timeout="12"` // call_timeout=17, as clampTimeout sends it
		number  = `callerId="+18025550102"`
	)
	for _, tc := range []struct{ app, data, gone string }{
		{"unset", "call_timeout", ring},
		{"set", "call_timeout=", ring},
		{"unset", "outbound_caller_id_number", number},
		{"set", "outbound_caller_id_number=", number},
	} {
		cfg := rcfg(
			dp("a", context, "1",
				detail("0", "condition", "destination_number", "^600$", ""),
				detail("0", "action", tc.app, tc.data, ""),
				detail("0", "action", "set", "continue_on_fail=true", ""),
				detail("0", "action", "bridge", bridge, ""),
				detail("0", "action", "bridge", bridge, ""),
				detail("0", "action", "transfer", "601 XML "+context, "")),
			dp("b", context, "2",
				detail("0", "condition", "destination_number", "^601$", ""),
				detail("0", "action", "bridge", bridge, "")))
		cfg.Extensions[0].Vars["call_timeout"] = "17"
		st := newMemStore()
		// Every request reaches an instance that has not seen the call.
		instance := func() *Interpreter {
			in := rinterp(cfg)
			if err := in.UseStore(st); err != nil {
				t.Fatal(err)
			}
			return in
		}
		c := destCall("600")
		c.Context, c.Caller = context, &cfg.Extensions[0]
		moved := *c
		moved.DestinationNumber = "601"

		check := func(when, doc string, removed bool) {
			t.Helper()
			if !strings.Contains(doc, "<Dial") {
				t.Fatalf("%s %s, %s: no dial: %s", tc.app, tc.data, when, doc)
			}
			for _, attr := range []string{ring, number} {
				if want := !removed || attr != tc.gone; strings.Contains(doc, attr) != want {
					t.Errorf("%s %s, %s: %s present is not %v: %s", tc.app, tc.data, when, attr, want, doc)
				}
			}
		}
		check("first bridge", body(instance().RunVoice(c, "")), true)
		check("a repeated request", body(instance().RunVoice(c, "")), true)
		check("second bridge", body(instance().RunDialResult(c, "no-answer")), true)
		if got := body(instance().RunDialResult(c, "no-answer")); !strings.Contains(got, "transfer_to=601") {
			t.Fatalf("no transfer: %s", got)
		}
		check("after the transfer", body(instance().RunVoice(c, "601")), true)

		// Calls without a session still get what the directory has.
		moved.CallSid = "CAnew"
		check("another call", body(instance().RunVoice(&moved, "")), false)
		moved.CallSid = "CAlost"
		check("a transfer of an unknown call", refer(t, instance(), &moved, "<sip:601@x>"), false)
		moved.CallSid = "CAlost2"
		check("a callback of an unknown call", string(cb(instance(), EndpointDial, &moved, "", "")), false)
	}
}

// A platform that asks for the first document again starts the dialplan over,
// with the variables the call came in with.
func TestRepeatedRequestHasDirectoryVariables(t *testing.T) {
	cfg := rcfg(dp("a", "pbx.example.com", "1",
		detail("0", "condition", "destination_number", "^600$", ""),
		detail("0", "action", "set", "ring=${call_timeout}", ""),
		detail("0", "action", "unset", "call_timeout", ""),
		detail("0", "action", "bridge", "{originate_timeout=${ring}}user/1001@pbx.example.com", "")))
	cfg.Extensions[0].Vars["call_timeout"] = "17"
	in := rinterp(cfg)
	c := destCall("600")
	c.Context, c.Caller = "pbx.example.com", &cfg.Extensions[0]
	first := body(in.RunVoice(c, ""))
	if !strings.Contains(first, `timeout="12"`) {
		t.Fatalf("first: %s", first)
	}
	if got := body(in.RunVoice(c, "")); !strings.Contains(got, `timeout="12"`) {
		t.Errorf("repeated: %s, want the ring time of the first", got)
	}
}
