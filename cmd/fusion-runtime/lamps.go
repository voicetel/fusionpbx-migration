package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/runtime"
)

// Message-waiting lamps. VoiceML keeps two numbers per SIP user, the new and
// the saved messages, and notifies the user's phones; the mailboxes are the
// runtime's, so the runtime reports the numbers.

const (
	// lampInterval is how often the counts are compared without a call
	// having changed them here: it picks up a failed report, a reloaded
	// configuration and what another instance changed.
	lampInterval = time.Minute
	// lampPacing spreads the reports of a start, which cover every phone.
	lampPacing = 50 * time.Millisecond
)

// lamps reports one tenant's counts.
type lamps struct {
	tn        *tenant
	allowHTTP bool
	client    *mapping.Client
	sent      map[string]runtime.MessageCount // by path: what VoiceML has
	last      string                          // why the last report failed, "" if it did not
	changed   chan struct{}
}

func newLamps(tn *tenant, allowHTTP bool) *lamps {
	l := &lamps{tn: tn, allowHTTP: allowHTTP, changed: make(chan struct{}, 1),
		client: &mapping.Client{HTTP: &http.Client{Timeout: 10 * time.Second}, MaxAttempts: 2, MinInterval: lampPacing}}
	tn.in.OnMessages = func() {
		select {
		case l.changed <- struct{}{}:
		default: // a look at the counts is due already
		}
	}
	return l
}

// startLamps reports the counts of every tenant until ctx ends. The account
// key is the one that verifies the webhooks; without it there is no report.
func startLamps(ctx context.Context, o *options, tenants []*tenant) {
	if o.insecureSkipSignature {
		log.Printf("fusion-runtime: message-waiting lamps are off: --insecure-skip-signature leaves no API key to report with")
		return
	}
	for _, tn := range tenants {
		go newLamps(tn, o.allowHTTP).run(ctx)
	}
}

func (l *lamps) run(ctx context.Context) {
	tick := time.NewTicker(lampInterval)
	defer tick.Stop()
	for {
		l.report(ctx)
		select {
		case <-ctx.Done():
			return
		case <-l.changed:
		case <-tick.C:
		}
	}
}

// say logs why nothing can be reported, once; "" is that it works.
func (l *lamps) say(problem string) {
	if problem == l.last {
		return
	}
	l.last = problem
	if problem == "" {
		problem = "reporting again"
	}
	l.logf("%s", problem)
}

// logf goes through the runtime's log, which masks numbers.
func (l *lamps) logf(format string, args ...any) {
	runtime.Logf("%s: message-waiting lamps: %s", logSafe(l.tn.label), logSafe(fmt.Sprintf(format, args...)))
}

// report sends the counts that differ from what VoiceML has.
func (l *lamps) report(ctx context.Context) {
	p := l.tn.in.Provisioned()
	if p.APIBaseURL == "" || p.AccountSid == "" || len(p.SIPDomainSids) == 0 {
		l.say("off, the configuration does not name the VoiceML API and SIP domains; run map --execute again")
		return
	}
	if !strings.HasPrefix(p.APIBaseURL, "https://") && !l.allowHTTP {
		l.say("off, the configuration names an API without https")
		return
	}
	if l.sent == nil || l.client.BaseURL != p.APIBaseURL || l.client.AccountSid != p.AccountSid {
		l.sent = map[string]runtime.MessageCount{}
	}
	l.client.BaseURL, l.client.AccountSid, l.client.APIKey = p.APIBaseURL, p.AccountSid, *l.tn.token.Load()

	counts := l.tn.in.MessageCounts()
	due := map[string]bool{}
	for _, c := range counts {
		due[lampPath(c)] = true
	}
	// A phone that lost its mailbox in a new configuration goes dark.
	for path, c := range l.sent {
		if !due[path] {
			c.New, c.Saved = 0, 0
			counts = append(counts, c)
		}
	}
	refused, example := 0, error(nil)
	for _, c := range counts {
		path := lampPath(c)
		if have, ok := l.sent[path]; !ok || have != c {
			if ctx.Err() != nil {
				return
			}
			err := l.send(path, c)
			switch {
			case refusedCount(err):
				refused, example = refused+1, err
			case err != nil:
				// The next user's report would fail too. All of it is due
				// again at the next look.
				l.say(err.Error())
				return
			}
			l.sent[path] = c
		}
		if !due[path] {
			delete(l.sent, path)
		}
	}
	if refused > 0 {
		l.logf("%d report(s) refused, not sent again until the messages change: %v", refused, example)
	}
	l.say("")
}

func lampPath(c runtime.MessageCount) string {
	return "/SIP/Domains/" + url.PathEscape(c.DomainSid) + "/MessageWaiting/" + url.PathEscape(c.Username) + ".json"
}

func (l *lamps) send(path string, c runtime.MessageCount) error {
	_, err := l.client.Update(path, url.Values{
		"NewMessages": {strconv.Itoa(c.New)}, "OldMessages": {strconv.Itoa(c.Saved)},
	})
	return err
}

// refusedCount reports whether VoiceML refused this one user's counts, as
// opposed to a failure to report at all.
func refusedCount(err error) bool {
	var refusal *mapping.APIError
	return errors.As(err, &refusal) && (refusal.Status == http.StatusBadRequest || refusal.Status == http.StatusNotFound)
}
