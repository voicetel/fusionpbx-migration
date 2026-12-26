package mapping

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestListCallerID(t *testing.T) {
	cfg := testConfig()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d2", Name: "two.example.com"})
	name := func(ids map[string]string) (string, error) {
		o := opts()
		o.ListCallerIDs = ids
		plan, err := Plan(cfg, o)
		if err != nil {
			return "", err
		}
		for _, op := range plan.Ops {
			if op.Key == "credential_list:d-uuid-1" {
				return op.Form.Get("FriendlyName"), nil
			}
		}
		return "", nil
	}
	if got, err := name(nil); err != nil || got != "fusion-pbx.example.com" {
		t.Errorf("default = %q, %v", got, err)
	}
	if got, err := name(map[string]string{"pbx.example.com": "+16315550104"}); err != nil || got != "+16315550104" {
		t.Errorf("with a number = %q, %v", got, err)
	}
	for want, ids := range map[string]map[string]string{
		"no domain":       {"nope": "+16315550104"},
		"E.164":           {"pbx.example.com": "6315550104"},
		"cannot both use": {"pbx.example.com": "+16315550104", "two.example.com": "+16315550104"},
	} {
		if _, err := name(ids); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", ids, err, want)
		}
	}
}

func TestClientDomainIsCreatedFirst(t *testing.T) {
	cfg := testConfig()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "d2", Name: "two.example.com"}, model.Domain{UUID: "d3", Name: "three.example.com"})
	order := func(client string) string {
		o := opts()
		o.ClientDomain = client
		plan, err := Plan(cfg, o)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, op := range plan.Ops {
			if op.Kind == "sip_domain" {
				if noted := strings.Contains(op.Note, "Voice SDK"); noted != (len(keys) == 0) {
					t.Errorf("%s: note = %q", op.Key, op.Note)
				}
				keys = append(keys, strings.TrimPrefix(op.Key, "sip_domain:"))
			}
		}
		return strings.Join(keys, ",")
	}
	if got := order(""); got != "d-uuid-1,d2,d3" {
		t.Errorf("default order = %s", got)
	}
	if got := order("Two.example.com"); got != "d2,d-uuid-1,d3" {
		t.Errorf("order = %s", got)
	}
	if cfg.Domains[0].UUID != "d-uuid-1" {
		t.Error("the configuration was reordered")
	}
	if _, err := Plan(cfg, Options{ClientDomain: "nope"}); err == nil {
		t.Error("an unknown client domain was accepted")
	}
}
