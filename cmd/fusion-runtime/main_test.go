package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1" // #nosec G505 -- Twilio's webhook signature is HMAC-SHA1
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/runtime"
)

const (
	testToken = "tenant-api-key"
	testBase  = "https://fusion.example.com"
)

func testServer(t *testing.T) *server {
	t.Helper()
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Extensions: []model.Extension{
			{UUID: "x1", DomainUUID: "d1", Extension: "1000", Enabled: true, UserContext: "pbx.example.com"},
		},
		Dialplans: []model.Dialplan{
			{UUID: "pub", DomainUUID: "d1", Context: "public", Order: "1", Enabled: true, Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^18029886911$", Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example.com/public.wav", Enabled: true},
			}},
			{UUID: "int", DomainUUID: "d1", Context: "pbx.example.com", Order: "1", Enabled: true, Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: `^\*97$`, Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example.com/internal-${caller_id_number}.wav", Enabled: true},
			}},
		},
		Provisioned: model.Provisioned{SIPDomains: map[string]string{"pbx.example.com": "pbx-example-com.vml.voice.tel"}},
	}
	in := runtime.New(cfg)
	in.BaseURL = testBase
	s := &server{tenants: []*tenant{newTenant("test", in, testToken)}, baseURL: testBase}
	s.ready.Store(true)
	return s
}

func sign(token, fullURL string, form url.Values) string {
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(fullURL)
	for _, k := range keys {
		b.WriteString(k + form.Get(k)) // the first value, as callBroadcast's sign.Compute
	}
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func post(t *testing.T, s *server, path string, form url.Values, signed bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if signed {
		req.Header.Set("X-Twilio-Signature", sign(testToken, testBase+path, form))
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func pstn() url.Values {
	return url.Values{"CallSid": {"CA1"}, "From": {"+12165285911"}, "To": {"+18029886911"}}
}

func TestSignedPSTNCall(t *testing.T) {
	rec := post(t, testServer(t), "/domain/d1/voice", pstn(), true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "public.wav") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/xml") {
		t.Errorf("content type %q", ct)
	}
}

func TestSignatureRequired(t *testing.T) {
	s := testServer(t)
	if rec := post(t, s, "/domain/d1/voice", pstn(), false); rec.Code != http.StatusForbidden {
		t.Fatalf("unsigned: %d", rec.Code)
	}
	// A signature over different parameters (tampered body) fails.
	form := pstn()
	req := httptest.NewRequest("POST", "/domain/d1/voice", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	form.Set("From", "+19999999999")
	req.Header.Set("X-Twilio-Signature", sign(testToken, testBase+"/domain/d1/voice", form))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("tampered: %d", rec.Code)
	}
}

// VoiceML signs the first value of a repeated parameter, and the runtime uses
// that one only.
func TestSignatureOfRepeatedParameter(t *testing.T) {
	form := pstn()
	form["To"] = append(form["To"], "+12165280911")
	if rec := post(t, testServer(t), "/domain/d1/voice", form, true); rec.Code != 200 || !strings.Contains(rec.Body.String(), "public.wav") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	form["To"] = []string{"+12165280911", "+18029886911"}
	req := httptest.NewRequest("POST", "/domain/d1/voice", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sign(testToken, testBase+"/domain/d1/voice", pstn()))
	rec := httptest.NewRecorder()
	testServer(t).routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a value in front of the signed one: %d", rec.Code)
	}
}

func TestRequestErrors(t *testing.T) {
	s := testServer(t)
	if rec := post(t, s, "/domain/nope/voice", pstn(), true); rec.Code != http.StatusNotFound {
		t.Errorf("unknown domain: %d", rec.Code)
	}
	if rec := post(t, s, "/domain/d1/bogus", pstn(), true); rec.Code != http.StatusNotFound {
		t.Errorf("unknown endpoint: %d", rec.Code)
	}
	noSid := pstn()
	noSid.Del("CallSid")
	if rec := post(t, s, "/domain/d1/voice", noSid, true); rec.Code != http.StatusBadRequest {
		t.Errorf("missing CallSid: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/domain/d1/voice", nil)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
	big := pstn()
	big.Set("Pad", strings.Repeat("x", maxBody+1))
	if rec := post(t, s, "/domain/d1/voice", big, true); rec.Code != http.StatusBadRequest {
		t.Errorf("oversized body: %d", rec.Code)
	}
}

func TestSIPDeviceCallUsesUserContext(t *testing.T) {
	form := url.Values{"CallSid": {"CA2"}, "From": {"sip:1000@pbx-example-com.vml.voice.tel"}, "To": {"sip:*97@pbx-example-com.vml.voice.tel"}}
	rec := post(t, testServer(t), "/domain/d1/voice", form, true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "internal-1000.wav") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestHangupDropsSession(t *testing.T) {
	s := testServer(t)
	form := url.Values{"CallSid": {"CA1"}, "CallStatus": {"completed"}}
	if rec := post(t, s, "/domain/d1/hangup", form, true); rec.Code != http.StatusNoContent {
		t.Fatalf("hangup: %d", rec.Code)
	}
}

func TestHealthAndReady(t *testing.T) {
	s := testServer(t)
	for _, p := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	s.ready.Store(false)
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("readyz while draining: %d", rec.Code)
	}
}

func TestParseFlags(t *testing.T) {
	if _, err := parseFlags([]string{"--config", "x.json"}); err == nil || !strings.Contains(err.Error(), "--base-url") {
		t.Errorf("missing base url: %v", err)
	}
	if _, err := parseFlags([]string{"--config", "x.json", "--base-url", "http://x"}); err == nil {
		t.Error("http base url must be refused")
	}
	if _, err := parseFlags([]string{"--config", "x.json", "--base-url", "http://x", "--allow-insecure-http"}); err != nil {
		t.Errorf("lab override: %v", err)
	}
	if o, err := parseFlags([]string{"--version"}); err != nil || !o.version {
		t.Errorf("--version needs nothing else: %v", err)
	}
	args := []string{"--config", "x.json", "--base-url", "https://x", "--insecure-skip-signature"}
	if _, err := parseFlags(append(args, "false", "--log-pii")); err == nil || !strings.Contains(err.Error(), `"false"`) {
		t.Errorf("a stray argument must be refused: %v", err)
	}
}

func TestLoadConfigRefusesCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ir.json")
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "x"}},
		Extensions: []model.Extension{{UUID: "e1", Password: "Secret-Pass-1"}},
	}
	if err := model.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(path, false); err == nil {
		t.Fatal("a config with passwords must be refused")
	}
	if _, err := loadConfig(path, true); err != nil {
		t.Fatalf("override: %v", err)
	}
	_ = os.Remove(path)
}

func TestMaskedLog(t *testing.T) {
	var got string
	old := phoneLike
	defer func() { phoneLike = old }()
	got = phoneLike.ReplaceAllStringFunc("dial +18029886911 pin 1234", func(m string) string {
		return strings.Repeat("•", len(m)-4) + m[len(m)-4:]
	})
	if strings.Contains(got, "8029886911") || !strings.Contains(got, "6911") || !strings.Contains(got, "1234") {
		t.Errorf("masked = %q", got)
	}
}

// TestMultiTenantRouting: two tenants in one process; each webhook is routed
// by the domain UUID in its path to the tenant that holds it and verified
// against that tenant's own key.
func TestMultiTenantRouting(t *testing.T) {
	a := testServer(t) // domain d1, key testToken
	cfgB := &model.Config{
		Domains: []model.Domain{{UUID: "d2", Name: "other.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "pub2", DomainUUID: "d2", Context: "public", Order: "1", Enabled: true,
			Details: []model.DialplanDetail{
				{Group: "0", Tag: "condition", Type: "destination_number", Data: "^18029886911$", Enabled: true},
				{Group: "0", Tag: "action", Type: "playback", Data: "https://cdn.example.com/b.wav", Enabled: true},
			},
		}},
	}
	inB := runtime.New(cfgB)
	inB.BaseURL = testBase
	b := newTenant("tenant-b", inB, "other-tenant-key")

	s := &server{tenants: append(a.tenants, b), baseURL: testBase}
	s.ready.Store(true)

	// d1 belongs to tenant A: signed with A's key it is served.
	rec := post(t, s, "/domain/d1/voice", pstn(), true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "public.wav") {
		t.Fatalf("tenant A domain: %d %s", rec.Code, rec.Body)
	}
	// d2 belongs to tenant B and only B's key verifies there.
	form := url.Values{"CallSid": {"CA2"}, "From": {"+12165285911"}, "To": {"+18029886911"}}
	rec = postSigned(t, s, "/domain/d2/voice", form, "other-tenant-key")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "b.wav") {
		t.Fatalf("tenant B domain: %d %s", rec.Code, rec.Body)
	}
	rec = postSigned(t, s, "/domain/d2/voice", form, testToken)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("tenant A's key must not open tenant B's domain: %d", rec.Code)
	}
	// An unknown domain routes nowhere.
	rec = post(t, s, "/domain/zzz/voice", pstn(), true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown domain: %d", rec.Code)
	}
}

// postSigned posts a form signed with the given key.
func postSigned(t *testing.T, s *server, path string, form url.Values, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sign(token, testBase+path, form))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func TestStoreLabelsRefuseTenantCollision(t *testing.T) {
	colliding := &options{configs: configList{"/srv/site-a/runtime.json", "/srv/site-b/runtime.json"}}
	if _, err := storeLabels(colliding, "postgres://db"); err == nil || !strings.Contains(err.Error(), "same store tenant label") {
		t.Errorf("same basename with --store=postgres: err = %v, want collision error", err)
	}
	// Without a shared store the labels are only log identities.
	if _, err := storeLabels(colliding, ""); err != nil {
		t.Errorf("no store: unexpected error %v", err)
	}
	distinct := &options{configs: configList{"/srv/site-a/runtime.json", "/srv/site-b/site-b.json"}}
	labels, err := storeLabels(distinct, "postgres://db")
	if err != nil || len(labels) != 2 || labels[0] == labels[1] {
		t.Errorf("distinct basenames: labels = %v, err = %v", labels, err)
	}
	single := &options{configs: configList{"/srv/site-a/runtime.json"}, storeTenant: "production"}
	if labels, err := storeLabels(single, "postgres://db"); err != nil || len(labels) != 1 || labels[0] != "production" {
		t.Errorf("single tenant label = %v, err = %v", labels, err)
	}
}

func TestReloadReadsTheKeyAgain(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	write := func(text string) {
		if err := os.WriteFile(key, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The config cannot be read: the key is replaced all the same.
	o := &options{configs: configList{filepath.Join(dir, "none.json")}, authTokenFiles: configList{key}}
	accepted := func(token string) bool {
		return postSigned(t, s, "/domain/d1/voice", pstn(), token).Code == http.StatusOK
	}

	write("rotated\n")
	done := make(chan struct{})
	go func() { defer close(done); reload(o, s.tenants) }()
	accepted(testToken) // a request meanwhile, for the race detector
	<-done
	if !accepted("rotated") || accepted(testToken) {
		t.Error("the new key is not the one in use")
	}
	write(" \n")
	if reload(o, s.tenants); !accepted("rotated") {
		t.Error("an empty file replaced the key")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if reload(o, s.tenants); !accepted("rotated") {
		t.Error("a missing file replaced the key")
	}
}

// A domain in two documents would leave the second tenant without webhooks.
func TestTenantsShareNoDomain(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, domains ...string) string {
		cfg := &model.Config{}
		for _, d := range domains {
			cfg.Domains = append(cfg.Domains, model.Domain{UUID: d, Name: d + ".example.com"})
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	o := &options{baseURL: testBase, insecureSkipSignature: true,
		configs: configList{write("a.json", "d1", "d2"), write("b.json", "d2")}}
	if _, _, err := buildTenants(o, []string{"", ""}, ""); err == nil || !strings.Contains(err.Error(), "a.json") || !strings.Contains(err.Error(), "d2.example.com") {
		t.Fatalf("err = %v, want one that names the domain and the other file", err)
	}

	write("b.json", "d3")
	tenants, _, err := buildTenants(o, []string{"", ""}, "")
	if err != nil {
		t.Fatal(err)
	}
	write("a.json", "d1")
	write("b.json", "d1", "d3")
	reload(o, tenants)
	if tenants[0].in.HasDomain("d2") || tenants[1].in.HasDomain("d1") || !tenants[1].in.HasDomain("d3") {
		t.Error("want a.json reloaded and b.json, which takes d1, refused")
	}
	// A domain can move to another tenant.
	write("a.json", "d2")
	if reload(o, tenants); !tenants[1].in.HasDomain("d1") {
		t.Error("d1 did not move to the second tenant")
	}
}

func TestWarnServerZone(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	cfg := &model.Config{Dialplans: []model.Dialplan{{Name: "holiday", Enabled: true, Details: []model.DialplanDetail{
		{Tag: "condition", Type: "date-time", Data: "2026-12-25 05:00:00~2026-12-26 05:00:00", Enabled: true},
	}}}}
	warnServerZone("rt.json", "", cfg)
	if got := buf.String(); !strings.Contains(got, "--default-tz") || !strings.Contains(got, "holiday") {
		t.Errorf("warning = %q", got)
	}
	buf.Reset()
	cfg.Conferences = []model.Conference{{Name: "board", Enabled: true, Rooms: []model.ConferenceRoom{{Enabled: true, StopDateTime: "2026-12-29 10:00:00"}}}}
	if warnServerZone("rt.json", "", cfg); !strings.Contains(buf.String(), "board") {
		t.Errorf("warning for a timed room = %q", buf.String())
	}
	buf.Reset()
	warnServerZone("rt.json", "UTC", cfg)
	if buf.Len() != 0 {
		t.Errorf("warning with --default-tz = %q", buf.String())
	}
}
