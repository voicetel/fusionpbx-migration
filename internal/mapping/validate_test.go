package mapping

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func TestCheckCredentials(t *testing.T) {
	const good = "Secret-Pass-1"
	for _, tc := range []struct {
		name, ext, password string
		refused, app        string // substrings; "" = no finding
	}{
		{"valid", "1000", good, "", ""},
		{"no number", "", good, "no extension number", ""},
		{"32 characters", strings.Repeat("a", 32), good, "", ""},
		{"33 characters", strings.Repeat("a", 33), good, "32-character", ""},
		{"no password", "1000", "", "no password", ""},
		{"weak password", "1000", "1234", "credential rule", ""},
		{"dash in name", "1001-desk", good, "", "letters and digits"},
		{"dot in name", "user.name", good, "", "letters and digits"},
		{"32-character password", "1000", "Aa1" + strings.Repeat("x", 29), "", ""},
		{"33-character password", "1000", "Aa1" + strings.Repeat("x", 30), "", "12 to 32"},
		{"space in password", "1000", "Secret Pass 1", "", "12 to 32"},
		{"every allowed symbol", "1000", "Aa1!@#$%^&*()_-=+[]{}.,?", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &model.Config{Extensions: []model.Extension{
				{UUID: "e", DomainUUID: "d", Extension: tc.ext, Password: tc.password, Enabled: true}}}
			got := CheckCredentials(cfg)["e"]
			for _, p := range []struct{ got, want string }{{got.Refused, tc.refused}, {got.AppProblem, tc.app}} {
				if (p.want == "") != (p.got == "") || !strings.Contains(p.got, p.want) {
					t.Errorf("finding %q, want %q", p.got, p.want)
				}
			}
		})
	}
}

func TestCheckCredentialsCollisions(t *testing.T) {
	ext := func(uuid, domain, name, password string) model.Extension {
		return model.Extension{UUID: uuid, DomainUUID: domain, Extension: name, Password: password, Enabled: true}
	}
	const good = "Secret-Pass-1"
	got := CheckCredentials(&model.Config{Extensions: []model.Extension{
		ext("weak", "d1", "ALICE", "x"), // creates nothing, so it takes no name
		ext("first", "d1", "alice", good),
		ext("second", "d1", "Alice", good),
		ext("elsewhere", "d2", "Alice", good),
	}})
	if got["first"].Refused != "" || got["elsewhere"].Refused != "" {
		t.Errorf("unexpected refusals: %+v", got)
	}
	if !strings.Contains(got["second"].Refused, "collides with extension alice") {
		t.Errorf("second = %+v", got["second"])
	}
}

func TestDomainLabels(t *testing.T) {
	cfg := &model.Config{Domains: []model.Domain{
		{UUID: "ok", Name: "PBX.example.com"},
		{UUID: "empty", Name: "---"},
		{UUID: "long", Name: strings.Repeat("a", 64)},
		{UUID: "dupA", Name: "a.b.com"},
		{UUID: "dupB", Name: "a-b.com"},
	}}
	labels, problems := DomainLabels(cfg, nil)
	if len(labels) != 1 || labels["ok"] != "pbx-example-com" {
		t.Errorf("labels = %v", labels)
	}
	for _, id := range []string{"empty", "long", "dupA", "dupB"} {
		if !strings.Contains(problems[id], "--domain-label") {
			t.Errorf("%s: problem = %q", id, problems[id])
		}
	}

	labels, problems = DomainLabels(cfg, map[string]string{"---": "Site2", "a.b.com": "ab", strings.Repeat("a", 64): "no_underscore"})
	if labels["empty"] != "site2" || labels["dupA"] != "ab" || labels["dupB"] != "a-b-com" {
		t.Errorf("overridden labels = %v", labels)
	}
	if len(problems) != 1 || problems["long"] == "" {
		t.Errorf("problems = %v", problems)
	}
}

func TestPlanSkipsWhatCannotBeCreated(t *testing.T) {
	cfg := testConfig()
	cfg.Domains = append(cfg.Domains, model.Domain{UUID: "bad", Name: "---"})
	cfg.Extensions = append(cfg.Extensions,
		model.Extension{UUID: "e-desk", DomainUUID: "d-uuid-1", Extension: "1001-desk", Password: "Secret-Pass-1", Enabled: true},
		model.Extension{UUID: "e-bad", DomainUUID: "bad", Extension: "2000", Password: "Secret-Pass-1", Enabled: true})
	o := opts()
	o.ACLDomains = map[string]string{"providers": "---"}
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	var warned, app, aclSkipped bool
	for _, op := range plan.Ops {
		if op.Executable() && (strings.Contains(op.Path, "sip_domain:bad") || op.Key == "credential:e-bad" || op.Kind == "ip_acl") {
			t.Errorf("planned for a domain without a label: %+v", op)
		}
		warned = warned || op.Key == "credential:e-desk" && strings.Contains(op.Warning, "letters and digits")
		app = app || op.Key == "application:bad"
		aclSkipped = aclSkipped || op.Kind == "ip_acl" && strings.Contains(op.SkipReason, "no SIP domain")
	}
	if !warned || !app || !aclSkipped {
		t.Errorf("warned=%v application=%v aclSkipped=%v", warned, app, aclSkipped)
	}
	if _, ok := plan.SIPDomains["---"]; ok {
		t.Error("a domain without a label got a SIP domain name")
	}
}

// No phone may register as a virtual extension: it gets neither credential
// nor password, and does not take the name from one that may.
func TestVirtualExtensionGetsNoCredential(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d", Name: "pbx.example.com"}},
		Extensions: []model.Extension{
			{UUID: "v", DomainUUID: "d", Extension: "700", Virtual: true, Enabled: true},
			{UUID: "x", DomainUUID: "d", Extension: "701", Enabled: true},
		},
	}
	s := &State{}
	s.GeneratePasswords(cfg, PasswordsAll)
	if len(s.Passwords) != 1 || s.Passwords["x"].Password == "" {
		t.Errorf("passwords = %v, want one, for 701", s.Passwords)
	}
	checks := CheckCredentials(cfg)
	if !strings.Contains(checks["v"].Refused, "virtual") || checks["x"].Refused != "" {
		t.Errorf("checks = %+v", checks)
	}
}
