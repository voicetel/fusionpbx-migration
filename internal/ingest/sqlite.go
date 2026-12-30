package ingest

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// sqliteSource reads a FusionPBX SQLite database file. Table names come from
// sqlite_master (schema introspection — never a hardcoded per-version list).
// The file is opened read-only (a URI with mode=ro), so ingest can never
// modify a live PBX database.
type sqliteSource struct {
	db     *sql.DB
	path   string
	policy Policy
	droppedColumns
}

func openSQLite(path string, policy Policy) (Source, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("ingest: sqlite path %s: %w", path, err)
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("ingest: open sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ingest: ping sqlite %s: %w", path, err)
	}
	return &sqliteSource{db: db, path: path, policy: policy, droppedColumns: droppedColumns{}}, nil
}

func (s *sqliteSource) Backend() Backend { return BackendSQLite }

func (s *sqliteSource) Captures(table string) bool { return s.policy.Captures(table) }

func (s *sqliteSource) MediaColumns(table string) []string { return s.policy.mediaColumns(table) }

func (s *sqliteSource) Tables() ([]string, error) {
	rows, err := s.db.Query(
		`select name from sqlite_master where type='table' and name like 'v\_%' escape '\' order by name`)
	if err != nil {
		return nil, fmt.Errorf("ingest: list tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, rows.Err()
}

func (s *sqliteSource) Rows(table string) ([]map[string]string, error) {
	if !isSafeTableName(table) {
		return nil, fmt.Errorf("ingest: refusing table name %q", table)
	}
	rows, err := s.db.Query(fmt.Sprintf(`select * from "%s"`, table)) // #nosec G201 -- validated identifier
	if err != nil {
		return nil, fmt.Errorf("ingest: query %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("ingest: columns of %s: %w", table, err)
	}
	s.note(table, s.policy.mediaColumns(table), cols)
	return scanRows(rows, table, s.policy.mediaColumns(table))
}

func (s *sqliteSource) Count(table string) (int, error) {
	if !isSafeTableName(table) {
		return 0, fmt.Errorf("ingest: refusing table name %q", table)
	}
	var n int
	if err := s.db.QueryRow(fmt.Sprintf(`select count(*) from "%s"`, table)).Scan(&n); err != nil { // #nosec G201
		return 0, fmt.Errorf("ingest: count %s: %w", table, err)
	}
	return n, nil
}

func (s *sqliteSource) DetectVersion() (string, error) {
	return detectVersionFrom(s)
}

func (s *sqliteSource) Close() error { return s.db.Close() }

// scanRows reads every row into column→string maps. NULL becomes ""; base64
// media columns are dropped, except the table's media columns (kept as
// base64 for Snapshot to extract to files).
func scanRows(rows *sql.Rows, table string, media []string) ([]map[string]string, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("ingest: columns of %s: %w", table, err)
	}
	raw := make([]sql.RawBytes, len(cols))
	ptrs := make([]any, len(cols))
	for i := range raw {
		ptrs[i] = &raw[i]
	}
	var out []map[string]string
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("ingest: scan %s: %w", table, err)
		}
		m := make(map[string]string, len(cols))
		for i, c := range cols {
			if dropColumn(media, c) {
				continue
			}
			if raw[i] != nil {
				m[c] = string(raw[i]) // copy: RawBytes is invalid after Next
			} else {
				m[c] = ""
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// detectVersionFrom reads v_software.software_version through any Source.
// "" (not an error) when the table or row is absent.
func detectVersionFrom(src Source) (string, error) {
	tables, err := src.Tables()
	if err != nil {
		return "", err
	}
	found := false
	for _, t := range tables {
		if t == "v_software" {
			found = true
			break
		}
	}
	if !found {
		return "", nil
	}
	rows, err := src.Rows("v_software")
	if err != nil {
		return "", nil // unreadable table: no version, not fatal
	}
	for _, r := range rows {
		for k, v := range r {
			if strings.EqualFold(k, "software_version") && v != "" {
				return v, nil
			}
		}
	}
	return "", nil
}

// isSafeTableName allows only plain identifiers (they come from
// introspection, but the pgdump path takes them from file content).
func isSafeTableName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
		default:
			return false
		}
	}
	return true
}
