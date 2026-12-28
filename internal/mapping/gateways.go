package mapping

import (
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// planGateways maps operator-selected gateways onto BYOC trunks: a connection
// policy with the gateway's address as its target, and a trunk bound to it.
// Only the outbound direction exists on VoiceML: nothing there reads a
// trunk's VoiceUrl or the v1 SourceIpMappings when a call comes in.
func planGateways(cfg *model.Config, opts Options, res *PlanResult) {
	planned := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(opts.Gateways)) {
		skip := func(format string, args ...any) {
			res.Ops = append(res.Ops, Op{Kind: "byoc_trunk", SkipReason: "--map-gateway " + name + ": " + fmt.Sprintf(format, args...)})
		}
		if mode := opts.Gateways[name]; !strings.EqualFold(mode, "byoc") {
			skip("%q is not a mapping; the only one is byoc", mode)
			continue
		}
		g, err := findGateway(cfg.Gateways, name)
		if err != nil {
			skip("%v", err)
			continue
		}
		if planned[g.UUID] {
			continue // named twice, by name and by uuid
		}
		planned[g.UUID] = true
		target, err := gatewayTarget(g)
		if err != nil {
			skip("%v", err)
			continue
		}
		res.Ops = append(res.Ops, gatewayOps(g, target)...)
	}
}

// findGateway finds an enabled gateway by uuid or by name. Names repeat
// between domains; a repeated one has to be given by uuid.
func findGateway(gateways []model.Gateway, name string) (*model.Gateway, error) {
	var found []*model.Gateway
	var uuids []string
	for i := range gateways {
		g := &gateways[i]
		if strings.EqualFold(g.UUID, name) || strings.EqualFold(g.Name, name) {
			found = append(found, g)
			uuids = append(uuids, g.UUID)
		}
	}
	switch {
	case len(found) == 0:
		return nil, fmt.Errorf("no such gateway in the IR")
	case len(found) > 1:
		return nil, fmt.Errorf("%d gateways have this name; use the uuid (%s)", len(found), strings.Join(uuids, ", "))
	case !found[0].Enabled:
		return nil, fmt.Errorf("the gateway is disabled in FusionPBX")
	}
	return found[0], nil
}

// gatewayTarget is the SIP address FreeSWITCH sends the gateway's calls to:
// its outbound proxy, else its proxy, else its realm (mod_sofia), with the
// gateway's transport.
func gatewayTarget(g *model.Gateway) (string, error) {
	addr := ""
	for _, a := range []string{g.OutboundProxy, g.Proxy, g.Realm} {
		if addr = strings.TrimSpace(a); addr != "" {
			break
		}
	}
	secureScheme := false
	for _, scheme := range []string{"sips:", "sip:"} {
		if len(addr) >= len(scheme) && strings.EqualFold(addr[:len(scheme)], scheme) {
			addr = addr[len(scheme):]
			secureScheme = strings.EqualFold(scheme, "sips:")
			break
		}
	}
	hostPort, params, _ := strings.Cut(addr, ";")
	if hostPort == "" {
		return "", fmt.Errorf("the gateway has no proxy")
	}
	if strings.ContainsAny(hostPort, " \t@/?<>") {
		return "", fmt.Errorf("its proxy %q is not a host", hostPort)
	}
	host := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		host = h
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && (ip.IsPrivate() || !ip.IsGlobalUnicast()) {
		return "", fmt.Errorf("its proxy %s is a private address, which VoiceML cannot reach", host)
	}

	transport := strings.ToLower(strings.TrimSpace(g.Transport))
	if transport == "" && secureScheme {
		transport = "tls" // sips: implies TLS unless the gateway names another transport
	}
	for _, p := range strings.Split(params, ";") {
		if k, v, _ := strings.Cut(p, "="); strings.EqualFold(strings.TrimSpace(k), "transport") {
			transport = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if transport == "tls" {
		// a VoiceML limitation: a trunk with such a target would never carry a call.
		return "", fmt.Errorf("it uses TLS, over which VoiceML cannot place calls yet; if the carrier also takes UDP or TCP, set that transport on the gateway in FusionPBX and export again")
	}
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && addr.Is6() && !strings.HasPrefix(hostPort, "[") {
		hostPort = "[" + hostPort + "]"
	}
	target := "sip:" + hostPort
	if transport == "tcp" {
		target += ";transport=tcp"
	}
	return target, nil
}

func gatewayOps(g *model.Gateway, target string) []Op {
	// The uuid tells gateways of the same name apart.
	name := url.Values{"FriendlyName": {friendly("fusion-" + g.Name + "-" + g.UUID[:min(8, len(g.UUID))])}}
	form := func(k, v string) url.Values {
		f := maps.Clone(name)
		f.Set(k, v)
		return f
	}
	policy, policyTarget := "connection_policy:"+g.UUID, "policy_target:"+g.UUID

	warning := "the carrier must admit calls from VoiceML's addresses; a call the trunk cannot place goes out over VoiceML's carrier"
	if g.Password != "" || strings.EqualFold(g.Register, "true") {
		warning = "the gateway's username and password do not migrate: VoiceML neither registers nor answers a password challenge, so " + warning
	}
	if g.OutboundProxy != "" && g.Proxy != "" && !strings.EqualFold(g.OutboundProxy, g.Proxy) {
		warning += fmt.Sprintf("; calls are addressed to the outbound proxy itself, no longer to %s through it", g.Proxy)
	}
	return []Op{
		{
			Key: policy, Kind: "connection_policy", Method: "POST",
			Path: "/v1/ConnectionPolicies",
			Form: name,
			Note: "gateway " + g.Name,
		},
		{
			Key: policyTarget, Kind: "policy_target", Method: "POST",
			Path: "/v1/ConnectionPolicies/{state:" + policy + "}/Targets",
			Form: form("Target", target),
			Note: target,
		},
		{
			Key: "byoc_trunk:" + g.UUID, Kind: "byoc_trunk", Method: "POST",
			Path:    "/v1/ByocTrunks",
			Form:    form("ConnectionPolicySid", "{state:"+policy+"}"),
			Note:    "outbound calls through gateway " + g.Name,
			Needs:   policyTarget,
			Warning: warning,
		},
	}
}
