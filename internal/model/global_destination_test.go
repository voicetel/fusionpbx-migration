package model

import (
	"testing"
)

// A destination saved as "Global" has no domain_uuid. The dialplan FusionPBX
// writes for it (destination_edit.php) says in which domain its calls run.
func TestGlobalDestinationHasTheDomainOfItsDialplan(t *testing.T) {
	xml := func(domain string) string {
		return `<extension name="n" continue="false"><condition field="destination_number" expression="^1$">` +
			`<action application="export" data="call_direction=inbound" inline="true"/>` +
			`<action application="set" data="domain_uuid=` + domain + `" inline="true"/></condition></extension>`
	}
	cfg, err := Build(snapshot(t, "5.6.0", map[string][]map[string]string{
		"v_domains": {
			{"domain_uuid": "d1", "domain_name": "a.example.com", "domain_enabled": "true"},
			{"domain_uuid": "d2", "domain_name": "b.example.com", "domain_enabled": "true"},
		},
		"v_dialplans": {
			{"dialplan_uuid": "p1", "dialplan_context": "public", "dialplan_enabled": "true", "dialplan_xml": xml("d1")},
			{"dialplan_uuid": "p2", "dialplan_context": "public", "dialplan_enabled": "true", "dialplan_xml": xml("D2")},
			{"dialplan_uuid": "p3", "dialplan_context": "public", "dialplan_enabled": "true", "dialplan_xml": xml("gone")},
		},
		"v_destinations": {
			{"destination_uuid": "in-a", "destination_number": "12165285911", "dialplan_uuid": "p1"},
			{"destination_uuid": "in-b", "destination_number": "18029886911", "dialplan_uuid": "p2"},
			{"destination_uuid": "own", "destination_number": "12083790911", "dialplan_uuid": "p1", "domain_uuid": "d2"},
			{"destination_uuid": "unknown", "destination_number": "12084081911", "dialplan_uuid": "p3"},
			{"destination_uuid": "none", "destination_number": "12085179911"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"d1", "d2", "d2", "", ""} {
		if d := cfg.Destinations[i]; d.DomainUUID != want {
			t.Errorf("destination %s: domain %q, want %q", d.UUID, d.DomainUUID, want)
		}
	}

	mine, err := SelectDomains(cfg, []string{"a.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range mine.Destinations {
		if d.UUID == "in-b" || d.UUID == "own" {
			t.Errorf("destination %s of the other domain is still there", d.UUID)
		}
	}
}
