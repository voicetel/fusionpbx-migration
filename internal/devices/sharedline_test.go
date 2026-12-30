package devices

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// Each vendor's template wants a value of its own, so the setting is sent as
// FusionPBX has it.
func TestSharedLineIsSentAsItIs(t *testing.T) {
	for _, value := range []model.SharedLine{"shared", "on", "1", "private", ""} {
		d := baseDevice("001565aabb01", "polycom/vvx450")
		d.Lines = []model.DeviceLine{
			{LineNumber: "1", ExtensionUUID: "ext-1", Extension: "1001", SharedLine: value, Enabled: true},
			{LineNumber: "2", ExtensionUUID: "ext-1", Extension: "1001", SharedLine: value, Enabled: true},
		}
		doc, err := Translate(singleIR(d), Options{})
		if err != nil || len(doc.Devices) != 1 || len(doc.Devices[0].AdditionalLines) != 1 {
			t.Fatalf("%q: %v %+v", value, err, doc)
		}
		if got := doc.Devices[0].AdditionalLines[0].SharedLine; got != string(value) {
			t.Errorf("line 2 = %q, want %q", got, value)
		}
		reported := slices.ContainsFunc(doc.Findings, func(f Finding) bool {
			return f.Kind == "line1_override" && strings.Contains(f.Message, "shared_line=")
		})
		if want := value != "" && value != "private"; reported != want {
			t.Errorf("line 1 with %q reported = %v, want %v", value, reported, want)
		}
	}
}
