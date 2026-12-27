package mapping

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ledgerKey is the ledger entry an op changes: its own or, for the mapping of
// an ACL to a domain, the ACL's, which records the domain.
func (o Op) ledgerKey() string {
	if o.Key != "" || !strings.HasSuffix(o.Path, "/"+aclSurface) {
		return o.Key
	}
	ref := strings.TrimPrefix(o.Form.Get("IpAccessControlListSid"), "{state:")
	return strings.TrimSuffix(ref, "}")
}

// moveACL takes an ACL off the domain it was mapped to before, now that it is
// mapped to the one with this sid: calls from its addresses need no password,
// so they must not stay admitted there. A ledger from before the domain was
// recorded does not say which one it was, so all others in it are tried.
// It returns what is left for the operator to check.
func (e *Executor) moveACL(key, domainSid string) (note string, err error) {
	acl, ok := e.State.Created[key]
	if !ok || acl.Domain == domainSid {
		return "", nil
	}
	domains := map[string]Created{} // by sid
	for _, c := range e.State.Created {
		if c.Kind == "sip_domain" {
			domains[c.Sid] = c
		}
	}
	from := slices.Sorted(maps.Keys(domains))
	if acl.Domain != "" {
		from = []string{acl.Domain}
	}
	for _, sid := range from {
		if sid == domainSid {
			continue
		}
		if acl.Adopted && domains[sid].Adopted {
			// As in a teardown: the mapping may have been there before.
			if acl.Domain != "" {
				note = fmt.Sprintf("the ACL %s may still admit calls to %s, where it was mapped before; both were on the account before the migration, so remove that mapping by hand if it is not wanted",
					acl.Sid, domains[sid].Name)
			}
			continue
		}
		if err := e.Client.Delete("/SIP/Domains/" + sid + "/" + aclSurface + "/" + acl.Sid); err != nil && !isNotFound(err) {
			return "", fmt.Errorf("the ACL is mapped, but it could not be taken off the SIP domain %s it was mapped to before, which still admits its addresses; run map again: %w", sid, err)
		}
	}
	acl.Domain = domainSid
	e.State.Created[key] = acl
	return note, nil
}
