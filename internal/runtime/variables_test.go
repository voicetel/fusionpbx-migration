package runtime

import (
	"math"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSwitchVariables(t *testing.T) {
	cfg := settingsConfig(t)
	cfg.Variables = map[string]string{"default_outbound_caller_id_number": "$${main_number}", "main_number": "+12165285911", "domain_name": "other"}
	cfg.Dialplans = append(cfg.Dialplans[:0:0],
		// FusionPBX's default_caller_id.
		dp("default_caller_id", "pbx.example.com", "80",
			detail("0", "condition", "${outbound_caller_id_number}", "^$", "never"),
			detail("0", "action", "set", "outbound_caller_id_number=${default_outbound_caller_id_number}", "")),
		dp("out", "pbx.example.com", "100",
			detail("0", "condition", "destination_number", "^500$", ""),
			detail("0", "action", "set", "effective_caller_id_number=${outbound_caller_id_number}", ""),
			detail("0", "action", "playback", "http://cdn/${domain_name}.wav", ""),
			detail("0", "action", "bridge", "sofia/gateway/g/18029886911", "")))
	cfg.Dialplans[0].Continue = true
	call := func() string { return body(rinterp(cfg).RunVoice(deviceCall(cfg, "500"), "")) }

	cfg.Extensions[0].Vars = nil
	if got := call(); !strings.Contains(got, `callerId="+12165285911"`) || !strings.Contains(got, "/pbx.example.com.wav") {
		t.Errorf("site default, and the channel's own domain_name: %s", got)
	}
	cfg.Extensions[0].Vars = map[string]string{"outbound_caller_id_number": "+18029885911"}
	if got := call(); !strings.Contains(got, `callerId="+18029885911"`) {
		t.Errorf("the extension's own: %s", got)
	}
}

// FreeSWITCH switch_channel_expand_variables_check keeps the whole value when
// a negative offset reaches further back than the string is long (and never
// indexes before the start of the string for any offset). ${x:<minInt>} must
// return the whole value too, never panic on -offset integer wrap (#271).
func TestVariableSliceMinIntOffset(t *testing.T) {
	minStr := strconv.Itoa(math.MinInt)
	v := NewVars(map[string]string{"x": "0123456789"}, nil, nil)

	for _, tc := range []struct{ expr, want string }{
		{"${x:" + minStr + "}", "0123456789"},
		{"${x:" + minStr + ":2}", "01"},
		{"${x:-4}", "6789"},
		{"${x:-10}", "0123456789"},
		{"${x:-11}", "0123456789"},
		{"${x:-11:2}", "01"},
		{"${x:0}", "0123456789"},
		{"${x:3}", "3456789"},
		{"${x:10}", ""},
		{"${x:11}", ""},
	} {
		if got := v.Expand(tc.expr); got != tc.want {
			t.Errorf("Expand(%q) = %q, want %q", tc.expr, got, tc.want)
		}
	}

	// Also through dialplan variable expansion (value stored in another variable).
	v2 := NewVars(map[string]string{"x": "${y:-" + strconv.Itoa(math.MinInt) + "}", "y": "hello"}, nil, nil)
	if got := v2.Expand("${x}"); got != "hello" {
		t.Errorf("recursive expansion of MinInt offset = %q, want %q", got, "hello")
	}
}

// A dialplan carrying ${x:<MinInt>} in an action must still return its TwiML
// from Handle instead of panicking (over HTTP the panic made the webhook
// connection drop with EOF and no TwiML, #271).
func TestHandleMinIntOffsetActionReturnsTwiML(t *testing.T) {
	minStr := strconv.Itoa(math.MinInt)
	cfg := rcfg(dp("d", "public", "1",
		detail("0", "condition", "destination_number", "^1000$", ""),
		detail("0", "action", "set", "greeting=${x:"+minStr+"}", ""),
		detail("0", "action", "playback", "http://cdn/hello.wav", "")))
	in := rinterp(cfg)
	out, err := in.Handle(Request{Endpoint: EndpointVoice, Call: destCall("1000"), Query: url.Values{"context": {"public"}}})
	if err != nil {
		t.Fatalf("Handle returned error: %v", err)
	}
	if got := string(out); !strings.Contains(got, "<Play>http://cdn/hello.wav</Play>") {
		t.Fatalf("Handle returned %s, want <Play>http://cdn/hello.wav</Play>", got)
	}
}

// A caller chooses its name and address and a transfer's target: references
// in them are neither evaluated nor followed (#272).
func TestCallerCannotPassReferences(t *testing.T) {
	const ctx = "pbx.example.com"
	cfg := rcfg(dp("any", "public", "1",
		detail("0", "condition", "destination_number", "^(.*)$", ""),
		detail("0", "action", "set", "name=${caller_id_name}", "true"),
		detail("0", "action", "transfer", "x${name}x${sip_from_user}x$1 XML "+ctx, "")))
	in := rinterp(cfg)
	run := func(from, name string) string {
		form := url.Values{"CallSid": {"CA" + name}, "From": {from}, "To": {"+12165285911"}, "CallerName": {name}}
		got, err := url.QueryUnescape(string(in.RunVoice(in.Webhook("d1", EndpointVoice, nil, form).Call, "")))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	self := strings.Repeat("${caller_id_name}", 3)
	if got := run("+12083790911", self); !strings.Contains(got, "x"+strings.Repeat("%{caller_id_name}", 3)+"x") {
		t.Errorf("name: %s", got)
	}
	if got := run("sip:${domain_name}@carrier.example.net", "A"); !strings.Contains(got, "xAx%{domain_name}x") {
		t.Errorf("address: %s", got)
	}
	c := destCall("1")
	if got, _ := url.QueryUnescape(string(in.RunVoice(c, "${domain_name}"))); !strings.Contains(got, "x%{domain_name}") {
		t.Errorf("transfer target: %s", got)
	}
	for in, want := range map[string]string{
		"$5 {a}": "$5 {a}", "$${a}": "$%{a}", `$\{a}`: `%\{a}`, "${": "%{", "a$": "a$", "": "",
	} {
		if got := withoutReferences(in); got != want {
			t.Errorf("withoutReferences(%q) = %q, want %q", in, got, want)
		}
	}
}

// Values that refer to each other several times end, whatever a dialplan holds.
func TestExpansionIsBounded(t *testing.T) {
	v := NewVars(map[string]string{"a": strings.Repeat("${a}", 3), "b": "ok"}, nil, nil)
	done := make(chan int, 1)
	go func() { done <- len(v.Expand("${a}")) }()
	select {
	case n := <-done:
		if n > 1<<20 {
			t.Errorf("%d bytes", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still expanding")
	}
	if got := v.Expand("${b}"); got != "ok" {
		t.Errorf("the next expansion starts anew: %q", got)
	}
}
