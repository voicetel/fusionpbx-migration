package model

import (
	"encoding/json"
	"testing"
)

func TestRingGroupForwardTollAllowModel(t *testing.T) {
	cfg, err := Build(snapshot(t, "5.6", map[string][]map[string]string{
		"v_domains": {{"domain_uuid": "d1", "domain_name": "example.com"}},
		"v_ring_groups": {
			{"ring_group_uuid": "rg-1", "domain_uuid": "d1", "ring_group_name": "Sales", "ring_group_extension": "6001",
				"ring_group_strategy": "simultaneous", "ring_group_forward_enabled": "true", "ring_group_forward_destination": "5550",
				"ring_group_forward_toll_allow": "toll_intl,toll_dom", "ring_group_enabled": "true"},
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.RingGroups) != 1 || cfg.RingGroups[0].ForwardTollAllow != "toll_intl,toll_dom" {
		t.Fatalf("ForwardTollAllow not modeled: %+v", cfg.RingGroups)
	}
	b, err := json.Marshal(cfg.RingGroups[0])
	if err != nil {
		t.Fatal(err)
	}
	var back RingGroup
	if err := json.Unmarshal(b, &back); err != nil || back.ForwardTollAllow != "toll_intl,toll_dom" {
		t.Fatalf("ForwardTollAllow JSON round-trip = %+v, err %v", back, err)
	}
}
