// Package ingest reads a FusionPBX installation (live PostgreSQL/SQLite or a
// dump file) into version-stamped JSON table snapshots.
package ingest

import (
	"bytes"
	"fmt"
	"io"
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
	Version string   `json:"version"` // detected FusionPBX software_version
	Backend Backend  `json:"backend"` // postgres, sqlite or pgdump
	Domains int      `json:"domains"` // row count of v_domains
	Tables  []string `json:"tables"`  // every v_* table captured
	// Skipped are v_* tables the policy excluded (row data never read),
	// with their row counts so the report can still list them.
	Skipped map[string]int `json:"skipped,omitempty"`
	// Unreadable are excluded tables that could not be counted either,
	// because the database login may not read them.
	Unreadable []string `json:"unreadable,omitempty"`
	// DamagedMedia names the audio that could not be decoded; it is missing.
	DamagedMedia []string `json:"damaged_media,omitempty"`
	// DroppedMedia are the base64 columns that captured tables with rows have
	// and the policy does not know ("v_x.y_base64"); their content is not in
	// the snapshot.
	DroppedMedia []string `json:"dropped_media,omitempty"`
	// MissingMedia are the audio columns the policy knows and such a table
	// does not have: another FusionPBX version may keep the audio elsewhere.
	MissingMedia []string `json:"missing_media,omitempty"`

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
	// Captures reports whether the source's policy captures a table's rows.
	Captures(table string) bool
	// Rows returns all rows of a captured table as column→value maps
	// (NULL is ""; base64 media columns are dropped except those listed by
	// MediaColumns, which are kept as base64 for extraction by Snapshot).
	Rows(table string) ([]map[string]string, error)
	// MediaColumns lists the base64 columns of a table that must be
	// extracted to files rather than dropped (nil for most tables).
	MediaColumns(table string) []string
	// DroppedColumns lists the base64 columns Rows has left out of a table.
	DroppedColumns(table string) []string
	// Count returns a table's row count without reading its rows.
	Count(table string) (int, error)
	// DetectVersion reports the FusionPBX version from
	// v_software.software_version (written by FusionPBX's upgrade script).
	// It returns "" when the table or row is absent; callers must not
	// guess a version from schema shape.
	DetectVersion() (string, error)
	Close() error
}

// sqliteMagic is the leading bytes of every SQLite database file.
var sqliteMagic = []byte("SQLite format 3\x00")

// pgdmpMagic is the leading bytes of a pg_dump custom-format archive. In a
// tar-format one (-Ft) they follow the tar header of its first file, toc.dat.
var pgdmpMagic = []byte("PGDMP")

// tarHeader is the length of the header before each file in a tar archive.
const tarHeader = 512

// IsPostgresDSN reports whether source is a PostgreSQL connection string:
// a postgres:// / postgresql:// URL or a libpq key=value string
// ("host=… dbname=… user=…").
func IsPostgresDSN(source string) bool {
	s := strings.TrimSpace(source)
	if strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://") {
		return true
	}
	if !strings.Contains(s, "=") {
		return false
	}
	if _, err := os.Stat(s); err == nil {
		return false // an existing file whose name contains "="
	}
	for _, f := range strings.Fields(s) {
		k, _, ok := strings.Cut(f, "=")
		switch strings.ToLower(k) {
		case "host", "hostaddr", "dbname", "user", "port", "sslmode", "service":
			if ok {
				return true
			}
		}
	}
	return false
}

// Open returns a Source with the default capture policy for:
//
//   - a PostgreSQL DSN (URL or key=value)                (live PostgreSQL)
//   - a SQLite database file                            (.db / .sqlite)
//   - a plain-text pg_dump .sql file                    (COPY … FROM stdin)
//
// A pg_dump archive (custom format -Fc or tar format -Ft) is rejected with
// instructions: pg_restore it into a scratch PostgreSQL, or re-dump plain.
// Passwords belong in PGPASSWORD or ~/.pgpass rather than the DSN (the DSN
// is visible in the process list); pgx reads both.
func Open(source string) (Source, error) { return OpenWithPolicy(source, DefaultPolicy()) }

// OpenWithPolicy is Open with an explicit capture policy.
func OpenWithPolicy(source string, policy Policy) (Source, error) {
	if IsPostgresDSN(source) {
		return openPostgres(source, policy)
	}
	head, err := readHead(source, tarHeader+len(pgdmpMagic))
	if err != nil {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(head, sqliteMagic):
		return openSQLite(source, policy)
	case bytes.HasPrefix(head, pgdmpMagic),
		len(head) > tarHeader && bytes.HasPrefix(head[tarHeader:], pgdmpMagic):
		return nil, fmt.Errorf("ingest: %s is a pg_dump custom- or tar-format archive; "+
			"pg_restore it into a scratch PostgreSQL and pass that DSN, "+
			"or re-dump in plain format (pg_dump without -Fc/-Ft)", source)
	default:
		// Plain-text SQL dump (or anything else) — the parser fails loudly
		// on a file with no COPY blocks.
		return openPGDump(source, policy)
	}
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-supplied path
	if err != nil {
		return nil, fmt.Errorf("ingest: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	got, err := io.ReadFull(f, buf)
	if err != nil && got == 0 {
		return nil, fmt.Errorf("ingest: read %s: %w", path, err)
	}
	return buf[:got], nil
}
