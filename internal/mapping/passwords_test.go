package mapping

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGeneratePasswordsModes(t *testing.T) {
	// testConfig: 1000 strong, 1001 missing, 1002 disabled, 1003 weak.
	for mode, want := range map[PasswordMode][]string{
		PasswordsNone:    nil,
		PasswordsMissing: {"e-uuid-2"},
		PasswordsWeak:    {"e-uuid-2", "e-uuid-4"},
		PasswordsAll:     {"e-uuid-1", "e-uuid-2", "e-uuid-4"},
	} {
		s, cfg := emptyState(), testConfig()
		s.GeneratePasswords(cfg, mode)
		if got := slices.Sorted(maps.Keys(s.Passwords)); !slices.Equal(got, want) {
			t.Errorf("%s: generated for %v, want %v", mode, got, want)
		}
		for _, e := range cfg.Extensions {
			g, ok := s.Passwords[e.UUID]
			if !ok {
				continue
			}
			if e.Password != g.Password || !StrongPassword(g.Password) || !appPassword.MatchString(g.Password) {
				t.Errorf("%s: %s got %q", mode, e.Extension, e.Password)
			}
			if g.Extension != e.Extension+"@pbx.example.com" {
				t.Errorf("name = %q", g.Extension)
			}
		}
	}
	if _, err := ParsePasswordMode("some"); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestGeneratedPasswordsSurviveReruns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, cfg := emptyState(), testConfig()
	s.GeneratePasswords(cfg, PasswordsAll)
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []PasswordMode{PasswordsAll, PasswordsNone} {
		again, err := LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		fresh := testConfig() // the source still has its own passwords
		again.GeneratePasswords(fresh, mode)
		if !maps.Equal(again.Passwords, s.Passwords) {
			t.Errorf("%s: passwords rotated", mode)
		}
		for i, e := range fresh.Extensions {
			if e.Password != cfg.Extensions[i].Password {
				t.Errorf("%s: %s = %q, want the ledger's", mode, e.Extension, e.Password)
			}
		}
	}
}

func TestPlanMarksGeneratedPasswords(t *testing.T) {
	s, cfg, o := emptyState(), testConfig(), opts()
	s.GeneratePasswords(cfg, PasswordsMissing)
	o.Generated = s.Passwords
	plan, err := Plan(cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range plan.Ops {
		if op.Kind == "credential" && op.Executable() {
			if marked := strings.Contains(op.Note, "generated password"); marked != (op.Key == "credential:e-uuid-2") {
				t.Errorf("%s: note = %q", op.Key, op.Note)
			}
		}
	}
}
