package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"fusionpbx-migration/internal/model"
)

// memStore is an in-memory Store standing in for the shared backend in
// tests: it behaves like the PostgreSQL one without a database.
type memStore struct {
	mu       sync.Mutex
	sessions map[string]*sessionState
	toggles  *toggleState
	fails    bool // when set, every method errors (the degradation path)
}

func newMemStore() *memStore { return &memStore{sessions: map[string]*sessionState{}} }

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

func (m *memStore) LoadToggles() (*toggleState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return nil, errors.New("store down")
	}
	if m.toggles == nil {
		return nil, nil
	}
	out := cloneToggles(m.toggles)
	return out, nil
}

func (m *memStore) SaveToggles(t *toggleState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails {
		return errors.New("store down")
	}
	m.toggles = cloneToggles(t)
	return nil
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
	var out toggleState
	_ = json.Unmarshal(raw, &out)
	return &out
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
	st.fails = true
	if err := in.UseStore(st); err == nil {
		t.Fatalf("UseStore should report an unreachable store at startup")
	}
	// A store that dies after startup degrades to the in-memory path: the
	// whole *97 flow still works, just without shared state.
	st.fails = false
	if err := in.UseStore(st); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	st.fails = true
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

	// Toggles round-trip and are scoped by tenant.
	if tg, err := pg.LoadToggles(); err != nil || tg != nil {
		t.Fatalf("load toggles on a fresh tenant: %v, %v", tg, err)
	}
	ts := newToggleState()
	ts.CallFlow["cf1"] = "false"
	ts.VoicemailIndex["RE1"] = &VMIndexEntry{SID: "RE1", BoxUUID: "v1", DomainUUID: "d1"}
	if err := pg.SaveToggles(ts); err != nil {
		t.Fatalf("save toggles: %v", err)
	}
	tg, err := pg.LoadToggles()
	if err != nil || tg == nil || tg.CallFlow["cf1"] != "false" || tg.VoicemailIndex["RE1"] == nil {
		t.Fatalf("toggle round trip: %+v, %v", tg, err)
	}
}
