package model

import (
	"encoding/json"
	"testing"
)

func TestSharedLineJSON(t *testing.T) {
	for in, want := range map[string]SharedLine{
		`{}`:                       "",
		`{"shared_line":true}`:     "shared", // v0.4.6 and earlier
		`{"shared_line":false}`:    "",
		`{"shared_line":null}`:     "",
		`{"shared_line":"1"}`:      "1",
		`{"shared_line":"shared"}`: "shared",
	} {
		var l DeviceLine
		if err := json.Unmarshal([]byte(in), &l); err != nil || l.SharedLine != want {
			t.Errorf("%s = %q, %v; want %q", in, l.SharedLine, err, want)
		}
	}
	if err := json.Unmarshal([]byte(`{"shared_line":1}`), &DeviceLine{}); err == nil {
		t.Error("a number was accepted")
	}
}
