// Package report generates the migration report: per-feature status
// (migrated / approximated / not-migratable with reasons) plus manual
// follow-up lists. Phase 6.
package report

import "fusionpbx-migration/internal/model"

// Status is the per-feature migration outcome.
type Status string

const (
	StatusMigrated       Status = "migrated"
	StatusApproximated   Status = "approximated"   // RUNTIME/PARTIAL in the matrix
	StatusNotMigratable  Status = "not-migratable" // GAP in the matrix
	StatusManualFollowUp Status = "manual-follow-up"
)

// Entry is one report line.
type Entry struct {
	Feature  string `json:"feature"` // FusionPBX app/table, e.g. "ivr_menus"
	ObjectID string `json:"object_id,omitempty"`
	Status   Status `json:"status"`
	Detail   string `json:"detail"`
}

// Report is the whole migration report.
type Report struct {
	Entries []Entry `json:"entries"`
}

// Build compiles the report from the IR and mapping state.
func Build(_ *model.Config) (*Report, error) {
	return nil, ErrNotImplemented
}

// ErrNotImplemented is returned until Phase 6 lands.
var ErrNotImplemented = errNotImplemented{}

type errNotImplemented struct{}

func (errNotImplemented) Error() string { return "report: not implemented yet (Phase 6)" }
