package mapping

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// pruneRun maps cfg and prunes, with --execute or, on the ledger as it is,
// without. It returns the keys by status.
func pruneRun(t *testing.T, e *Executor, cfg *model.Config, o Options) map[string][]string {
	t.Helper()
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.State.CheckPrune(plan); err != nil {
		t.Fatal(err)
	}
	if res, err := e.Run(plan, cfg, o); err != nil || res.Failed != 0 {
		t.Fatalf("map: %+v, %v", res, err)
	}
	results, err := e.Prune(plan, cfg)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][]string{}
	for _, r := range results {
		by[r.Status] = append(by[r.Status], r.Key)
	}
	return by
}

func pruneOpts() Options {
	o := opts()
	delete(o.PhoneAssignments, "+12165550101")
	return o
}

// deletes are the DELETE requests the tenant got.
func deletes(n *tenant) []string {
	return slices.DeleteFunc(slices.Clone(n.posts), func(p string) bool { return !strings.HasPrefix(p, "delete ") })
}

func TestPruneNothingToDo(t *testing.T) {
	n, base, state := migrated(t)
	before := len(state.Created)
	by := pruneRun(t, executor(base, state), testConfig(), pruneOpts())
	if len(by) != 0 || len(deletes(n)) != 0 || len(state.Created) != before {
		t.Errorf("results %v, requests %v", by, deletes(n))
	}
}

func TestPruneDeletesLeftovers(t *testing.T) {
	n, base, state := migrated(t)
	state.Passwords = map[string]GeneratedPassword{"e-uuid-1": {Password: "x"}}
	state.Codes = map[string]ProvisionCode{"e-uuid-1": {Sid: "PC1"}}
	cfg, o := testConfig(), pruneOpts()
	cfg.Extensions[0].Enabled = false
	o.ACLDomains, o.PhoneAssignments = nil, nil // the number keeps its routing
	credential, acl := state.Created["credential:e-uuid-1"].Path, state.Created["ip_acl:acl-uuid-1"].Path
	domain := state.Created["sip_domain:d-uuid-1"].Path

	dry := pruneRun(t, &Executor{Target: Target{DryRun: true}, State: state}, cfg, o)
	if len(dry["planned"]) != 5 || len(deletes(n)) != 0 || state.Created["credential:e-uuid-1"].Sid == "" {
		t.Fatalf("dry run: %v, requests %v", dry, deletes(n))
	}

	by := pruneRun(t, executor(base, state), cfg, o)
	want := []string{"mapping ip_acl:acl-uuid-1 → sip_domain:d-uuid-1", "credential:e-uuid-1",
		"ip_address:acl-uuid-1:10.0.0.0/8", "ip_address:acl-uuid-1:203.0.113.5", "ip_acl:acl-uuid-1"}
	if !slices.Equal(by["deleted"], want) || len(by) != 1 {
		t.Errorf("results = %v", by)
	}
	got := deletes(n)
	if len(got) != 5 || got[0] != "delete "+domain+"/"+aclSurface+"/"+strings.TrimPrefix(acl, "/SIP/IpAccessControlLists/") ||
		got[1] != "delete "+credential || got[4] != "delete "+acl {
		t.Errorf("requests = %q", got)
	}
	if state.Created["phone:+16315550104"].Sid == "" || state.Created["sip_domain:d-uuid-1"].Sid == "" ||
		len(state.Passwords)+len(state.Codes) != 0 || state.AccountSid == "" {
		t.Errorf("ledger = %+v", state)
	}
}

// What the plan skips is still in FusionPBX: it stays.
func TestPruneKeepsSkippedAndAdopted(t *testing.T) {
	n, base, state := migrated(t)
	state.Created["byoc_trunk:g1"] = Created{Kind: "byoc_trunk", Sid: "BY1", Path: "/v1/ByocTrunks/BY1"}
	state.Created["application:gone"] = Created{Kind: "application", Sid: "AP9", Path: "/Applications/AP9", Adopted: true}
	cfg, o := testConfig(), pruneOpts()
	cfg.Extensions[0].Password = "" // VoiceML refuses it, so the plan skips it
	o.ACLDomains = map[string]string{"providers": "typo.example.com"}
	o.Gateways = map[string]string{"typo": "byoc"}
	by := pruneRun(t, executor(base, state), cfg, o)
	want := []string{"credential:e-uuid-1", "ip_address:acl-uuid-1:10.0.0.0/8", "ip_address:acl-uuid-1:203.0.113.5",
		"ip_acl:acl-uuid-1", "byoc_trunk:g1", "application:gone"}
	if !slices.Equal(by["kept"], want) || len(by) != 1 || len(deletes(n)) != 0 {
		t.Errorf("results %v, requests %v", by, deletes(n))
	}
}

// An address that was denied since must not go on calling.
func TestPruneAddressDeniedSince(t *testing.T) {
	_, base, state := migrated(t)
	cfg := testConfig()
	cfg.ACLs[0].Nodes[0] = "deny 10.0.0.0/8"
	by := pruneRun(t, executor(base, state), cfg, pruneOpts())
	if !slices.Equal(by["deleted"], []string{"ip_address:acl-uuid-1:10.0.0.0/8"}) || len(by) != 1 {
		t.Errorf("results = %v", by)
	}
}

// An extension deleted and made again has a new uuid and the same credential.
func TestPruneKeepsAdoptedAgain(t *testing.T) {
	n, base, state := migrated(t)
	old := state.Created["credential:e-uuid-1"]
	state.Passwords = map[string]GeneratedPassword{"e-uuid-1": {Password: "x"}}
	state.Codes = map[string]ProvisionCode{"e-uuid-1": {Sid: "PC1", CredentialSid: old.Sid}}
	cfg := testConfig()
	cfg.Extensions[0].UUID = "e-uuid-new"
	by := pruneRun(t, executor(base, state), cfg, pruneOpts())
	if len(by) != 0 || len(deletes(n)) != 0 {
		t.Errorf("results %v, requests %v", by, deletes(n))
	}
	if _, ok := state.Created["credential:e-uuid-1"]; ok {
		t.Error("the old entry is still in the ledger")
	}
	if c := state.Created["credential:e-uuid-new"]; c.Sid != old.Sid || c.Adopted {
		t.Errorf("new entry %+v, old %+v", c, old)
	}
	if len(state.Passwords) != 0 || len(state.Codes) != 1 || state.Codes["e-uuid-new"].Sid != "PC1" {
		t.Errorf("passwords %v, codes %v", state.Passwords, state.Codes)
	}
}

func TestPruneDomainGone(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	cfg, o := testConfig(), pruneOpts()
	o.PhoneAssignments = nil
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d2", Name: "two.example.com"})
	cfg.Extensions = append(cfg.Extensions, model.Extension{UUID: "e2", DomainUUID: "d2", Extension: "1000", Password: "Secret-Pass-2", Enabled: true})
	pruneRun(t, executor(base, state), cfg, o)
	by := pruneRun(t, executor(base, state), testConfig(), o)
	if len(by["failed"])+len(by["kept"]) != 0 || len(state.Created) != planned || n.total() != planned {
		t.Errorf("results %v, ledger %v, tenant %v", by, state.Created, n.rows)
	}
}

func TestPruneFailureStaysInLedger(t *testing.T) {
	n, base, state := migrated(t)
	n.stuck = state.Created["credential:e-uuid-1"].Path
	cfg := testConfig()
	cfg.Extensions[0].Enabled = false
	by := pruneRun(t, executor(base, state), cfg, pruneOpts())
	if !slices.Equal(by["failed"], []string{"credential:e-uuid-1"}) || state.Created["credential:e-uuid-1"].Sid == "" {
		t.Errorf("results %v", by)
	}
}

func TestCheckPruneRefusesAnotherSite(t *testing.T) {
	_, _, state := migrated(t)
	for name, tc := range map[string]struct {
		state  *State
		cfg    *model.Config
		refuse bool
	}{
		"same site":    {state, testConfig(), false},
		"another site": {state, &model.Config{Domains: []model.Domain{{UUID: "other", Name: "other.example.com"}}}, true},
		"empty IR":     {state, &model.Config{}, true},
		"new ledger":   {emptyState(), testConfig(), false},
	} {
		plan, err := Plan(tc.cfg, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := tc.state.CheckPrune(plan); (err != nil) != tc.refuse {
			t.Errorf("%s: %v", name, err)
		}
	}
}
