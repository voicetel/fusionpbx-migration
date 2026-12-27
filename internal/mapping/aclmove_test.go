package mapping

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// twoDomains is testConfig with a second domain.
func twoDomains() *model.Config {
	cfg := testConfig()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d-uuid-2", Name: "two.example.com"})
	return cfg
}

func aclTo(domain string) Options {
	o := opts()
	o.ACLDomains = map[string]string{"providers": domain}
	return o
}

// admitting are the ledger keys of the domains the ACL is mapped to.
func admitting(n *tenant, state *State) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(state.Created)) {
		if n.mappings["/SIP/Domains/"+state.Created[key].Sid+"/"+aclSurface+"/"+state.Created["ip_acl:acl-uuid-1"].Sid] {
			out = append(out, key)
		}
	}
	return out
}

func set(state *State, key string, change func(*Created)) {
	c := state.Created[key]
	change(&c)
	state.Created[key] = c
}

func TestMovedACLLeavesFormerDomain(t *testing.T) {
	const acl, one, two = "ip_acl:acl-uuid-1", "sip_domain:d-uuid-1", "sip_domain:d-uuid-2"
	adopt := func(c *Created) { c.Adopted = true }
	for name, tc := range map[string]struct {
		prepare func(*State)
		want    []string
		note    bool
	}{
		"recorded":       {func(*State) {}, []string{two}, false},
		"older ledger":   {func(s *State) { set(s, acl, func(c *Created) { c.Domain = "" }) }, []string{two}, false},
		"adopted ACL":    {func(s *State) { set(s, acl, adopt) }, []string{two}, false},
		"adopted domain": {func(s *State) { set(s, one, adopt) }, []string{two}, false},
		"both adopted":   {func(s *State) { set(s, acl, adopt); set(s, one, adopt) }, []string{one, two}, true},
	} {
		t.Run(name, func(t *testing.T) {
			n, base := newTenant(t)
			state := emptyState()
			executeConfig(t, base, state, twoDomains(), aclTo("pbx.example.com"))
			if got := admitting(n, state); !slices.Equal(got, []string{one}) {
				t.Fatalf("first run: mapped to %v", got)
			}
			tc.prepare(state)
			res := executeConfig(t, base, state, twoDomains(), aclTo("two.example.com"))
			if got := admitting(n, state); res.Failed != 0 || !slices.Equal(got, tc.want) {
				t.Errorf("failed %d, mapped to %v, want %v", res.Failed, got, tc.want)
			}
			if state.Created[acl].Domain != state.Created[two].Sid {
				t.Errorf("entry %+v", state.Created[acl])
			}
			noted := slices.ContainsFunc(res.Results, func(r OpResult) bool { return strings.Contains(r.Note, "by hand") })
			if noted != tc.note {
				t.Errorf("noted = %v, want %v", noted, tc.note)
			}
		})
	}
}

// A mapping that could not be deleted fails the run and is tried again.
func TestMovedACLRetriesDelete(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	executeConfig(t, base, state, twoDomains(), aclTo("pbx.example.com"))
	acl := state.Created["ip_acl:acl-uuid-1"]
	n.stuck = "/SIP/Domains/" + acl.Domain + "/" + aclSurface + "/" + acl.Sid
	res := executeConfig(t, base, state, twoDomains(), aclTo("two.example.com"))
	if got := state.Created["ip_acl:acl-uuid-1"].Domain; res.Failed != 1 || got != acl.Domain {
		t.Errorf("failed %d, domain %q, want 1 and %q", res.Failed, got, acl.Domain)
	}
	n.stuck = ""
	res = executeConfig(t, base, state, twoDomains(), aclTo("two.example.com"))
	if got := admitting(n, state); res.Failed != 0 || !slices.Equal(got, []string{"sip_domain:d-uuid-2"}) {
		t.Errorf("failed %d, mapped to %v", res.Failed, got)
	}
}

// The domain is written to disk although the mapping has no entry of its own.
func TestMovedACLIsPersisted(t *testing.T) {
	_, base := newTenant(t)
	state := emptyState()
	cfg, o := twoDomains(), aclTo("pbx.example.com")
	o.PhoneAssignments = nil
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	saved := ""
	e := executor(base, state)
	e.Persist = func(s *State) error { saved = s.Created["ip_acl:acl-uuid-1"].Domain; return nil }
	if _, err := e.Run(plan, cfg, o); err != nil {
		t.Fatal(err)
	}
	if want := state.Created["sip_domain:d-uuid-1"].Sid; saved != want {
		t.Errorf("saved domain %q, want %q", saved, want)
	}
}
