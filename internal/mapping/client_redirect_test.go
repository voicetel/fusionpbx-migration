package mapping

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRedirectKeepsMethod(t *testing.T) {
	var got []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = append(got, r.Method+" "+r.PostForm.Get("VoiceUrl"))
		_, _ = w.Write([]byte(`{"sid":"PN1"}`))
	}))
	defer target.Close()

	for _, status := range []int{301, 302, 303, 307, 308} {
		requests := 0
		moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			http.Redirect(w, r, target.URL+r.URL.Path, status)
		}))
		c := &Client{BaseURL: moved.URL, AccountSid: "AC1", APIKey: "k"}

		got = nil
		_, updateErr := c.Update("/IncomingPhoneNumbers/PN1", url.Values{"VoiceUrl": {"new"}})
		deleteErr := c.Delete("/SIP/Domains/SD1")
		writes := strings.Join(got, ",")
		if _, err := c.Get("/IncomingPhoneNumbers/PN1", nil); err != nil {
			t.Errorf("%d: a read is not followed: %v", status, err)
		}
		moved.Close()

		if status >= 307 {
			if updateErr != nil || deleteErr != nil || writes != "POST new,DELETE " {
				t.Errorf("%d: %v, %v, target saw %q", status, updateErr, deleteErr, writes)
			}
			continue
		}
		if writes != "" {
			t.Errorf("%d: the target saw %q", status, writes)
		}
		if requests != 3 {
			t.Errorf("%d: %d requests, want 3 (a redirect is not retried)", status, requests)
		}
		for _, err := range []error{updateErr, deleteErr} {
			var e *APIError
			if !errors.As(err, &e) || e.Status != status || !strings.Contains(e.Message, target.URL) {
				t.Errorf("%d: error %v does not name the new address", status, err)
			}
		}
	}
}

func TestRedirectLoopEnds(t *testing.T) {
	requests := 0
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer loop.Close()
	c := &Client{BaseURL: loop.URL, AccountSid: "AC1", APIKey: "k", MaxAttempts: 1}
	if err := c.Delete("/SIP/Domains/SD1"); err == nil || requests != 10 {
		t.Errorf("%d requests, error %v", requests, err)
	}
}
