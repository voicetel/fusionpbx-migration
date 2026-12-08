// Package ingest reads a FusionPBX installation (live PostgreSQL/SQLite or a
// dump file) into version-stamped JSON table snapshots.
package ingest

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"
)

// Backend identifies the source database engine.
type Backend string

const (
	BackendPostgres Backend = "postgres"
	BackendSQLite   Backend = "sqlite"
	BackendPGDump   Backend = "pgdump" // plain-text pg_dump file
)

// Meta is written to snapshot/meta.json alongside the table snapshots.
type Meta struct {
	Version    string    `json:"version"` // detected FusionPBX software_version
	Backend    Backend   `json:"backend"` // postgres, sqlite or pgdump
	Domains    int       `json:"domains"` // row count of v_domains
	Tables     []string  `json:"tables"`  // every v_* table captured
	CapturedAt time.Time `json:"captured_at"`
	Source     string    `json:"source"` // dsn or file path (credentials redacted)
}

// Source yields raw rows for one table. Columns are returned as strings:
// FusionPBX stores nearly everything as text, and the IR layer does the typing.
type Source interface {
	// Backend reports which engine this source reads.
	Backend() Backend
	// Tables lists every v_* table present in the database.
	Tables() ([]string, error)
	// Rows returns all rows of table as column→value maps. NULL is "".
	Rows(table string) ([]map[string]string, error)
	// DetectVersion reports the FusionPBX version from
	// v_software.software_version (written by FusionPBX's upgrade script).
	// It returns "" when the table or row is absent; callers must not
	// guess a version from schema shape.
	DetectVersion() (string, error)
	Close() error
}

// sqliteMagic is the leading bytes of every SQLite database file.
var sqliteMagic = []byte("SQLite format 3\x00")

// pgdmpMagic is the leading bytes of a pg_dump custom/tar-format archive.
var pgdmpMagic = []byte("PGDMP")

// Open returns a Source for:
//
//   - a DSN starting with postgres:// or postgresql://  (live PostgreSQL)
//   - a SQLite database file                            (.db / .sqlite)
//   - a plain-text pg_dump .sql file                    (COPY … FROM stdin)
//
// A pg_dump custom-format archive (-Fc, "PGDMP" magic) is rejected with
// instructions: pg_restore it into a scratch PostgreSQL, or re-dump plain.
func Open(source string) (Source, error) {
	if strings.HasPrefix(source, "postgres://") || strings.HasPrefix(source, "postgresql://") {
		return openPostgres(source)
	}
	head, err := readHead(source, 512)
	if err != nil {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(head, sqliteMagic):
		return openSQLite(source)
	case bytes.HasPrefix(head, pgdmpMagic):
		return nil, fmt.Errorf("ingest: %s is a pg_dump custom-format archive; "+
			"pg_restore it into a scratch PostgreSQL and pass that DSN, "+
			"or re-dump in plain format (pg_dump without -Fc/-Ft)", source)
	default:
		// Plain-text SQL dump (or anything else) — the parser fails loudly
		// on a file with no COPY blocks.
		return openPGDump(source)
	}
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("ingest: open %s: %w", path, err)
	}
	defer f.Close()
	buf := make([]byte, n)
	got, err := f.Read(buf)
	if err != nil && got == 0 {
		return nil, fmt.Errorf("ingest: read %s: %w", path, err)
	}
	return buf[:got], nil
}
