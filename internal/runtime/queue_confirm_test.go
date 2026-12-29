package runtime

import (
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// An agent reached through a gateway is asked to press 1 before the caller is
// connected, so an outside voicemail cannot take the caller.
func TestQueueGatewayAgentIsAskedToAccept(t *testing.T) {
	c := newQueueCall(t, func(q *model.Queue) {
		q.Agents[0].Contact = "sofia/gateway/g1/12083790911"
	})
	got := c.start()
	if !strings.Contains(got, `<Number url="https://rt.example.com/domain/d1/confirm?key=1&amp;sound=ivr%2Fivr-accept_reject_voicemail.wav">+12083790911</Number>`) {
		t.Fatalf("gateway agent is not asked to press 1: %s", got)
	}
	// Anything but 1 (a decline, timeout or voicemail) goes on with the queue.
	c.want(t, "after the agent did not accept", c.next(20, "no-answer"), held)
}

// A contact with its own group_confirm_key is asked too, even on a site
// phone, using the key it names.
func TestQueueAgentOwnConfirmKey(t *testing.T) {
	c := newQueueCall(t, func(q *model.Queue) {
		q.Agents[0].Contact = "{group_confirm_key=1}user/1000@pbx.example.com"
	})
	if got := c.start(); !strings.Contains(got, `<Sip url="https://rt.example.com/domain/d1/confirm?key=1">sip:1000@pbx.example.com</Sip>`) {
		t.Fatalf("agent with its own group_confirm_key is not asked: %s", got)
	}
}

// Agents on the site's phones are not asked.
func TestQueueSitePhoneAgentIsNotAsked(t *testing.T) {
	c := newQueueCall(t, func(*model.Queue) {})
	got := c.start()
	if !strings.Contains(got, "sip:1000@") || strings.Contains(got, "/confirm?") {
		t.Fatalf("site-phone agent should ring without a confirm URL: %s", got)
	}
}
