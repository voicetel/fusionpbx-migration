package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"fusionpbx-migration/internal/model"
)

// ErrTooManySessions is returned when the live-session cap is reached and
// no expired session can be evicted to make room.
var ErrTooManySessions = errors.New("runtime: live-session limit reached")

// DefaultMaxSessions bounds the per-call state the runtime keeps in memory.
const DefaultMaxSessions = 50000

// sessionTTL is how long an idle session is kept. A call that has not sent a
// webhook in this long is over.
const sessionTTL = 4 * time.Hour

// Session is the per-call interpreter state, keyed by CallSid. Every webhook
// for a call holds the session's lock for the whole evaluation, so two
// concurrent callbacks for one call (a Gather action racing a hangup, a
// retried webhook) are serialized rather than racing on the state.
type Session struct {
	mu sync.Mutex

	CallSid  string
	LastSeen time.Time
	Vars     map[string]string // channel variables surviving across webhooks

	// The active dialplan execution: the context and destination the plan
	// was hunted for, the collected action list and the next action to run.
	// A blocking verb (Gather, Dial with action, …) parks the plan; its
	// callback resumes at Cursor.
	Context     string
	Destination string
	Plan        []planItem
	Cursor      int

	// Pending describes what the last blocking verb is waiting for.
	Pending *pending
	// Seq numbers every callback URL the session issues; a callback whose
	// seq does not match Pending.Seq is stale (replayed or out of order).
	Seq int
}

// sessionStore owns every live session.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]*Session
	max      int
}

func newSessionStore(max int) *sessionStore {
	if max <= 0 {
		max = DefaultMaxSessions
	}
	return &sessionStore{sessions: map[string]*Session{}, max: max}
}

// acquire returns the call's session, locked. The caller must release it.
func (st *sessionStore) acquire(callSid string, now time.Time) (*Session, error) {
	st.mu.Lock()
	s, ok := st.sessions[callSid]
	if !ok {
		if len(st.sessions) >= st.max {
			st.sweepLocked(now)
		}
		if len(st.sessions) >= st.max {
			st.mu.Unlock()
			return nil, ErrTooManySessions
		}
		s = &Session{CallSid: callSid, Vars: map[string]string{}}
		st.sessions[callSid] = s
	}
	st.mu.Unlock()

	s.mu.Lock()
	s.LastSeen = now
	// A sweep may have evicted the session between the map lookup and the
	// lock; re-register it so its state is not orphaned.
	st.mu.Lock()
	if cur, ok := st.sessions[callSid]; !ok || cur != s {
		if ok {
			// Another request created a fresh session meanwhile; use it.
			st.mu.Unlock()
			s.mu.Unlock()
			return st.acquire(callSid, now)
		}
		st.sessions[callSid] = s
	}
	st.mu.Unlock()
	return s, nil
}

func (st *sessionStore) release(s *Session) { s.mu.Unlock() }

// drop forgets a session. Callers holding the session's lock keep it until
// they release; the next acquire for the CallSid starts fresh.
func (st *sessionStore) drop(callSid string) {
	st.mu.Lock()
	delete(st.sessions, callSid)
	st.mu.Unlock()
}

// sweep evicts sessions idle for longer than sessionTTL.
func (st *sessionStore) sweep(now time.Time) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sweepLocked(now)
}

func (st *sessionStore) sweepLocked(now time.Time) int {
	n := 0
	for k, s := range st.sessions {
		// TryLock: a session mid-request is by definition not idle.
		if !s.mu.TryLock() {
			continue
		}
		idle := now.Sub(s.LastSeen) > sessionTTL
		s.mu.Unlock()
		if idle {
			delete(st.sessions, k)
			n++
		}
	}
	return n
}

func (st *sessionStore) len() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return len(st.sessions)
}

// ---------------------------------------------------------------------------
// Live toggles (call-flow status, follow-me) with optional persistence
// ---------------------------------------------------------------------------

// toggleState is FusionPBX's database-persisted switch state: call_flow.lua
// UPDATEs v_call_flows.call_flow_status and follow_me.lua UPDATEs
// follow_me_enabled, globally across calls. The runtime keeps it in memory
// and, when a state file is configured, writes it through on every change
// so a restart does not silently revert a toggle.
type toggleState struct {
	mu       sync.Mutex
	path     string
	CallFlow map[string]string `json:"call_flow_status"`  // call-flow uuid → "true"/"false"
	FollowMe map[string]bool   `json:"follow_me_enabled"` // domainUUID|extension → enabled
	// Voicemail is voicemail_message_uuid → "saved"|"deleted": the *97
	// retrieval toggles a migrated message's status, overriding the IR's
	// static message_status. Deleted messages are hidden; absent means the
	// IR's status wins.
	Voicemail map[string]string `json:"voicemail_messages"`
	// VoicemailIndex is the *97 index of post-migration messages, keyed by
	// the platform RecordingSid. A message left through the mailbox <Record>
	// lands in the platform's Recording resource; the runtime stores only
	// this pointer (sid, media URL, mailbox, status flags) — never the
	// audio or a metadata copy. Entries whose status override says
	// "deleted" stay (hidden from *97): deletion hides the recording, it
	// does not remove it from the platform (owner decision pending).
	VoicemailIndex map[string]*VMIndexEntry `json:"voicemail_index,omitempty"`
}

// VMIndexEntry is one post-migration voicemail message: the platform
// recording a caller left through the mailbox's <Record>, filed into the
// mailbox it belongs to. Created is when the deposit callback arrived.
type VMIndexEntry struct {
	SID           string    `json:"sid"`      // platform RecordingSid (RE…)
	URL           string    `json:"url"`      // media URL from the callback
	BoxUUID       string    `json:"box_uuid"` // mailbox (voicemail) uuid
	DomainUUID    string    `json:"domain_uuid"`
	CallerNumber  string    `json:"caller_number,omitempty"`
	Created       time.Time `json:"created"`
	Duration      string    `json:"duration,omitempty"` // RecordingDuration as received
	Transcription string    `json:"transcription,omitempty"`
}

func newToggleState() *toggleState {
	return &toggleState{CallFlow: map[string]string{}, FollowMe: map[string]bool{}, Voicemail: map[string]string{}, VoicemailIndex: map[string]*VMIndexEntry{}}
}

// load reads path (a missing file is an empty state) and enables
// write-through persistence to it.
func (t *toggleState) load(path string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	raw, err := os.ReadFile(path) // #nosec G304 -- operator-supplied path
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return fmt.Errorf("runtime: read state %s: %w", path, err)
	default:
		var disk toggleState
		if err := json.Unmarshal(raw, &disk); err != nil {
			return fmt.Errorf("runtime: parse state %s: %w", path, err)
		}
		if disk.CallFlow != nil {
			t.CallFlow = disk.CallFlow
		}
		if disk.FollowMe != nil {
			t.FollowMe = disk.FollowMe
		}
		if disk.Voicemail != nil {
			t.Voicemail = disk.Voicemail
		}
		if disk.VoicemailIndex != nil {
			t.VoicemailIndex = disk.VoicemailIndex
		}
	}
	t.path = path
	return nil
}

// persistLocked writes the state file; t.mu must be held.
func (t *toggleState) persistLocked() error {
	if t.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return model.WriteFileAtomic(t.path, append(raw, '\n'), 0o600)
}
