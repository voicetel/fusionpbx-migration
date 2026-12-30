package devices

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestDeadKeysAreNamed(t *testing.T) {
	d := baseDevice("001565aabb01", "yealink/t54w")
	for i, value := range []string{"1001", "park+*5901", "*5902", "flow+*30", "voicemail+1001", "*97", "5901", "Park+5900", "*59011"} {
		d.Keys = append(d.Keys, model.DeviceKey{ID: string(rune('1' + i)), Category: "memory", Type: "16", Line: "1", Value: value})
	}
	doc, err := Translate(singleIR(d), Options{})
	if err != nil || len(doc.Devices) != 1 {
		t.Fatalf("%v %+v", err, doc)
	}
	if got := len(doc.Devices[0].Keys["memory"]); got != len(d.Keys) {
		t.Errorf("%d keys were imported, want %d", got, len(d.Keys))
	}
	want := map[string]string{
		"park_keys":      "memory/2 (park+*5901), memory/3 (*5902), memory/8 (Park+5900)",
		"dark_lamp_keys": "memory/4 (flow+*30), memory/5 (voicemail+1001)",
	}
	for _, f := range doc.Findings {
		if list, ok := want[f.Kind]; ok {
			if !strings.HasSuffix(f.Message, ": "+list) {
				t.Errorf("%s: %s", f.Kind, f.Message)
			}
			delete(want, f.Kind)
		}
	}
	if len(want) != 0 {
		t.Errorf("not reported: %v", want)
	}

	d.Keys = d.Keys[:1]
	if doc, _ = Translate(singleIR(d), Options{}); hasFinding(doc, "park_keys", "") || hasFinding(doc, "dark_lamp_keys", "") {
		t.Errorf("a key for an extension was reported: %+v", doc.Findings)
	}
}
