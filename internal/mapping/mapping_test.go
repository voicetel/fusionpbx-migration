package mapping

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// testConfig is a minimal synthetic IR: one domain, extensions (one strong
// password, one without a password, one with a weak password, one
// disabled), a default-deny ACL with allow + deny nodes, and a queue (which
// the plan no longer provisions: the runtime rings agents directly).
func testConfig() *model.Config {
	return &model.Config{
		Domains: []model.Domain{{
			UUID: "d-uuid-1",
			Name: "pbx.example.com",
		}},
		Extensions: []model.Extension{
			{UUID: "e-uuid-1", DomainUUID: "d-uuid-1", Extension: "1000", Password: "Secret-Pass-1", Enabled: true},
			{UUID: "e-uuid-2", DomainUUID: "d-uuid-1", Extension: "1001", Enabled: true}, // no password
			{UUID: "e-uuid-3", DomainUUID: "d-uuid-1", Extension: "1002", Password: "x", Enabled: false},
			{UUID: "e-uuid-4", DomainUUID: "d-uuid-1", Extension: "1003", Password: "1234", Enabled: true}, // weak
		},
		Queues: []model.Queue{{UUID: "q-uuid-1", DomainUUID: "d-uuid-1", Name: "support", Extension: "7300", Strategy: "longest-idle-agent"}},
		ACLs: []model.AccessControl{
			{
				UUID:    "acl-uuid-1",
				Name:    "providers",
				Default: "deny",
				Nodes:   []string{"allow 10.0.0.0/8", "deny 10.1.2.3", "203.0.113.5"},
			},
			{UUID: "acl-uuid-2", Name: "lan", Default: "allow", Nodes: []string{"deny 192.168.0.0/16"}},
		},
	}
}

func opts() Options {
	return Options{
		RuntimeBaseURL:   "https://fusion.example.com:8090/",
		PhoneAssignments: map[string]string{"+16315550104": "d-uuid-1", "+12165550101": "no-such-domain"},
		ACLDomains:       map[string]string{"providers": "pbx.example.com"},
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
		"domain_mapping", "phone_number",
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
	if cred.Form.Get("Username") != "1000" || cred.Form.Get("Password") != "Secret-Pass-1" {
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

	if len(byKind["queue"]) != 0 {
		t.Errorf("queues must not be provisioned: %v", byKind["queue"])
	}

	// Skips: passwordless extension, weak password, deny node, unknown
	// phone domain. The unselected default-allow "lan" ACL is not planned.
	var skips []string
	for _, op := range plan.Ops {
		if !op.Executable() {
			skips = append(skips, op.SkipReason)
		}
	}
	if len(skips) != 4 {
		t.Fatalf("skips = %v, want 4", skips)
	}
	if !strings.Contains(skips[0], "1001") || !strings.Contains(skips[0], "no password") {
		t.Errorf("skip[0] = %q", skips[0])
	}
	if !strings.Contains(skips[1], "1003") || !strings.Contains(skips[1], "12+ characters") {
		t.Errorf("skip[1] = %q", skips[1])
	}
	if !strings.Contains(skips[3], "+12165550101") {
		t.Errorf("skip[3] = %q", skips[3])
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
	for _, tc := range []struct {
		in, ip, prefix string
		wantErr        bool
	}{
		{"203.0.113.5", "203.0.113.5", "32", false},
		{"10.0.0.0/8", "10.0.0.0", "8", false},
		{"2001:db8::1", "2001:db8::1", "128", false},
		{"2001:db8::/64", "2001:db8::", "64", false},
		{"10.0.0.0/", "", "", true},
		{"10.0.0.0/x", "", "", true},
		{"10.0.0.0/999", "", "", true},
		{"not-an-ip", "", "", true},
		{"", "", "", true},
	} {
		ip, prefix, err := splitCIDR(tc.in)
		if (err != nil) != tc.wantErr || ip != tc.ip || prefix != tc.prefix {
			t.Errorf("splitCIDR(%q) = %q,%q,%v; want %q,%q,err=%v", tc.in, ip, prefix, err, tc.ip, tc.prefix, tc.wantErr)
		}
	}
}

func TestPlanACLIPv6AndInvalidNodes(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		ACLs: []model.AccessControl{{
			UUID: "a1", Name: "v6", Default: "deny",
			Nodes: []string{"allow 2001:db8::1", "allow 2001:db8:1::/64", "allow 10.0.0.0/999", "allow not-an-ip"},
		}},
	}
	plan, err := Plan(cfg, Options{
		RuntimeBaseURL: "https://rt.example.com",
		ACLDomains:     map[string]string{"v6": "pbx.example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var ips, skips []string
	for _, op := range plan.Ops {
		if op.Kind != "ip_address" {
			continue
		}
		if !op.Executable() {
			skips = append(skips, op.SkipReason)
			continue
		}
		ips = append(ips, op.Form.Get("IpAddress")+"/"+op.Form.Get("CidrPrefixLength"))
	}
	if got, want := strings.Join(ips, ","), "2001:db8::1/128,2001:db8:1::/64"; got != want {
		t.Errorf("ip addresses = %q, want %q", got, want)
	}
	if len(skips) != 2 || !strings.Contains(skips[0], "10.0.0.0/999") || !strings.Contains(skips[1], "not-an-ip") {
		t.Errorf("skips = %q", skips)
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
			_ = json.NewEncoder(w).Encode(body)
		case strings.HasSuffix(path, "/IncomingPhoneNumbers"):
			// POST claim — the migration never claims; fail loudly if asked.
			w.WriteHeader(405)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 20001, "message": "test: unexpected claim"})
		case r.Method == "GET":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"applications": []any{}, "ip_access_control_lists": []any{}, "ip_addresses": []any{}})
		default:
			switch {
			case strings.HasSuffix(path, "/SIP/Domains"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("SD")})
			case strings.HasSuffix(path, "/SIP/CredentialLists"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("CL")})
			case strings.HasSuffix(path, "/Credentials"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("CR")})
			case strings.HasSuffix(path, "/Applications"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("AP")})
			case strings.HasSuffix(path, "/Queues"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("QU")})
			case strings.HasSuffix(path, "/IpAccessControlLists"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("AL")})
			case strings.HasSuffix(path, "/IpAddresses"):
				_ = json.NewEncoder(w).Encode(map[string]any{"sid": f.nextSid("IP")})
			default:
				// Mappings and update POSTs: an sid-less success envelope.
				_ = json.NewEncoder(w).Encode(map[string]any{})
			}
		}
	})
}

func TestExecutorLiveAndIdempotent(t *testing.T) {
	f := &fakeTenant{numbers: map[string]string{"+16315550104": "PN0000000000000000000000001"}}
	srv := httptest.NewServer(f.handler())
	defer srv.Close()

	cfg := testConfig()
	o := opts()
	delete(o.PhoneAssignments, "+12165550101") // keep the live run to the valid assignment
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
	if res.Applied != 4 { // three credential-list surfaces + one IP ACL mapping (opted in)
		t.Errorf("applied = %d, want 4", res.Applied)
	}

	// State ledger keys.
	for _, key := range []string{
		"sip_domain:d-uuid-1", "credential_list:d-uuid-1", "credential:e-uuid-1",
		"application:d-uuid-1", "ip_acl:acl-uuid-1", "phone:+16315550104",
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
	if got := cfg.Provisioned.SIPDomainSids["d-uuid-1"]; got != sd {
		t.Errorf("Provisioned.SIPDomainSids = %v, want %s", cfg.Provisioned.SIPDomainSids, sd)
	}
	if got := cfg.Provisioned.APIBaseURL; got == "" || got != e.Target.BaseURL {
		t.Errorf("Provisioned.APIBaseURL = %q", got)
	}
	if got := cfg.Provisioned.PhoneNumbers["+16315550104"]; got != "PN0000000000000000000000001" {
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
	o.PhoneAssignments = map[string]string{"+16315550104": "d-uuid-1"}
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
	// credential op skipped on the unresolved ref — not posting to a path
	// with a literal {state:…} in it.
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"applications": []any{}, "ip_access_control_lists": []any{}, "ip_addresses": []any{}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/SIP/CredentialLists") {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 20001, "message": "nope"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sid": "SD0000000000000000000000001"})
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
		if r.Status == "failed" || r.Status == "skipped" && r.Error != "" {
			byKind[r.Op.Kind] = r.Error
		}
	}
	if res.Failed != 1 {
		t.Errorf("failed = %d, want the credential list alone", res.Failed)
	}
	if _, ok := byKind["credential_list"]; !ok {
		t.Error("credential_list should have failed")
	}
	if errText, ok := byKind["credential"]; !ok || !strings.Contains(errText, "unresolved parent") {
		t.Errorf("credential outcome = %q, want unresolved-parent", errText)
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

func TestPlanRefusesUnknownDomainLabel(t *testing.T) {
	o := opts()
	o.DomainLabels = map[string]string{"PBX.example.com": "voicetel"}
	if _, err := Plan(testConfig(), o); err == nil || !strings.Contains(err.Error(), `no domain "PBX.example.com"`) {
		t.Fatalf("Plan with unknown domain label: err = %v", err)
	}
}

// The state file of fusion-runtime must not become the ledger.
func TestLoadStateRefusesRuntimeState(t *testing.T) {
	path := t.TempDir() + "/runtime-state.json"
	if err := os.WriteFile(path, []byte(`{"call_flow_status":{},"follow_me_enabled":{},"voicemail_messages":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(path); err == nil {
		t.Fatal("the runtime's state was accepted as a ledger")
	}
}
