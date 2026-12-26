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

func mapPhones(t *testing.T, base string, state *State) {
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
