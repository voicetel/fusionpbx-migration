package mapping

import (
	"slices"
	"strings"
	"testing"
)

// migrated runs a full map against a tenant with one phone number.
func migrated(t *testing.T) (*tenant, string, *State) {
	t.Helper()
	n, base := newTenant(t)
	n.rows["phones"] = []map[string]any{{"sid": "PN1", "phone_number": "+16313530000", "voice_url": "https://old.example.com/v",
		"voice_method": "GET", "voice_application_sid": "APold", "status_callback": nil, "status_callback_method": "POST"}}
	state := emptyState()
	mapPhones(t, base, state)
	return n, base, state
}

func mapPhones(t *testing.T, base string, state *State) *RunResult {
	t.Helper()
	cfg, o := testConfig(), opts()
	delete(o.PhoneAssignments, "+12165285911")
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	res, err := executor(base, state).Run(plan, cfg, o)
	if err != nil || res.Failed != 0 {
		t.Fatalf("map: %+v, %v", res, err)
	}
	return res
}

func TestMapNamesTheFallbackURLOfANumber(t *testing.T) {
	const fallback = "https://old.example.com/down"
	n, base := newTenant(t)
	n.rows["phones"] = []map[string]any{{"sid": "PN1", "phone_number": "+16313530000", "voice_fallback_url": fallback}}
	state := emptyState()
	for run, want := range []int{1, 0} { // only when the number is taken over
		notes := 0
		for _, r := range mapPhones(t, base, state).Results {
			if strings.Contains(r.Note, fallback) {
				notes++
			}
		}
		if notes != want {
			t.Errorf("run %d: %d notes, want %d", run+1, notes, want)
		}
	}
	if got := n.rows["phones"][0]["voice_fallback_url"]; got != fallback {
		t.Errorf("voice_fallback_url = %v", got)
	}
}

func teardownRun(t *testing.T, base string, state *State, includeAdopted bool) map[string][]string {
	t.Helper()
	res, err := executor(base, state).Teardown(includeAdopted)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][]string{}
	for _, r := range res {
		by[r.Status] = append(by[r.Status], r.Key)
	}
	return by
}

func TestTeardownLeavesNothing(t *testing.T) {
	n, base, state := migrated(t)
	phone := n.rows["phones"][0]
	if phone["voice_application_sid"] != "" {
		t.Error("the number is still bound to its old application, which overrides VoiceUrl")
	}
	mapPhones(t, base, state) // a re-run must not forget the old routing
	state.Passwords = map[string]GeneratedPassword{"e-uuid-1": {Password: "x"}}
	n.posts = nil

	by := teardownRun(t, base, state, false)
	if len(by["failed"])+len(by["kept"]) != 0 {
		t.Errorf("results = %v", by)
	}
	if n.total() != 1 || len(n.mappings) != 0 { // the phone number itself stays
		t.Errorf("left on the tenant: %v %v", n.rows, n.mappings)
	}
	if phone["voice_url"] != "https://old.example.com/v" || phone["voice_method"] != "GET" ||
		phone["voice_application_sid"] != "APold" || phone["status_callback"] != "" {
		t.Errorf("routing not restored: %v", phone)
	}
	if len(state.Created)+len(state.Passwords) != 0 || state.AccountSid != "" {
		t.Errorf("ledger = %+v", state)
	}
	// Children first, the SIP domain last.
	if last := n.posts[len(n.posts)-1]; !strings.HasPrefix(last, "delete /SIP/Domains/") {
		t.Errorf("last request = %q", last)
	}
}

func TestTeardownDryRunChangesNothing(t *testing.T) {
	n, _, state := migrated(t)
	before, posts := len(state.Created), len(n.posts)
	e := &Executor{Target: Target{DryRun: true}, State: state}
	res, err := e.Teardown(false)
	if err != nil || len(res) == 0 {
		t.Fatalf("%v %v", res, err)
	}
	for _, r := range res {
		if r.Status != "planned" {
			t.Errorf("%+v", r)
		}
	}
	if len(state.Created) != before || len(n.posts) != posts {
		t.Error("the dry run changed something")
	}
}

func TestTeardownKeepsAdopted(t *testing.T) {
	n, base, state := migrated(t)
	total, mappings := n.total(), len(n.mappings)
	lost := emptyState()
	mapPhones(t, base, lost)
	by := teardownRun(t, base, lost, false)
	if n.total() != total || len(n.mappings) != mappings {
		t.Errorf("deleted resources it had adopted: %v", by)
	}
	// Its routing before the first migration is not known to this ledger.
	if !slices.Contains(by["kept"], "phone:+16313530000") {
		t.Errorf("kept = %v", by["kept"])
	}
	if by := teardownRun(t, base, lost, true); n.total() != 1 || len(n.mappings) != 0 {
		t.Errorf("--include-adopted left %v (%v)", n.rows, by)
	}
	_ = state
}

func TestTeardownRespectsChangedNumbers(t *testing.T) {
	n, base, state := migrated(t)
	n.rows["phones"][0]["voice_url"] = "https://new.example.com/v"
	by := teardownRun(t, base, state, false)
	if n.rows["phones"][0]["voice_url"] != "https://new.example.com/v" || !slices.Contains(by["kept"], "phone:+16313530000") {
		t.Errorf("a number repointed by hand was overwritten: %v", by)
	}
}

func TestTeardownResumes(t *testing.T) {
	n, base, state := migrated(t)
	n.stuck = state.Created["application:d-uuid-1"].Path
	by := teardownRun(t, base, state, false)
	if len(by["failed"]) != 1 || len(state.Created) != 1 || state.AccountSid == "" {
		t.Errorf("results = %v, ledger = %v", by, state.Created)
	}
	n.stuck = ""
	if by = teardownRun(t, base, state, false); len(by["failed"]) != 0 || len(state.Created) != 0 {
		t.Errorf("second run = %v, ledger = %v", by, state.Created)
	}
}

func TestTeardownRevokesCodes(t *testing.T) {
	n, base, state := migrated(t)
	cred := state.Created["credential:e-uuid-1"]
	state.Codes = map[string]ProvisionCode{
		"e-uuid-1": {Sid: "PG1", CredentialSid: cred.Sid},
		"gone":     {Sid: "PG2", CredentialSid: "CRgone"},
	}
	teardownRun(t, base, state, false)
	if !slices.Contains(n.posts, "delete "+cred.Path+"/ProvisionCodes/PG1") || len(state.Codes) != 0 {
		t.Errorf("codes = %v", state.Codes)
	}
}

func TestTeardownCodesStaleRowsPersistedAndReported(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra func(s *State)
	}{
		{"credential missing from ledger", func(s *State) {}},
		{"credential replaced by new sid", func(s *State) {
			s.Created["credential:ext-1"] = Created{Kind: "credential", Sid: "CRnew", Path: "/SIP/CredentialLists/CL1/Credentials/CRnew", Adopted: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, base := newTenant(t)
			state := emptyState()
			state.AccountSid = "ACtest"
			state.Created["sip_domain:d1"] = Created{Kind: "sip_domain", Sid: "SD1", Path: "/SIP/Domains/SD1", Adopted: true}
			state.Codes = map[string]ProvisionCode{"ext-1": {Sid: "PGold", CredentialSid: "CRold"}}
			tc.extra(state)
			path := t.TempDir() + "/state.json"
			if err := state.Save(path); err != nil {
				t.Fatal(err)
			}
			e := executor(base, state)
			e.Persist = func(s *State) error { return s.Save(path) }
			res, err := e.Teardown(false)
			if err != nil {
				t.Fatal(err)
			}
			disk, err := LoadState(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, onDisk := disk.Codes["ext-1"]; onDisk || len(state.Codes) != 0 {
				t.Fatalf("stale code survived teardown on disk: %+v (memory %+v)", disk.Codes, state.Codes)
			}
			foundNote := false
			for _, r := range res {
				if r.Key == "code:ext-1" && r.Status == "deleted" {
					foundNote = true
				}
			}
			if !foundNote {
				t.Fatalf("no result row recorded for removing stale code: %+v", res)
			}
		})
	}
}

func TestTeardownCodesMissingCredentialPathKept(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	state.AccountSid = "ACtest"
	state.Created["credential:ext-1"] = Created{Kind: "credential", Sid: "CR1", Path: ""}
	state.Codes = map[string]ProvisionCode{"ext-1": {Sid: "PGlive", CredentialSid: "CR1"}}
	path := t.TempDir() + "/state.json"
	if err := state.Save(path); err != nil {
		t.Fatal(err)
	}
	e := executor(base, state)
	e.Persist = func(s *State) error { return s.Save(path) }
	res, err := e.Teardown(false)
	if err != nil {
		t.Fatal(err)
	}
	disk, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Codes["ext-1"]; !ok {
		t.Fatal("live code dropped from in-memory ledger")
	}
	if _, ok := disk.Codes["ext-1"]; !ok {
		t.Fatal("live code dropped from on-disk ledger")
	}
	foundKept := false
	for _, r := range res {
		if r.Key == "code:ext-1" && r.Status == "kept" {
			foundKept = true
		}
	}
	if !foundKept {
		t.Fatalf("missing-path code not reported as kept: %+v", res)
	}
	for _, post := range n.posts {
		if strings.Contains(post, "ProvisionCodes") {
			t.Fatalf("code revocation attempted without credential path: %q", post)
		}
	}
}

func TestTeardownCodesDryRunNeverMutates(t *testing.T) {
	state := emptyState()
	state.Created["credential:a"] = Created{Kind: "credential", Sid: "CR1", Path: "/SIP/CredentialLists/CL1/Credentials/CR1", Adopted: true}
	state.Created["credential:old"] = Created{Kind: "credential", Sid: "CR1old", Path: "", Adopted: true}
	state.Codes = map[string]ProvisionCode{
		"a":    {Sid: "PG1", CredentialSid: "CR1"},
		"old":  {Sid: "PG2", CredentialSid: "CR1old"},
		"gone": {Sid: "PG3", CredentialSid: "CRgone"},
	}
	before := len(state.Codes)
	e := &Executor{Target: Target{DryRun: true, AccountSid: "ACtest"}, State: state}
	res, err := e.Teardown(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Codes) != before {
		t.Fatalf("dry run changed Codes in memory: before %d after %d", before, len(state.Codes))
	}
	countCodeRows := 0
	for _, r := range res {
		if strings.HasPrefix(r.Key, "code:") {
			countCodeRows++
			if r.Status != "planned" {
				t.Errorf("code dry run emitted non-planned result: %+v", r)
			}
		}
	}
	if countCodeRows != 3 {
		t.Fatalf("expected 3 code plan rows, got %d: %+v", countCodeRows, res)
	}
}
