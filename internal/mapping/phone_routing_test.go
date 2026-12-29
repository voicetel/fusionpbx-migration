package mapping

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

// The routing from before the migration survives a change whose answer is
// lost, and a refused change leaves nothing in the ledger.
func TestFormerRoutingIsRecordedFirst(t *testing.T) {
	const key, before, after = "phone:+12165550101", "https://old.example.com/v", "https://rt.example.com/v"
	for name, tc := range map[string]struct {
		status  int // of the first change; 0 makes it and cuts the connection
		applied bool
		kept    bool
	}{
		"answer lost":  {0, true, true},
		"server error": {http.StatusBadGateway, true, true},
		"refused":      {http.StatusBadRequest, false, false},
		"gone":         {http.StatusNotFound, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex // a cut connection orders nothing
			var saved map[string]Created
			voice, changes := before, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				_ = r.ParseForm()
				if r.Method == http.MethodPost {
					changes++
					if p := saved[key].Previous; p == nil || p.VoiceURL != before {
						t.Errorf("change %d: the saved ledger has %+v", changes, saved)
					}
					if changes > 1 || tc.applied {
						voice = r.PostForm.Get("VoiceUrl")
					}
					if changes == 1 {
						if tc.status == 0 {
							panic(http.ErrAbortHandler)
						}
						w.WriteHeader(tc.status)
						return
					}
				}
				row := map[string]any{"sid": "PN1", "phone_number": "+12165550101", "voice_url": voice}
				if r.URL.Query().Has("PhoneNumber") {
					row = map[string]any{"incoming_phone_numbers": []any{row}}
				}
				_ = json.NewEncoder(w).Encode(row)
			}))
			defer server.Close()

			e := &Executor{
				Target:  Target{AccountSid: "AC1"},
				State:   &State{Created: map[string]Created{}},
				Client:  &Client{BaseURL: server.URL, AccountSid: "AC1", APIKey: "k", MaxAttempts: 1},
				Persist: func(s *State) error { saved = maps.Clone(s.Created); return nil },
			}
			op := Op{Kind: "phone_number", Key: key, Form: url.Values{"PhoneNumber": {"+12165550101"}, "VoiceUrl": {after}}}

			state := func() (string, int) {
				mu.Lock()
				defer mu.Unlock()
				return voice, changes
			}
			res := e.executePhone(op)
			if _, n := state(); res.Status != "failed" || n != 1 {
				t.Fatalf("first run: %+v after %d change(s)", res, n)
			}
			if _, ok := saved[key]; ok != tc.kept {
				t.Errorf("the saved ledger after the failure: %+v", saved)
			}
			res = e.executePhone(op)
			if now, _ := state(); res.Status != "updated" || now != after {
				t.Fatalf("second run: %+v, VoiceUrl %s", res, now)
			}
			_, err := e.Teardown(false)
			if now, _ := state(); err != nil || now != before {
				t.Errorf("teardown left VoiceUrl %s (%v)", now, err)
			}
		})
	}
}
