package report

import (
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// Members of a ring group or a follow-me rule that only the dialplan can
// answer are named with their feature, for both (#274).
func TestInsideMembersAreNamed(t *testing.T) {
	const d = "d1"
	var members []model.RingGroupDestination
	var destinations []model.FollowMeDestination
	for _, n := range []string{"600", "601", "602", "603", "604", "1001"} {
		members = append(members, model.RingGroupDestination{Number: n})
		destinations = append(destinations, model.FollowMeDestination{DestNumber: n})
	}
	cfg := &model.Config{
		Domains:     []model.Domain{{UUID: d, Name: "pbx.example.com"}},
		Extensions:  []model.Extension{{UUID: "e1", DomainUUID: d, Extension: "1001", Enabled: true}},
		IVRMenus:    []model.IVRMenu{{UUID: "m", DomainUUID: d, Name: "main", Extension: "600"}},
		Queues:      []model.Queue{{UUID: "q", DomainUUID: d, Name: "sales", Extension: "601"}},
		CallFlows:   []model.CallFlow{{UUID: "f", DomainUUID: d, Name: "night", Extension: "602", Enabled: true}},
		Conferences: []model.Conference{{UUID: "c", DomainUUID: d, Name: "room", Extension: "603", Enabled: true}},
		RingGroups: []model.RingGroup{
			{UUID: "g1", DomainUUID: d, Name: "all", Extension: "700", Enabled: true, Destinations: members},
			{UUID: "g2", DomainUUID: d, Name: "inner", Extension: "604", Enabled: true},
		},
		FollowMes: []model.FollowMe{{UUID: "x", DomainUUID: d, Extension: "1001", Enabled: true, Destinations: destinations}},
	}
	text := Build(cfg, nil, time.Now()).Text()
	for _, want := range []string{
		`does not ring: 600 (IVR menu "main"), 601 (call-center queue "sales"), 602 (call flow "night"), 603 (conference "room"); send the callers there`,
		`are not carried out: 604 (ring group "inner")`,
	} {
		if got := strings.Count(text, want); got != 2 {
			t.Errorf("%q named %d times, want once for the group and once for follow-me\n%s", want, got, text)
		}
	}
}
