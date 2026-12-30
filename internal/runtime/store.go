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
// It is longer than the longest dial, during which none comes: VoiceML ends one
// 4 hours after the answer.
const sessionTTL = 5 * time.Hour

// endedTTL is how long the state of a call that was hung up after a dial is
// kept: the phone may have ended the dial by transferring the caller, and
// that request comes right after the dial's (see Interpreter.finish).
const endedTTL = time.Minute

// Session is the per-call interpreter state, keyed by CallSid. Every webhook
// for a call holds the session's lock for the whole evaluation, so two
// concurrent callbacks for one call (a Gather action racing a hangup, a
// retried webhook) are serialized rather than racing on the state.
//
// The serializable image lives in the embedded sessionState, so a Store can
// move sessions between processes.
type Session struct {
	mu sync.Mutex
	// unlock gives up the Store's lock on the call, held like mu.
	unlock func()
	// unsaved tells that the Store does not have the present state.
	unsaved bool

	sessionState
}

// sessionState is everything about a call that survives across webhooks.
type sessionState struct {
	CallSid  string            `json:"call_sid"`
	LastSeen time.Time         `json:"last_seen"`
	Vars     map[string]string `json:"vars"` // channel variables surviving across webhooks
	// DirectoryVars is set when Vars has the calling phone's directory
	// variables, less those the dialplan removed.
	DirectoryVars bool `json:"directory_vars,omitempty"`

	// The active dialplan execution: the context and destination the plan
	// was hunted for, the collected action list and the next action to run.
	// A blocking verb (Gather, Dial with action, …) parks the plan; its
	// callback resumes at Cursor.
	Context     string     `json:"context,omitempty"`
	Destination string     `json:"destination,omitempty"`
	Plan        []planItem `json:"plan,omitempty"`
	Cursor      int        `json:"cursor,omitempty"`
	// Menus are the menus of the ivr application the caller is in, the
	// present one last.
	Menus []menuState `json:"menus,omitempty"`

	// Pending describes what the last blocking verb is waiting for.
	Pending *pending `json:"pending,omitempty"`
	// Seq numbers every callback URL the session issues; a callback whose
	// seq does not match Pending.Seq is stale (replayed or out of order).
	Seq int `json:"seq,omitempty"`
	// Recording is set while the dialplan has the call recorded.
	Recording bool `json:"recording,omitempty"`
	// Private is set while the caller hides the number.
	Private bool `json:"private,omitempty"`
	// Nameless is set while the caller hides the name only.
	Nameless bool `json:"nameless,omitempty"`
	// CallerName is the name that the caller sent, which dialplans copy into
	// other variables (callertext.go).
	CallerName string `json:"caller_name,omitempty"`
	// Answered is set when the dialplan ran the answer application.
	Answered bool `json:"answered,omitempty"`
	// Ended marks a call that was told to hang up: only a transfer that
	// arrives within endedTTL may still use its state.
	Ended bool `json:"ended,omitempty"`
}

// ttl is how long the state may stay idle.
func (s *sessionState) ttl() time.Duration {
	if s.Ended {
		return endedTTL
	}
	return sessionTTL
}

// ---------------------------------------------------------------------------
// Store: where sessions and toggles live across requests and restarts
// ---------------------------------------------------------------------------

// Store persists the runtime's cross-request state so a restart, a deploy or
// a second instance does not drop calls mid-flow. The default runtime keeps
// everything in memory (toggles optionally written through to a state file).
//
// With a Store, memory is only the fallback: a session is locked and read
// again for every webhook, and the toggles are read again at its start and
// changed one by one in the Store. A Store error degrades to memory (a
// logged note), never to a failed call.
type Store interface {
	// LockSession keeps other instances off the call until unlock is called.
	LockSession(callSid string) (unlock func(), err error)
	// LoadSession returns the call's saved state, or nil when unknown.
	LoadSession(callSid string) (*sessionState, error)
	// SaveSession writes the call's state; it expires after ttl.
	SaveSession(s *sessionState, ttl time.Duration) error
	// DeleteSession forgets the call (it ended).
	DeleteSession(callSid string) error
	// SweepSessions deletes expired sessions, returning how many.
	SweepSessions(now time.Time) (int, error)
	// LoadToggles returns the persisted toggle/voicemail state and its
	// revision, or nil when there is none or it still has the known one.
	LoadToggles(known string) (*toggleState, string, error)
	// UpdateToggles applies edit to the persisted state, with no other
	// update in between, and returns the result and its revision.
	UpdateToggles(edit func(*toggleState)) (*toggleState, string, error)
}

// sessionStore owns every live session.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]*Session
	max      int
	store    Store // nil = memory is the whole store
}

func newSessionStore(max int) *sessionStore {
	if max <= 0 {
		max = DefaultMaxSessions
	}
	return &sessionStore{sessions: map[string]*Session{}, max: max}
}

// acquire returns the call's session, locked. The caller must release it.
// With a Store the state is the Store's: another instance may have served the
// call since.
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
		s = &Session{sessionState: sessionState{CallSid: callSid, Vars: map[string]string{}}}
		st.sessions[callSid] = s
	}
	st.mu.Unlock()

	s.mu.Lock()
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
	if st.store != nil {
		st.loadShared(s)
	}
	s.LastSeen = now
	return s, nil
}

// loadShared locks the call in the Store and takes its state from there.
// Store errors leave what memory has: the call continues (and the state-less
// re-entry path handles a lost plan). Without the lock the state is read, so
// that the caller gets the right answer, and not written back (saveShared):
// another instance may be changing it.
func (st *sessionStore) loadShared(s *Session) {
	unlock, err := st.store.LockSession(s.CallSid)
	if err != nil {
		logf("%s: session store lock failed: %v", s.CallSid, err)
	}
	s.unlock = unlock
	saved, err := st.store.LoadSession(s.CallSid)
	if err != nil {
		logf("%s: session store read failed (%v); continuing in memory", s.CallSid, err)
		return
	}
	if s.unsaved && (saved == nil || !saved.LastSeen.After(s.LastSeen)) {
		return // the Store was away when this state was to be saved
	}
	if saved == nil {
		saved = &sessionState{}
	}
	saved.CallSid = s.CallSid
	if saved.Vars == nil {
		saved.Vars = map[string]string{}
	}
	s.sessionState, s.unsaved = *saved, false
}

func (st *sessionStore) release(s *Session) {
	if s.unlock != nil {
		s.unlock()
		s.unlock = nil
	}
	s.mu.Unlock()
}

// drop forgets a session. Callers holding the session's lock keep it until
// they release; the next acquire for the CallSid starts fresh. The shared
// copy, if any, is deleted too.
func (st *sessionStore) drop(callSid string) {
	st.mu.Lock()
	delete(st.sessions, callSid)
	st.mu.Unlock()
	if st.store != nil {
		if err := st.store.DeleteSession(callSid); err != nil {
			logf("%s: session store delete failed: %v", callSid, err)
		}
	}
}

// saveShared writes a session through to the Store.
func (st *sessionStore) saveShared(s *Session) {
	if st.store == nil {
		return
	}
	if s.unlock == nil {
		s.unsaved = true
		logf("%s: session not saved, for want of its lock", s.CallSid)
		return
	}
	err := st.store.SaveSession(&s.sessionState, s.ttl())
	s.unsaved = err != nil
	if err != nil {
		logf("%s: session store write failed: %v", s.CallSid, err)
	}
}

// sweep evicts sessions idle for longer than their ttl, and the Store's
// expired rows.
func (st *sessionStore) sweep(now time.Time) int {
	st.mu.Lock()
	n := st.sweepLocked(now)
	st.mu.Unlock()
	if st.store != nil {
		if m, err := st.store.SweepSessions(now); err != nil {
			logf("session store sweep failed: %v", err)
		} else {
			n += m
		}
	}
	return n
}

func (st *sessionStore) sweepLocked(now time.Time) int {
	n := 0
	for k, s := range st.sessions {
		// TryLock: a session mid-request is by definition not idle.
		if !s.mu.TryLock() {
			continue
		}
		idle := now.Sub(s.LastSeen) > s.ttl()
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
// and, when a state file or a Store is configured, writes it through on
// every change so a restart (or a second instance) does not silently revert
// a toggle.
type toggleState struct {
	mu       sync.Mutex
	path     string
	store    Store  // nil = memory + optional state file
	revision string // of the Store's state in the maps
	// unsent are the changes the Store has not taken yet.
	unsent []func(*toggleState)
	// FileTakenOver records in the store that a state file was copied into
	// it by useStore. A store whose changes are later all deleted or pruned
	// stays non-empty for that purpose, so the old file is never copied a
	// second time.
	FileTakenOver bool `json:"file_taken_over,omitempty"`

	CallFlow map[string]string `json:"call_flow_status"`  // call-flow uuid → "true"/"false"
	FollowMe map[string]bool   `json:"follow_me_enabled"` // domainUUID|extension → enabled
	// Agents is call-center agent uuid → status set by phone.
	Agents map[string]string `json:"agent_status,omitempty"`
	// Extensions is extension uuid → directory variables set by phone since
	// the migration (forward_all_enabled, forward_all_destination,
	// do_not_disturb); they win over the IR's.
	Extensions map[string]map[string]string `json:"extensions,omitempty"`
	// Hash is the table of the hash application, realm_key → value.
	Hash map[string]string `json:"hash,omitempty"`
	// Voicemail is voicemail_message_uuid → "saved"|"deleted": the *97
	// retrieval toggles a migrated message's status, overriding the IR's
	// static message_status. Deleted messages are hidden; absent means the
	// IR's status wins.
	Voicemail map[string]string `json:"voicemail_messages"`
	// VoicemailIndex is the *97 index of post-migration messages, keyed by
	// the platform RecordingSid; another mailbox's copy of the message has
	// "@" and that mailbox's uuid after it. A message left through the mailbox <Record>
	// lands in the platform's Recording resource; the runtime stores only
	// this pointer (sid, media URL, mailbox, status flags) — never the
	// audio or a metadata copy. Deleting a message in *97 hides it at once
	// and removes its entry vmDeletedKept later; the recording stays on the
	// platform.
	VoicemailIndex map[string]*VMIndexEntry `json:"voicemail_index,omitempty"`
	// Mailboxes is mailbox uuid → what its user changed by phone, the PIN
	// among it.
	Mailboxes map[string]MailboxSettings `json:"mailboxes,omitempty"`
}

// VMIndexEntry is one post-migration voicemail message: the platform
// recording a caller left through the mailbox's <Record>, filed into the
// mailbox it belongs to. Created is when the deposit callback arrived.
type VMIndexEntry struct {
	SID           string    `json:"sid"`                 // platform RecordingSid (RE…); empty for a forwarded FusionPBX message
	URL           string    `json:"url"`                 // media URL from the callback
	IntroURL      string    `json:"intro_url,omitempty"` // a forwarded message's introduction
	BoxUUID       string    `json:"box_uuid"`            // mailbox (voicemail) uuid
	DomainUUID    string    `json:"domain_uuid"`
	CallerNumber  string    `json:"caller_number,omitempty"`
	Created       time.Time `json:"created"`
	Duration      string    `json:"duration,omitempty"` // RecordingDuration as received
	Transcription string    `json:"transcription,omitempty"`
	Deleted       time.Time `json:"deleted,omitzero"` // when it was deleted by phone
}

// vmDeletedKept is how long the entry of a message deleted by phone stays in
// the state, so that the owner can still find who called and the recording.
const vmDeletedKept = 30 * 24 * time.Hour

func newToggleState() *toggleState {
	return &toggleState{Agents: map[string]string{}, CallFlow: map[string]string{}, FollowMe: map[string]bool{}, Hash: map[string]string{}, Extensions: map[string]map[string]string{}, Voicemail: map[string]string{}, VoicemailIndex: map[string]*VMIndexEntry{}, Mailboxes: map[string]MailboxSettings{}}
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
		var disk struct {
			toggleState
			Created json.RawMessage `json:"created"` // only a migration ledger has it
		}
		if err := json.Unmarshal(raw, &disk); err != nil {
			return fmt.Errorf("runtime: parse state %s: %w", path, err)
		}
		if disk.Created != nil {
			// Writing to it would lose what the migration created and the
			// passwords it generated.
			return fmt.Errorf("runtime: %s is the state ledger of fusion-migrate; give the runtime a state file of its own", path)
		}
		t.adoptLocked(&disk.toggleState)
	}
	t.path = path
	return nil
}

// adoptLocked takes over the maps of from; t.mu must be held. Maps from
// before a field existed stay empty.
func (t *toggleState) adoptLocked(from *toggleState) {
	t.FileTakenOver = from.FileTakenOver
	if from.CallFlow != nil {
		t.CallFlow = from.CallFlow
	}
	if from.FollowMe != nil {
		t.FollowMe = from.FollowMe
	}
	if from.Extensions != nil {
		t.Extensions = from.Extensions
	}
	if from.Agents != nil {
		t.Agents = from.Agents
	}
	if from.Hash != nil {
		t.Hash = from.Hash
	}
	if from.Voicemail != nil {
		t.Voicemail = from.Voicemail
	}
	if from.VoicemailIndex != nil {
		t.VoicemailIndex = from.VoicemailIndex
	}
	if from.Mailboxes != nil {
		t.Mailboxes = from.Mailboxes
	}
	t.pruneDeletedIndex(time.Now())
}

// pruneDeletedIndex drops the index entries of messages deleted by phone
// vmDeletedKept or longer ago, with their status overrides. Entries deleted by
// a version that did not record the time go at once. A migrated message has no
// index entry — it lives in runtime.json — so its "deleted" status stays.
func (t *toggleState) pruneDeletedIndex(now time.Time) {
	for key, entry := range t.VoicemailIndex {
		if t.Voicemail[key] != "deleted" {
			continue
		}
		if entry == nil || entry.Deleted.IsZero() || now.Sub(entry.Deleted) >= vmDeletedKept {
			delete(t.VoicemailIndex, key)
			delete(t.Voicemail, key)
		}
	}
}

// useStore loads the persisted state from s and keeps later changes there. If
// a state file was loaded before, a store without state takes it over; the
// file stops being written.
func (t *toggleState) useStore(s Store) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	var saved *toggleState
	var revision string
	var err error
	if t.path != "" && !t.empty() {
		copied := false
		saved, revision, err = s.UpdateToggles(func(stored *toggleState) {
			// Another instance may have been first, or this store already
			// took over the file before its changes were emptied or pruned.
			if copied = stored.empty() && !stored.FileTakenOver; copied {
				stored.adoptLocked(t)
				stored.FileTakenOver = true
			}
		})
		switch {
		case err != nil:
		case copied:
			logf("the state file %s was copied into the store; it is no longer written", t.path)
		default:
			logf("the state file %s is not used: the store has state already", t.path)
		}
	} else {
		saved, revision, err = s.LoadToggles("")
	}
	if err != nil {
		return err
	}
	if saved != nil {
		t.adoptLocked(saved)
	}
	t.path, t.store, t.revision = "", s, revision
	return nil
}

// empty reports whether nothing was changed by phone and no message left.
func (t *toggleState) empty() bool {
	return len(t.CallFlow)+len(t.FollowMe)+len(t.Agents)+len(t.Extensions)+len(t.Hash)+
		len(t.Voicemail)+len(t.VoicemailIndex)+len(t.Mailboxes) == 0
}

// refresh takes over what other instances changed. Without a Store there is
// nothing to do.
func (t *toggleState) refresh() {
	t.mu.Lock()
	store, known, unsent := t.store, t.revision, t.unsent
	t.unsent = nil
	if store == nil {
		t.mu.Unlock()
		return
	}
	// Keep other requests out while a queued edit is replayed, so that a
	// newer change cannot commit before or overwrite it out of order.
	held := len(unsent) > 0
	if !held {
		t.mu.Unlock()
	}
	var saved *toggleState
	var revision string
	var err error
	if len(unsent) > 0 {
		saved, revision, err = store.UpdateToggles(func(s *toggleState) {
			for _, edit := range unsent {
				edit(s)
			}
		})
	} else {
		saved, revision, err = store.LoadToggles(known)
	}
	if !held {
		t.mu.Lock()
	}
	defer t.mu.Unlock()
	if err != nil {
		t.unsent = append(unsent, t.unsent...)
		logf("toggle store read failed (%v); continuing in memory", err)
		return
	}
	if saved != nil {
		t.takeLocked(known, saved, revision)
	}
}

// takeLocked adopts what a Store call that began at revision known brought;
// t.mu must be held. If another request has adopted a state since, that one
// may be the later: only the Store can tell, so its present state is read.
func (t *toggleState) takeLocked(known string, saved *toggleState, revision string) {
	if t.revision != known {
		var err error
		if saved, revision, err = t.store.LoadToggles(t.revision); err != nil {
			logf("toggle store read failed (%v); continuing in memory", err)
			return
		}
		if saved == nil {
			return // memory has it
		}
	}
	t.adoptLocked(saved)
	t.revision = revision
}

// change applies edit and persists the result. edit may run more than once,
// each time on another copy of the state; it must replace what the maps
// hold, not change it in place, because readers keep it after unlocking.
// Edits the Store has not taken yet go ahead of it, so that they do not
// overwrite it later.
func (t *toggleState) change(edit func(*toggleState)) error {
	t.mu.Lock()
	store, known := t.store, t.revision
	if store == nil {
		defer t.mu.Unlock()
		edit(t)
		return t.writeFileLocked()
	}
	unsent := t.unsent
	t.unsent = nil
	held := len(unsent) > 0
	if !held {
		t.mu.Unlock()
	}

	saved, revision, err := store.UpdateToggles(func(s *toggleState) {
		for _, earlier := range unsent {
			earlier(s)
		}
		edit(s)
	})
	if !held {
		t.mu.Lock()
	}
	defer t.mu.Unlock()
	if err != nil {
		edit(t)
		t.unsent = append(append(unsent, t.unsent...), edit)
		return err
	}
	t.takeLocked(known, saved, revision)
	return nil
}

// writeFileLocked writes the state file, if there is one; t.mu must be held.
func (t *toggleState) writeFileLocked() error {
	if t.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return model.WriteFileAtomic(t.path, append(raw, '\n'), 0o600)
}
