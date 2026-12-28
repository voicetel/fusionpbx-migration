package runtime

import (
	"net/url"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestReadFinishedOnKeyRecoversResultAndTermRules(t *testing.T) {
	cases := []struct {
		name       string
		readData   string
		digits     string
		finKey     string // <Gather> FinishedOnKey form value
		wantVars   string // expected ${pin}-${read_result}
		wantFinish string
	}{
		{"partial timeout bare", "2 9 silence pin 10000 #", "12", "", "12-timeout", `finishOnKey="#"`},
		{"early pound bare min met", "2 9 silence pin 10000 #", "12", "#", "12-success", `finishOnKey="#"`},
		{"numDigits reached bare", "2 4 silence pin 10000 #", "1234", "", "1234-success", `finishOnKey="#"`},
		{"partial timeout required =#", "2 9 silence pin 10000 =#", "12", "", "12-failure", `finishOnKey="#"`},
		{"terminator pressed =#", "2 9 silence pin 10000 =#", "12", "#", "12-success", `finishOnKey="#"`},
		{"keep +# ends on pound with # kept", "2 9 silence pin 10000 +#", "12", "#", "12#-success", `finishOnKey="#"`},
		{"x keep and failure on pound", "2 9 silence pin 10000 x#", "12", "#", "12#-failure", `finishOnKey="#"`},
		{"too few on timeout failure", "4 9 silence pin 10000 #", "12", "", "12-failure", `finishOnKey="#"`},
		{"x prefix timeout without pound gives timeout", "2 9 silence pin 10000 x#", "12", "", "12-timeout", `finishOnKey="#"`},
		{"empty timeout failure", "2 9 silence pin 10000 #", "", "", "-failure", `finishOnKey="#"`},
		{"only the terminator, plain", "1 9 silence pin 10000 #", "", "#", "-failure", `actionOnEmptyResult="true"`},
		{"only the terminator, kept", "1 9 silence pin 10000 +#", "", "#", "#-success", `actionOnEmptyResult="true"`},
		{"only the terminator, x", "1 9 silence pin 10000 x#", "", "#", "#-failure", `actionOnEmptyResult="true"`},
		{"one key asked for, terminator kept", "1 1 silence pin 10000 +#", "", "#", "-success", `actionOnEmptyResult="true"`},
		{"one key asked for, digit", "1 1 silence pin 10000 +#", "5", "", "5-success", `actionOnEmptyResult="true"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &model.Config{
				Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
				Dialplans: []model.Dialplan{{
					UUID: "dp", DomainUUID: "d1", Name: "d", Context: "public", Order: "10", Enabled: true,
					Details: []model.DialplanDetail{
						{Group: "0", Tag: "condition", Type: "destination_number", Data: "^500$", Enabled: true},
						{Group: "0", Tag: "action", Type: "read", Data: tc.readData, Enabled: true},
						{Group: "0", Tag: "action", Type: "playback", Data: "http://cdn/${pin}-${read_result}.wav", Enabled: true},
					},
				}},
			}
			in := New(cfg)
			in.BaseURL = "https://rt.example.com"
			c := &Call{CallSid: "CA-r", DomainUUID: "d1", DomainName: "pbx.example.com", Context: "public", DestinationNumber: "500", CallerIDNumber: "+18025550102"}
			out := string(in.RunVoice(c, ""))
			if !strings.Contains(out, tc.wantFinish) {
				t.Errorf("Gather attrs: got %s, want finishOnKey matching %s", out, tc.wantFinish)
			}
			q := url.Values{"seq": {"1"}}
			form := url.Values{"CallSid": {"CA-r"}, "From": {"+18025550102"}, "To": {"500"}, "Digits": {tc.digits}, "FinishedOnKey": {tc.finKey}}
			req := in.Webhook("d1", EndpointRead, q, form)
			gotBytes, err := in.Handle(req)
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			got := string(gotBytes)
			if !strings.Contains(got, "http://cdn/"+tc.wantVars+".wav") {
				t.Errorf("got %s, want .../%s.wav", got, tc.wantVars)
			}
		})
	}
}
