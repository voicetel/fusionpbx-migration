package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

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

	sessionState
}

// sessionState is everything about a call that survives across webhooks.
type sessionState struct {
	CallSid  string            `json:"call_sid"`
	LastSeen time.Time         `json:"last_seen"`
	Vars     map[string]string `json:"vars"` // channel variables surviving across webhooks

	// The active dialplan execution: the context and destination the plan
	// was hunted for, the collected action list and the next action to run.
	// A blocking verb (Gather, Dial with action, …) parks the plan; its
	// callback resumes at Cursor.
	Context     string     `json:"context,omitempty"`
	Destination string     `json:"destination,omitempty"`
	Plan        []planItem `json:"plan,omitempty"`
	Cursor      int        `json:"cursor,omitempty"`

	// Pending describes what the last blocking verb is waiting for.
	Pending *pending `json:"pending,omitempty"`
	// Seq numbers every callback URL the session issues; a callback whose
	// seq does not match Pending.Seq is stale (replayed or out of order).
	Seq int `json:"seq,omitempty"`
	// Recording is set while the dialplan has the call recorded.
	Recording bool `json:"recording,omitempty"`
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
// everything in memory (toggles optionally written through to a state file);
// a shared Store moves sessions and toggles between instances.
//
// Bounds, by design: reads and writes are whole-state (a session or the
// toggle set), so concurrent writers on the same call are last-writer-wins —
// in practice the platform serializes a call's webhooks. Implementations
// should be treated as best-effort by callers: a Store error degrades to the
// in-memory path (a logged note), never to a failed call.
type Store interface {
	// LoadSession returns the call's saved state, or nil when unknown.
	LoadSession(callSid string) (*sessionState, error)
	// SaveSession writes the call's state; it expires after ttl.
	SaveSession(s *sessionState, ttl time.Duration) error
	// DeleteSession forgets the call (it ended).
	DeleteSession(callSid string) error
	// SweepSessions deletes expired sessions, returning how many.
	SweepSessions(now time.Time) (int, error)
	// LoadToggles returns the persisted toggle/voicemail state, or nil when
	// none is stored yet.
	LoadToggles() (*toggleState, error)
	// SaveToggles writes the toggle/voicemail state through.
	SaveToggles(t *toggleState) error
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
// A call unknown in memory is loaded from the Store when one is configured
// (another instance served it earlier, or this process restarted).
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
		s = st.loadShared(callSid, now)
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

// loadShared builds the session for callSid, restoring saved state when the
// Store has it. Store errors degrade to a fresh session: the call continues
// in memory (and the state-less re-entry path handles the lost plan).
func (st *sessionStore) loadShared(callSid string, now time.Time) *Session {
	s := &Session{sessionState: sessionState{CallSid: callSid, Vars: map[string]string{}}}
	if st.store == nil {
		return s
	}
	saved, err := st.store.LoadSession(callSid)
	if err != nil {
		logf("%s: session store read failed (%v); continuing in memory", callSid, err)
		return s
	}
	if saved == nil {
		return s
	}
	saved.CallSid = callSid
	saved.LastSeen = now
	if saved.Vars == nil {
		saved.Vars = map[string]string{}
	}
	s.sessionState = *saved
	return s
}

func (st *sessionStore) release(s *Session) { s.mu.Unlock() }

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

// saveShared writes a session through to the Store (write-through cache).
func (st *sessionStore) saveShared(s *Session) {
	if st.store == nil {
		return
	}
	if err := st.store.SaveSession(&s.sessionState, s.ttl()); err != nil {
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
	store    Store             // nil = memory + optional state file
	CallFlow map[string]string `json:"call_flow_status"`  // call-flow uuid → "true"/"false"
	FollowMe map[string]bool   `json:"follow_me_enabled"` // domainUUID|extension → enabled
	// Extensions is extension uuid → directory variables set by phone since
	// the migration (forward_all_enabled, forward_all_destination,
	// do_not_disturb); they win over the IR's.
	Extensions map[string]map[string]string `json:"extensions,omitempty"`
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
	// audio or a metadata copy. Entries whose status override says
	// "deleted" stay (hidden from *97): deletion hides the recording, it
	// does not remove it from the platform (owner decision pending).
	VoicemailIndex map[string]*VMIndexEntry `json:"voicemail_index,omitempty"`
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
}

func newToggleState() *toggleState {
	return &toggleState{CallFlow: map[string]string{}, FollowMe: map[string]bool{}, Extensions: map[string]map[string]string{}, Voicemail: map[string]string{}, VoicemailIndex: map[string]*VMIndexEntry{}}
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
		if disk.Extensions != nil {
			t.Extensions = disk.Extensions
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

// useStore loads the persisted state from s and switches write-through
// persistence to it (the state file, if any, stops being written).
func (t *toggleState) useStore(s Store) error {
	saved, err := s.LoadToggles()
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if saved != nil {
		if saved.CallFlow != nil {
			t.CallFlow = saved.CallFlow
		}
		if saved.FollowMe != nil {
			t.FollowMe = saved.FollowMe
		}
		if saved.Extensions != nil {
			t.Extensions = saved.Extensions
		}
		if saved.Voicemail != nil {
			t.Voicemail = saved.Voicemail
		}
		if saved.VoicemailIndex != nil {
			t.VoicemailIndex = saved.VoicemailIndex
		}
	}
	t.path = ""
	t.store = s
	return nil
}

// persistLocked writes the state through (Store first, then the state
// file); t.mu must be held.
func (t *toggleState) persistLocked() error {
	if t.store != nil {
		if err := t.store.SaveToggles(t); err != nil {
			return err
		}
	}
	if t.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return model.WriteFileAtomic(t.path, append(raw, '\n'), 0o600)
}

// ---------------------------------------------------------------------------
// PostgreSQL Store: sessions and toggles shared across instances
// ---------------------------------------------------------------------------

// PostgresStore is a Store over PostgreSQL, chosen for fusion-runtime
// deployments because a FusionPBX site already runs PostgreSQL (the source
// it migrated from); no new infrastructure is needed. State lives in one
// table, keyed by tenant (an opaque label distinguishing co-hosted runtimes)
// and scope, so several tenants or independent test instances can share one
// database safely.
type PostgresStore struct {
	db     *sql.DB
	tenant string
}

// The schema is created on first use; existing rows are never touched by
// the migration beyond upserts keyed on (tenant, scope).
const pgStoreSchema = `
CREATE TABLE IF NOT EXISTS fusion_runtime_state (
	tenant     text        NOT NULL,
	scope      text        NOT NULL,
	state      jsonb       NOT NULL,
	expires_at timestamptz,
	updated_at timestamptz NOT NULL,
	PRIMARY KEY (tenant, scope)
);`

const pgScopeToggles = "toggles"

// NewPostgresStore opens the database, verifies it and creates the state
// table when missing. tenant isolates co-hosted runtimes sharing a database.
func NewPostgresStore(ctx context.Context, dsn, tenant string) (*PostgresStore, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("runtime: store dsn: %w", err)
	}
	db, err := sql.Open("pgx", cfg.ConnString())
	if err != nil {
		return nil, fmt.Errorf("runtime: store open: %w", err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(time.Hour)
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("runtime: store ping: %w", err)
	}
	if _, err := db.ExecContext(pingCtx, pgStoreSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("runtime: store schema: %w", err)
	}
	if tenant == "" {
		tenant = "default"
	}
	return &PostgresStore{db: db, tenant: tenant}, nil
}

// Close releases the pool.
func (p *PostgresStore) Close() error { return p.db.Close() }

// LoadSession implements Store.
func (p *PostgresStore) LoadSession(callSid string) (*sessionState, error) {
	var raw []byte
	err := p.db.QueryRow(
		`SELECT state FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2 AND (expires_at IS NULL OR expires_at > now())`,
		p.tenant, "session:"+callSid).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var st sessionState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("runtime: store session %s: %w", callSid, err)
	}
	return &st, nil
}

// SaveSession implements Store.
func (p *PostgresStore) SaveSession(s *sessionState, ttl time.Duration) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = p.db.Exec(
		`INSERT INTO fusion_runtime_state (tenant, scope, state, expires_at, updated_at)
		 VALUES ($1, $2, $3, now() + make_interval(secs => $4), now())
		 ON CONFLICT (tenant, scope) DO UPDATE
		 SET state = EXCLUDED.state, expires_at = EXCLUDED.expires_at, updated_at = now()`,
		p.tenant, "session:"+s.CallSid, raw, int(ttl.Seconds()))
	return err
}

// DeleteSession implements Store.
func (p *PostgresStore) DeleteSession(callSid string) error {
	_, err := p.db.Exec(`DELETE FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2`,
		p.tenant, "session:"+callSid)
	return err
}

// SweepSessions implements Store: expired rows are deleted, whether the
// owning process is still around or not.
func (p *PostgresStore) SweepSessions(time.Time) (int, error) {
	res, err := p.db.Exec(
		`DELETE FROM fusion_runtime_state WHERE tenant = $1 AND scope LIKE 'session:%' AND expires_at IS NOT NULL AND expires_at <= now()`,
		p.tenant)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// LoadToggles implements Store.
func (p *PostgresStore) LoadToggles() (*toggleState, error) {
	var raw []byte
	err := p.db.QueryRow(
		`SELECT state FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2`,
		p.tenant, pgScopeToggles).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var t toggleState
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("runtime: store toggles: %w", err)
	}
	return &t, nil
}

// SaveToggles implements Store. Toggles never expire.
func (p *PostgresStore) SaveToggles(t *toggleState) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = p.db.Exec(
		`INSERT INTO fusion_runtime_state (tenant, scope, state, expires_at, updated_at)
		 VALUES ($1, $2, $3, NULL, now())
		 ON CONFLICT (tenant, scope) DO UPDATE
		 SET state = EXCLUDED.state, updated_at = now()`,
		p.tenant, pgScopeToggles, raw)
	return err
}
