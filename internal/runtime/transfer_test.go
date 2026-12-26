package runtime

import (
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
		"<sip:+18029886911@a.example:5061>":      "+18029886911",
		"tel:+18029886911":                       "+18029886911",
		"200":                                    "200",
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
			detail("0", "condition", "destination_number", "^8029886911$", ""),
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
	c := destCall("8029886911") // each request says so, also after the transfer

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
	c := destCall("8029886911")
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
	if got := refer(t, in, c, "<sip:2165285911@x>"); !strings.Contains(got, "<Number>+12165285911") || strings.Contains(got, "referUrl") {
		t.Errorf("outside number: %s", got)
	}
}

func TestEndedCallIsKeptBrieflyForATransfer(t *testing.T) {
	in := rinterp(transferConfig())
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	in.Now = func() time.Time { return now }
	c := destCall("8029886911")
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
