package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// queueCall is a caller in the queue of agentConfig, with a clock.
type queueCall struct {
	in   *Interpreter
	cfg  *model.Config
	call *Call
	now  time.Time
	seq  int
}

func newQueueCall(t *testing.T, change func(q *model.Queue)) *queueCall {
	t.Helper()
	cfg := agentConfig(t)
	q := &cfg.Queues[1]
	change(q)
	queue := &cfg.Dialplans[len(cfg.Dialplans)-1]
	queue.Details = append(queue.Details, detail("0", "action", "playback", "http://cdn/${cc_cause}-${cc_cancel_reason}.wav", ""))
	c := &queueCall{in: rinterp(cfg), cfg: cfg, call: pstnCall("700"), now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
	c.in.Now = func() time.Time { return c.now }
	return c
}

func (c *queueCall) start() string {
	call := *c.call // each webhook is a request of its own time
	return body(c.in.RunVoice(&call, ""))
}

// next is the callback of the last document, after a number of seconds.
func (c *queueCall) next(seconds int, status string) string {
	c.now = c.now.Add(time.Duration(seconds) * time.Second)
	c.seq++
	call := *c.call
	out, err := c.in.Handle(Request{Endpoint: EndpointDial, Call: &call, DialCallStatus: status,
		Query: map[string][]string{"seq": {fmt.Sprint(c.seq)}}})
	if err != nil {
		return "error: " + err.Error()
	}
	return body(out)
}

func (c *queueCall) want(t *testing.T, step, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("%s: %s, want %s", step, got, want)
	}
}

const held = "<Play>" + queueRinging + "</Play><Redirect>"

func TestQueue_AnsweredInALaterRound(t *testing.T) {
	c := newQueueCall(t, func(*model.Queue) {})
	c.want(t, "first round", c.start(), "sip:1000@")
	c.want(t, "nobody answered", c.next(20, "no-answer"), held)
	// Bob comes back from his break meanwhile.
	c.in.toggles.Agents = map[string]string{"b": "Available"}
	got := c.next(12, "")
	c.want(t, "second round", got, "sip:1000@")
	c.want(t, "second round", got, "sip:1001@")
	if got := c.next(60, "completed"); got != "<Response><Hangup/></Response>" {
		t.Errorf("answered: %s", got)
	}
}

func TestQueue_MaximumWait(t *testing.T) {
	c := newQueueCall(t, func(q *model.Queue) { q.MaxWaitSec = "30" })
	c.start()
	c.want(t, "20 s", c.next(20, "busy"), held)
	c.want(t, "32 s", c.next(12, ""), "cancel-TIMEOUT.wav")

	// Without a limit of its own the queue has the runtime's.
	c = newQueueCall(t, func(*model.Queue) {})
	c.start()
	c.want(t, "an hour", c.next(3600, "busy"), held)
	c.want(t, "four hours", c.next(3*3600, ""), "cancel-TIMEOUT.wav")
}

func TestQueue_NoAgent(t *testing.T) {
	away := func(wait, grace string) func(*model.Queue) {
		return func(q *model.Queue) {
			q.Agents[0].Status, q.NoAgentWaitSec, q.NoAgentGraceSec = "Logged Out", wait, grace
		}
	}
	const left = "cancel-NO_AGENT_TIMEOUT.wav"
	c := newQueueCall(t, away("", ""))
	c.want(t, "setting unknown", c.start(), left)
	c = newQueueCall(t, away("90", "0"))
	c.want(t, "no grace period", c.start(), left)

	c = newQueueCall(t, away("90", "30"))
	c.want(t, "grace period", c.start(), held)
	c.want(t, "119 s", c.next(119, ""), held)
	c.want(t, "120 s", c.next(1, ""), left)

	c = newQueueCall(t, away("0", ""))
	c.want(t, "never", c.start(), held)
	c.want(t, "never, an hour", c.next(3600, ""), held)
	c.in.toggles.Agents = map[string]string{"a": "Available"}
	c.want(t, "agent logged in", c.next(12, ""), "sip:1000@")

	// The last agent logs out while the caller waits.
	c = newQueueCall(t, away("90", ""))
	c.in.toggles.Agents = map[string]string{"a": "Available"}
	c.want(t, "agent there", c.start(), "sip:1000@")
	c.in.toggles.Agents = map[string]string{"a": "Logged Out"}
	c.want(t, "agent gone, 20 s", c.next(20, "no-answer"), held)
	c.want(t, "agent gone, 90 s", c.next(70, ""), left)
}

func TestQueue_DoNotDisturbIsStillAnAgent(t *testing.T) {
	c := newQueueCall(t, func(q *model.Queue) { q.NoAgentWaitSec = "90" })
	c.cfg.Extensions[0].Vars = map[string]string{"do_not_disturb": "true"}
	c.want(t, "do not disturb", c.start(), held)
}

func TestQueue_RemovedWhileWaiting(t *testing.T) {
	c := newQueueCall(t, func(*model.Queue) {})
	c.start()
	c.next(20, "no-answer")
	cfg := *c.cfg
	cfg.Queues = nil
	c.in.Reload(&cfg)
	c.want(t, "removed", c.next(12, ""), "<Play>http://cdn/")
}
