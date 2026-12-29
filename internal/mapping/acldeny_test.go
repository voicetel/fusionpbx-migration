package mapping

import (
	"slices"
	"strings"
	"testing"
)

// VoiceML asks listed addresses for no password, so nothing that FreeSWITCH
// denies may be in a listed network.
func TestPlanACLDenyWithinAllow(t *testing.T) {
	for name, tt := range map[string]struct {
		nodes  []string
		mapped []string
		reason string // part of a skip reason
	}{
		"address inside":     {[]string{"allow 203.0.113.0/24", "deny 203.0.113.9"}, nil, "denies 203.0.113.9"},
		"deny comes first":   {[]string{"deny 203.0.113.9/32", "allow 203.0.113.0/24"}, nil, "denies 203.0.113.9/32"},
		"host bits set":      {[]string{"allow 203.0.113.77/24", "deny 203.0.113.9"}, nil, "denies 203.0.113.9"},
		"same network":       {[]string{"allow 203.0.113.0/24", "deny 203.0.113.0/24"}, nil, "denies 203.0.113.0/24"},
		"wider deny":         {[]string{"deny 203.0.113.0/24", "allow 203.0.113.9"}, []string{"203.0.113.9/32"}, "deny node"},
		"allow inside again": {[]string{"allow 203.0.113.0/24", "deny 203.0.113.0/28", "allow 203.0.113.9"}, []string{"203.0.113.9/32"}, "denies 203.0.113.0/28"},
		"elsewhere":          {[]string{"allow 203.0.113.0/24", "deny 198.51.100.9"}, []string{"203.0.113.0/24"}, "deny node"},
		"IPv6":               {[]string{"allow 2001:db8::/32", "deny 2001:db8::9"}, nil, "denies 2001:db8::9"},
		"other family":       {[]string{"allow 203.0.113.0/24", "deny ::/0"}, []string{"203.0.113.0/24"}, "deny node"},
		"everyone":           {[]string{"allow 0.0.0.0/0", "allow 203.0.113.9"}, []string{"203.0.113.9/32"}, "every address"},
		"everyone, IPv6":     {[]string{"allow ::/0"}, nil, "every address"},
		"no type":            {[]string{"203.0.113.9"}, nil, "not of the type allow"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig()
			cfg.ACLs[0].Nodes = tt.nodes
			plan, err := Plan(cfg, opts())
			if err != nil {
				t.Fatal(err)
			}
			var mapped []string
			said := false
			for _, op := range plan.Ops {
				if op.Kind != "ip_address" {
					continue
				}
				if op.Executable() {
					mapped = append(mapped, op.Form.Get("IpAddress")+"/"+op.Form.Get("CidrPrefixLength"))
				}
				said = said || strings.Contains(op.SkipReason, tt.reason)
			}
			if !slices.Equal(mapped, tt.mapped) || !said {
				t.Errorf("mapped %v, want %v; reason %q given: %t", mapped, tt.mapped, tt.reason, said)
			}
		})
	}
}
