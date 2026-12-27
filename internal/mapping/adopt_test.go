package mapping

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// tenant is a stateful VoiceML account: it keeps what is created, refuses
// duplicates with the platform's codes, and pages its lists.
type tenant struct {
	rows     map[string][]map[string]any // collection path → resources
	mappings map[string]bool
	foreign  string // a domain name held by another account
	seq      int
	keys     []string // Idempotency-Key of every create
	// drop answers 502 after performing the create of this collection
	// suffix; refuse answers 502 without performing it. Each fires once.
	drop, refuse string
	posts        []string
	// stuck answers 500 to every DELETE of this path.
	stuck string
}

const acct = "/2010-04-01/Accounts/ACtest"

// collections maps a path suffix to its list key, sid prefix, the form
// field / response field that names a row, and the duplicate-name code (0 =
// the platform accepts duplicates).
var collections = []struct {
	suffix, key, prefix, field, prop string
	code                             int
}{
	{"/SIP/Domains", "domains", "SD", "DomainName", "domain_name", 21232},
	{"/SIP/CredentialLists", "credential_lists", "CL", "FriendlyName", "friendly_name", 21240},
	{"/Credentials", "credentials", "CR", "Username", "username", 21240},
	{"/Applications", "applications", "AP", "FriendlyName", "friendly_name", 0},
	{"/SIP/IpAccessControlLists", "ip_access_control_lists", "AL", "FriendlyName", "friendly_name", 0},
	{"/IpAddresses", "ip_addresses", "IP", "IpAddress", "ip_address", 0},
	{"/v1/ConnectionPolicies", "connection_policies", "NY", "FriendlyName", "friendly_name", 0},
	{"/Targets", "targets", "NE", "FriendlyName", "friendly_name", 0},
	{"/v1/ByocTrunks", "byoc_trunks", "BY", "FriendlyName", "friendly_name", 0},
}

func (n *tenant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	path := strings.TrimPrefix(r.URL.Path, acct)
	answer := func(status int, v map[string]any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(status, code int, msg string) { answer(status, map[string]any{"code": code, "message": msg}) }

	if r.Method == "DELETE" {
		n.delete(answer, path)
		return
	}
	if strings.HasPrefix(path, "/IncomingPhoneNumbers") {
		n.phone(answer, path, r)
		return
	}
	if strings.HasSuffix(path, "Mappings") {
		id := path + "/" + r.PostForm.Get("CredentialListSid") + r.PostForm.Get("IpAccessControlListSid")
		if n.mappings[id] {
			refuse(400, 21231, "already associated")
			return
		}
		n.mappings[id] = true
		answer(201, map[string]any{"sid": "CL"})
		return
	}
	for _, c := range collections {
		if !strings.HasSuffix(path, c.suffix) {
			continue
		}
		if r.Method == "GET" {
			n.list(answer, path, c.key, r.URL.Query())
			return
		}
		n.posts = append(n.posts, "create "+c.suffix)
		n.keys = append(n.keys, r.Header.Get("Idempotency-Key"))
		if n.refuse == c.suffix {
			n.refuse = ""
			refuse(502, 0, "bad gateway")
			return
		}
		name := r.PostForm.Get(c.field)
		for _, row := range n.rows[path] {
			if c.code != 0 && strings.EqualFold(row[c.prop].(string), name) {
				refuse(400, c.code, name+" already exists")
				return
			}
		}
		if name == n.foreign {
			refuse(400, 21232, "Domain "+name+" already exists.")
			return
		}
		n.seq++
		row := map[string]any{"sid": c.prefix + strconv.Itoa(n.seq), c.prop: name}
		if p, err := strconv.Atoi(r.PostForm.Get("CidrPrefixLength")); err == nil {
			row["cidr_prefix_length"] = p
		}
		n.rows[path] = append(n.rows[path], row)
		if n.drop == c.suffix {
			n.drop = ""
			refuse(502, 0, "bad gateway")
			return
		}
		answer(201, row)
		return
	}
	// An update of one resource.
	coll, sid := path[:strings.LastIndex(path, "/")], path[strings.LastIndex(path, "/")+1:]
	for _, row := range n.rows[coll] {
		if row["sid"] == sid {
			n.posts = append(n.posts, "update "+sid)
			answer(200, row)
			return
		}
	}
	refuse(404, 20404, "The requested resource was not found")
}

func (n *tenant) delete(answer func(int, map[string]any), path string) {
	n.posts = append(n.posts, "delete "+path)
	coll, sid := path[:strings.LastIndex(path, "/")], path[strings.LastIndex(path, "/")+1:]
	i := slices.IndexFunc(n.rows[coll], func(row map[string]any) bool { return row["sid"] == sid })
	switch {
	case path == n.stuck:
		answer(500, map[string]any{"code": 20500, "message": "stuck"})
	case n.mappings[path]:
		delete(n.mappings, path)
		answer(204, nil)
	case i >= 0:
		n.rows[coll] = slices.Delete(n.rows[coll], i, i+1)
		answer(204, nil)
	default:
		answer(404, map[string]any{"code": 20404, "message": "The requested resource was not found"})
	}
}

// phone serves the numbers kept under rows["phones"].
func (n *tenant) phone(answer func(int, map[string]any), path string, r *http.Request) {
	for _, row := range n.rows["phones"] {
		if !strings.HasSuffix(path, "/"+row["sid"].(string)) {
			continue
		}
		for field, prop := range map[string]string{"VoiceUrl": "voice_url", "VoiceMethod": "voice_method",
			"VoiceApplicationSid": "voice_application_sid", "StatusCallback": "status_callback", "StatusCallbackMethod": "status_callback_method"} {
			if r.PostForm.Has(field) {
				row[prop] = r.PostForm.Get(field)
			}
		}
		answer(200, row)
		return
	}
	answer(200, map[string]any{"incoming_phone_numbers": append([]map[string]any{}, n.rows["phones"]...)})
}

// list serves one row per page, so every lookup has to follow the paging.
func (n *tenant) list(answer func(int, map[string]any), path, key string, q url.Values) {
	page, _ := strconv.Atoi(q.Get("Page"))
	rows, next := append([]map[string]any{}, n.rows[path]...), any(nil)
	page = min(page, len(rows))
	end := min(page+1, len(rows))
	if end < len(rows) {
		next = fmt.Sprintf("%s%s.json?PageSize=1&Page=%d", acct, path, page+1)
	}
	if strings.HasPrefix(path, v1Prefix) {
		if next != nil { // the platform's v1 links name Twilio's host
			next = fmt.Sprintf("https://voice.twilio.com%s?PageSize=1&Page=%d", path, page+1)
		}
		answer(200, map[string]any{key: rows[page:end], "meta": map[string]any{"next_page_url": next}})
		return
	}
	answer(200, map[string]any{key: rows[page:end], "next_page_uri": next})
}

func (n *tenant) total() int {
	total := 0
	for _, rows := range n.rows {
		total += len(rows)
	}
	return total
}

func newTenant(t *testing.T) (*tenant, string) {
	t.Helper()
	n := &tenant{rows: map[string][]map[string]any{}, mappings: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimSuffix(r.URL.Path, ".json")
		n.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return n, srv.URL
}

func execute(t *testing.T, base string, state *State) *RunResult {
	t.Helper()
	return executeConfig(t, base, state, testConfig(), opts())
}

func executeConfig(t *testing.T, base string, state *State, cfg *model.Config, o Options) *RunResult {
	t.Helper()
	o.PhoneAssignments = nil
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	res, err := executor(base, state).Run(plan, cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func executor(base string, state *State) *Executor {
	return &Executor{
		Target: Target{BaseURL: base, AccountSid: "ACtest"},
		State:  state,
		Client: &Client{BaseURL: base, AccountSid: "ACtest", Sleep: func(time.Duration) {}},
	}
}

func emptyState() *State { return &State{Created: map[string]Created{}} }

func wantCounts(t *testing.T, res *RunResult, created, adopted, updated, applied, failed int) {
	t.Helper()
	got := []int{res.Created, res.Adopted, res.Updated, res.Applied, res.Failed}
	if !slices.Equal(got, []int{created, adopted, updated, applied, failed}) {
		t.Errorf("created/adopted/updated/applied/failed = %v, want %v", got, []int{created, adopted, updated, applied, failed})
		for _, r := range res.Results {
			if r.Error != "" {
				t.Logf("%s %s: %s", r.Status, r.Op.Kind, r.Error)
			}
		}
	}
}

// The plan of testConfig: domain, list, credential, application, IP ACL and
// two addresses are created; four mappings are applied.
const planned = 7

func TestRerunAndLostLedgerCreateNothingTwice(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	wantCounts(t, execute(t, base, state), planned, 0, 0, 4, 0)
	first := n.total()

	// The mappings answer 21231 now, which is success.
	wantCounts(t, execute(t, base, state), 0, 0, planned, 4, 0)

	lost := emptyState()
	wantCounts(t, execute(t, base, lost), 0, planned, 0, 4, 0)
	if n.total() != first {
		t.Errorf("tenant has %d resources, want %d", n.total(), first)
	}
	for key, c := range state.Created {
		if got := lost.Created[key]; got.Sid != c.Sid || got.Path != c.Path || !got.Adopted {
			t.Errorf("%s: adopted %+v, want %+v", key, got, c)
		}
	}
}

func TestCreateWithUnknownOutcome(t *testing.T) {
	const all = planned + 3 // and a gateway's policy, target and trunk
	run := func(t *testing.T, base string) *RunResult {
		t.Helper()
		cfg, o := testConfig(), opts()
		cfg.Gateways = []model.Gateway{{UUID: "g-uuid-1", Name: "acme", Proxy: "sip.acme.example", Enabled: true}}
		o.Gateways = map[string]string{"acme": "byoc"}
		return executeConfig(t, base, emptyState(), cfg, o)
	}
	for _, c := range collections {
		t.Run("done"+c.suffix, func(t *testing.T) {
			n, base := newTenant(t)
			n.drop = c.suffix
			wantCounts(t, run(t, base), all-1, 1, 0, 4, 0)
			if n.total() != all {
				t.Errorf("tenant has %d resources, want %d", n.total(), all)
			}
		})
		t.Run("not done"+c.suffix, func(t *testing.T) {
			n, base := newTenant(t)
			n.refuse = c.suffix
			wantCounts(t, run(t, base), all, 0, 0, 4, 0)
			if n.total() != all {
				t.Errorf("tenant has %d resources, want %d", n.total(), all)
			}
		})
	}
}

func TestForeignDomainNameStopsThatDomain(t *testing.T) {
	n, base := newTenant(t)
	n.foreign = "pbx-example-com.vml.voice.tel"
	res := execute(t, base, emptyState())
	wantCounts(t, res, 4, 0, 0, 0, 1) // the application, the ACL and its addresses
	for _, r := range res.Results {
		if r.Status == "failed" && !strings.Contains(r.Error, "--domain-label") {
			t.Errorf("failure does not say what to do: %s", r.Error)
		}
	}
	if len(n.rows["/SIP/CredentialLists"]) != 0 {
		t.Error("credentials were created for a domain that does not exist")
	}
}

func TestDeletedOnTenantIsRecreated(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	execute(t, base, state)
	n.rows["/Applications"] = nil
	wantCounts(t, execute(t, base, state), 1, 0, planned-1, 4, 0)
	if len(n.rows["/Applications"]) != 1 {
		t.Error("application not recreated")
	}
}

func TestAmbiguousNameIsRefused(t *testing.T) {
	n, base := newTenant(t)
	n.rows["/Applications"] = []map[string]any{
		{"sid": "AP1", "friendly_name": "fusion-pbx.example.com"},
		{"sid": "AP2", "friendly_name": "fusion-pbx.example.com"},
	}
	res := execute(t, base, emptyState())
	if res.Failed != 1 || len(n.rows["/Applications"]) != 2 {
		t.Errorf("failed=%d applications=%d", res.Failed, len(n.rows["/Applications"]))
	}
}

func TestLedgerOfAnotherAccountIsRefused(t *testing.T) {
	cfg := testConfig()
	plan, err := Plan(cfg, opts())
	if err != nil {
		t.Fatal(err)
	}
	state := &State{AccountSid: "ACother", Created: map[string]Created{}}
	if _, err := executor("http://127.0.0.1:1", state).Run(plan, cfg, opts()); err == nil || !strings.Contains(err.Error(), "ACother") {
		t.Fatalf("err = %v", err)
	}
}

func TestTwoPlannedResourcesNeverShareOne(t *testing.T) {
	_, base := newTenant(t)
	cfg := &model.Config{ACLs: []model.AccessControl{
		{UUID: "a", Name: "same", Default: "deny"}, {UUID: "b", Name: "same", Default: "deny"}}}
	op := func(uuid string) Op {
		return Op{Key: "ip_acl:" + uuid, Kind: "ip_acl", Method: "POST", Path: "/SIP/IpAccessControlLists",
			Form: url.Values{"FriendlyName": {"same"}}}
	}
	res, err := executor(base, emptyState()).Run(&PlanResult{Ops: []Op{op("a"), op("b")}}, cfg, Options{})
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, res, 1, 0, 0, 0, 1)
}

func TestIdempotencyKeys(t *testing.T) {
	n, base := newTenant(t)
	execute(t, base, emptyState())
	n.rows = map[string][]map[string]any{}
	execute(t, base, emptyState())
	seen := map[string]bool{}
	for _, k := range n.keys {
		if k == "" || seen[k] {
			t.Fatalf("key %q is empty or repeats within or across runs", k)
		}
		seen[k] = true
	}
}

func TestCheckTenantOnlyReads(t *testing.T) {
	n, base := newTenant(t)
	execute(t, base, emptyState())
	n.posts = nil
	plan, err := Plan(testConfig(), opts())
	if err != nil {
		t.Fatal(err)
	}
	state := emptyState()
	got, err := executor(base, state).CheckTenant(plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != planned {
		t.Errorf("existing = %+v", got)
	}
	if len(n.posts) != 0 || len(state.Created) != 0 {
		t.Errorf("the check wrote something: %v %v", n.posts, state.Created)
	}
}

// What a tenant's list or ACL lacks is new, and so is all of a new one.
func TestCheckTenantChildren(t *testing.T) {
	kinds := func(delete string) string {
		n, base := newTenant(t)
		execute(t, base, emptyState())
		for path := range n.rows {
			if strings.HasSuffix(path, delete) {
				n.rows[path] = nil
			}
		}
		plan, err := Plan(testConfig(), opts())
		if err != nil {
			t.Fatal(err)
		}
		got, err := executor(base, emptyState()).CheckTenant(plan)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range got {
			out = append(out, x.Op.Kind)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	for gone, want := range map[string]string{
		"/Credentials":     "application credential_list ip_acl ip_address ip_address sip_domain",
		"/CredentialLists": "application ip_acl ip_address ip_address sip_domain",
		"/IpAddresses":     "application credential credential_list ip_acl sip_domain",
	} {
		if got := kinds(gone); got != want {
			t.Errorf("without %s: %s, want %s", gone, got, want)
		}
	}
}

func TestClientPacing(t *testing.T) {
	_, base := newTenant(t)
	var slept time.Duration
	c := &Client{BaseURL: base, AccountSid: "ACtest", MinInterval: time.Hour, Sleep: func(d time.Duration) { slept += d }}
	for range 3 {
		if _, err := c.List("/Applications", "applications"); err != nil {
			t.Fatal(err)
		}
	}
	if slept < 119*time.Minute || slept > 2*time.Hour {
		t.Errorf("slept %v between three requests, want about two intervals", slept)
	}
}

func TestFriendlyKeepsLongNamesDistinct(t *testing.T) {
	long := strings.Repeat("é", 70)
	a, b := friendly(long+"a"), friendly(long+"b")
	if a == b || len([]rune(a)) != 64 {
		t.Errorf("friendly: %q %q", a, b)
	}
}
