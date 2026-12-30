package runtime

import (
	"encoding/xml"
	"net/url"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

func TestReferUser(t *testing.T) {
	for in, want := range map[string]string{
		"<sip:200@acme.vml.voice.tel>":           "200",
		`"Desk" <sip:*99200@acme.vml.voice.tel>`: "*99200",
		"<sip:%2A99200@a.example>":               "*99200",
		"<sips:200;x=1@a.example?Replaces=a>":    "200",
		"<sip:+18025550102@a.example:5061>":      "+18025550102",
		"tel:+18025550102":                       "+18025550102",
		"200":                                    "200",
		"<sip:20%000@a.example>":                 "20",
		"<sip:%00200@a.example>":                 "",
		"<sip:a.example>":                        "a.example",
		"":                                       "",
		"<>":                                     "",
	} {
		if got := referUser(in); got != want {
			t.Errorf("referUser(%q) = %q, want %q", in, got, want)
		}
	}
}

func transferConfig() *model.Config {
	const ctx = "pbx.example.com"
	return rcfg(
		dp("in", "public", "10",
			detail("0", "condition", "destination_number", "^8025550102$", ""),
			inbound(),
			detail("0", "action", "set", "campaign=spring", ""),
			detail("0", "action", "transfer", "1000 XML "+ctx, "")),
		dp("ext", ctx, "20",
			detail("0", "condition", "destination_number", `^(10\d\d)$`, ""),
			detail("0", "action", "set", "hangup_after_bridge=true", ""),
			detail("0", "action", "bridge", "user/$1@${domain_name}", "")),
		dp("sales", ctx, "30",
			detail("0", "condition", "destination_number", "^8300$", ""),
			detail("0", "action", "playback", "http://cdn/sales-${campaign}-${call_direction}.wav", "")),
		dp("out", ctx, "40",
			detail("0", "condition", "destination_number", `^\+?1?(\d{10})$`, ""),
			detail("0", "action", "bridge", "sofia/gateway/gw/$1", "")),
	)
}

func refer(t *testing.T, in *Interpreter, c *Call, target string) string {
	t.Helper()
	out, err := in.Handle(Request{Endpoint: EndpointRefer, Call: c, Query: map[string][]string{"context": {"pbx.example.com"}}, ReferTransferTarget: target})
	if err != nil {
		t.Fatal(err)
	}
	return body(out)
}

func TestBlindTransferRunsTheDialplan(t *testing.T) {
	in := rinterp(transferConfig())
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	in.Now = func() time.Time { return now }
	c := destCall("8025550102") // each request says so, also after the transfer

	in.RunVoice(c, "")
	inDomain := *c
	inDomain.Context = "pbx.example.com"
	if got := body(in.RunVoice(&inDomain, "1000")); !strings.Contains(got, `referUrl="`+rt+`/domain/d1/refer?context=pbx.example.com" referMethod="POST"`) {
		t.Fatalf("no referUrl: %s", got)
	}
	if got := body(in.RunDialResult(c, "completed")); got != "<Response><Hangup/></Response>" {
		t.Fatalf("action: %s", got)
	}
	if got := refer(t, in, c, "<sip:8300@acme.vml.voice.tel>"); !strings.Contains(got, "sales-spring-inbound.wav") {
		t.Errorf("the target must run in the domain's context with the caller's variables: %s", got)
	}
}

func TestTransferToExtensionAndBack(t *testing.T) {
	in := rinterp(transferConfig())
	c := destCall("8025550102")
	inDomain := *c
	inDomain.Context = "pbx.example.com"
	in.RunVoice(&inDomain, "1000")
	for _, ext := range []string{"1001", "1000"} {
		in.RunDialResult(c, "completed")
		if got := refer(t, in, c, "<sip:"+ext+"@x>"); !strings.Contains(got, "sip:"+ext+"@") || !strings.Contains(got, "referUrl=") {
			t.Fatalf("transfer to %s: %s", ext, got)
		}
	}
	// A dial that only reaches telephone numbers cannot be transferred.
	in.RunDialResult(c, "completed")
	if got := refer(t, in, c, "<sip:2165550101@x>"); !strings.Contains(got, "<Number>+12165550101") || strings.Contains(got, "referUrl") {
		t.Errorf("outside number: %s", got)
	}
}

func TestEndedCallIsKeptBrieflyForATransfer(t *testing.T) {
	in := rinterp(transferConfig())
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	in.Now = func() time.Time { return now }
	c := destCall("8025550102")
	inDomain := *c
	inDomain.Context = "pbx.example.com"
	answered := func() {
		in.RunVoice(c, "")
		in.RunVoice(&inDomain, "1000")
		in.RunDialResult(c, "completed")
	}

	answered()
	now = now.Add(endedTTL + time.Second)
	if in.SweepSessions(); in.LiveSessions() != 0 {
		t.Error("the ended call is still held after endedTTL")
	}
	// State lost (or swept): the context comes with the request.
	if got := refer(t, in, c, "<sip:8300@x>"); !strings.Contains(got, "sales--inbound.wav") {
		t.Errorf("transfer without state: %s", got)
	}

	// Anything but a transfer starts clean.
	answered()
	if in.RunVoice(&inDomain, "8300"); in.sessions.sessions[c.CallSid] != nil && in.sessions.sessions[c.CallSid].Vars["campaign"] != "" {
		t.Error("a new hunt inherited the variables of the ended call")
	}

	answered()
	if got := refer(t, in, c, ""); got != "<Response><Hangup/></Response>" || in.LiveSessions() != 0 {
		t.Errorf("no target: %s, %d live", got, in.LiveSessions())
	}
}

// countRedirects follows <Redirect> responses through real webhook Call
// construction (in.Webhook + in.Handle, as the HTTP server does) and returns
// how many consecutive <Redirect> documents were emitted, plus the first
// non-redirect response after them.
func countRedirects(in *Interpreter, first []byte, form url.Values, maxFollow int) (int, string) {
	raw := string(first)
	redirects := 0
	for i := 0; i < maxFollow; i++ {
		var doc struct {
			Redirect string `xml:"Redirect"`
		}
		if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
			return redirects, raw
		}
		if doc.Redirect == "" {
			return redirects, raw
		}
		redirects++
		u, err := url.Parse(doc.Redirect)
		if err != nil {
			return redirects, raw
		}
		out, err := in.Handle(in.Webhook("d1", EndpointVoice, u.Query(), form))
		if err != nil {
			return redirects, "error: " + err.Error()
		}
		raw = string(out)
	}
	return redirects, raw
}

// FreeSWITCH switch_ivr_session_transfer (src/switch_ivr.c on v1.11.4) bounds
// transfers with max_session_transfers (falling back to max_forwards), default
// 70: an unset variable counts down from 70 ("70" after the first transfer),
// a set value is decremented by one before the check, and at <= 0 the switch
// hangs up with EXCHANGE_ROUTING_ERROR (#269).
func TestTransferCircleHangsUpAtDefaultLimit(t *testing.T) {
	cfg := rcfg(
		dp("one", "pbx.example.com", "10",
			detail("0", "condition", "destination_number", "^9001$", ""),
			detail("0", "action", "transfer", "9002 XML pbx.example.com", "")),
		dp("two", "pbx.example.com", "20",
			detail("0", "condition", "destination_number", "^9002$", ""),
			detail("0", "action", "transfer", "9001 XML pbx.example.com", "")),
	)
	in := rinterp(cfg)
	c := destCall("9001")
	c.Context = "pbx.example.com"
	c.From, c.To = "+18025550102", "sip:9001@pbx.example.com"
	form := url.Values{"CallSid": {c.CallSid}, "From": {c.From}, "To": {c.To}}

	n, last := countRedirects(in, in.RunVoice(c, ""), form, 90)
	if n != 70 || !strings.Contains(last, "<Hangup") || strings.Contains(last, "<Redirect") {
		t.Fatalf("circular transfers produced %d <Redirect>s then %s, want 70 then <Hangup/>", n, last)
	}
	if in.LiveSessions() != 0 {
		t.Errorf("%d live sessions after transfer-limit hangup, want 0 (session dropped)", in.LiveSessions())
	}
	// A reused CallSid after the hangup starts a fresh budget, not a stale exhausted one.
	n2, last2 := countRedirects(in, in.RunVoice(c, ""), form, 90)
	if n2 != 70 || !strings.Contains(last2, "<Hangup") {
		t.Errorf("second call on reused CallSid: %d redirects then %s, want 70 then <Hangup/>", n2, last2)
	}
}

func TestTransferBudgetVariableSemantics(t *testing.T) {
	loop := func(setup ...model.DialplanDetail) *model.Config {
		d := []model.DialplanDetail{detail("0", "condition", "destination_number", "^9000$", "")}
		d = append(d, setup...)
		d = append(d, detail("0", "action", "transfer", "9001 XML pbx.example.com", ""))
		return rcfg(
			dp("entry", "pbx.example.com", "5", d...),
			dp("one", "pbx.example.com", "10",
				detail("0", "condition", "destination_number", "^9001$", ""),
				detail("0", "action", "transfer", "9002 XML pbx.example.com", "")),
			dp("two", "pbx.example.com", "20",
				detail("0", "condition", "destination_number", "^9002$", ""),
				detail("0", "action", "transfer", "9001 XML pbx.example.com", "")),
		)
	}

	for _, tc := range []struct {
		name   string
		setup  []model.DialplanDetail
		wantRe int
	}{
		{"max_forwards set counts down from value", []model.DialplanDetail{detail("0", "action", "set", "max_forwards=4", "")}, 3},
		{"max_forwards 1 refuses first transfer", []model.DialplanDetail{detail("0", "action", "set", "max_forwards=1", "")}, 0},
		{"max_session_transfers takes priority over max_forwards", []model.DialplanDetail{
			detail("0", "action", "set", "max_forwards=99", ""),
			detail("0", "action", "set", "max_session_transfers=2", ""),
		}, 1},
		{"explicit max_session_transfers decrements first", []model.DialplanDetail{
			detail("0", "action", "set", "max_session_transfers=3", ""),
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := rinterp(loop(tc.setup...))
			c := destCall("9000")
			c.Context = "pbx.example.com"
			c.From, c.To = "+18025550102", "sip:9000@pbx.example.com"
			form := url.Values{"CallSid": {c.CallSid}, "From": {c.From}, "To": {c.To}}
			n, last := countRedirects(in, in.RunVoice(c, ""), form, 20)
			if n != tc.wantRe || !strings.Contains(last, "<Hangup") || strings.Contains(last, "<Redirect") {
				t.Fatalf("got %d redirects then %s, want %d then <Hangup/>", n, last, tc.wantRe)
			}
		})
	}
}

// referLeg is VoiceML's request after the calling phone transferred the called
// party (live since 2026-12-28): the call is that party's leg.
func referLeg(t *testing.T, in *Interpreter, from, to, target string) (string, url.Values) {
	t.Helper()
	form := url.Values{
		"CallSid": {"CAleg"}, "ParentCallSid": {"CAcaller"}, "Direction": {"outbound-dial"}, "CallStatus": {"in-progress"},
		"From": {from}, "To": {to}, "ReferTransferTarget": {target},
	}
	out, err := in.Handle(in.Webhook("d1", EndpointRefer, url.Values{"context": {"pbx.example.com"}}, form))
	if err != nil {
		t.Fatal(err)
	}
	return body(out), form
}

func callerTransferConfig() *model.Config {
	cfg := transferConfig()
	const ctx = "pbx.example.com"
	cfg.Dialplans = append(cfg.Dialplans, dp("who", ctx, "5",
		detail("0", "condition", "destination_number", "^8400$", ""),
		detail("0", "action", "playback", "http://cdn/${caller_id_number}-${call_direction}-${toll_allow}.wav", "")))
	cfg.Provisioned.SIPDomains = map[string]string{ctx: "acme.vml.voice.tel"}
	for i := range cfg.Extensions {
		if x := &cfg.Extensions[i]; x.Extension == "1001" {
			x.UserContext = ctx
			x.Vars = map[string]string{"outbound_caller_id_number": "2165550105", "toll_allow": "domestic"}
		}
	}
	return cfg
}

func TestCallingPhoneCanTransferAnOutsideCall(t *testing.T) {
	in := rinterp(callerTransferConfig())
	form := url.Values{"CallSid": {"CAcaller"}, "From": {"sip:1001@acme.vml.voice.tel"}, "To": {"sip:2165550101@acme.vml.voice.tel"}}
	out, err := in.Handle(in.Webhook("d1", EndpointVoice, nil, form))
	if err != nil {
		t.Fatal(err)
	}
	if got := body(out); !strings.Contains(got, "<Number>+12165550101") || !strings.Contains(got, `referUrl="`+rt+`/domain/d1/refer?context=pbx.example.com"`) {
		t.Errorf("a phone's call to an outside number: %s", got)
	}
}

func TestPartyTransferredByTheCallerIsTheCalledOne(t *testing.T) {
	in := rinterp(callerTransferConfig())

	// An outside party: its own number, no rights of an extension.
	if got, _ := referLeg(t, in, "+12165550105", "+12165550101", "<sip:8400@x>"); !strings.Contains(got, "/12165550101-outbound-.wav") {
		t.Errorf("outside party: %s", got)
	}
	// An extension: called by 1000, it is 1001 that goes on, with its variables.
	if got, _ := referLeg(t, in, "1000", "sip:1001@acme.vml.voice.tel", "<sip:8400@x>"); !strings.Contains(got, "/1001--domestic.wav") {
		t.Errorf("extension: %s", got)
	}
	got, form := referLeg(t, in, "1000", "sip:1001@acme.vml.voice.tel", "<sip:2165550101@x>")
	if !strings.Contains(got, `callerId="+12165550105"`) || !strings.Contains(got, "<Number>+12165550101") {
		t.Errorf("extension to an outside number: %s", got)
	}
	// The leg's later requests are about the same party.
	form.Set("DialCallStatus", "no-answer")
	c := in.Webhook("d1", EndpointDial, nil, form).Call
	if c.Caller == nil || c.Caller.Extension != "1001" || c.CallerIDNumber != "1001" {
		t.Errorf("later request: %+v", c)
	}
}

func TestCallerThatTransferredRingsNobodyElse(t *testing.T) {
	cfg := rcfg(dp("out", "pbx.example.com", "10",
		detail("0", "condition", "destination_number", `^(\d{10})$`, ""),
		detail("0", "action", "bridge", "sofia/gateway/a/$1", ""),
		detail("0", "action", "bridge", "sofia/gateway/b/$1", "")))
	for _, tc := range []struct {
		bridged, duration string
		hangup            bool
	}{
		{"true", "", true},
		{"true", "7", false},
		{"", "", false},
	} {
		in := rinterp(cfg)
		c := destCall("2165550101")
		c.Context = "pbx.example.com"
		in.RunVoice(c, "")
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, Query: url.Values{"seq": {"1"}},
			DialCallStatus: "completed", DialBridged: tc.bridged, DialCallDuration: tc.duration})
		if err != nil {
			t.Fatal(err)
		}
		if got := body(out); strings.Contains(got, "<Hangup/>") != tc.hangup {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

func TestConferenceActionWithoutDurationGoesOn(t *testing.T) {
	in := rinterp(rcfg(dp("room", "pbx.example.com", "10",
		detail("0", "condition", "destination_number", "^8300$", ""),
		detail("0", "action", "conference", "room@default", ""),
		detail("0", "action", "playback", "http://cdn/after.wav", ""))))
	c := destCall("8300")
	c.Context = "pbx.example.com"
	in.RunVoice(c, "")
	out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, Query: url.Values{"seq": {"1"}}, DialCallStatus: "completed", DialBridged: "true"})
	if err != nil {
		t.Fatal(err)
	}
	if got := body(out); !strings.Contains(got, "after.wav") {
		t.Errorf("after a conference: %s", got)
	}
}
