package mapping

import (
	"fmt"
	"strings"

	"fusionpbx-migration/internal/model"
)

// CheckPrune refuses to prune a ledger with which the plan has nothing in
// common: the wrong IR or ledger was named, and everything of the site would be
// deleted. It has to run before the plan is executed.
func (s *State) CheckPrune(plan *PlanResult) error {
	planned, any := plan.keys(), false
	for key, c := range s.Created {
		if c.Kind != "sip_domain" {
			continue
		}
		if planned[key] {
			return nil
		}
		any = true
	}
	if any {
		return fmt.Errorf("mapping: --prune: none of the SIP domains in the state ledger is in this plan; check --ir and --state. If the domain was made again in FusionPBX, run map without --prune first; teardown removes a whole migration")
	}
	return nil
}

// Prune deletes what Leftovers lists, the way Teardown does: only resources of
// the ledger, and none that were on the tenant before the migration. It has to
// run after the plan was executed without a failure. What the plan only skipped
// is kept, since the source still has it.
func (e *Executor) Prune(plan *PlanResult, cfg *model.Config) ([]TeardownResult, error) {
	if err := e.bindAccount(); err != nil {
		return nil, err
	}
	t := &teardown{e: e, prune: map[string]string{}}
	reason := keepReasons(plan, cfg)
	for _, l := range e.State.Leftovers(plan, cfg) {
		t.prune[l.Key] = reason(l.Key)
	}
	if err := t.mappings(); err != nil {
		return t.out, err
	}
	return t.out, t.resources()
}

// keys are the ledger keys the plan provides for.
func (p *PlanResult) keys() map[string]bool {
	keys := map[string]bool{}
	for _, op := range p.Ops {
		if op.Executable() && op.Key != "" {
			keys[op.Key] = true
		}
	}
	return keys
}

// keepReasons returns a function that says why a leftover must stay although
// the plan does not provide for it, or "" when it can go.
func keepReasons(plan *PlanResult, cfg *model.Config) func(key string) string {
	domains := map[string]bool{}
	for _, d := range cfg.Domains {
		domains[d.UUID] = true
	}
	extensions := map[string]bool{}
	for _, x := range cfg.Extensions {
		extensions[x.UUID] = x.Enabled && domains[x.DomainUUID]
	}
	planned := plan.keys()
	skipped := map[string]bool{}
	for _, op := range plan.Ops {
		if !op.Executable() {
			skipped[op.Kind] = true
		}
	}
	return func(key string) string {
		kind, id, _ := strings.Cut(key, ":")
		uuid, _, _ := strings.Cut(id, ":")
		switch kind {
		case "sip_domain", "credential_list", "application":
			if domains[uuid] {
				return "its domain is still in FusionPBX, but was skipped"
			}
		case "credential":
			if extensions[uuid] {
				return "its extension is still enabled in FusionPBX, but was skipped"
			}
		case "ip_acl", "ip_address":
			if skipped["ip_acl"] && !planned["ip_acl:"+uuid] {
				return "a --map-acl was skipped; correct it first"
			}
		case "byoc_trunk", "policy_target", "connection_policy":
			if skipped["byoc_trunk"] {
				return "a --map-gateway was skipped; correct it first"
			}
		}
		return ""
	}
}
