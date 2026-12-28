package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// The last member's offline destination is a number that DISA may not call
// without a caller ID: the group is over, and its timeout destination follows.
func TestDISARefusesTheLastOfflineDestination(t *testing.T) {
	const ctx = "pbx.example.com"
	cfg := rcfg(
		dp("a", ctx, "1", detail("0", "condition", "destination_number", "^4000$", ""),
			detail("0", "action", "set", "disa_outbound=true", ""),
			detail("0", "action", "ring_group", "rg", "")))
	cfg.Extensions[1].Vars = map[string]string{
		"forward_user_not_registered_enabled":     "true",
		"forward_user_not_registered_destination": "2165550101",
	}
	cfg.RingGroups = []model.RingGroup{{UUID: "rg", DomainUUID: "d1", Name: "sales", Extension: "4000", Enabled: true,
		Strategy: "sequence", TimeoutApp: "transfer", TimeoutData: "1000 XML " + ctx,
		Destinations: []model.RingGroupDestination{{Number: "1000"}, {Number: "1001"}}}}
	in := rinterp(cfg)
	c := pstnCall("4000")
	if out := body(in.RunVoice(c, "")); !strings.Contains(out, "sip:1000@") {
		t.Fatalf("first member: %s", out)
	}
	next := func(sipCode string) string {
		out, err := in.Handle(Request{Endpoint: EndpointDial, Call: c, DialCallStatus: "no-answer", DialSipResponseCode: sipCode})
		if err != nil {
			t.Fatal(err)
		}
		return body(out)
	}
	if out := next("487"); !strings.Contains(out, "sip:1001@") {
		t.Fatalf("second member: %s", out)
	}
	if out := next("480"); strings.Contains(out, "<Number") || !strings.Contains(out, "transfer_to=1000") {
		t.Errorf("after the refused destination: %s", out)
	}
}
