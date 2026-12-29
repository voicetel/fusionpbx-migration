package devices

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImportIsNotTurnedIntoARead(t *testing.T) {
	var got []string
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method)
	}))
	defer target.Close()
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusMovedPermanently)
	}))
	defer moved.Close()

	c := &Client{BaseURL: moved.URL, AccountSid: "AC1", APIKey: "k"}
	_, _, err := c.importDevices([]ImportDevice{{}})
	if err == nil || !strings.Contains(err.Error(), "HTTP 301: redirected to "+target.URL) {
		t.Errorf("error %v does not name the new address", err)
	}
	if len(got) != 0 {
		t.Errorf("the target saw %q", got)
	}
}
