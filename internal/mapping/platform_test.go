package mapping

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// newPlatform serves h as the platform serves its 2010-04-01 API: JSON only
// under a path that ends in .json, XML otherwise. h sees the path without the
// suffix.
func newPlatform(h http.Handler) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/2010-04-01/") {
			path, ok := strings.CutSuffix(r.URL.Path, ".json")
			if !ok {
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, "<?xml version='1.0' encoding='UTF-8'?><TwilioResponse/>")
				return
			}
			r.URL.Path, r.URL.RawPath = path, ""
		}
		h.ServeHTTP(w, r)
	}))
}

func TestClientAsksForJSONPaths(t *testing.T) {
	c := &Client{AccountSid: "AC1"}
	for path, want := range map[string]string{
		"/SIP/Domains":                        "/2010-04-01/Accounts/AC1/SIP/Domains.json",
		"/SIP/Domains?PageSize=1000":          "/2010-04-01/Accounts/AC1/SIP/Domains.json?PageSize=1000",
		"/SIP/Domains.json?Page=1&PageSize=2": "/2010-04-01/Accounts/AC1/SIP/Domains.json?Page=1&PageSize=2",
		"/v1/ByocTrunks?PageSize=1000":        "/v1/ByocTrunks?PageSize=1000",
	} {
		if got := c.absolute(path); got != want {
			t.Errorf("absolute(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestClientReadsThePlatformsAnswers(t *testing.T) {
	srv := newPlatform(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = io.WriteString(w, `{"sid":"SD1"}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, AccountSid: "AC1", APIKey: "k", MaxAttempts: 1}
	if _, err := c.Create("/SIP/Domains", url.Values{"DomainName": {"a"}}, ""); err != nil {
		t.Error(err)
	}
	if _, err := c.Update("/SIP/Domains/SD1", url.Values{"FriendlyName": {"a"}}); err != nil {
		t.Error(err)
	}
	if _, err := c.Get("/IncomingPhoneNumbers", url.Values{"PhoneNumber": {"+12165550101"}}); err != nil {
		t.Error(err)
	}
	if err := c.Delete("/SIP/Domains/SD1"); err != nil {
		t.Error(err)
	}
}
