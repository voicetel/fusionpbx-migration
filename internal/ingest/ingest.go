// Package ingest reads a FusionPBX installation (live PostgreSQL/SQLite or a
// dump file) into version-stamped JSON table snapshots.
package ingest

import "time"

// Backend identifies the source database engine.
type Backend string

const (
	BackendPostgres Backend = "postgres"
	BackendSQLite   Backend = "sqlite"
)

// Meta is written to snapshot/meta.json alongside the table snapshots.
type Meta struct {
	Version    string    `json:"version"` // detected FusionPBX software_version
	Backend    Backend   `json:"backend"` // postgres or sqlite
	Domains    int       `json:"domains"` // row count of v_domains
	Tables     []string  `json:"tables"`  // every v_* table captured
	CapturedAt time.Time `json:"captured_at"`
	Source     string    `json:"source"` // dsn or file path (credentials redacted)
}

// Source yields raw rows for one table. Columns are returned as strings:
// FusionPBX stores nearly everything as text, and the IR layer does the typing.
type Source interface {
	// Tables lists every v_* table present in the database.
	Tables() ([]string, error)
	// Rows returns all rows of table as column→value maps.
	Rows(table string) ([]map[string]string, error)
	// DetectVersion reports the FusionPBX version, preferring
	// v_default_settings.software_version and falling back to
	// schema fingerprinting.
	DetectVersion() (string, error)
	Close() error
}

// Open returns a Source for a DSN ("postgres://…"), a sqlite file path, or a
// dump file. Phase 1 implements the concrete backends.
func Open(_ string) (Source, error) {
	return nil, ErrNotImplemented
}

// ErrNotImplemented is returned by Open until Phase 1 lands.
var ErrNotImplemented = errNotImplemented{}

type errNotImplemented struct{}

func (errNotImplemented) Error() string { return "ingest: not implemented yet (Phase 1)" }
