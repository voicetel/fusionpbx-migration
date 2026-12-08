package ingest

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// postgresSource reads a live FusionPBX PostgreSQL database. Table names come
// from information_schema — never a hardcoded per-version list.
type postgresSource struct {
	db     *sql.DB
	source string // redacted
}

func openPostgres(dsn string) (Source, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("ingest: parse postgres dsn: %w", err)
	}
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(2)
	db.SetConnMaxLifetime(10 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ingest: connect postgres: %w", err)
	}
	return &postgresSource{db: db, source: RedactDSN(dsn)}, nil
}

func (p *postgresSource) Backend() Backend { return BackendPostgres }

func (p *postgresSource) Tables() ([]string, error) {
	rows, err := p.db.Query(`
		select table_name from information_schema.tables
		where table_schema = 'public' and table_type = 'BASE TABLE'
		  and table_name like 'v\_%'
		order by table_name`)
	if err != nil {
		return nil, fmt.Errorf("ingest: list tables: %w", err)
	}
	defer rows.Close()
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

func (p *postgresSource) Rows(table string) ([]map[string]string, error) {
	if !isSafeTableName(table) {
		return nil, fmt.Errorf("ingest: refusing table name %q", table)
	}
	// Column order comes from information_schema so the select list and the
	// result columns always agree regardless of physical layout.
	colRows, err := p.db.Query(`
		select column_name from information_schema.columns
		where table_schema='public' and table_name=$1
		order by ordinal_position`, table)
	if err != nil {
		return nil, fmt.Errorf("ingest: columns of %s: %w", table, err)
	}
	var cols []string
	for colRows.Next() {
		var c string
		if err := colRows.Scan(&c); err != nil {
			colRows.Close()
			return nil, err
		}
		cols = append(cols, c)
	}
	colRows.Close()
	if err := colRows.Err(); err != nil {
		return nil, err
	}
	if len(cols) == 0 {
		return nil, fmt.Errorf("ingest: table %s has no columns", table)
	}
	casted := make([]string, len(cols))
	for i, c := range cols {
		if !isSafeTableName(c) {
			return nil, fmt.Errorf("ingest: refusing column name %q in %s", c, table)
		}
		// Cast to ::text so every column arrives in one uniform string
		// form (uuid, timestamptz, boolean all cast cleanly).
		casted[i] = `"` + c + `"::text`
	}
	q := fmt.Sprintf(`select %s from "%s"`, strings.Join(casted, ", "), table)
	rows, err := p.db.Query(q)
	if err != nil {
		return nil, fmt.Errorf("ingest: query %s: %w", table, err)
	}
	defer rows.Close()
	return scanRows(rows, table)
}

func (p *postgresSource) DetectVersion() (string, error) {
	return detectVersionFrom(p)
}

func (p *postgresSource) Close() error { return p.db.Close() }

// RedactDSN strips the password from a postgres DSN for meta.json/logs.
func RedactDSN(dsn string) string {
	schemeEnd := strings.Index(dsn, "://")
	if schemeEnd < 0 {
		return dsn
	}
	authority := dsn[schemeEnd+3:]
	// The userinfo ends at the last '@' before the host part begins
	// (host starts at the first '/', '?' or '#').
	end := len(authority)
	for _, c := range []byte{'/', '?', '#'} {
		if j := strings.IndexByte(authority, c); j >= 0 && j < end {
			end = j
		}
	}
	at := strings.LastIndexByte(authority[:end], '@')
	if at < 0 {
		return dsn // no userinfo
	}
	user := authority[:at]
	if !strings.Contains(user, ":") {
		return dsn // no password to redact
	}
	name := user[:strings.IndexByte(user, ':')]
	return dsn[:schemeEnd+3] + name + ":***@" + authority[at+1:]
}
