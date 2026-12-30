package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// memStore is an in-memory Store standing in for the shared backend in
// tests: it behaves like the PostgreSQL one without a database.
type memStore struct {
	mu       sync.Mutex
	sessions map[string]*sessionState
	locked   map[string]*sync.Mutex
	toggles  *toggleState
	revision int
	fails    bool // when set, every method errors (the degradation path)
	noLocks  bool // when set, only LockSession errors
}

func newMemStore() *memStore {
	return &memStore{sessions: map[string]*sessionState{}, locked: map[string]*sync.Mutex{}}
}

// setFails makes every method fail, or work again.
func (m *memStore) setFails(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fails = on
}

func (m *memStore) LockSession(callSid string) (func(), error) {
	m.mu.Lock()
	if m.fails || m.noLocks {
		m.mu.Unlock()
		return nil, errors.New("no lock")
	}
	l := m.locked[callSid]
	if l == nil {
		l = &sync.Mutex{}
		m.locked[callSid] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock, nil
}

func (m *memStore) LoadSession(callSid string) (*sessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return nil, errors.New("store down")
	}
	s, ok := m.sessions[callSid]
	if !ok {
		return nil, nil
	}
	cp := cloneSession(s)
	return &cp, nil
}

func (m *memStore) SaveSession(s *sessionState, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return errors.New("store down")
	}
	cp := cloneSession(s)
	m.sessions[s.CallSid] = &cp
	return nil
}

func (m *memStore) DeleteSession(callSid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return errors.New("store down")
	}
	delete(m.sessions, callSid)
	return nil
}

func (m *memStore) SweepSessions(time.Time) (int, error) { return 0, nil }

func (m *memStore) LoadToggles(known string) (*toggleState, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return nil, known, errors.New("store down")
	}
	if rev := strconv.Itoa(m.revision); m.toggles != nil && rev != known {
		return cloneToggles(m.toggles), rev, nil
	}
	return nil, known, nil
}

func (m *memStore) UpdateToggles(edit func(*toggleState)) (*toggleState, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return nil, "", errors.New("store down")
	}
	t := newToggleState()
	if m.toggles != nil {
		t = cloneToggles(m.toggles)
	}
	edit(t)
	m.toggles = cloneToggles(t)
	m.revision++
	return t, strconv.Itoa(m.revision), nil
}

// cloneSession copies a session state without its (lock-free) shareable
// internals aliasing between store and cache.
func cloneSession(s *sessionState) sessionState {
	raw, _ := json.Marshal(s)
	var out sessionState
	_ = json.Unmarshal(raw, &out)
	if out.Vars == nil {
		out.Vars = map[string]string{}
	}
	return out
}

// cloneToggles copies the toggle state through JSON so the store never
// aliases another instance's maps (and never copies a mutex).
func cloneToggles(t *toggleState) *toggleState {
	raw, _ := json.Marshal(t)
	out, _ := parseToggles(raw)
	return out
}

func TestStore_SessionsSurviveAcrossInterpreters(t *testing.T) {
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: vmDialplan(),
		Voicemails: []model.Voicemail{vmBox(model.VoicemailMessage{
			UUID: "m1", CallerNumber: "+12165550101", CreatedEpoch: "1733750000",
		})},
	}
	st := newMemStore()

	a := vmInterp(t, cfg)
	if err := a.UseStore(st); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	// Instance A answers *97: the PIN gather parks the session, which is
	// written through to the store.
	if got := string(a.RunVoice(vmCallerCall("*97", "1000"), "")); !strings.Contains(got, "Please enter your pin number") {
		t.Fatalf("A PIN prompt:\n%s", got)
	}
	st.mu.Lock()
	saved := len(st.sessions)
	st.mu.Unlock()
	if saved != 1 {
		t.Fatalf("the parked session should be in the store, got %d entries", saved)
	}

	// Instance B (a restart or the second instance) serves the PIN callback:
	// the session comes back from the store and the menu is reached.
	b := vmInterp(t, cfg)
	if err := b.UseStore(st); err != nil {
		t.Fatalf("UseStore B: %v", err)
	}
	got := string(b.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234"))
	if !strings.Contains(got, "You have 1 new message.") {
		t.Fatalf("B should resume the parked *97 session from the store:\n%s", got)
	}
}

func TestStore_CallbackWithoutSessionReenters(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	// A fresh interpreter (no store, nothing in memory): the *97 PIN
	// callback finds no parked session. Instead of failing the call it
	// re-enters the dialplan, which prompts for the PIN again.
	in := vmInterp(t, cfg)
	got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234"))
	if !strings.Contains(got, "Please enter your pin number") || strings.Contains(got, "<Hangup/>") {
		t.Fatalf("a callback with lost state should re-enter the dialplan:\n%s", got)
	}
}

func TestStore_TogglesSharedAcrossInterpreters(t *testing.T) {
	f := testCallFlow("")
	cfg := &model.Config{
		Domains:   []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		CallFlows: []model.CallFlow{f},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", `^\*7000$`, "on-true"),
				detail("0", "action", "answer", "", ""),
				detail("0", "action", "set", "feature_code=true", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}, {
			UUID: "dp2", DomainUUID: "d1", Context: "public", Order: "20", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^9000$", ""),
				detail("0", "action", "set", "call_flow_uuid=cf1", ""),
				detail("0", "action", "lua", "call_flow.lua", ""),
			},
		}},
	}
	st := newMemStore()
	a := interp(cfg)
	a.BaseURL = "https://rt.example.com"
	if err := a.UseStore(st); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	// Enter the no-PIN flow's code and toggle it (the flow above has no PIN:
	// the *7000 run toggles straight through).
	_ = a.RunVoice(destCall("*7000"), "")

	b := interp(cfg)
	b.BaseURL = "https://rt.example.com"
	if err := b.UseStore(st); err != nil {
		t.Fatalf("UseStore B: %v", err)
	}
	got := string(b.RunVoice(destCall("9000"), ""))
	if !strings.Contains(got, "http://cdn/alt.wav") {
		t.Fatalf("B should see the toggle A made (state from the store):\n%s", got)
	}
}

func TestStore_StoreFailureDegradesToMemory(t *testing.T) {
	cfg := &model.Config{
		Domains:    []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans:  vmDialplan(),
		Voicemails: []model.Voicemail{vmBox()},
	}
	st := newMemStore()
	in := vmInterp(t, cfg)
	// Startup fails fast when the store is unreachable: the operator sees
	// the misconfiguration instead of a quietly stateless runtime.
	st.setFails(true)
	if err := in.UseStore(st); err == nil {
		t.Fatalf("UseStore should report an unreachable store at startup")
	}
	// A store that dies after startup degrades to the in-memory path: the
	// whole *97 flow still works, just without shared state.
	st.setFails(false)
	if err := in.UseStore(st); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	st.setFails(true)
	if got := string(in.RunVoice(vmCallerCall("*97", "1000"), "")); !strings.Contains(got, "Please enter your pin number") {
		t.Fatalf("PIN prompt:\n%s", got)
	}
	if got := string(in.RunVoicemailDigits(vmCallerCall("*97", "1000"), "1234")); !strings.Contains(got, "You have 0 new messages.") {
		t.Fatalf("in-memory session must keep working when the store is down:\n%s", got)
	}
}

// TestPostgresStore_Live needs a real PostgreSQL (the deployment backend a
// FusionPBX site already runs). Point FUSION_RUNTIME_TEST_PG_DSN at a
// scratch database to run it; without the variable it skips.
func TestPostgresStore_Live(t *testing.T) {
	dsn := os.Getenv("FUSION_RUNTIME_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("FUSION_RUNTIME_TEST_PG_DSN not set; PostgreSQL store not exercised")
	}
	tenant := "store-test-" + time.Now().UTC().Format("150405.000000000")
	pg, err := NewPostgresStore(context.Background(), dsn, tenant)
	if err != nil {
		t.Fatalf("NewPostgresStore: %v", err)
	}
	defer func() { _ = pg.Close() }()

	if n, err := pg.SweepSessions(time.Now()); err != nil || n != 0 {
		t.Fatalf("sweep on a fresh tenant: %d, %v", n, err)
	}
	if s, err := pg.LoadSession("CA1"); err != nil || s != nil {
		t.Fatalf("load unknown session: %v, %v", s, err)
	}
	in := &sessionState{CallSid: "CA1", Context: "public", Destination: "*97",
		Vars: map[string]string{"k": "v"}, Seq: 3,
		Pending: &pending{Kind: "voicemail", VMStage: "pin", Ref: "v1", Seq: 3}}
	if err := pg.SaveSession(in, sessionTTL); err != nil {
		t.Fatalf("save: %v", err)
	}
	out, err := pg.LoadSession("CA1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if out == nil || out.Pending == nil || out.Pending.VMStage != "pin" || out.Vars["k"] != "v" || out.Seq != 3 {
		t.Fatalf("round trip lost state: %+v", out)
	}
	if err := pg.DeleteSession("CA1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if s, _ := pg.LoadSession("CA1"); s != nil {
		t.Fatalf("session should be gone, got %+v", s)
	}

	storeContract(t, pg, func() Store {
		again, err := NewPostgresStore(context.Background(), dsn, tenant)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = again.Close() })
		return again
	})
	alternatingInstances(t, pg)

	// Rows of another tenant are not seen.
	other, err := NewPostgresStore(context.Background(), dsn, tenant+"-other")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	if tg, _, err := other.LoadToggles(""); err != nil || tg != nil {
		t.Errorf("another tenant's toggles: %v, %v", tg, err)
	}
	storeTakesOverStateFile(t, other)
	storeTakesNUL(t, other)
}

// A FusionPBX database has the encoding of the server's locale. One that is
// not UTF-8 refuses non-ASCII characters written as escapes (#423).
func TestPostgresStore_OtherEncodings(t *testing.T) {
	dsn := os.Getenv("FUSION_RUNTIME_TEST_PG_DSN")
	u, err := url.Parse(dsn)
	if dsn == "" || err != nil || u.Scheme == "" {
		t.Skip("FUSION_RUNTIME_TEST_PG_DSN is not set to a URL")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	for _, encoding := range []string{"LATIN1", "SQL_ASCII"} {
		t.Run(encoding, func(t *testing.T) {
			name := "fusion_store_test_" + strings.ToLower(encoding) + "_" + strconv.FormatInt(time.Now().UnixNano(), 36)
			if _, err := admin.Exec("CREATE DATABASE " + name + " ENCODING '" + encoding + "' LC_COLLATE 'C' LC_CTYPE 'C' TEMPLATE template0"); err != nil {
				t.Skipf("cannot create a database: %v", err)
			}
			defer func() {
				if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
					t.Error(err)
				}
			}()
			there := *u
			there.Path = "/" + name
			pg, err := NewPostgresStore(context.Background(), there.String(), "t")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pg.Close() }()
			tg := newToggleState()
			if err := tg.useStore(pg); err != nil {
				t.Fatal(err)
			}
			for value, want := range map[string]string{
				"José Łukasz 田中 😀": "José Łukasz 田中 😀",
				"a\u2028b\u2029":   "a\u2028b\u2029",
				"a\xffb":           "a\ufffdb",
			} {
				if err := tg.change(func(s *toggleState) { s.Hash["k"] = value }); err != nil {
					t.Errorf("change to %q: %v", value, err)
				}
				if saved, _, err := pg.LoadToggles(""); err != nil || saved == nil || saved.Hash["k"] != want {
					t.Errorf("stored for %q: %+v, %v", value, saved, err)
				}
			}
		})
	}
}

// storeTakesNUL: PostgreSQL refuses a NUL in jsonb, and one refused change
// would keep all later ones out of the store.
func storeTakesNUL(t *testing.T, st Store) {
	t.Helper()
	if err := st.SaveSession(&sessionState{CallSid: "CAnul", Vars: map[string]string{"a\x00b": "c\x00"}}, sessionTTL); err != nil {
		t.Errorf("session with a NUL: %v", err)
	} else if s, err := st.LoadSession("CAnul"); err != nil || s == nil || s.Vars["ab"] != "c" {
		t.Errorf("session with a NUL: %+v, %v", s, err)
	}
	tg := newToggleState()
	if err := tg.useStore(st); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"6\x0001", "2"} {
		if err := tg.change(func(s *toggleState) { s.Hash["nul"] = value }); err != nil {
			t.Errorf("change to %q: %v", value, err)
		}
	}
	if saved, _, err := st.LoadToggles(""); err != nil || saved == nil || saved.Hash["nul"] != "2" {
		t.Errorf("stored: %+v, %v", saved, err)
	}
}

func TestJSONBText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                 `"plain"`,
		"a\x00b\x00":            `"ab"`,
		"\x00":                  `""`,
		`\u0000`:                `"\\u0000"`, // text, not a NUL
		"\\\x00\"\n":            `"\\\"\n"`,
		`\u0000` + "\x00" + "é": `"\\u0000é"`,
		"a\u2028\u2029b\xff":    "\"a\u2028\u2029b\ufffd\"",
		`\u2028`:                `"\\u2028"`,
		"\x01<":                 `"\u0001\u003c"`,
	} {
		if got, err := jsonbText(in); err != nil || got != want {
			t.Errorf("jsonbText(%q) = %s, %v, want %s", in, got, err, want)
		}
	}
}

// The store can carry out a queued transcript in another request while the
// one that brought it goes on. For the race detector.
func TestQueuedTranscriptIsReplayedElsewhere(t *testing.T) {
	st := newMemStore()
	in := rinterp(rcfg())
	if err := in.UseStore(st); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		st.setFails(true)
		var wg sync.WaitGroup
		wg.Go(func() {
			in.vmTranscript(in.snap(), destCall("1"), Request{RecordingSid: "RE1", TranscriptionStatus: "completed", TranscriptionText: "x"})
		})
		wg.Go(func() {
			st.setFails(false)
			for range 20 {
				in.toggles.refresh()
			}
		})
		wg.Wait()
	}
}

func TestMemStoreContract(t *testing.T) {
	st := newMemStore()
	storeContract(t, st, func() Store { return st })
}

// storeContract checks what the runtime relies on. again opens the same
// state as another process would.
func storeContract(t *testing.T, st Store, again func() Store) {
	t.Helper()
	other := again()
	if tg, rev, err := st.LoadToggles(""); err != nil || tg != nil || rev != "" {
		t.Fatalf("toggles of a new tenant: %v, %q, %v", tg, rev, err)
	}
	// Updates from both sides at once are all kept.
	var wg sync.WaitGroup
	for i := range 20 {
		s := st
		if i%2 == 1 {
			s = other
		}
		wg.Go(func() {
			if _, _, err := s.UpdateToggles(func(ts *toggleState) { ts.CallFlow[strconv.Itoa(i)] = "false" }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	tg, rev, err := st.LoadToggles("")
	if err != nil || tg == nil || len(tg.CallFlow) != 20 {
		t.Fatalf("after 20 updates: %+v, %v", tg, err)
	}
	if tg, same, err := other.LoadToggles(rev); err != nil || tg != nil || same != rev {
		t.Errorf("unchanged toggles were sent again: %v %q %v", tg, same, err)
	}
	_, next, err := other.UpdateToggles(func(ts *toggleState) { ts.VoicemailIndex["RE1"] = &VMIndexEntry{SID: "RE1"} })
	if err != nil || next == rev {
		t.Fatalf("revision %q after %q: %v", next, rev, err)
	}
	if tg, got, err := st.LoadToggles(rev); err != nil || tg == nil || tg.VoicemailIndex["RE1"] == nil || got != next {
		t.Errorf("changed toggles: %+v %q %v", tg, got, err)
	}

	// The lock on a call keeps the other side out, and only for that call.
	unlock, err := st.LockSession("CA-lock")
	if err != nil {
		t.Fatal(err)
	}
	free, err := other.LockSession("CA-other")
	if err != nil {
		t.Fatal(err)
	}
	free()
	got := make(chan struct{})
	go func() {
		defer close(got)
		if u, err := other.LockSession("CA-lock"); err != nil {
			t.Error(err)
		} else {
			u()
		}
	}()
	select {
	case <-got:
		t.Error("two holders of one call's lock")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("the lock was not given up")
	}
}

// twoInstances are two runtimes on one store.
func twoInstances(t *testing.T, cfg *model.Config, st Store) (a, b *Interpreter) {
	t.Helper()
	a, b = rinterp(cfg), rinterp(cfg)
	for _, in := range []*Interpreter{a, b} {
		if err := in.UseStore(st); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

func TestStore_AlternatingInstances(t *testing.T) { alternatingInstances(t, newMemStore()) }

// alternatingInstances sends the webhooks of one call, and calls that change
// settings, to one instance and the other in turn.
func alternatingInstances(t *testing.T, st Store) {
	t.Helper()
	cfg := settingsConfig(t)
	cfg.Dialplans = append(cfg.Dialplans, dp("ask", "pbx.example.com", "1000",
		detail("0", "condition", "destination_number", "^500$", ""),
		detail("0", "action", "read", "1 1 silence a 1000 #", ""),
		detail("0", "action", "read", "1 1 silence b 1000 #", ""),
		detail("0", "action", "read", "1 1 silence c 1000 #", ""),
		detail("0", "action", "playback", "http://cdn/${a}${b}${c}.wav", "")))
	a, b := twoInstances(t, cfg, st)
	c := pstnCall("500")
	c.CallSid = "CA-alternating"
	a.RunVoice(c, "")
	cb(b, EndpointRead, c, "seq=1", "1")
	cb(a, EndpointRead, c, "seq=2", "2")
	if got := body(cb(b, EndpointRead, c, "seq=3", "3")); !strings.Contains(got, "http://cdn/123.wav") {
		t.Errorf("digits taken in turn: %s", got)
	}

	fromPhone(a, cfg, "*721001")
	reaches(t, b, "set on A", "transfer_to=1001<")
	fromPhone(b, cfg, "*78")
	reaches(t, a, "do not disturb on B", "USER_BUSY.wav")
	if err := a.setFlowStatus("cf", "false"); err != nil {
		t.Fatal(err)
	}
	fromPhone(b, cfg, "*79")
	reaches(t, a, "off on B", "sip:1000@")
	if got := a.flowStatus(&model.CallFlow{UUID: "cf"}); got != "false" {
		t.Errorf("B's change undid A's call flow: %s", got)
	}
}

// What changes while the store is away reaches it, and the other instance,
// when it is back; a call goes on with the state that could not be saved.
func TestStore_ComesBack(t *testing.T) {
	st := newMemStore()
	cfg := settingsConfig(t)
	a, b := twoInstances(t, cfg, st)
	c := deviceCall(cfg, "*72")
	c.CallSid = "CA-outage"
	a.RunVoice(c, "") // asks for the number
	st.setFails(true)
	cb(a, EndpointRead, c, "seq=1", "") // asks again
	fromPhone(a, cfg, "*78")
	reaches(t, a, "while away", "USER_BUSY.wav")
	st.setFails(false)
	reaches(t, a, "back, on A", "USER_BUSY.wav")
	reaches(t, b, "back, on B", "USER_BUSY.wav")
	if got := body(cb(a, EndpointRead, c, "seq=2", "1001")); !strings.Contains(got, "has been set") {
		t.Errorf("the call lost its place: %s", got)
	}
	reaches(t, b, "forwarded", "transfer_to=1001<")
}

// Another instance holds the call's lock for too long: the request is
// answered from the shared state and leaves it alone.
func TestStore_NothingIsSavedWithoutTheLock(t *testing.T) {
	st := newMemStore()
	put := func(value string, seen time.Time) {
		if err := st.SaveSession(&sessionState{CallSid: "CA1", Vars: map[string]string{"v": value}, LastSeen: seen}, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	setLocks := func(on bool) {
		st.mu.Lock()
		defer st.mu.Unlock()
		st.noLocks = !on
	}
	start := time.Now()
	put("theirs", start)
	sessions := newSessionStore(10)
	sessions.store = st
	request := func(now time.Time, value string) (read string) {
		s, err := sessions.acquire("CA1", now)
		if err != nil {
			t.Fatal(err)
		}
		defer sessions.release(s)
		read = s.Vars["v"]
		s.Vars["v"] = value
		sessions.saveShared(s)
		return read
	}

	setLocks(false)
	if got := request(start.Add(time.Second), "ours"); got != "theirs" {
		t.Errorf("read %q without the lock", got)
	}
	if got := st.sessions["CA1"].Vars["v"]; got != "theirs" {
		t.Errorf("the shared state was overwritten with %q", got)
	}
	// With the lock back, the newer state counts: ours here ...
	setLocks(true)
	if got := request(start.Add(2*time.Second), "ours 2"); got != "ours" {
		t.Errorf("read %q, want the unsaved state", got)
	}
	if got := st.sessions["CA1"].Vars["v"]; got != "ours 2" {
		t.Errorf("not saved with the lock: %q", got)
	}
	// ... and the other instance's when it served the call since.
	setLocks(false)
	request(start.Add(3*time.Second), "ours 3")
	put("theirs 4", start.Add(4*time.Second))
	setLocks(true)
	if got := request(start.Add(5*time.Second), "x"); got != "theirs 4" {
		t.Errorf("read %q, want the other instance's newer state", got)
	}
}

// pausedStore holds the first toggle call back after its transaction, as a
// goroutine that loses the processor there.
type pausedStore struct {
	*memStore
	paused        atomic.Bool
	done, proceed chan struct{}
}

func (p *pausedStore) pause() {
	if p.paused.CompareAndSwap(false, true) {
		close(p.done)
		<-p.proceed
	}
}

func (p *pausedStore) LoadToggles(known string) (*toggleState, string, error) {
	t, revision, err := p.memStore.LoadToggles(known)
	p.pause()
	return t, revision, err
}

func (p *pausedStore) UpdateToggles(edit func(*toggleState)) (*toggleState, string, error) {
	t, revision, err := p.memStore.UpdateToggles(edit)
	p.pause()
	return t, revision, err
}

// A request that comes back late from the Store does not put its older state
// in place of the one another request has adopted since.
func TestTogglesKeepTheLaterState(t *testing.T) {
	set := func(key string) func(*toggleState) {
		return func(ts *toggleState) { ts.CallFlow[key] = "false" }
	}
	for name, late := range map[string]func(*toggleState){
		"change":  func(ts *toggleState) { _ = ts.change(set("a")) },
		"refresh": func(ts *toggleState) { ts.refresh() },
	} {
		t.Run(name, func(t *testing.T) {
			st := &pausedStore{memStore: newMemStore(), done: make(chan struct{}), proceed: make(chan struct{})}
			ts := newToggleState()
			if err := ts.useStore(st.memStore); err != nil {
				t.Fatal(err)
			}
			ts.store = st
			if _, _, err := st.memStore.UpdateToggles(set("a")); err != nil { // by another instance
				t.Fatal(err)
			}
			finished := make(chan struct{})
			go func() { defer close(finished); late(ts) }()
			<-st.done
			if err := ts.change(set("b")); err != nil {
				t.Fatal(err)
			}
			close(st.proceed)
			<-finished

			_, revision, err := st.memStore.LoadToggles("")
			if err != nil || ts.revision != revision {
				t.Errorf("revision %q, the store has %q (%v)", ts.revision, revision, err)
			}
			if ts.CallFlow["a"] != "false" || ts.CallFlow["b"] != "false" {
				t.Errorf("a change was lost: %v", ts.CallFlow)
			}
		})
	}
}

// gatedStore blocks its first UpdateToggles until release, and reports whether
// another UpdateToggles runs meanwhile.
type gatedStore struct {
	*memStore
	gate      atomic.Bool
	first     atomic.Bool
	entered   chan struct{}
	release   chan struct{}
	overlap   chan struct{}
	overlapDo sync.Once
}

func (g *gatedStore) UpdateToggles(edit func(*toggleState)) (*toggleState, string, error) {
	if g.gate.Load() {
		if g.first.CompareAndSwap(false, true) {
			close(g.entered)
			<-g.release
		} else {
			g.overlapDo.Do(func() { close(g.overlap) })
		}
	}
	return g.memStore.UpdateToggles(edit)
}

// A refresh draining the queue and a concurrent change must not run two Store
// updates at once, or the older queued edit can commit after the newer one.
func TestTogglesQueueDrainIsSerialized(t *testing.T) {
	set := func(value string) func(*toggleState) {
		return func(ts *toggleState) { ts.CallFlow["a"] = value }
	}
	base := newMemStore()
	st := &gatedStore{memStore: base, entered: make(chan struct{}), release: make(chan struct{}), overlap: make(chan struct{})}
	ts := newToggleState()
	if err := ts.useStore(st); err != nil {
		t.Fatal(err)
	}
	base.setFails(true)
	if err := ts.change(set("1")); err == nil {
		t.Fatal("stored while the store was away")
	}
	base.setFails(false)
	st.gate.Store(true)

	refresh := make(chan struct{})
	go func() { ts.refresh(); close(refresh) }()
	<-st.entered
	changed := make(chan error, 1)
	go func() { changed <- ts.change(set("2")) }()
	overlap := false
	select {
	case <-st.overlap:
		overlap = true
	case <-time.After(50 * time.Millisecond):
	}
	close(st.release)
	<-refresh
	if err := <-changed; err != nil {
		t.Fatal(err)
	}
	if overlap {
		t.Error("a Store update ran while the queue was being drained")
	}
	if ts.CallFlow["a"] != "2" {
		t.Errorf("memory has a=%q, want 2", ts.CallFlow["a"])
	}
	if stored, _, err := st.LoadToggles(""); err != nil || stored.CallFlow["a"] != "2" {
		t.Errorf("stored a=%q (%v), want 2", stored.CallFlow["a"], err)
	}
}

// A change that finds the Store back sends those queued before it first: the
// older one must not overwrite it later, nor be forgotten until then (#418).
func TestTogglesSendQueuedChangesFirst(t *testing.T) {
	set := func(key, value string) func(*toggleState) {
		return func(ts *toggleState) { ts.CallFlow[key] = value }
	}
	st := newMemStore()
	ts := newToggleState()
	if err := ts.useStore(st); err != nil {
		t.Fatal(err)
	}
	st.setFails(true)
	for _, edit := range []func(*toggleState){set("a", "1"), set("b", "1"), set("a", "2")} {
		if err := ts.change(edit); err == nil {
			t.Fatal("stored while the store was away")
		}
	}
	st.setFails(false)
	if err := ts.change(set("a", "3")); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"after the change", "after the next request"} {
		if ts.CallFlow["a"] != "3" || ts.CallFlow["b"] != "1" {
			t.Errorf("%s: %v, want a=3 b=1", when, ts.CallFlow)
		}
		ts.refresh()
	}
	if stored, _, err := st.LoadToggles(""); err != nil || stored.CallFlow["a"] != "3" || stored.CallFlow["b"] != "1" {
		t.Errorf("stored %+v (%v), want a=3 b=1", stored, err)
	}
}

// A dial that ended after a conversation is not placed again when the state is
// lost; one that nobody answered is.
func TestLostStateAfterDial(t *testing.T) {
	cfg := &model.Config{
		Domains: []model.Domain{{UUID: "d1", Name: "pbx.example.com"}},
		Dialplans: []model.Dialplan{{
			UUID: "dp", DomainUUID: "d1", Context: "public", Order: "10", Enabled: true,
			Details: []model.DialplanDetail{
				detail("0", "condition", "destination_number", "^9000$", ""),
				detail("0", "action", "bridge", "sofia/gateway/gw/18025550102", ""),
			},
		}},
	}
	for _, tt := range []struct {
		status, bridged string
		again           bool
	}{
		{"completed", "true", false},
		{"answered", "", false},
		{"completed", "false", true}, // hung up before the caller was connected
		{"no-answer", "", true},
	} {
		in := vmInterp(t, cfg)
		in.BaseURL = "https://rt.example.com"
		out, err := in.Handle(Request{
			Endpoint: EndpointDial, DialCallStatus: tt.status, DialBridged: tt.bridged,
			Call: &Call{CallSid: "CAlost", DomainUUID: "d1", Context: "public", DestinationNumber: "9000"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out), "<Dial"); got != tt.again {
			t.Errorf("%s, bridged %q: dialed again = %t, want %t:\n%s", tt.status, tt.bridged, got, tt.again, out)
		}
	}
}

// The ledger of fusion-migrate must not become the runtime's state file.
func TestStoreTakesOverStateFile(t *testing.T) { storeTakesOverStateFile(t, newMemStore()) }

// storeTakesOverStateFile moves a site from a state file to st, which must
// have no toggles.
func storeTakesOverStateFile(t *testing.T, st Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	write := func(pin string) {
		t.Helper()
		old := newToggleState()
		if err := old.load(path); err != nil {
			t.Fatal(err)
		}
		if err := old.change(func(s *toggleState) {
			s.Mailboxes["box"] = MailboxSettings{Password: pin}
			s.VoicemailIndex["RE1"] = &VMIndexEntry{SID: "RE1", BoxUUID: "box"}
		}); err != nil {
			t.Fatal(err)
		}
	}
	start := func(file bool) *toggleState {
		t.Helper()
		s := newToggleState()
		if file {
			if err := s.load(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.useStore(st); err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(why string, s *toggleState, pin string) {
		t.Helper()
		if s.Mailboxes["box"].Password != pin || s.VoicemailIndex["RE1"] == nil {
			t.Errorf("%s: mailboxes %v, index %v", why, s.Mailboxes, s.VoicemailIndex)
		}
	}
	if s := start(true); !s.empty() { // a file that is not there yet
		t.Errorf("state out of nowhere: %+v", s.Mailboxes)
	}
	write("1111")
	first := start(true)
	check("the file is copied", first, "1111")
	check("without the file", start(false), "1111")

	// The store's state is the later one.
	if err := first.change(func(s *toggleState) { s.Mailboxes["box"] = MailboxSettings{Password: "2222"} }); err != nil {
		t.Fatal(err)
	}
	check("the store wins over the file", start(true), "2222")
	write("3333")
	check("the file is not read again", start(true), "2222")

	// Once everything the store took over is deleted or pruned, the old file
	// must still not be copied again.
	if err := first.change(func(s *toggleState) {
		delete(s.Mailboxes, "box")
		delete(s.VoicemailIndex, "RE1")
	}); err != nil {
		t.Fatal(err)
	}
	if !first.empty() {
		t.Fatalf("state should be empty: %+v", first)
	}
	write("4444")
	if s := start(true); !s.empty() {
		t.Errorf("an emptied store took the old state file over again: mailboxes %v, index %v", s.Mailboxes, s.VoicemailIndex)
	}
}

func TestStoreAwayAtTakeover(t *testing.T) {
	s, st := newToggleState(), newMemStore()
	s.path = filepath.Join(t.TempDir(), "state.json")
	s.CallFlow["cf"] = "true"
	st.setFails(true)
	if err := s.useStore(st); err == nil {
		t.Error("started without copying the state file")
	}
}

func TestStateFileRefusesMigrationLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	ledger := `{"account_sid":"AC1","created":{},"passwords":{"x1":{"password":"p"}}}`
	if err := os.WriteFile(path, []byte(ledger), 0o600); err != nil {
		t.Fatal(err)
	}
	in := New(&model.Config{})
	if err := in.UseStateFile(path); err == nil {
		t.Fatal("a migration ledger was accepted")
	}
	if err := in.setFlowStatus("f1", "false"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != ledger {
		t.Errorf("the ledger was changed: %s (%v)", got, err)
	}
}
