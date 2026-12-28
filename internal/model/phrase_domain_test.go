package model

import (
	"slices"
	"testing"
)

// phrase_edit.php changes the domain of a phrase and leaves its steps in the
// one they were made in, where languages.lua goes on finding them.
func TestPhraseIsInTheDomainOfItsSteps(t *testing.T) {
	step := func(phrase, domain, order, text string) map[string]string {
		return map[string]string{"phrase_uuid": phrase, "domain_uuid": domain, "phrase_detail_order": order,
			"phrase_detail_function": "speak-text", "phrase_detail_data": text}
	}
	cfg, err := Build(snapshot(t, "5.6.0", map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "a.example.com", "domain_enabled": "true"},
			{"domain_uuid": "d2", "domain_name": "b.example.com", "domain_enabled": "true"},
		},
		"v_phrases": {
			{"phrase_uuid": "global", "domain_uuid": "", "phrase_name": "global", "phrase_enabled": "true"},
			{"phrase_uuid": "moved", "domain_uuid": "d2", "phrase_name": "moved", "phrase_enabled": "true"},
			{"phrase_uuid": "plain", "domain_uuid": "d1", "phrase_name": "plain", "phrase_enabled": "true"},
			{"phrase_uuid": "empty", "domain_uuid": "d1", "phrase_name": "empty", "phrase_enabled": "true"},
		},
		"v_phrase_details": {
			step("global", "d1", "0", "one"),
			step("moved", "d2", "2", "new"),
			step("moved", "d1", "1", "second"),
			step("moved", "d1", "0", "first"),
			step("plain", "", "0", "no domain"),
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	list := func(cfg *Config) []string {
		var out []string
		for _, p := range cfg.Phrases {
			line := p.UUID + "@" + p.DomainUUID
			for _, a := range p.Actions {
				line += " " + a.Data
			}
			out = append(out, line)
		}
		return out
	}
	want := []string{"global@d1 one", "moved@d1 first second", "moved@d2 new", "plain@d1 no domain", "empty@d1"}
	if got := list(cfg); !slices.Equal(got, want) {
		t.Errorf("phrases = %q, want %q", got, want)
	}

	mine, err := SelectDomains(cfg, []string{"b.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := list(mine), []string{"moved@d2 new"}; !slices.Equal(got, want) {
		t.Errorf("phrases of b.example.com = %q, want %q", got, want)
	}
}
