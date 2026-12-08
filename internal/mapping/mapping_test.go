package mapping

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// testConfig is a minimal synthetic IR: one domain, two extensions (one
// without a password), an ACL with allow + deny nodes, a queue, and phone
// assignments (one valid, one for an unknown domain).
func testConfig() *model.Config {
	return &model.Config{
		Domains: []model.Domain{{
			UUID: "d-uuid-1",
			Name: "pbx.example.com",
		}},
		Extensions: []model.Extension{
			{UUID: "e-uuid-1", DomainUUID: "d-uuid-1", Extension: "1000", Password: "secret-1", Enabled: true},
			{UUID: "e-uuid-2", DomainUUID: "d-uuid-1", Extension: "1001", Enabled: true}, // no password
			{UUID: "e-uuid-3", DomainUUID: "d-uuid-1", Extension: "1002", Password: "x", Enabled: false},
		},
		Queues: []model.Queue{{UUID: "q-uuid-1", DomainUUID: "d-uuid-1", Name: "support", Extension: "7300", Strategy: "longest-idle-agent"}},
		ACLs: []model.AccessControl{{
			UUID:   "acl-uuid-1",
			Name:   "domains",
			Domain: "pbx.example.com",
			Nodes:  []string{"allow 10.0.0.0/8", "deny 10.1.2.3", "203.0.113.5"},
		}},
	}
}

func opts() Options {
	return Options{
		RuntimeBaseURL:   "https://fusion.example.com:8090/",
		PhoneAssignments: map[string]string{"+16313530000": "d-uuid-1", "+12165285911": "no-such-domain"},
	}
}

func TestPlanShape(t *testing.T) {
	plan, err := Plan(testConfig(), opts())
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}

	if got := plan.SIPDomains["pbx.example.com"]; got != "pbx-example-com.vml.voice.tel" {
		t.Errorf("SIPDomains = %q", got)
	}

	// Executable ops, in order.
	var kinds []string
	for _, op := range plan.Ops {
		if op.Executable() {
			kinds = append(kinds, op.Kind)
		}
	}
	want := []string{
		"sip_domain", "credential_list", "credential",
		"domain_mapping", "domain_mapping", "domain_mapping",
		"application", "ip_acl", "ip_address", "ip_address",
		"domain_mapping", "queue", "phone_number",
	}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Errorf("op order:\n got %v\nwant %v", kinds, want)
	}

	byKind := map[string][]Op{}
	for _, op := range plan.Ops {
		byKind[op.Kind] = append(byKind[op.Kind], op)
	}

	// SIP Domain carries the runtime voice URL and registration.
	sd := byKind["sip_domain"][0]
	if got := sd.Form.Get("VoiceUrl"); got != "https://fusion.example.com:8090/domain/d-uuid-1/voice" {
		t.Errorf("VoiceUrl = %q", got)
	}
	if sd.Form.Get("SipRegistration") != "true" {
		t.Error("SipRegistration not true")
	}

	// Only the enabled extension with a password gets a credential.
	var creds []Op
	for _, op := range byKind["credential"] {
		if op.Executable() {
			creds = append(creds, op)
		}
	}
	if len(creds) != 1 {
		t.Fatalf("credentials = %d, want 1", len(creds))
	}
	cred := creds[0]
	if cred.Form.Get("Username") != "1000" || cred.Form.Get("Password") != "secret-1" {
		t.Errorf("credential form = %v", cred.Form)
	}
	if !strings.Contains(cred.Path, "{state:credential_list:d-uuid-1}") {
		t.Errorf("credential path lacks parent state ref: %q", cred.Path)
	}

	// Three credential-list mapping surfaces.
	var surfaces []string
	for _, op := range byKind["domain_mapping"] {
		if op.Form.Has("CredentialListSid") {
			surfaces = append(surfaces, op.Note)
		}
	}
	wantSurfaces := "CredentialListMappings,Auth/Calls/CredentialListMappings,Auth/Registrations/CredentialListMappings"
	if strings.Join(surfaces, ",") != wantSurfaces {
		t.Errorf("mapping surfaces = %v", surfaces)
	}

	// ACL: allow and bare nodes become IpAddresses; the deny node is a skip.
	var ips []string
	for _, op := range byKind["ip_address"] {
		if !op.Executable() {
			if !strings.Contains(op.SkipReason, "deny node 10.1.2.3") {
				t.Errorf("deny skip reason = %q", op.SkipReason)
			}
			continue
		}
		ips = append(ips, op.Form.Get("IpAddress")+"/"+op.Form.Get("CidrPrefixLength"))
	}
	if strings.Join(ips, ",") != "10.0.0.0/8,203.0.113.5/32" {
		t.Errorf("ip addresses = %v", ips)
	}

	// Queue friendly name prefers "<extension>-<name>".
	if got := byKind["queue"][0].Form.Get("FriendlyName"); got != "7300-support" {
		t.Errorf("queue FriendlyName = %q", got)
	}

	// Skips: passwordless extension and unknown phone domain.
	var skips []string
	for _, op := range plan.Ops {
		if !op.Executable() {
			skips = append(skips, op.SkipReason)
		}
	}
	if len(skips) != 3 {
		t.Fatalf("skips = %v, want 3", skips)
	}
	if !strings.Contains(skips[0], "1001") || !strings.Contains(skips[0], "no password") {
		t.Errorf("skip[0] = %q", skips[0])
	}
	if !strings.Contains(skips[2], "+12165285911") {
		t.Errorf("skip[2] = %q", skips[2])
	}
}

func TestPlanDomainLabelOverride(t *testing.T) {
	o := opts()
	o.DomainLabels = map[string]string{"pbx.example.com": "voicetel"}
	plan, err := Plan(testConfig(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.SIPDomains["pbx.example.com"]; got != "voicetel.vml.voice.tel" {
		t.Errorf("SIPDomains = %q", got)
	}
}

func TestSanitizeLabel(t *testing.T) {
	cases := map[string]string{
		"pbx.example.com": "pbx-example-com",
		"PBX.Example.COM": "pbx-example-com",
		"a__b--c":         "a-b-c",
		".leading.dot":    "leading-dot",
		"trailing.dot...": "trailing-dot",
		"voicetel":        "voicetel",
		"exämple.eu":      "ex-mple-eu",
	}
	for in, want := range cases {
		if got := sanitizeLabel(in); got != want {
			t.Errorf("sanitizeLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitCIDR(t *testing.T) {
	ip, prefix, err := splitCIDR("203.0.113.5")
	if err != nil || ip != "203.0.113.5" || prefix != "32" {
		t.Errorf("bare = %q,%q,%v", ip, prefix, err)
	}
	ip, prefix, err = splitCIDR("10.0.0.0/8")
	if err != nil || ip != "10.0.0.0" || prefix != "8" {
		t.Errorf("cidr = %q,%q,%v", ip, prefix, err)
	}
	if _, _, err := splitCIDR("10.0.0.0/"); err == nil {
		t.Error("empty prefix: want error")
	}
	if _, _, err := splitCIDR("10.0.0.0/x"); err == nil {
		t.Error("non-numeric prefix: want error")
	}
	if _, _, err := splitCIDR(""); err == nil {
		t.Error("empty: want error")
	}
}

func TestExecutorDryRun(t *testing.T) {
	cfg := testConfig()
	state := &State{Created: map[string]Created{}}
	plan, err := Plan(cfg, opts())
	if err != nil {
		t.Fatal(err)
	}

	// A client pointed at a dead address proves the dry run sends nothing.
	e := &Executor{
		Target: Target{DryRun: true, AccountSid: "ACtest"},
		State:  state,
		Client: &Client{BaseURL: "http://127.0.0.1:1", AccountSid: "ACtest"},
	}
	res, err := e.Run(plan, cfg, opts())
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 0 || res.Created != 0 {
		t.Errorf("dry run: failed=%d created=%d, want 0/0", res.Failed, res.Created)
	}
	if len(state.Created) != 0 {
		t.Errorf("dry run wrote state: %v", state.Created)
	}
	if got := cfg.Provisioned.SIPDomains["pbx.example.com"]; got != "pbx-example-com.vml.voice.tel" {
		t.Errorf("Provisioned.SIPDomains = %v", cfg.Provisioned.SIPDomains)
	}
	if got := cfg.Provisioned.Extensions["e-uuid-1"]; got != "1000" {
		t.Errorf("Provisioned.Extensions = %v", cfg.Provisioned.Extensions)
	}
	if cfg.Provisioned.AccountSid != "ACtest" {
		t.Errorf("AccountSid = %q", cfg.Provisioned.AccountSid)
	}
}

// fakeTenant serves the minimal VoiceML REST surface the executor uses and
// records every request path.
type fakeTenant struct {
	paths   []string
	numbers map[string]string // E.164 → sid on the tenant
	seq     int
}

func (f *fakeTenant) record(r *http.Request) string {
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	return r.URL.Path
}

func (f *fakeTenant) nextSid(prefix string) string {
	f.seq++
	return prefix + string(rune('A'+f.seq-1)) + "0000000000000000000000000000"
}

func (f *fakeTenant) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := f.record(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && strings.HasSuffix(path, "/IncomingPhoneNumbers"):
			number := r.URL.Query().Get("PhoneNumber")
			sid := f.numbers[number]
			body := map[string]any{"incoming_phone_numbers": []any{}}
			if sid != "" {
				body["incoming_phone_numbers"] = []any{map[string]any{"sid": sid, "phone_number": number}}
			}
			json.NewEncoder(w).Encode(body)
		case strings.HasSuffix(path, "/IncomingPhoneNumbers"):
			// POST claim — the migration never claims; fail loudly if asked.
			w.WriteHeader(405)
			json.NewEncoder(w).Encode(map[string]any{"code": 20001, "message": "test: unexpected claim"})
		default:
			switch {
			case strings.HasSuffix(path, "/SIP/Domains"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("SD")})
			case strings.HasSuffix(path, "/SIP/CredentialLists"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("CL")})
			case strings.HasSuffix(path, "/Credentials"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("CR")})
			case strings.HasSuffix(path, "/Applications"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("AP")})
			case strings.HasSuffix(path, "/Queues"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("QU")})
			case strings.HasSuffix(path, "/IpAccessControlLists"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("AL")})
			case strings.HasSuffix(path, "/IpAddresses"):
				json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("IP")})
			default:
				// Mappings and update POSTs: an sid-less success envelope.
				json.NewEncoder(w).Encode(map[string]any{})
			}
		}
	})
}

func TestExecutorLiveAndIdempotent(t *testing.T) {
	f := &fakeTenant{numbers: map[string]string{"+16313530000": "PN0000000000000000000000001"}}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()

	cfg := testConfig()
	o := opts()
	delete(o.PhoneAssignments, "+12165285911") // keep the live run to the valid assignment
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}

	state := &State{Created: map[string]Created{}}
	e := &Executor{
		Target: Target{BaseURL: srv.URL, AccountSid: "ACtest"},
		State:  state,
		Client: &Client{BaseURL: srv.URL, AccountSid: "ACtest", APIKey: "key"},
	}
	res, err := e.Run(plan, cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 0 {
		for _, r := range res.Results {
			if r.Status == "failed" {
				t.Errorf("failed: %s %s: %s", r.Op.Method, r.Op.Path, r.Error)
			}
		}
		t.Fatalf("%d failures", res.Failed)
	}
	if res.Created == 0 {
		t.Error("nothing created")
	}
	if res.Applied != 4 { // three credential-list surfaces + one IP ACL mapping
		t.Errorf("applied = %d, want 4", res.Applied)
	}

	// State ledger keys.
	for _, key := range []string{
		"sip_domain:d-uuid-1", "credential_list:d-uuid-1", "credential:e-uuid-1",
		"application:d-uuid-1", "queue:q-uuid-1", "ip_acl:acl-uuid-1", "phone:+16313530000",
	} {
		if _, ok := state.Created[key]; !ok {
			t.Errorf("state missing %q", key)
		}
	}
	sd := state.Created["sip_domain:d-uuid-1"].Sid
	if sd == "" || !strings.HasPrefix(sd, "SD") {
		t.Errorf("sip domain sid = %q", sd)
	}

	// The phone number was looked up and updated in place, never claimed.
	joined := strings.Join(f.paths, "\n")
	if !strings.Contains(joined, "POST /2010-04-01/Accounts/ACtest/IncomingPhoneNumbers/PN0000000000000000000000001") {
		t.Errorf("phone update path missing:\n%s", joined)
	}
	// Credentials were posted under the created credential list.
	cl := state.Created["credential_list:d-uuid-1"].Sid
	if !strings.Contains(joined, "/SIP/CredentialLists/"+cl+"/Credentials") {
		t.Errorf("credential path not under %s:\n%s", cl, joined)
	}

	// Provisioned on the IR.
	if got := cfg.Provisioned.Applications["d-uuid-1"]; !strings.HasPrefix(got, "AP") {
		t.Errorf("Provisioned.Applications = %v", cfg.Provisioned.Applications)
	}
	if got := cfg.Provisioned.Queues["q-uuid-1"]; !strings.HasPrefix(got, "QU") {
		t.Errorf("Provisioned.Queues = %v", cfg.Provisioned.Queues)
	}
	if got := cfg.Provisioned.PhoneNumbers["+16313530000"]; got != "PN0000000000000000000000001" {
		t.Errorf("Provisioned.PhoneNumbers = %v", cfg.Provisioned.PhoneNumbers)
	}

	// Re-run with the same state: every keyed op takes the update path
	// (POST to its own resource URL), nothing is created twice.
	f.paths = nil
	res2, err := e.Run(plan, cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Failed != 0 {
		for _, r := range res2.Results {
			if r.Status == "failed" {
				t.Errorf("re-run failed: %s %s: %s", r.Op.Method, r.Op.Path, r.Error)
			}
		}
		t.Fatal("re-run failures")
	}
	if res2.Created != 0 {
		t.Errorf("re-run created %d resources", res2.Created)
	}
	if res2.Applied != res.Applied {
		t.Errorf("re-run applied = %d, want %d", res2.Applied, res.Applied)
	}
	joined = strings.Join(f.paths, "\n")
	if !strings.Contains(joined, "POST /2010-04-01/Accounts/ACtest/SIP/Domains/"+sd) {
		t.Errorf("re-run did not update the SIP domain in place:\n%s", joined)
	}
}

func TestExecutorPhoneNotOnTenant(t *testing.T) {
	f := &fakeTenant{numbers: map[string]string{}} // tenant owns no numbers
	srv := httptest.NewServer(f.handler())
	defer srv.Close()

	cfg := testConfig()
	o := opts()
	o.PhoneAssignments = map[string]string{"+16313530000": "d-uuid-1"}
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{
		Target: Target{BaseURL: srv.URL, AccountSid: "ACtest"},
		State:  &State{Created: map[string]Created{}},
		Client: &Client{BaseURL: srv.URL, AccountSid: "ACtest"},
	}
	res, err := e.Run(plan, cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 0 {
		t.Errorf("failed = %d, want 0 (missing number must skip, not fail)", res.Failed)
	}
	var found bool
	for _, r := range res.Results {
		if r.Op.Kind == "phone_number" && r.Status == "skipped" {
			found = true
			if !strings.Contains(r.Error, "not an IncomingPhoneNumber") {
				t.Errorf("skip reason = %q", r.Error)
			}
		}
	}
	if !found {
		t.Error("phone_number op was not skipped")
	}
}

func TestExecutorUnresolvedParentSkipsChild(t *testing.T) {
	// A client that fails the credential-list create must leave the
	// credential op failing on the unresolved ref — not posting to a path
	// with a literal {state:…} in it.
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/SIP/CredentialLists") {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]any{"code": 20001, "message": "nope"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"sid": "SD0000000000000000000000001"})
	}))
	defer srv.Close()

	cfg := testConfig()
	o := opts()
	o.PhoneAssignments = nil
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{
		Target: Target{BaseURL: srv.URL, AccountSid: "ACtest"},
		State:  &State{Created: map[string]Created{}},
		Client: &Client{BaseURL: srv.URL, AccountSid: "ACtest"},
	}
	res, err := e.Run(plan, cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]string{}
	for _, r := range res.Results {
		if r.Status == "failed" {
			byKind[r.Op.Kind] = r.Error
		}
	}
	if _, ok := byKind["credential_list"]; !ok {
		t.Error("credential_list should have failed")
	}
	if errText, ok := byKind["credential"]; !ok || !strings.Contains(errText, "unresolved parent") {
		t.Errorf("credential failure = %q, want unresolved-parent", errText)
	}
	for _, p := range paths {
		if strings.Contains(p, "{state:") {
			t.Errorf("literal state ref reached the wire: %s", p)
		}
	}
}

func TestStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/state.json"
	s := &State{Created: map[string]Created{"sip_domain:x": {Kind: "sip_domain", Sid: "SD1"}}}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Created["sip_domain:x"].Sid != "SD1" {
		t.Errorf("round trip = %+v", loaded.Created)
	}
	// Missing file → empty ledger.
	empty, err := LoadState(dir + "/absent.json")
	if err != nil || len(empty.Created) != 0 {
		t.Errorf("absent = %+v, %v", empty, err)
	}
}
