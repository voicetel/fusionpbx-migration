package mapping

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Op is one VoiceML REST call the executor will make (or record, in a dry
// run). Path is relative to /2010-04-01/Accounts/{AccountSid} unless it starts
// with /v1/ (Client); Path and Form
// values may contain {state:<key>} references, resolved from the state
// ledger at execution time (parent sids of child resources). Key is the
// state-ledger entry the created sid is recorded under; empty for ops that
// are asserted on every run (domain mappings). SkipReason marks an op that
// is never executed and only reported.
type Op struct {
	Key    string     `json:"key"`
	Kind   string     `json:"kind"`
	Method string     `json:"method"`
	Path   string     `json:"path"`
	Form   url.Values `json:"form"`
	Note   string     `json:"note,omitempty"`
	// Needs names a state-ledger entry that must exist before this op makes
	// sense, when no {state:…} reference already says so.
	Needs string `json:"needs,omitempty"`
	// Warning marks an op that runs but whose result has a limit the
	// operator should know about.
	Warning    string `json:"warning,omitempty"`
	SkipReason string `json:"skip,omitempty"`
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
	// SIPDomainNames are the names of the SIP domains made already, by
	// FusionPBX domain uuid (State.SIPDomainNames). map does not rename a
	// domain, where phones register, so these stay, whatever label a run would derive.
	SIPDomainNames map[string]string
	// ClientDomain is the FusionPBX domain whose SIP domain is created first
	// (default: the first in the IR). VoiceML sends calls for a Voice SDK
	// client to the account's oldest domain with registration.
	ClientDomain string
	// ListCallerIDs names a FusionPBX domain's credential list after an E.164
	// number (key: FusionPBX domain name). VoiceML presents that number for
	// what registered devices do outside fusion-runtime, which is mainly
	// texts from the apps; calls get theirs from fusion-runtime. The number
	// must be on the tenant.
	ListCallerIDs map[string]string
	// PhoneAssignments maps an E.164 number to the FusionPBX domain (uuid or
	// name) whose runtime voice URL should serve it. The number must already
	// be an IncomingPhoneNumber on the tenant (migration never claims DIDs).
	PhoneAssignments map[string]string
	// AssignDestinations adds every enabled inbound destination
	// (v_destinations) with an E.164 form and a public context to
	// PhoneAssignments.
	AssignDestinations bool
	// ACLDomains opts FusionPBX access-control lists into VoiceML SIP-domain
	// IP authentication: ACL name → FusionPBX domain name. FusionPBX ACLs
	// are switch-wide (lan, domains, providers, …); an IP ACL on a VoiceML
	// SIP domain lets every listed address place calls WITHOUT credentials,
	// so nothing is mapped unless the operator names it here.
	ACLDomains map[string]string
	// Gateways opts FusionPBX gateways into VoiceML BYOC trunks: gateway name
	// or uuid → "byoc". Calls through any other gateway go over VoiceML's
	// carrier.
	Gateways map[string]string
	// Generated names the extensions whose password this tool chose
	// (State.Passwords), so that the plan can say so.
	Generated map[string]GeneratedPassword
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
	// Phones is the resolved, sorted phone assignment list (E.164 → domain uuid).
	Phones map[string]string
}

// Plan turns the IR into a deterministic, ordered provisioning plan:
// per domain the SIP Domain, its credential list + credentials, the three
// credential-list mapping surfaces, and the Application; then the
// operator-selected ACLs and phone-number voice-routing updates.
func Plan(cfg *model.Config, opts Options) (*PlanResult, error) {
	if cfg == nil {
		return nil, fmt.Errorf("mapping: nil config")
	}
	if cfg.Meta.SecretsStripped {
		return nil, fmt.Errorf("mapping: this document is a stripped runtime config (no credentials); run map on the IR written by the model phase")
	}
	sipNames, nameProblems, err := planSIPNames(cfg, opts)
	if err != nil {
		return nil, err
	}
	opts.withDefaults()

	res := &PlanResult{SIPDomains: map[string]string{}, Phones: map[string]string{}}
	domainByUUID := map[string]*model.Domain{}
	domainByName := map[string]*model.Domain{}
	for i := range cfg.Domains {
		domainByUUID[cfg.Domains[i].UUID] = &cfg.Domains[i]
		domainByName[strings.ToLower(cfg.Domains[i].Name)] = &cfg.Domains[i]
	}

	if err := checkListCallerIDs(opts.ListCallerIDs, domainByName); err != nil {
		return nil, err
	}
	if err := checkDomainLabels(cfg, opts.DomainLabels); err != nil {
		return nil, err
	}
	for _, number := range slices.Sorted(maps.Keys(opts.PhoneAssignments)) {
		if !e164.MatchString(number) {
			return nil, fmt.Errorf("mapping: --assign-phone: %q is not an E.164 number, such as +12165550101", number)
		}
	}
	domains, err := clientDomainFirst(cfg.Domains, opts.ClientDomain)
	if err != nil {
		return nil, err
	}
	checks := CheckCredentials(cfg)

	for i := range domains {
		d := &domains[i]
		sipName, ok := sipNames[d.UUID]
		if !ok {
			// No SIP domain means no credentials either; the application and
			// the phone numbers only need the runtime and are still planned.
			res.Ops = append(res.Ops, Op{
				Kind: "sip_domain",
				SkipReason: fmt.Sprintf("domain %s and the credentials of its extensions: %s",
					d.Name, nameProblems[d.UUID]),
				Note: "FusionPBX domain " + d.Name,
			}, applicationOp(d, opts.RuntimeBaseURL))
			continue
		}
		res.SIPDomains[d.Name] = sipName
		voiceURL := runtimeVoiceURL(opts.RuntimeBaseURL, d.UUID)
		hangupURL := runtimeURL(opts.RuntimeBaseURL, d.UUID, "hangup")

		note := "FusionPBX domain " + d.Name
		if len(domains) > 1 && len(res.SIPDomains) == 1 {
			note += "; Voice SDK clients are called here, unless the account already has a domain"
		}

		// SIP Domain — registrations enabled so extensions can REGISTER
		// (Auth/Registrations mapping below). VoiceUrl on
		// the domain catches calls from registered devices.
		res.Ops = append(res.Ops, Op{
			Key:    "sip_domain:" + d.UUID,
			Kind:   "sip_domain",
			Method: "POST",
			Path:   "/SIP/Domains",
			Form: url.Values{
				"DomainName":                {sipName},
				"FriendlyName":              {friendly("fusion-" + d.Name)},
				"SipRegistration":           {"true"},
				"VoiceUrl":                  {voiceURL},
				"VoiceMethod":               {"POST"},
				"VoiceStatusCallbackUrl":    {hangupURL},
				"VoiceStatusCallbackMethod": {"POST"},
			},
			Note: note,
		})

		// One credential list per domain holds every extension credential.
		clKey := "credential_list:" + d.UUID
		clName, clNote := friendly("fusion-"+d.Name), ""
		if number := opts.ListCallerIDs[d.Name]; number != "" {
			clName, clNote = number, "caller ID of the domain's apps"
		}
		res.Ops = append(res.Ops, Op{
			Key:    clKey,
			Kind:   "credential_list",
			Method: "POST",
			Path:   "/SIP/CredentialLists",
			Form:   url.Values{"FriendlyName": {clName}},
			Note:   clNote,
			Needs:  "sip_domain:" + d.UUID,
		})

		for j := range cfg.Extensions {
			e := &cfg.Extensions[j]
			if e.DomainUUID != d.UUID || !e.Enabled {
				continue
			}
			check := checks[e.UUID]
			if check.Refused != "" {
				res.Ops = append(res.Ops, Op{
					Kind:       "credential",
					SkipReason: fmt.Sprintf("extension %s: %s", e.Extension, check.Refused),
					Note:       "extension " + e.Extension,
				})
				continue
			}
			note := "extension " + e.Extension + "@" + d.Name
			if _, ok := opts.Generated[e.UUID]; ok {
				note += ", generated password"
			}
			warning := ""
			if check.AppProblem != "" {
				warning = "works on a SIP phone, but cannot be activated in a VoiceML app: " + check.AppProblem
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
				Note:    note,
				Warning: warning,
			})
		}

		// Mapping surfaces (asserted on every run, no state key):
		// base CredentialListMappings (call auth), Auth/Calls, and
		// Auth/Registrations — REGISTER on VoiceML requires the latter.
		for _, surface := range credentialSurfaces {
			res.Ops = append(res.Ops, Op{
				Kind:   "domain_mapping",
				Method: "POST",
				Path:   "/SIP/Domains/{state:sip_domain:" + d.UUID + "}/" + surface,
				Form:   url.Values{"CredentialListSid": {"{state:" + clKey + "}"}},
				Note:   surface,
			})
		}

		res.Ops = append(res.Ops, applicationOp(d, opts.RuntimeBaseURL))
	}

	planACLs(cfg, opts, domainByName, res)
	planGateways(cfg, opts, res)

	// Phone numbers — point existing tenant DIDs at the domain runtime.
	phones := map[string]string{}
	var leftOut []Op
	if opts.AssignDestinations {
		for number, domains := range DestinationDomains(cfg) {
			if len(domains) == 1 && domains[0] != "" {
				phones[number] = domains[0]
				continue
			}
			// Whichever got it would get the callers of the other, too.
			if opts.PhoneAssignments[number] != "" {
				continue
			}
			names := make([]string, len(domains))
			for i, uuid := range domains {
				names[i] = uuid
				if d := domainByUUID[uuid]; d != nil {
					names[i] = d.Name
				} else if uuid == "" {
					names[i] = "all domains (Global)"
				}
			}
			slices.Sort(names)
			leftOut = append(leftOut, Op{
				Kind: "phone_number",
				SkipReason: fmt.Sprintf("%s is an inbound destination of %s; say who gets it with --assign-phone %s=<domain>",
					number, strings.Join(names, " and "), number),
			})
		}
		for number, context := range unservedDestinations(cfg) {
			if opts.PhoneAssignments[number] != "" {
				continue
			}
			leftOut = append(leftOut, Op{
				Kind: "phone_number",
				SkipReason: fmt.Sprintf("%s is an inbound destination in context %q, but fusion-runtime starts calls from outside in \"public\" and would hang up; move the destination to the public context, or assign the number all the same with --assign-phone %s=<domain>",
					number, context, number),
			})
		}
	}
	slices.SortFunc(leftOut, func(a, b Op) int { return strings.Compare(a.SkipReason, b.SkipReason) })
	res.Ops = append(res.Ops, leftOut...)
	for number, dom := range opts.PhoneAssignments {
		phones[number] = dom // explicit assignments win
	}
	numbers := make([]string, 0, len(phones))
	for n := range phones {
		numbers = append(numbers, n)
	}
	sort.Strings(numbers)
	for _, number := range numbers {
		ref := phones[number]
		d := domainByUUID[ref]
		if d == nil {
			d = domainByName[strings.ToLower(ref)]
		}
		if d == nil {
			res.Ops = append(res.Ops, Op{
				Kind:       "phone_number",
				SkipReason: fmt.Sprintf("%s: no such domain %q in the IR", number, ref),
			})
			continue
		}
		res.Phones[number] = d.UUID
		res.Ops = append(res.Ops, Op{
			Key:    "phone:" + number,
			Kind:   "phone_number",
			Method: "POST",
			Path:   "/IncomingPhoneNumbers",
			Form: url.Values{
				"PhoneNumber":          {number},
				"VoiceUrl":             {runtimeVoiceURL(opts.RuntimeBaseURL, d.UUID)},
				"VoiceMethod":          {"POST"},
				"StatusCallback":       {runtimeURL(opts.RuntimeBaseURL, d.UUID, "hangup")},
				"StatusCallbackMethod": {"POST"},
			},
			Note: "voice routing → fusion-runtime domain " + d.Name,
		})
	}

	return res, nil
}

// DestinationDomains lists the domains that have an enabled inbound
// destination for a number (E.164). FusionPBX allows several when
// destinations/unique is off. "" stands for one that belongs to no domain.
// Destinations in a context that calls from outside do not reach are not
// among them.
func DestinationDomains(cfg *model.Config) map[string][]string {
	out := map[string][]string{}
	for _, dst := range cfg.Destinations {
		if !inboundDestination(dst) || !PublicContext(dst.Context) {
			continue
		}
		if number := dst.E164(); number != "" && !slices.Contains(out[number], dst.DomainUUID) {
			out[number] = append(out[number], dst.DomainUUID)
		}
	}
	return out
}

// unservedDestinations lists the numbers (E.164) that are inbound destinations
// only in contexts that calls from outside do not reach, with the first such
// context.
func unservedDestinations(cfg *model.Config) map[string]string {
	served, out := DestinationDomains(cfg), map[string]string{}
	for _, dst := range cfg.Destinations {
		if !inboundDestination(dst) || PublicContext(dst.Context) {
			continue
		}
		number := dst.E164()
		if number != "" && len(served[number]) == 0 && out[number] == "" {
			out[number] = strings.TrimSpace(dst.Context)
		}
	}
	return out
}

func inboundDestination(dst model.Destination) bool {
	return dst.Enabled && (dst.Type == "" || strings.EqualFold(dst.Type, "inbound"))
}

// PublicContext tells whether fusion-runtime runs the dialplan of a destination
// in this context for calls from outside. They start in "public" and, as in
// FusionPBX, get the dialplans of exactly that context: not those of
// public@example.com, example.com.public or Public. A destination without a
// context is taken as public.
func PublicContext(context string) bool {
	c := strings.TrimSpace(context)
	return c == "" || c == "public"
}

// clientDomainFirst returns the domains with the named one in front.
func clientDomainFirst(domains []model.Domain, name string) ([]model.Domain, error) {
	if name == "" {
		return domains, nil
	}
	i := slices.IndexFunc(domains, func(d model.Domain) bool { return strings.EqualFold(d.Name, name) })
	if i < 0 {
		return nil, fmt.Errorf("mapping: --client-domain: no domain %q in the IR", name)
	}
	out := slices.Clone(domains[i : i+1])
	out = append(out, domains[:i]...)
	return append(out, domains[i+1:]...), nil
}

var e164 = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

// checkDomainLabels refuses a label override whose domain name is not in the
// IR (a typo or a different case would otherwise be ignored silently and the
// domain would get its derived label).
func checkDomainLabels(cfg *model.Config, overrides map[string]string) error {
	names := make([]string, 0, len(overrides))
	for name := range overrides {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		found := false
		for i := range cfg.Domains {
			if cfg.Domains[i].Name == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("mapping: --domain-label: no domain %q in the IR", name)
		}
	}
	return nil
}

func checkListCallerIDs(ids map[string]string, domains map[string]*model.Domain) error {
	owner := map[string]string{}
	names := make([]string, 0, len(ids))
	for name := range ids {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		number := ids[name]
		if d := domains[strings.ToLower(name)]; d == nil || d.Name != name {
			return fmt.Errorf("mapping: --list-caller-id: no domain %q in the IR", name)
		}
		if !e164.MatchString(number) {
			return fmt.Errorf("mapping: --list-caller-id %s: %q is not an E.164 number", name, number)
		}
		if other, dup := owner[number]; dup {
			return fmt.Errorf("mapping: --list-caller-id: %s and %s cannot both use %s (credential list names are unique)", other, name, number)
		}
		owner[number] = name
	}
	return nil
}

// applicationOp is the named webhook bundle of a domain; numbers and the
// SIP domain can both point at it. Same VoiceUrl as the SIP domain.
func applicationOp(d *model.Domain, runtimeBase string) Op {
	return Op{
		Key:    "application:" + d.UUID,
		Kind:   "application",
		Method: "POST",
		Path:   "/Applications",
		Form: url.Values{
			"FriendlyName":         {friendly("fusion-" + d.Name)},
			"VoiceUrl":             {runtimeVoiceURL(runtimeBase, d.UUID)},
			"VoiceMethod":          {"POST"},
			"StatusCallback":       {runtimeURL(runtimeBase, d.UUID, "hangup")},
			"StatusCallbackMethod": {"POST"},
		},
	}
}

// planACLs maps operator-selected ACLs onto SIP domains. FusionPBX ACL
// semantics: access_control_default decides unlisted addresses and each
// node allows or denies its CIDR. A VoiceML IP ACL is a pure allow-list
// (listed addresses skip credential auth), which is only equivalent to a
// default-deny FusionPBX ACL's allow nodes.
func planACLs(cfg *model.Config, opts Options, domainByName map[string]*model.Domain, res *PlanResult) {
	names := make([]string, 0, len(opts.ACLDomains))
	for n := range opts.ACLDomains {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		domainName := opts.ACLDomains[name]
		var acl *model.AccessControl
		for i := range cfg.ACLs {
			if strings.EqualFold(cfg.ACLs[i].Name, name) {
				acl = &cfg.ACLs[i]
			}
		}
		d := domainByName[strings.ToLower(domainName)]
		switch {
		case acl == nil:
			res.Ops = append(res.Ops, Op{Kind: "ip_acl", SkipReason: fmt.Sprintf("--map-acl %s: no such access-control list in the IR", name)})
			continue
		case d == nil:
			res.Ops = append(res.Ops, Op{Kind: "ip_acl", SkipReason: fmt.Sprintf("--map-acl %s=%s: no such domain in the IR", name, domainName)})
			continue
		case acl.Default != "" && acl.Default != "deny":
			res.Ops = append(res.Ops, Op{Kind: "ip_acl", SkipReason: fmt.Sprintf(
				"ACL %s has default %q: a VoiceML IP ACL is an allow-list and cannot express default-allow; enforce it at the network edge", acl.Name, acl.Default)})
			continue
		}
		if res.SIPDomains[d.Name] == "" {
			res.Ops = append(res.Ops, Op{Kind: "ip_acl", SkipReason: fmt.Sprintf("--map-acl %s=%s: that domain has no SIP domain in this plan", name, domainName)})
			continue
		}
		aclKey := "ip_acl:" + acl.UUID
		res.Ops = append(res.Ops, Op{
			Key:    aclKey,
			Kind:   "ip_acl",
			Method: "POST",
			Path:   "/SIP/IpAccessControlLists",
			Form:   url.Values{"FriendlyName": {friendly("fusion-" + acl.Name)}},
			Note:   "credential-free calls from these addresses into " + d.Name,
		})
		for k, node := range acl.Nodes {
			nodeType, cidr := splitACLNode(node)
			switch nodeType {
			case "allow":
			case "deny":
				res.Ops = append(res.Ops, Op{
					Kind:       "ip_address",
					SkipReason: fmt.Sprintf("deny node %s: VoiceML IP ACLs are allow-lists; an address that is not listed needs a password", cidr),
				})
				continue
			default:
				res.Ops = append(res.Ops, Op{
					Kind:       "ip_address",
					SkipReason: fmt.Sprintf("node %d (%q) is not of the type allow, and FreeSWITCH denies it", k, node),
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
			if prefix == "0" {
				res.Ops = append(res.Ops, Op{
					Kind: "ip_address",
					SkipReason: fmt.Sprintf("allow node %s: every address, and VoiceML has no such entry: it takes the prefix length 0 as none given and admits %s only; "+
						"calls need a password instead", cidr, ip),
				})
				continue
			}
			if denied := deniedWithin(acl.Nodes, cidr); denied != "" {
				res.Ops = append(res.Ops, Op{
					Kind: "ip_address",
					SkipReason: fmt.Sprintf("allow node %s: the ACL denies %s, which is part of it, and VoiceML would admit that without a password; "+
						"in FusionPBX, replace the node by networks without it and export again", cidr, denied),
				})
				continue
			}
			res.Ops = append(res.Ops, Op{
				Key:    fmt.Sprintf("ip_address:%s:%s", acl.UUID, cidr),
				Kind:   "ip_address",
				Method: "POST",
				Path:   "/SIP/IpAccessControlLists/{state:" + aclKey + "}/IpAddresses",
				Form: url.Values{
					"FriendlyName":     {friendly(fmt.Sprintf("%s-%d", acl.Name, k))},
					"IpAddress":        {ip},
					"CidrPrefixLength": {prefix},
				},
				Note: "node " + node,
			})
		}
		for _, nd := range acl.NodeDomains {
			res.Ops = append(res.Ops, Op{
				Kind:       "ip_address",
				SkipReason: fmt.Sprintf("ACL %s node_domain %q has no IP form; VoiceML authenticates domain users by credential", acl.Name, nd),
			})
		}
		res.Ops = append(res.Ops, Op{
			Kind:   "domain_mapping",
			Method: "POST",
			Path:   "/SIP/Domains/{state:sip_domain:" + d.UUID + "}/" + aclSurface,
			Form:   url.Values{"IpAccessControlListSid": {"{state:" + aclKey + "}"}},
			Note:   "IpAccessControlListMappings " + acl.Name + " → " + d.Name,
		})
	}
}

// friendly bounds a FriendlyName to Twilio's 64 characters. A longer name is
// cut and given a hash, so that two long names stay distinct: names identify
// existing resources (adopt.go).
func friendly(s string) string {
	r := []rune(s)
	if len(r) <= 64 {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return string(r[:55]) + "-" + hex.EncodeToString(sum[:4])
}

// runtimeVoiceURL is the fusion-runtime initial-webhook URL for a domain.
func runtimeVoiceURL(base, domainUUID string) string { return runtimeURL(base, domainUUID, "voice") }

// runtimeURL is a fusion-runtime route for a domain ("" without a base).
func runtimeURL(base, domainUUID, endpoint string) string {
	if base == "" {
		return ""
	}
	return base + "/domain/" + url.PathEscape(domainUUID) + "/" + endpoint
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

// deniedWithin returns the first deny node inside the allowed network, or "".
// FreeSWITCH goes by the longest matching prefix, so such a node takes
// addresses out of the network, while a wider one does not. Of two equal ones
// the last counts; their order is not known here, so it is taken as a deny.
func deniedWithin(nodes []string, allowed string) string {
	network, ok := parseNetwork(allowed)
	if !ok {
		return ""
	}
	for _, node := range nodes {
		nodeType, cidr := splitACLNode(node)
		if nodeType != "deny" {
			continue
		}
		if d, ok := parseNetwork(cidr); ok && d.Bits() >= network.Bits() && network.Contains(d.Addr()) {
			return cidr
		}
	}
	return ""
}

// parseNetwork reads an address or a CIDR.
func parseNetwork(cidr string) (netip.Prefix, bool) {
	ip, bits, err := splitCIDR(cidr)
	if err != nil {
		return netip.Prefix{}, false
	}
	p, err := netip.ParsePrefix(ip + "/" + bits)
	return p, err == nil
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

// splitCIDR splits "1.2.3.4", "1.2.3.0/24" or "2001:db8::/64" into
// address and prefix length. A bare address defaults to the whole address:
// "32" for IPv4 and "128" for IPv6.
func splitCIDR(cidr string) (string, string, error) {
	cidr = strings.TrimSpace(cidr)
	if cidr == "" {
		return "", "", fmt.Errorf("empty cidr")
	}
	if strings.Contains(cidr, "/") {
		p, err := netip.ParsePrefix(cidr)
		if err != nil {
			return "", "", fmt.Errorf("cidr %q: %w", cidr, err)
		}
		return p.Addr().String(), strconv.Itoa(p.Bits()), nil
	}
	addr, err := netip.ParseAddr(cidr)
	if err != nil {
		return "", "", fmt.Errorf("address %q: %w", cidr, err)
	}
	if addr.Is4() {
		return addr.String(), "32", nil
	}
	return addr.String(), "128", nil
}
