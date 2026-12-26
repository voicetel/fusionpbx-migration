package model

import (
	"slices"
	"testing"
)

func TestExtensionSettingsModelAndStrip(t *testing.T) {
	es := func(uuid, extID, typ, name, val string, enabled string) map[string]string {
		return map[string]string{
			"extension_setting_uuid": uuid, "extension_uuid": extID, "domain_uuid": "d1",
			"extension_setting_type": typ, "extension_setting_name": name, "extension_setting_value": val,
			"extension_setting_enabled": enabled,
		}
	}
	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_extensions": {
			{"extension_uuid": "e1", "domain_uuid": "d1", "extension": "1001", "toll_allow": "local", "password": "SipPass1Strong", "enabled": "true"},
			{"extension_uuid": "e2", "domain_uuid": "d1", "extension": "1002", "enabled": "true"},
		},
		"v_extension_settings": {
			es("s1", "e1", "variable", "toll_allow", "toll_intl", "true"),      // wins over column toll_allow=local
			es("s2", "e1", "variable", "custom_flag", "yes", "true"),           // new variable joins Vars
			es("s3", "e1", "variable", "disabled_var", "no", "false"),          // disabled -> skipped
			es("s4", "e1", "variable", "voicemail_password", "secret", "true"), // secret-bearing name -> left out
			es("s5", "e1", "param", "register", "true", "true"),                // param -> named, not in Vars
			es("s6", "e1", "param", "voicemail_password", "parampass", "true"), // param name listed for follow-up, value never stored
			es("s7", "e1", "param", "register", "false", "true"),               // duplicate name deduplicated
			es("s8", "e1", "param", "off_param", "1", "false"),                 // disabled param skipped
			es("s9", "missing-ext", "variable", "orphan", "1", "true"),         // row for unmodeled extension ignored cleanly
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Unmapped) != 0 {
		t.Fatalf("v_extension_settings is modeled, unmapped = %+v", cfg.Unmapped)
	}
	if len(cfg.Extensions) != 2 {
		t.Fatalf("extensions = %+v", cfg.Extensions)
	}
	e1 := cfg.Extensions[0]
	if e1.Vars["toll_allow"] != "toll_intl" || e1.Vars["custom_flag"] != "yes" {
		t.Fatalf("variable settings did not apply over column vars: %v", e1.Vars)
	}
	for _, absent := range []string{"disabled_var", "voicemail_password", "register"} {
		if _, found := e1.Vars[absent]; found {
			t.Errorf("unexpected key %q in Extension.Vars: %v", absent, e1.Vars)
		}
	}
	if !slices.Equal(e1.ParamNames, []string{"register", "voicemail_password"}) {
		t.Fatalf("ParamNames = %v, want [register voicemail_password]", e1.ParamNames)
	}
	// StripSecrets leaves non-secret variable rows in place and removes secrets.
	out := StripSecrets(cfg)
	if HasSecrets(out) {
		t.Fatal("StripSecrets result reports secrets")
	}
	if out.Extensions[0].Vars["custom_flag"] != "yes" || out.Extensions[0].Vars["toll_allow"] != "toll_intl" {
		t.Fatalf("non-secret variable settings lost in runtime.json: %v", out.Extensions[0].Vars)
	}

	// Defense in depth: StripSecrets / HasSecrets also catch a secret name
	// already inside Extension.Vars (e.g. hand-edited IR).
	cfg.Extensions[1].Vars = map[string]string{"custom_password": "leak"}
	if !HasSecrets(cfg) {
		t.Fatal("HasSecrets missed password inside Extension.Vars")
	}
	stripped2 := StripSecrets(cfg)
	if HasSecrets(stripped2) || stripped2.Extensions[1].Vars["custom_password"] != "" {
		t.Fatalf("StripSecrets left secret in Extension.Vars: %v", stripped2.Extensions[1].Vars)
	}
}
