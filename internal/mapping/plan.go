package mapping

import (
	"fmt"
	"net/url"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Op is one VoiceML REST call the executor will make (or record, in a dry
// run). Path is relative to /2010-04-01/Accounts/{AccountSid} and may
// contain {state:<key>} references, resolved from the state ledger at
// execution time (parent sids of child resources). Key is the state-ledger
// entry the created sid is recorded under; empty for ops that are
// server-side idempotent (domain mappings). SkipReason marks an op that is
// never executed and only reported (e.g. a deny ACL node).
type Op struct {
	Key        string     `json:"key"`
	Kind       string     `json:"kind"`
	Method     string     `json:"method"`
	Path       string     `json:"path"`
	Form       url.Values `json:"form"`
	Note       string     `json:"note,omitempty"`
	SkipReason string     `json:"skip,omitempty"`
}

// Executable reports whether the executor should send this op.
func (o Op) Executable() bool { return o.SkipReason == "" }

// Options steer plan building. Zero values give the documented defaults.
type Options struct {
	// RuntimeBaseURL is the public base URL of the fusion-runtime webhook
	// service (no trailing slash). VoiceUrls are built from it.
	RuntimeBaseURL string
	// SIPDomainSuffix is the VoiceML SIP domain suffix; the per-domain label
	// is prepended. Default "vml.voice.tel".
	SIPDomainSuffix string
	// DomainLabels overrides the derived SIP domain label for a FusionPBX
	// domain name (key: FusionPBX domain name).
	DomainLabels map[string]string
	// PhoneAssignments maps an E.164 number to the FusionPBX domain UUID
	// whose runtime voice URL should serve it. The number must already be
	// an IncomingPhoneNumber on the tenant (migration never claims DIDs).
	PhoneAssignments map[string]string
}

func (o *Options) withDefaults() {
	if o.SIPDomainSuffix == "" {
		o.SIPDomainSuffix = "vml.voice.tel"
	}
	o.RuntimeBaseURL = strings.TrimRight(o.RuntimeBaseURL, "/")
}

// PlanResult is the ordered op list plus the per-domain SIP names the plan
// will produce (also recorded in Provisioned after execution).
type PlanResult struct {
	Ops        []Op
	SIPDomains map[string]string // FusionPBX domain name → VoiceML SIP domain name
}

// Plan turns the IR into a deterministic, ordered provisioning plan:
// per domain the SIP Domain, its credential list + credentials, the three
// credential-list mapping surfaces, and the Application; then ACLs,
// queues, and phone-number voice-routing updates.
func Plan(cfg *model.Config, opts Options) (*PlanResult, error) {
	if cfg == nil {
		return nil, fmt.Errorf("mapping: nil config")
	}
	opts.withDefaults()

	res := &PlanResult{SIPDomains: map[string]string{}}
	domainByUUID := map[string]*model.Domain{}
	for i := range cfg.Domains {
		domainByUUID[cfg.Domains[i].UUID] = &cfg.Domains[i]
	}

	labels := map[string]string{} // domain uuid → SIP domain full name
	for i := range cfg.Domains {
		d := &cfg.Domains[i]
		label := opts.DomainLabels[d.Name]
		if label == "" {
			label = sanitizeLabel(d.Name)
		}
		sipName := label + "." + opts.SIPDomainSuffix
		labels[d.UUID] = sipName
		res.SIPDomains[d.Name] = sipName
		voiceURL := runtimeVoiceURL(opts.RuntimeBaseURL, d.UUID)

		// SIP Domain — registrations enabled so extensions can REGISTER
		// through OpenSIPS (Auth/Registrations mapping below). VoiceUrl on
		// the domain catches calls addressed to the domain directly.
		res.Ops = append(res.Ops, Op{
			Key:    "sip_domain:" + d.UUID,
			Kind:   "sip_domain",
			Method: "POST",
			Path:   "/SIP/Domains",
			Form: url.Values{
				"DomainName":      {sipName},
				"FriendlyName":    {"fusion-" + d.Name},
				"SipRegistration": {"true"},
				"VoiceUrl":        {voiceURL},
				"VoiceMethod":     {"POST"},
			},
			Note: "FusionPBX domain " + d.Name,
		})

		// One credential list per domain holds every extension credential.
		clKey := "credential_list:" + d.UUID
		res.Ops = append(res.Ops, Op{
			Key:    clKey,
			Kind:   "credential_list",
			Method: "POST",
			Path:   "/SIP/CredentialLists",
			Form: url.Values{
				"FriendlyName": {"fusion-" + d.Name},
			},
		})

		for j := range cfg.Extensions {
			e := &cfg.Extensions[j]
			if e.DomainUUID != d.UUID || !e.Enabled {
				continue
			}
			if e.Password == "" {
				res.Ops = append(res.Ops, Op{
					Kind:       "credential",
					SkipReason: fmt.Sprintf("extension %s has no password in the source; set one and re-run", e.Extension),
					Note:       "extension " + e.Extension,
				})
				continue
			}
			res.Ops = append(res.Ops, Op{
				Key:    "credential:" + e.UUID,
				Kind:   "credential",
				Method: "POST",
				Path:   "/SIP/CredentialLists/{state:" + clKey + "}/Credentials",
				Form: url.Values{
					"Username": {e.Extension},
					"Password": {e.Password},
				},
				Note: "extension " + e.Extension + "@" + d.Name,
			})
		}

		// Mapping surfaces (server-side idempotent upserts, no state key):
		// base CredentialListMappings (call auth), Auth/Calls, and
		// Auth/Registrations — REGISTER on VoiceML requires the latter.
		for _, surface := range []string{
			"CredentialListMappings",
			"Auth/Calls/CredentialListMappings",
			"Auth/Registrations/CredentialListMappings",
		} {
			res.Ops = append(res.Ops, Op{
				Kind:   "domain_mapping",
				Method: "POST",
				Path:   "/SIP/Domains/{state:sip_domain:" + d.UUID + "}/" + surface,
				Form:   url.Values{"CredentialListSid": {"{state:" + clKey + "}"}},
				Note:   surface,
			})
		}

		// Application — the named webhook bundle; numbers and the domain can
		// both point at it. Same VoiceUrl as the domain.
		res.Ops = append(res.Ops, Op{
			Key:    "application:" + d.UUID,
			Kind:   "application",
			Method: "POST",
			Path:   "/Applications",
			Form: url.Values{
				"FriendlyName": {"fusion-" + d.Name},
				"VoiceUrl":     {voiceURL},
				"VoiceMethod":  {"POST"},
			},
		})
	}

	// Access controls → IpAccessControlLists + IpAddresses (+ domain
	// mappings where the ACL names a domain).
	for i := range cfg.ACLs {
		acl := &cfg.ACLs[i]
		aclKey := "ip_acl:" + acl.UUID
		res.Ops = append(res.Ops, Op{
			Key:    aclKey,
			Kind:   "ip_acl",
			Method: "POST",
			Path:   "/SIP/IpAccessControlLists",
			Form:   url.Values{"FriendlyName": {"fusion-" + acl.Name}},
		})
		for k, node := range acl.Nodes {
			nodeType, cidr := splitACLNode(node)
			if nodeType != "" && nodeType != "allow" {
				// VoiceML IpAccessControlLists are allow-lists; a deny node
				// has no counterpart and must be re-expressed upstream
				// (firewall) — report only.
				res.Ops = append(res.Ops, Op{
					Kind:       "ip_address",
					SkipReason: fmt.Sprintf("deny node %s: VoiceML IP ACLs are allow-lists; enforce via firewall", cidr),
				})
				continue
			}
			ip, prefix, err := splitCIDR(cidr)
			if err != nil {
				res.Ops = append(res.Ops, Op{
					Kind:       "ip_address",
					SkipReason: fmt.Sprintf("node %d (%q): %v", k, node, err),
				})
				continue
			}
			res.Ops = append(res.Ops, Op{
				Key:    fmt.Sprintf("ip_address:%s:%s", acl.UUID, cidr),
				Kind:   "ip_address",
				Method: "POST",
				Path:   "/SIP/IpAccessControlLists/{state:" + aclKey + "}/IpAddresses",
				Form: url.Values{
					"FriendlyName":     {fmt.Sprintf("%s-%d", acl.Name, k)},
					"IpAddress":        {ip},
					"CidrPrefixLength": {prefix},
				},
				Note: "node " + node,
			})
		}
		// Map the ACL onto matching domains (ACL domain empty = all).
		for j := range cfg.Domains {
			d := &cfg.Domains[j]
			if acl.Domain != "" && !strings.EqualFold(acl.Domain, d.Name) {
				continue
			}
			res.Ops = append(res.Ops, Op{
				Kind:   "domain_mapping",
				Method: "POST",
				Path:   "/SIP/Domains/{state:sip_domain:" + d.UUID + "}/IpAccessControlListMappings",
				Form:   url.Values{"IpAccessControlListSid": {"{state:" + aclKey + "}"}},
				Note:   "IpAccessControlListMappings " + acl.Name + " → " + d.Name,
			})
		}
	}

	// Queues — VoiceML Queue resources; agent/tier strategy stays runtime.
	for i := range cfg.Queues {
		q := &cfg.Queues[i]
		friendly := q.Name
		if q.Extension != "" {
			friendly = q.Extension + "-" + q.Name
		}
		res.Ops = append(res.Ops, Op{
			Key:    "queue:" + q.UUID,
			Kind:   "queue",
			Method: "POST",
			Path:   "/Queues",
			Form:   url.Values{"FriendlyName": {friendly}},
			Note:   fmt.Sprintf("strategy %q approximated at runtime", q.Strategy),
		})
	}

	// Phone numbers — point existing tenant DIDs at the domain runtime.
	for number, domainUUID := range opts.PhoneAssignments {
		d := domainByUUID[domainUUID]
		if d == nil {
			// Try by name too (CLI convenience).
			for uuid := range labels {
				if dn := domainByUUID[uuid]; dn != nil && strings.EqualFold(dn.Name, domainUUID) {
					d, domainUUID = dn, uuid
					break
				}
			}
		}
		if d == nil {
			res.Ops = append(res.Ops, Op{
				Kind:       "phone_number",
				SkipReason: fmt.Sprintf("%s: no such domain %q in the IR", number, domainUUID),
			})
			continue
		}
		res.Ops = append(res.Ops, Op{
			Key:    "phone:" + number,
			Kind:   "phone_number",
			Method: "POST",
			Path:   "/IncomingPhoneNumbers",
			Form: url.Values{
				"PhoneNumber": {number},
				"VoiceUrl":    {runtimeVoiceURL(opts.RuntimeBaseURL, domainUUID)},
				"VoiceMethod": {"POST"},
			},
			Note: "voice routing → fusion-runtime domain " + d.Name,
		})
	}

	return res, nil
}

// runtimeVoiceURL is the fusion-runtime initial-webhook URL for a domain.
func runtimeVoiceURL(base, domainUUID string) string {
	if base == "" {
		return ""
	}
	return base + "/domain/" + domainUUID + "/voice"
}

// sanitizeLabel derives a SIP domain label from a FusionPBX domain name:
// lowercase, runs of non-alphanumerics collapsed to a single dash, trimmed.
func sanitizeLabel(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// splitACLNode splits a stored "<type> <cidr>" node (model.AccessControl
// keeps nodes in that rendered form). A node without a type prefix is
// returned as ("", cidr).
func splitACLNode(node string) (nodeType, cidr string) {
	node = strings.TrimSpace(node)
	if t, rest, ok := strings.Cut(node, " "); ok {
		if t == "allow" || t == "deny" {
			return t, strings.TrimSpace(rest)
		}
	}
	return "", node
}

// splitCIDR splits "1.2.3.4" or "1.2.3.0/24" into address and prefix
// length (default "32" for a bare address).
func splitCIDR(cidr string) (string, string, error) {
	cidr = strings.TrimSpace(cidr)
	if cidr == "" {
		return "", "", fmt.Errorf("empty cidr")
	}
	if ip, prefix, ok := strings.Cut(cidr, "/"); ok {
		if prefix == "" {
			return "", "", fmt.Errorf("cidr %q: empty prefix length", cidr)
		}
		for _, r := range prefix {
			if r < '0' || r > '9' {
				return "", "", fmt.Errorf("cidr %q: non-numeric prefix length", cidr)
			}
		}
		return ip, prefix, nil
	}
	return cidr, "32", nil
}
