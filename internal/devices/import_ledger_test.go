package devices

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/mapping"
)

// The phones of an import whose answer is lost are the migration's own, and a
// refused import leaves nothing in the ledger.
func TestPhonesAreRecordedBeforeTheImport(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		carried bool // the import is carried out before it answers status
	}{
		"answer lost": {http.StatusGatewayTimeout, true},
		"refused":     {http.StatusBadRequest, false},
	} {
		t.Run(name, func(t *testing.T) {
			a, c := newApps(t)
			a.phones[mac2] = ImportDevice{DomainSID: "SD1"} // there before
			a.other = []string{mac3}
			var saved map[string]mapping.ImportedDevice
			broken := true
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					a.ServeHTTP(w, r)
					return
				}
				if len(saved) != 3 || saved[mac1].Adopted || !saved[mac2].Adopted {
					t.Errorf("the saved ledger at the import: %+v", saved)
				}
				if !broken {
					a.ServeHTTP(w, r)
					return
				}
				if tc.carried {
					a.ServeHTTP(httptest.NewRecorder(), r)
				}
				w.WriteHeader(tc.status)
			}))
			defer front.Close()
			c.BaseURL = front.URL

			state, cfg := mapped(), site(mac1, mac2, mac3)
			im := importer(c, state)
			im.Persist = func(s *mapping.State) error { saved = maps.Clone(s.Devices); return nil }
			doc, err := Translate(cfg, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := im.Run(cfg, doc); err == nil || !strings.Contains(err.Error(), "HTTP") {
				t.Fatalf("first run: %v", err)
			}
			if want := map[bool]int{true: 3, false: 0}[tc.carried]; len(saved) != want {
				t.Errorf("the saved ledger after the failure has %+v, want %d phones", saved, want)
			}

			broken = false
			if got := run(t, im, cfg); !strings.Contains(got, mac1+"=") || strings.Contains(got, mac1+"=failed") {
				t.Fatalf("second run: %s", got)
			}
			if _, err := im.Remove(false); err != nil {
				t.Fatal(err)
			}
			if left := slices.Collect(maps.Keys(a.phones)); len(left) != 1 || left[0] != mac2 {
				t.Errorf("teardown left the phones %v, want only the one that was there before", left)
			}
		})
	}
}
