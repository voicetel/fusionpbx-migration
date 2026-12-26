package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/mapping"
)

func TestWriteHandovers(t *testing.T) {
	list := []mapping.Handover{{Extension: "1001", Name: "=HYPERLINK(1)", Email: "a@example.com", Domain: "s.vml.voice.tel",
		Code: "AAAA-BBBB", ExpiresAt: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)}}
	for _, ext := range []string{".csv", ".json"} {
		path := filepath.Join(t.TempDir(), "codes"+ext)
		if err := writeHandovers(path, ext, list); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "AAAA-BBBB") {
			t.Errorf("%s: %s", ext, raw)
		}
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", ext, st.Mode())
		}
		if ext == ".csv" && !strings.Contains(string(raw), ",'=HYPERLINK(1),") {
			t.Errorf("formula not neutralized: %s", raw)
		}
	}
}

func TestCodesNeedsAnOutputFile(t *testing.T) {
	err := cmdCodes([]string{"--ir", "ir.json", "--execute"})
	if err == nil || !strings.Contains(err.Error(), "--out") {
		t.Errorf("err = %v", err)
	}
}
