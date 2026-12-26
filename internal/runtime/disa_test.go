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
	in := rinterp(disaConfig("pin_number=4711", "digit_timeout=3000"))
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
	if got = body(cb(in, EndpointRead, c, "seq=3", "12165285911")); !strings.Contains(got, "transfer_to=12165285911<") {
		t.Fatalf("number: %s", got)
	}
	got = body(cb(in, EndpointVoice, c, "context=pbx.example.com&transfer_to=12165285911", ""))
	if !strings.Contains(got, "<Number>+12165285911</Number>") || !strings.Contains(got, `callerId="+18029886911"`) {
		t.Errorf("not dialed as the caller: %s", got)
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
