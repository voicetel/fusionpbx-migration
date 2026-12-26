package main

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

// lampTenant is a tenant whose VoiceML answers with *status, and the reports
// it received.
func lampTenant(t *testing.T, status *int) (l *lamps, cfg *model.Config, reports func() []string) {
	t.Helper()
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, key, _ := r.BasicAuth()
		_ = r.ParseForm()
		got = append(got, strings.Join([]string{r.Method, r.URL.Path, user, key,
			r.PostForm.Get("NewMessages") + "/" + r.PostForm.Get("OldMessages")}, " "))
		w.WriteHeader(*status)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	cfg = &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{{UUID: "x1", DomainUUID: "d1", Extension: "1000"}, {UUID: "x2", DomainUUID: "d1", Extension: "1001"}},
		Voicemails: []model.Voicemail{
			{UUID: "v1", DomainUUID: "d1", Extension: "1000", Enabled: true, Messages: []model.VoicemailMessage{{UUID: "m1"}, {UUID: "m2", Status: "saved"}}},
			{UUID: "v2", DomainUUID: "d1", Extension: "1001", Enabled: true},
		},
		Provisioned: model.Provisioned{AccountSid: "AC1", APIBaseURL: srv.URL,
			SIPDomainSids: map[string]string{"d1": "SD1"}, Extensions: map[string]string{"x1": "1000", "x2": "1001"}},
	}
	l = newLamps(newTenant("test", runtime.New(cfg), "key"), true)
	l.client.MinInterval, l.client.Sleep = 0, func(time.Duration) {}
	return l, cfg, func() []string { r := got; got = nil; return r }
}

func lampReport(user, counts string) string {
	return "POST /2010-04-01/Accounts/AC1/SIP/Domains/SD1/MessageWaiting/" + user + ".json AC1 key " + counts
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

func TestLampsReportChangesOnly(t *testing.T) {
	status := http.StatusOK
	l, cfg, reports := lampTenant(t, &status)
	expect := func(step string, want ...string) {
		t.Helper()
		l.report(context.Background())
		if got := reports(); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", step, got, want)
		}
	}
	expect("start", lampReport("1000", "1/1"), lampReport("1001", "0/0"))
	expect("nothing changed")

	next := *cfg
	next.Voicemails = cfg.Voicemails[1:]
	l.tn.in.Reload(&next)
	expect("mailbox gone", lampReport("1000", "0/0"))
	expect("said once")
}

func TestLampsRetryFailures(t *testing.T) {
	out := captureLog(t)
	status := http.StatusUnauthorized
	l, _, reports := lampTenant(t, &status)
	for range 2 {
		l.report(context.Background())
		if got := reports(); len(got) != 1 {
			t.Fatalf("a failure should end the round after one request, got %q", got)
		}
	}
	if n := strings.Count(out.String(), "HTTP 401"); n != 1 {
		t.Errorf("failure logged %d times, want once:\n%s", n, out)
	}
	status = http.StatusOK
	l.report(context.Background())
	if got := reports(); len(got) != 2 {
		t.Errorf("after the failure: %q, want both users", got)
	}
	if !strings.Contains(out.String(), "reporting again") {
		t.Errorf("recovery not logged:\n%s", out)
	}
}

func TestLampsRefusedCountsAreNotRepeated(t *testing.T) {
	out := captureLog(t)
	status := http.StatusBadRequest
	l, _, reports := lampTenant(t, &status)
	l.report(context.Background())
	if got := reports(); len(got) != 2 {
		t.Errorf("one refusal must not stop the others: %q", got)
	}
	l.report(context.Background())
	if got := reports(); len(got) != 0 {
		t.Errorf("refused counts sent again: %q", got)
	}
	if s := out.String(); strings.Count(s, "2 report(s) refused") != 1 || strings.Contains(s, "again\n") {
		t.Errorf("log:\n%s", s)
	}
}

// A 404 is about the SIP domain: a stale SID, or a VoiceML without the
// resource. It must not leave the lamps dark once that is put right.
func TestLampsUnknownDomain(t *testing.T) {
	out := captureLog(t)
	status := http.StatusNotFound
	l, cfg, reports := lampTenant(t, &status)
	for range 2 {
		l.report(context.Background())
		if got := reports(); len(got) != 1 {
			t.Fatalf("one request per look finds out, got %q", got)
		}
	}
	if s := out.String(); strings.Count(s, "does not know SIP domain(s) SD1 ") != 1 {
		t.Errorf("want one line:\n%s", s)
	}
	status = http.StatusOK
	l.report(context.Background())
	if got := reports(); !slices.Equal(got, []string{lampReport("1000", "1/1"), lampReport("1001", "0/0")}) {
		t.Errorf("recovery without a new message: %q", got)
	}
	if !strings.Contains(out.String(), "reporting again") {
		t.Errorf("recovery not logged:\n%s", out)
	}

	// The lamps of a domain that is gone on both sides are forgotten.
	status = http.StatusNotFound
	next := *cfg
	next.Extensions = nil
	l.tn.in.Reload(&next)
	l.report(context.Background())
	reports()
	l.report(context.Background())
	if got := reports(); len(got) != 0 {
		t.Errorf("a removed domain is still reported: %q", got)
	}
}

// The other domains are reported while one is unknown.
func TestLampsUnknownDomainAlone(t *testing.T) {
	captureLog(t)
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		if strings.Contains(r.URL.Path, "/SD1/") {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	status := http.StatusOK
	l, cfg, _ := lampTenant(t, &status)
	next := *cfg
	next.Domains = append(slices.Clone(cfg.Domains), model.Domain{UUID: "d2", Name: "two.example.com"})
	next.Extensions = append(slices.Clone(cfg.Extensions), model.Extension{UUID: "x3", DomainUUID: "d2", Extension: "2000"})
	next.Voicemails = append(slices.Clone(cfg.Voicemails), model.Voicemail{UUID: "v3", DomainUUID: "d2", Extension: "2000", Enabled: true})
	next.Provisioned = model.Provisioned{AccountSid: "AC1", APIBaseURL: srv.URL,
		SIPDomainSids: map[string]string{"d1": "SD1", "d2": "SD2"}, Extensions: map[string]string{"x1": "1000", "x2": "1001", "x3": "2000"}}
	l.tn.in.Reload(&next)
	l.report(context.Background())
	if len(got) != 2 || !strings.Contains(got[1], "/SD2/MessageWaiting/2000") {
		t.Errorf("reports: %q", got)
	}
}

func TestLampsOff(t *testing.T) {
	out := captureLog(t)
	status := http.StatusOK
	l, cfg, reports := lampTenant(t, &status)
	l.allowHTTP = false
	l.report(context.Background())
	old := *cfg
	old.Provisioned.SIPDomainSids = nil
	l.allowHTTP = true
	l.tn.in.Reload(&old)
	l.report(context.Background())
	if got := reports(); len(got) != 0 {
		t.Errorf("reported: %q", got)
	}
	for _, want := range []string{"without https", "run map --execute again"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

// A change during a call is reported without waiting for the next look.
func TestLampsRunOnChange(t *testing.T) {
	status := http.StatusOK
	l, _, _ := lampTenant(t, &status)
	l.tn.in.OnMessages()
	l.tn.in.OnMessages() // does not block
	select {
	case <-l.changed:
	default:
		t.Fatal("no report is due")
	}
}
