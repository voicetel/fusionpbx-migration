package runtime

import (
	"encoding/xml"
	"testing"

	"fusionpbx-migration/internal/model"
)

// A value that XML cannot hold must not cost the caller the call.
func TestTwiMLIsValidXMLForAnyValue(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp1", DomainUUID: "d1", Name: "d", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: `^1$`, Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "say:${caller_id_name}", Enabled: true},
			},
		}},
	}
	for name, want := range map[string]string{
		"A\x00\x01\x1fB":   "AB",
		"Jos\xe9":          "Jos\uFFFD",
		"A\uFFFE\uFFFFB":   "AB",
		"Zoë & \U0001F600": "Zoë & \U0001F600",
	} {
		out := New(cfg).RunVoice(&Call{
			CallSid: "CA1", DomainUUID: "d1", Context: "public", DestinationNumber: "1", CallerIDName: name,
		}, "")
		var doc struct{ Say string }
		if err := xml.Unmarshal(out, &doc); err != nil {
			t.Errorf("%q: %v in %q", name, err, out)
		} else if doc.Say != want {
			t.Errorf("%q: said %q, want %q", name, doc.Say, want)
		}
		if got := escapeAttr(name); got != escapeText(name) {
			t.Errorf("%q: attribute %q differs from text", name, got)
		}
	}
}
