package mapping

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// wireTenant records every request with its decoded form.
type wireTenant struct {
	mu   sync.Mutex
	reqs []string
	seq  int
}

func (w *wireTenant) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.mu.Lock()
		w.reqs = append(w.reqs, r.Method+" "+r.URL.Path+" "+r.PostForm.Encode())
		w.seq++
		n := w.seq
		w.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_ = json.NewEncoder(rw).Encode(map[string]any{
				"applications": []any{}, "ip_access_control_lists": []any{}, "ip_addresses": []any{},
				"incoming_phone_numbers": []any{
					// The list filter is a pattern match: a different number
					// comes first.
					map[string]any{"sid": "PNwrong", "phone_number": "+163155501041"},
					map[string]any{"sid": "PNright", "phone_number": "+16315550104"},
				}})
			return
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"sid": "XX" + strings.Repeat("0", 3) + strconv.Itoa(n)})
	})
}

func liveRun(t *testing.T, srvURL string, state *State, persist func(*State) error) (*RunResult, *model.Config) {
	t.Helper()
	cfg := testConfig()
	o := opts()
	o.PhoneAssignments = map[string]string{"+16315550104": "pbx.example.com"}
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	e := &Executor{
		Target:  Target{BaseURL: srvURL, AccountSid: "ACtest"},
		State:   state,
		Client:  &Client{BaseURL: srvURL, AccountSid: "ACtest", APIKey: "k", Sleep: func(time.Duration) {}},
		Persist: persist,
	}
	res, err := e.Run(plan, cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	return res, cfg
}

func TestMappingRefsResolvedInFormBodies(t *testing.T) {
	w := &wireTenant{}
	srv := newPlatform(w.handler(t))
	defer srv.Close()
	res, _ := liveRun(t, srv.URL, &State{Created: map[string]Created{}}, nil)
	if res.Failed != 0 {
		t.Fatalf("failed = %d: %+v", res.Failed, res.Results)
	}
	for _, r := range w.reqs {
		if strings.Contains(r, "%7Bstate") || strings.Contains(r, "{state") {
			t.Errorf("unresolved state ref on the wire: %s", r)
		}
	}
	joined := strings.Join(w.reqs, "\n")
	if !strings.Contains(joined, "CredentialListSid=XX") || !strings.Contains(joined, "IpAccessControlListSid=XX") {
		t.Errorf("mapping bodies lack resolved sids:\n%s", joined)
	}
}

func TestPhoneLookupMatchesExactNumber(t *testing.T) {
	w := &wireTenant{}
	srv := newPlatform(w.handler(t))
	defer srv.Close()
	_, cfg := liveRun(t, srv.URL, &State{Created: map[string]Created{}}, nil)
	if got := cfg.Provisioned.PhoneNumbers["+16315550104"]; got != "PNright" {
		t.Fatalf("phone sid = %q, want PNright", got)
	}
}

func TestStatePersistedAfterEveryCreate(t *testing.T) {
	w := &wireTenant{}
	srv := newPlatform(w.handler(t))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "state.json")
	saves := 0
	_, _ = liveRun(t, srv.URL, &State{Created: map[string]Created{}}, func(s *State) error {
		saves++
		return s.Save(path)
	})
	if saves < 5 {
		t.Fatalf("ledger saved %d times; want one save per created resource", saves)
	}
	st, err := LoadState(path)
	if err != nil || len(st.Created) == 0 {
		t.Fatalf("state on disk: %+v %v", st, err)
	}
}

func TestPersistFailureAbortsRun(t *testing.T) {
	w := &wireTenant{}
	srv := newPlatform(w.handler(t))
	defer srv.Close()
	cfg := testConfig()
	plan, _ := Plan(cfg, opts())
	e := &Executor{
		Target:  Target{BaseURL: srv.URL, AccountSid: "ACtest"},
		State:   &State{Created: map[string]Created{}},
		Client:  &Client{BaseURL: srv.URL, AccountSid: "ACtest"},
		Persist: func(*State) error { return errors.New("disk full") },
	}
	if _, err := e.Run(plan, cfg, opts()); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	if len(w.reqs) != 1 {
		t.Fatalf("run continued after the ledger could not be saved: %d requests", len(w.reqs))
	}
}

func TestCredentialUpdateSendsPasswordOnly(t *testing.T) {
	w := &wireTenant{}
	srv := newPlatform(w.handler(t))
	defer srv.Close()
	state := &State{Created: map[string]Created{}}
	liveRun(t, srv.URL, state, nil)
	w.reqs = nil
	liveRun(t, srv.URL, state, nil)
	for _, r := range w.reqs {
		if strings.Contains(r, "/Credentials/") && strings.Contains(r, "Username=") {
			t.Errorf("credential update carries Username: %s", r)
		}
	}
}

func TestClientRetries(t *testing.T) {
	var calls int
	srv := newPlatform(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch {
		case strings.HasSuffix(r.URL.Path, "/Throttled") && calls < 3:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		case strings.HasSuffix(r.URL.Path, "/Flaky"):
			w.WriteHeader(503)
		default:
			_, _ = w.Write([]byte(`{"sid":"OK"}`))
		}
	}))
	defer srv.Close()
	var slept []time.Duration
	c := &Client{BaseURL: srv.URL, AccountSid: "AC", Sleep: func(d time.Duration) { slept = append(slept, d) }}

	if _, err := c.Create("/Throttled", nil, "k"); err != nil || calls != 3 {
		t.Fatalf("429 should be retried: calls=%d err=%v", calls, err)
	}
	if len(slept) != 2 || slept[0] != time.Second {
		t.Errorf("Retry-After not honored: %v", slept)
	}

	calls = 0
	if _, err := c.Create("/Flaky", nil, "k"); err == nil || calls != 1 {
		t.Fatalf("a create must not be retried on 5xx (it may have succeeded): calls=%d err=%v", calls, err)
	}
	calls = 0
	if _, err := c.Update("/Flaky", nil); err == nil || calls != 4 {
		t.Fatalf("an update is idempotent and retried on 5xx: calls=%d err=%v", calls, err)
	}
}

func TestPlanRefusesStrippedDocument(t *testing.T) {
	cfg := testConfig()
	cfg.Meta.SecretsStripped = true
	if _, err := Plan(cfg, opts()); err == nil {
		t.Fatal("planning from a stripped runtime document must fail")
	}
}

func TestPlanAssignDestinationsAndACLDefaults(t *testing.T) {
	cfg := testConfig()
	cfg.Destinations = []model.Destination{
		{UUID: "ds1", DomainUUID: "d-uuid-1", Number: "8025550102", Type: "inbound", Enabled: true},
		{UUID: "ds2", DomainUUID: "d-uuid-1", Number: `^\+?1?(2165550101)$`, Type: "inbound", Enabled: true},
	}
	o := opts()
	o.PhoneAssignments = nil
	o.AssignDestinations = true
	o.ACLDomains = map[string]string{"lan": "pbx.example.com"}
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	var phones, skips []string
	for _, op := range plan.Ops {
		if op.Kind == "phone_number" && op.Executable() {
			phones = append(phones, op.Form.Get("PhoneNumber"))
		}
		if !op.Executable() {
			skips = append(skips, op.SkipReason)
		}
	}
	if strings.Join(phones, ",") != "+18025550102" {
		t.Errorf("assigned phones = %v", phones)
	}
	if !strings.Contains(strings.Join(skips, "\n"), `default "allow"`) {
		t.Errorf("default-allow ACL must be refused: %v", skips)
	}
}

func TestPlanLeavesOutANumberOfTwoDomains(t *testing.T) {
	cfg := testConfig()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d-uuid-2", Name: "other.example.com"})
	cfg.Destinations = []model.Destination{
		{DomainUUID: "d-uuid-1", Number: "2165550101", Prefix: "1", Enabled: true},
		{DomainUUID: "d-uuid-2", Number: "+12165550101", Enabled: true},
		{DomainUUID: "d-uuid-2", Number: "8025550102", Enabled: true}, // twice in one domain is fine
		{DomainUUID: "d-uuid-2", Number: "+18025550102", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "8025550102", Enabled: false},
	}
	o := opts()
	o.PhoneAssignments, o.AssignDestinations = nil, true
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"+18025550102": "d-uuid-2"}; !maps.Equal(plan.Phones, want) {
		t.Errorf("phones = %v, want %v", plan.Phones, want)
	}
	if !slices.ContainsFunc(plan.Ops, func(o Op) bool {
		return strings.HasPrefix(o.SkipReason, "+12165550101 is an inbound destination of other.example.com and pbx.example.com;")
	}) {
		t.Errorf("the number is left out without a word: %+v", plan.Ops)
	}

	o.PhoneAssignments = map[string]string{"+12165550101": "pbx.example.com"}
	if plan, err = Plan(cfg, o); err != nil {
		t.Fatal(err)
	}
	if plan.Phones["+12165550101"] != "d-uuid-1" || slices.ContainsFunc(plan.Ops, func(o Op) bool { return strings.HasPrefix(o.SkipReason, "+1216") }) {
		t.Errorf("--assign-phone does not decide: %v %+v", plan.Phones, plan.Ops)
	}

	o.PhoneAssignments = map[string]string{"2165550101": "pbx.example.com"}
	if _, err = Plan(cfg, o); err == nil || !strings.Contains(err.Error(), "--assign-phone") {
		t.Errorf("not an E.164 number: %v", err)
	}
}

func TestPlanNamesANumberOfNoDomain(t *testing.T) {
	cfg := testConfig()
	cfg.Destinations = []model.Destination{
		{Number: "+12165550101", Enabled: true},
		{Number: "+18025550102", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+18025550102", Enabled: true},
	}
	o := opts()
	o.PhoneAssignments, o.AssignDestinations = nil, true
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Phones) != 0 {
		t.Errorf("phones = %v", plan.Phones)
	}
	for _, want := range []string{
		"+12165550101 is an inbound destination of all domains (Global); say who gets it with --assign-phone +12165550101=<domain>",
		"+18025550102 is an inbound destination of all domains (Global) and pbx.example.com; say who gets it with --assign-phone +18025550102=<domain>",
	} {
		if !slices.ContainsFunc(plan.Ops, func(o Op) bool { return o.SkipReason == want }) {
			t.Errorf("no operation says %q: %+v", want, plan.Ops)
		}
	}
}

func TestPlanLeavesOutANumberInANonPublicContext(t *testing.T) {
	cfg := testConfig()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d-uuid-2", Name: "other.example.com"})
	cfg.Destinations = []model.Destination{
		{DomainUUID: "d-uuid-1", Number: "+12165550101", Context: "custom", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+18025550102", Context: "custom", Enabled: true}, // the public one decides
		{DomainUUID: "d-uuid-2", Number: "+18025550102", Context: "public", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+16315550104", Context: "public@pbx.example.com", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+12085550103", Context: "pbx.example.com.public", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+12085550109", Context: "Public", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+12165550108", Enabled: true},
		{DomainUUID: "d-uuid-1", Number: "+18025550106", Context: "custom", Enabled: false},
		{DomainUUID: "d-uuid-1", Number: "+12085550110", Context: "custom", Type: "outbound", Enabled: true},
	}
	skipped := func(plan *PlanResult) (out []string) {
		for _, op := range plan.Ops {
			if op.Kind == "phone_number" && !op.Executable() {
				out = append(out, op.SkipReason)
			}
		}
		return out
	}
	o := opts()
	o.PhoneAssignments, o.AssignDestinations = nil, true
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"+18025550102": "d-uuid-2", "+12165550108": "d-uuid-1"}
	if !maps.Equal(plan.Phones, want) {
		t.Errorf("phones = %v, want %v", plan.Phones, want)
	}
	got := skipped(plan)
	left := []string{ // sorted
		`+12085550103 is an inbound destination in context "pbx.example.com.public"`,
		`+12085550109 is an inbound destination in context "Public"`,
		`+12165550101 is an inbound destination in context "custom"`,
		`+16315550104 is an inbound destination in context "public@pbx.example.com"`,
	}
	if !slices.EqualFunc(got, left, strings.HasPrefix) {
		t.Errorf("skipped = %q", got)
	}

	o.PhoneAssignments = map[string]string{"+12165550101": "pbx.example.com"}
	if plan, err = Plan(cfg, o); err != nil {
		t.Fatal(err)
	}
	if got := skipped(plan); plan.Phones["+12165550101"] != "d-uuid-1" || len(got) != 3 {
		t.Errorf("--assign-phone does not decide: %v %q", plan.Phones, got)
	}
}

func TestStrongPassword(t *testing.T) {
	for p, want := range map[string]bool{
		"Secret-Pass-1": true, "short1A": false, "alllowercase12": false,
		"ALLUPPERCASE12": false, "NoDigitsHereAtAll": false,
	} {
		if got := StrongPassword(p); got != want {
			t.Errorf("StrongPassword(%q) = %v", p, got)
		}
	}
}

func TestWriteRuntimeConfigStripsSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.json")
	cfg := testConfig()
	if err := WriteRuntimeConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := model.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if model.HasSecrets(got) || !got.Meta.SecretsStripped {
		t.Fatalf("runtime config carries secrets: %+v", got.Extensions)
	}
	if cfg.Extensions[0].Password == "" {
		t.Fatal("WriteRuntimeConfig mutated the IR")
	}
}
