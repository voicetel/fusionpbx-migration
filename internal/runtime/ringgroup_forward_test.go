package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

func forwardRGConfig(forwardTollAllow, rgCIDNum string) *model.Config {
	return &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "example.com"}},
		Extensions: []model.Extension{
			{UUID: "e1001", DomainUUID: "d1", Extension: "1001", Enabled: true, Vars: map[string]string{
				"outbound_caller_id_name": "Local Outbound", "outbound_caller_id_number": "+12165550099",
			}},
			{UUID: "e1002", DomainUUID: "d1", Extension: "1002", Enabled: true},
		},
		RingGroups: []model.RingGroup{{
			UUID: "rg-uuid-1", DomainUUID: "d1", Name: "Sales", Extension: "6001", Strategy: "simultaneous",
			Destinations:   []model.RingGroupDestination{{Number: "1002"}},
			ForwardEnabled: true, ForwardDest: "5550", ForwardTollAllow: forwardTollAllow, CallerIDNumber: rgCIDNum,
			Enabled: true,
		}},
		Dialplans: []model.Dialplan{
			{
				UUID: "dp-rg", DomainUUID: "d1", Context: "public", Enabled: true, Order: "1",
				Details: []model.DialplanDetail{
					{Tag: "condition", Type: "destination_number", Data: "^6001$", Group: "1", Order: "1", Enabled: true},
					{Tag: "action", Type: "set", Data: "ring_group_uuid=rg-uuid-1", Group: "1", Order: "2", Enabled: true},
					{Tag: "action", Type: "lua", Data: "app.lua ring_groups", Group: "1", Order: "3", Enabled: true},
				},
			},
			{
				UUID: "dp-fwd", DomainUUID: "d1", Context: "public", Enabled: true, Order: "2",
				Details: []model.DialplanDetail{
					{Tag: "condition", Type: "${toll_allow}", Data: "^toll_intl$", Group: "1", Order: "1", Enabled: true},
					{Tag: "action", Type: "bridge", Data: "1002", Group: "1", Order: "2", Enabled: true},
					{Tag: "anti-action", Type: "playback", Data: "say:route-blocked", Group: "1", Order: "3", Enabled: true},
				},
			},
		},
	}
}

// runForwardedGroup starts a call to the ring group extension, follows the
// forward redirect through the runtime voice endpoint, and returns the
// resulting TwiML.
func runForwardedGroup(t *testing.T, cfg *model.Config, caller *model.Extension) string {
	t.Helper()
	in := New(cfg)
	in.BaseURL = "https://runtime.example.test"
	c := &Call{
		CallSid: "CA-fwd-rg", DomainUUID: "d1", DomainName: "example.com", Context: "public",
		DestinationNumber: "6001", CallerIDNumber: "13105551212", CallerIDName: "Outside Caller", From: "+13105551212", To: "6001",
		Caller: caller,
	}
	if caller != nil {
		c.CallerIDNumber = caller.Extension
		c.Context = "public"
	}
	step1 := string(in.RunVoice(c, ""))
	if !strings.Contains(step1, "<Redirect") || !strings.Contains(step1, "transfer_to=5550") {
		t.Fatalf("expected forward redirect to 5550, got %s", step1)
	}
	c2 := *c
	c2.DestinationNumber = "5550"
	return string(in.RunVoice(&c2, "5550"))
}

func TestRingGroupForwardTollAllowAndGroupCallerID(t *testing.T) {
	// Outside caller (no local extension outbound CID): ring group's own caller
	// ID and toll_allow carry through the transfer into the outbound route.
	got := runForwardedGroup(t, forwardRGConfig("toll_intl", "+18025551234"), nil)
	if strings.Contains(got, "route-blocked") || !strings.Contains(got, "<Dial") || !strings.Contains(got, `callerId="+18025551234"`) {
		t.Fatalf("group-forwarded call wrong TwiML: %s", got)
	}
}

func TestRingGroupForwardUsesLocalCallerOutboundCID(t *testing.T) {
	cfg := forwardRGConfig("toll_intl", "")
	got := runForwardedGroup(t, cfg, &cfg.Extensions[0])
	if strings.Contains(got, "route-blocked") || !strings.Contains(got, `callerId="+12165550099"`) {
		t.Fatalf("local-caller forward did not use outbound_caller_id_number: %s", got)
	}
}

func TestRingGroupForwardWithoutTollAllowDoesNotMatchTollRoute(t *testing.T) {
	// Control: no ring_group_forward_toll_allow -> toll_allow not set to
	// route's value -> toll-gated route falls to anti-action, rings nobody.
	got := runForwardedGroup(t, forwardRGConfig("", "+18025551234"), nil)
	if !strings.Contains(got, "route-blocked") || strings.Contains(got, "<Dial") {
		t.Fatalf("call without forward toll_allow matched toll-gated route: %s", got)
	}
}
