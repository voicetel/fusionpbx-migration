package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// disaConfig is stock 420_disa.xml with the given options.
func disaConfig(options ...string) *model.Config {
	rows := []model.DialplanDetail{detail("0", "condition", "destination_number", `^\*(3472)$`, ""), detail("0", "action", "answer", "", "")}
	for _, o := range options {
		rows = append(rows, detail("0", "action", "set", o, ""))
	}
	rows = append(rows, detail("0", "action", "lua", "disa.lua", ""))
	return rcfg(dp("disa", "pbx.example.com", "420", rows...),
		dp("out", "pbx.example.com", "500", detail("0", "condition", "destination_number", `^(\d{10,11})$`, ""),
			detail("0", "action", "bridge", "sofia/gateway/gw/$1", "")))
}

func TestDISA(t *testing.T) {
	in := rinterp(disaConfig("pin_number=4711", "digit_timeout=3000", "outbound_caller_id_number=+18025550106"))
	c := pstnCall("*3472")
	got := body(in.RunVoice(c, ""))
	if !strings.Contains(got, `numDigits="5" timeout="3" finishOnKey="#"`) || !strings.Contains(got, "enter your pin") {
		t.Fatalf("no PIN prompt: %s", got)
	}
	if got = body(cb(in, EndpointRead, c, "seq=1", "47")); !strings.Contains(got, "enter your pin") {
		t.Fatalf("short PIN: %s", got)
	}
	got = body(cb(in, EndpointRead, c, "seq=2", "4711"))
	if !strings.Contains(got, `numDigits="11"`) || !strings.Contains(got, "destination telephone number") {
		t.Fatalf("right PIN: %s", got)
	}
	if got = body(cb(in, EndpointRead, c, "seq=3", "12165550101")); !strings.Contains(got, "transfer_to=12165550101<") {
		t.Fatalf("number: %s", got)
	}
	got = body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=12165550101", ""))
	if !strings.Contains(got, "<Number>+12165550101</Number>") || !strings.Contains(got, `callerId="+18025550106"`) || strings.Contains(got, `callerId="+18025550102"`) {
		t.Errorf("not dialed as the DISA caller ID (the caller's own number must not present): %s", got)
	}
}

func TestDISARefusals(t *testing.T) {
	// A wrong PIN ends the call at once.
	in, c := rinterp(disaConfig("pin_number=4711")), pstnCall("*3472")
	in.RunVoice(c, "")
	if got := body(cb(in, EndpointRead, c, "seq=1", "4712")); strings.Contains(got, "<Gather") || !strings.Contains(got, "not valid") || !strings.Contains(got, "<Hangup") {
		t.Errorf("wrong PIN: %s", got)
	}
	// So does none, after three tries.
	in = rinterp(disaConfig("pin_number=4711"))
	in.RunVoice(c, "")
	cb(in, EndpointRead, c, "seq=1", "")
	cb(in, EndpointRead, c, "seq=2", "")
	if got := body(cb(in, EndpointRead, c, "seq=3", "")); strings.Contains(got, "<Gather") || !strings.Contains(got, "<Hangup") {
		t.Errorf("no PIN entered: %s", got)
	}
	// An install that never replaced the template has no PIN that fits.
	in = rinterp(disaConfig("pin_number={v_pin_number}", "pin_tries=1"))
	in.RunVoice(c, "")
	if got := body(cb(in, EndpointRead, c, "seq=1", "12345678901234")); !strings.Contains(got, "<Hangup") {
		t.Errorf("template PIN: %s", got)
	}
	// Without a PIN, only an extension may dial on.
	if got := body(rinterp(disaConfig()).RunVoice(c, "")); strings.Contains(got, "<Gather") || !strings.Contains(got, "<Hangup") {
		t.Errorf("open to everyone: %s", got)
	}
	cfg := disaConfig()
	if got := body(rinterp(cfg).RunVoice(deviceCall(cfg, "*3472"), "")); !strings.Contains(got, "destination telephone number") {
		t.Errorf("extension without a PIN: %s", got)
	}
}

func TestDISADestinations(t *testing.T) {
	c := pstnCall("*3472")
	if got := body(rinterp(disaConfig("predefined_destination=1001")).RunVoice(c, "")); !strings.Contains(got, "transfer_to=1001<") {
		t.Errorf("predefined destination: %s", got)
	}
	for option, want := range map[string]string{"fallback_destination=1000": "transfer_to=1000<", "unused=1": "<Hangup"} {
		in := rinterp(disaConfig("pin_number=4711", "extension_tries=1", option))
		in.RunVoice(c, "")
		cb(in, EndpointRead, c, "seq=1", "4711")
		if got := body(cb(in, EndpointRead, c, "seq=2", "12")); !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %s", option, got, want)
		}
	}
}

// TestDISACallerID pins the caller-ID contract: the authenticated caller
// presents the DISA caller ID — the dialplan's outbound_caller_id_number,
// else the extension behind the DISA number — on inside and outside
// destinations alike, and an outside call with none to carry is refused
// rather than going out as the caller's own number.
func TestDISACallerID(t *testing.T) {
	c := pstnCall("*3472")
	local := dp("local", "pbx.example.com", "1000",
		detail("0", "condition", "destination_number", `^100\d$`, ""),
		detail("0", "action", "bridge", "user/$1@pbx.example.com", ""))
	dial := func(cfg *model.Config, dest string) string {
		cfg.Dialplans = append(cfg.Dialplans, local)
		in := rinterp(cfg)
		in.RunVoice(c, "")
		cb(in, EndpointRead, c, "seq=1", "4711")
		got := body(cb(in, EndpointRead, c, "seq=2", dest))
		if strings.Contains(got, "<Hangup") { // the call is over
			return got
		}
		return body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to="+dest, ""))
	}
	// The dialplan's caller ID rides an inside bridge to extension 1001.
	got := dial(disaConfig("pin_number=4711", "digit_min_length=4", "outbound_caller_id_number=+18025550106"), "1001")
	if !strings.Contains(got, `callerId="+18025550106"`) || strings.Contains(got, `callerId="+18025550102"`) {
		t.Errorf("inside bridge does not present the DISA caller ID: %s", got)
	}
	// With nothing in the dialplan, the extension behind the feature code is
	// used: *3472 belongs to extension 3472.
	cfg := disaConfig("pin_number=4711")
	cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "x3472", DomainUUID: "d1", Extension: "3472", Enabled: true,
		Vars: map[string]string{"outbound_caller_id_number": "+18025497700"}})
	if got = dial(cfg, "12165550101"); !strings.Contains(got, `callerId="+18025497700"`) || strings.Contains(got, `callerId="+18025550102"`) {
		t.Errorf("outside bridge does not present the DISA extension's caller ID: %s", got)
	}
	// No caller ID anywhere: an outside call is refused, never presented as
	// the caller's own number.
	if got = dial(disaConfig("pin_number=4711"), "12165550101"); strings.Contains(got, "<Number") || strings.Contains(got, "callerId") || !strings.Contains(got, "<Hangup") {
		t.Errorf("outside call without a caller ID to carry: %s", got)
	}
}

// TestDISAPINCompare pins the constant-time PIN comparison: equal only when
// the digits equal the PIN, whatever the lengths.
func TestDISAPINCompare(t *testing.T) {
	for _, tc := range []struct {
		digits, pin string
		want        bool
	}{
		{"4711", "4711", true},
		{"4712", "4711", false},
		{"471", "4711", false},
		{"47110", "4711", false},
		{"", "4711", false},
		{"", "", true},
	} {
		if got := disaPinMatches(tc.digits, tc.pin); got != tc.want {
			t.Errorf("pinMatches(%q, %q) = %v, want %v", tc.digits, tc.pin, got, tc.want)
		}
	}
}

// Without a caller ID of the site, a call from outside still reaches what is
// inside, but no telephone number, also not as a member of a ring group. An
// extension that uses DISA presents its own.
func TestDISAWithoutCallerID(t *testing.T) {
	cfg := disaConfig("pin_number=4711", "digit_min_length=3")
	cfg.Dialplans = append(cfg.Dialplans, dp("rg", "pbx.example.com", "400",
		detail("0", "condition", "destination_number", `^(7000)$`, ""),
		detail("0", "action", "set", "ring_group_uuid=rg1", ""),
		detail("0", "action", "lua", "app.lua ring_groups", "")))
	cfg.RingGroups = []model.RingGroup{{UUID: "rg1", DomainUUID: "d1", Extension: "7000", Enabled: true, Strategy: "simultaneous",
		Destinations: []model.RingGroupDestination{{Number: "1001", TimeoutSec: "20"}, {Number: "12165550101", TimeoutSec: "20"}}}}
	for name, tc := range map[string]struct {
		call       *Call
		dest       string
		want, none string
	}{
		"ring group":        {pstnCall("*3472"), "7000", "<Sip>sip:1001@", "<Number"},
		"number":            {pstnCall("*3472"), "12165550101", "<Hangup", "<Number"},
		"extension outside": {deviceCall(cfg, "*3472"), "12165550101", `callerId="+18025550102"`, "<Hangup"},
	} {
		t.Run(name, func(t *testing.T) {
			in := rinterp(cfg)
			in.RunVoice(tc.call, "")
			cb(in, EndpointRead, tc.call, "seq=1", "4711")
			if got := body(cb(in, EndpointRead, tc.call, "seq=2", tc.dest)); !strings.Contains(got, "transfer_to="+tc.dest+"<") {
				t.Fatalf("not transferred: %s", got)
			}
			got := body(cb(in, EndpointVoice, tc.call, "context=pbx.example.com&transfer_to="+tc.dest, ""))
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.none) {
				t.Errorf("got %s, want %s and no %s", got, tc.want, tc.none)
			}
		})
	}
}

// Stock 420_disa.xml leaves outbound_caller_id_* unset. When an extension
// shares the DISA number's digits (*3472 -> extension 3472) and has no outside
// caller ID of its own, its internal extension number is not a caller ID:
// VoiceML refuses an explicit callerId that is neither owned nor verified with
// 21210 on <Sip> as well as <Number>. Inside bridges omit callerId, and outside
// numbers are refused by sanctionedSteps in the runtime (note +
// originate_disposition=OUTGOING_CALL_BARRED), not handed to VoiceML with it.
func TestDISAExtensionInternalNumberIsNotCallerID(t *testing.T) {
	local := dp("loc", "pbx.example.com", "1000",
		detail("0", "condition", "destination_number", `^(1001)$`, ""),
		detail("0", "action", "bridge", "user/$1@pbx.example.com", ""))
	for _, eff := range []string{"", "3472"} {
		cfg := disaConfig("pin_number=4711", "digit_min_length=4")
		cfg.Extensions = append(cfg.Extensions, model.Extension{
			UUID: "x3472", DomainUUID: "d1", Extension: "3472", EffectiveCIDNum: eff, Enabled: true,
		})
		cfg.Dialplans = append(cfg.Dialplans, local, dp("rg", "pbx.example.com", "700",
			detail("0", "condition", "destination_number", `^(7000)$`, ""),
			detail("0", "action", "set", "ring_group_uuid=rg1", ""),
			detail("0", "action", "lua", "app.lua ring_groups", "")))
		cfg.RingGroups = []model.RingGroup{{UUID: "rg1", DomainUUID: "d1", Extension: "7000", Enabled: true, Strategy: "simultaneous",
			Destinations: []model.RingGroupDestination{{Number: "1001", TimeoutSec: "20"}, {Number: "12165550101", TimeoutSec: "20"}}}}

		dial := func(dest string) string {
			c := pstnCall("*3472")
			c.To = "sip:*3472@pbx.example.com"
			in := rinterp(cfg)
			in.RunVoice(c, "")
			cb(in, EndpointRead, c, "seq=1", "4711")
			got := body(cb(in, EndpointRead, c, "seq=2", dest))
			if strings.Contains(got, "transfer_to=") {
				return body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to="+dest, ""))
			}
			return got
		}

		if got := dial("1001"); !strings.Contains(got, "<Sip>sip:1001@") || strings.Contains(got, "callerId=") {
			t.Errorf("EffectiveCIDNum %q: inside bridge to 1001 = %s, want <Sip> without a bogus callerId", eff, got)
		}
		if got := dial("12165550101"); !strings.Contains(got, "<Hangup") || strings.Contains(got, "<Number") || strings.Contains(got, "<Dial") {
			t.Errorf("EffectiveCIDNum %q: outside call to 12165550101 = %s, want runtime <Hangup> and no <Dial>", eff, got)
		}
		if got := dial("7000"); !strings.Contains(got, "<Sip>sip:1001@") || strings.Contains(got, "<Number") || strings.Contains(got, "callerId=") {
			t.Errorf("EffectiveCIDNum %q: ring group 7000 = %s, want internal <Sip> only and no bogus callerId", eff, got)
		}
	}
}

// #236: a DISA call from a registered extension that has no caller ID
// configured (no outbound_caller_id_number, no effective_caller_id_number)
// presents no callerId attribute on <Dial> — exactly like a non-DISA call
// from the same phone — instead of inventing callerId="<extension number>".
func TestDISAExtensionOriginWithoutCallerIDMatchesPlainBridge(t *testing.T) {
	bridge := dp("out", "pbx.example.com", "500",
		detail("0", "condition", "destination_number", `^(\d{10,11})$`, ""),
		detail("0", "action", "bridge", "sofia/gateway/gw/$1", ""))
	local := dp("loc", "pbx.example.com", "1000",
		detail("0", "condition", "destination_number", `^(1001)$`, ""),
		detail("0", "action", "bridge", "user/$1@pbx.example.com", ""))

	cfg := disaConfig("pin_number=4711", "digit_min_length=4")
	cfg.Dialplans = append(cfg.Dialplans, bridge, local)
	cfg.Extensions = append(cfg.Extensions, model.Extension{
		UUID: "x2000", DomainUUID: "d1", Extension: "2000", Enabled: true,
	}, model.Extension{
		UUID: "x1001", DomainUUID: "d1", Extension: "1001", Enabled: true,
	})

	plainCfg := rcfg(bridge, local)
	plainCfg.Extensions = append([]model.Extension(nil), cfg.Extensions...)

	pCaller := model.Extension{UUID: "p2000", DomainUUID: "d1", Extension: "2000", Enabled: true, UserContext: "pbx.example.com"}
	plainCall := func(dest string) string {
		c := destCall(dest)
		c.Context, c.Caller, c.CallerIDNumber = "pbx.example.com", &pCaller, "2000"
		return body(rinterp(plainCfg).RunVoice(c, ""))
	}
	disaCall := func(dest string) string {
		caller := model.Extension{UUID: "p2000", DomainUUID: "d1", Extension: "2000", Enabled: true, UserContext: "pbx.example.com"}
		c := destCall("*3472")
		c.Context, c.Caller, c.CallerIDNumber = "pbx.example.com", &caller, "2000"
		in := rinterp(cfg)
		in.RunVoice(c, "")
		cb(in, EndpointRead, c, "seq=1", "4711")
		cb(in, EndpointRead, c, "seq=2", dest)
		return body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to="+dest, ""))
	}

	gotPlain, gotDISA := plainCall("12165550101"), disaCall("12165550101")
	if strings.Contains(gotPlain, "callerId=") {
		t.Fatalf("precondition: plain bridge unexpectedly carries callerId: %s", gotPlain)
	}
	if strings.Contains(gotDISA, "callerId=") || !strings.Contains(gotDISA, "<Number>+12165550101</Number>") {
		t.Errorf("extension DISA outside dial = %s, want <Number> with no callerId like %s", gotDISA, gotPlain)
	}
	if gotIn := disaCall("1001"); !strings.Contains(gotIn, "<Sip>sip:1001@") || strings.Contains(gotIn, `callerId="2000"`) {
		t.Errorf("extension DISA inside dial = %s, want <Sip> without bare extension callerId", gotIn)
	}
}

// An extension with an E.164 effective_caller_id_number (but no
// outbound_caller_id_number) still presents it through DISA.
func TestDISAExtensionE164EffectiveCallerID(t *testing.T) {
	cfg := disaConfig("pin_number=4711", "digit_min_length=4")
	cfg.Extensions = append(cfg.Extensions, model.Extension{
		UUID: "x3472", DomainUUID: "d1", Extension: "3472", EffectiveCIDNum: "+18025497700", Enabled: true,
	})
	c := pstnCall("*3472")
	c.To = "sip:*3472@pbx.example.com"
	in := rinterp(cfg)
	in.RunVoice(c, "")
	cb(in, EndpointRead, c, "seq=1", "4711")
	cb(in, EndpointRead, c, "seq=2", "12165550101")
	got := body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=12165550101", ""))
	if !strings.Contains(got, `<Number>+12165550101</Number>`) || !strings.Contains(got, `callerId="+18025497700"`) {
		t.Errorf("E.164 effective_caller_id_number not presented on outside DISA call: %s", got)
	}
}
