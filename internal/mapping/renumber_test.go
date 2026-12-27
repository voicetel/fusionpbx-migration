package mapping

import (
	"slices"
	"strings"
	"testing"

	"fusionpbx-migration/internal/model"
)

// logins are the usernames on the tenant.
func logins(n *tenant) []string {
	var out []string
	for path, rows := range n.rows {
		if strings.HasSuffix(path, "/Credentials") {
			for _, row := range rows {
				out = append(out, row["username"].(string))
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestRenumberedExtensionGetsNewLogin(t *testing.T) {
	for name, adopted := range map[string]bool{"ours": false, "adopted": true} {
		t.Run(name, func(t *testing.T) {
			n, base := newTenant(t)
			state := emptyState()
			execute(t, base, state)
			old := state.Created["credential:e-uuid-1"]
			old.Adopted = adopted
			state.Created["credential:e-uuid-1"] = old
			state.Codes = map[string]ProvisionCode{"e-uuid-1": {Sid: "PC1"}}

			cfg := testConfig()
			cfg.Extensions[0].Extension = "1010"
			wantCounts(t, executeConfig(t, base, state, cfg, opts()), 1, 0, planned-1, 4, 0)
			want := []string{"1010"}
			if adopted {
				want = []string{"1000", "1010"}
			}
			if got := logins(n); !slices.Equal(got, want) {
				t.Errorf("logins %v, want %v", got, want)
			}
			if c := state.Created["credential:e-uuid-1"]; c.Sid == old.Sid || c.Adopted || len(state.Codes) != 0 {
				t.Errorf("entry %+v, codes %v", c, state.Codes)
			}
			wantCounts(t, executeConfig(t, base, state, cfg, opts()), 0, 0, planned, 4, 0)
		})
	}
}

func TestRenumberedLoginNotDeletedStays(t *testing.T) {
	n, base := newTenant(t)
	state := emptyState()
	execute(t, base, state)
	old := state.Created["credential:e-uuid-1"]
	n.stuck = old.Path
	cfg := testConfig()
	cfg.Extensions[0].Extension = "1010"
	if res := executeConfig(t, base, state, cfg, opts()); res.Failed != 1 || state.Created["credential:e-uuid-1"].Sid != old.Sid {
		t.Errorf("failed %d, entry %+v", res.Failed, state.Created["credential:e-uuid-1"])
	}
}

// Exchanged numbers settle in the second run.
func TestExchangedNumbers(t *testing.T) {
	_, base := newTenant(t)
	state, cfg := emptyState(), testConfig()
	cfg.Extensions = []model.Extension{
		{UUID: "a", DomainUUID: "d-uuid-1", Extension: "1000", Password: "Secret-Pass-1", Enabled: true},
		{UUID: "b", DomainUUID: "d-uuid-1", Extension: "1001", Password: "Secret-Pass-2", Enabled: true},
	}
	executeConfig(t, base, state, cfg, opts())
	cfg.Extensions[0].Extension, cfg.Extensions[1].Extension = "1001", "1000"
	if res := executeConfig(t, base, state, cfg, opts()); res.Failed != 1 {
		t.Errorf("first run: %d failed", res.Failed)
	}
	if res := executeConfig(t, base, state, cfg, opts()); res.Failed != 0 || state.Created["credential:a"].Sid == "" {
		t.Errorf("second run: %d failed", res.Failed)
	}
}

// loginNotes counts the credentials a run noted as new.
func loginNotes(res *RunResult) int {
	n := 0
	for _, r := range res.Results {
		if r.Op.Kind == "credential" && strings.Contains(r.Note, "run devices again") {
			n++
		}
	}
	return n
}

func TestNewLoginIsNoted(t *testing.T) {
	n, base := newTenant(t)
	state, cfg := emptyState(), testConfig()
	if got := loginNotes(execute(t, base, state)); got != 0 {
		t.Errorf("first run: %d notes", got)
	}
	cfg.Extensions[0].Extension = "1010"
	if got := loginNotes(executeConfig(t, base, state, cfg, opts())); got != 1 {
		t.Errorf("renumbered: %d notes", got)
	}
	if got := loginNotes(executeConfig(t, base, state, cfg, opts())); got != 0 {
		t.Errorf("unchanged: %d notes", got)
	}
	c := state.Created["credential:e-uuid-1"]
	n.rows[strings.TrimSuffix(c.Path, "/"+c.Sid)] = nil
	if got := loginNotes(executeConfig(t, base, state, cfg, opts())); got != 1 {
		t.Errorf("deleted on the tenant: %d notes", got)
	}
	// The old one went in an earlier run, whose create failed.
	c = state.Created["credential:e-uuid-1"]
	n.rows[strings.TrimSuffix(c.Path, "/"+c.Sid)] = nil
	delete(state.Created, "credential:e-uuid-1")
	state.Devices = map[string]ImportedDevice{"001565aabbcc": {}}
	if got := loginNotes(executeConfig(t, base, state, cfg, opts())); got != 1 {
		t.Errorf("with imported phones: %d notes", got)
	}
}
