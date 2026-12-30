package ingest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// postgresSource reads a live FusionPBX PostgreSQL database. Table names come
// from the system catalog — never a hardcoded per-version list. Every read
// runs inside ONE read-only REPEATABLE READ transaction, so the snapshot is
// a consistent point-in-time view even while the PBX keeps writing (a
// dialplan saved mid-ingest can never leave details without their parent).
type postgresSource struct {
	db     *sql.DB
	tx     *sql.Tx
	ctx    context.Context
	cancel context.CancelFunc
	source string // redacted
	policy Policy
	denied map[string]bool // tables the role may not read
	droppedColumns
}

// statementTimeout bounds every query of the ingest transaction.
const statementTimeout = "10min"

func openPostgres(dsn string, policy Policy) (Source, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("ingest: parse postgres dsn: %w", err)
	}
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(1)
	pingCtx, pingCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer pingCancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ingest: connect postgres: %w", err)
	}
	// The whole ingest is bounded so a stuck query cannot hang it forever.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		cancel()
		_ = db.Close()
		return nil, fmt.Errorf("ingest: begin snapshot transaction: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL statement_timeout = '"+statementTimeout+"'"); err != nil {
		_ = tx.Rollback()
		cancel()
		_ = db.Close()
		return nil, fmt.Errorf("ingest: set statement_timeout: %w", err)
	}
	return &postgresSource{db: db, tx: tx, ctx: ctx, cancel: cancel, source: RedactDSN(dsn), policy: policy, droppedColumns: droppedColumns{}}, nil
}

func (p *postgresSource) Backend() Backend { return BackendPostgres }

func (p *postgresSource) Captures(table string) bool { return p.policy.Captures(table) }

func (p *postgresSource) MediaColumns(table string) []string { return p.policy.mediaColumns(table) }

func (p *postgresSource) Tables() ([]string, error) {
	// information_schema.tables would leave out, without a word, what the role
	// has no privilege on.
	rows, err := p.tx.QueryContext(p.ctx, `
		select c.relname, has_table_privilege(c.oid, 'SELECT')
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')
		  and c.relname like 'v\_%'`)
	if err != nil {
		return nil, fmt.Errorf("ingest: list tables: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	p.denied = map[string]bool{}
	for rows.Next() {
		var name string
		var readable bool
		if err := rows.Scan(&name, &readable); err != nil {
			return nil, err
		}
		out = append(out, name)
		if !readable {
			p.denied[name] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, p.policy.checkAccess(p.denied)
}

func (p *postgresSource) columns(table string) ([]string, error) {
	colRows, err := p.tx.QueryContext(p.ctx, `
		select column_name from information_schema.columns
		where table_schema='public' and table_name=$1
		order by ordinal_position`, table)
	if err != nil {
		return nil, fmt.Errorf("ingest: columns of %s: %w", table, err)
	}
	defer func() { _ = colRows.Close() }()
	var cols []string
	for colRows.Next() {
		var c string
		if err := colRows.Scan(&c); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	return cols, colRows.Err()
}

func (p *postgresSource) Rows(table string) ([]map[string]string, error) {
	if !isSafeTableName(table) {
		return nil, fmt.Errorf("ingest: refusing table name %q", table)
	}
	// Column order comes from information_schema so the select list and the
	// result columns always agree regardless of physical layout.
	cols, err := p.columns(table)
	if err != nil {
		return nil, err
	}
	p.note(table, p.policy.mediaColumns(table), cols)
	casted := make([]string, 0, len(cols))
	for _, c := range cols {
		if !isSafeTableName(c) {
			return nil, fmt.Errorf("ingest: refusing column name %q in %s", c, table)
		}
		if dropColumn(p.policy.mediaColumns(table), c) {
			continue
		}
		// Cast to ::text so every column arrives in one uniform string
		// form (uuid, timestamptz, boolean all cast cleanly).
		casted = append(casted, `"`+c+`"::text`)
	}
	if len(casted) == 0 {
		return nil, fmt.Errorf("ingest: table %s has no capturable columns", table)
	}
	// Identifiers are validated by isSafeTableName above.
	q := fmt.Sprintf(`select %s from "%s"`, strings.Join(casted, ", "), table) // #nosec G201
	rows, err := p.tx.QueryContext(p.ctx, q)
	if err != nil {
		return nil, fmt.Errorf("ingest: query %s: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	return scanRows(rows, table, p.policy.mediaColumns(table))
}

func (p *postgresSource) Count(table string) (int, error) {
	if !isSafeTableName(table) {
		return 0, fmt.Errorf("ingest: refusing table name %q", table)
	}
	if p.denied[table] {
		return 0, errNoAccess
	}
	var n int
	q := fmt.Sprintf(`select count(*) from "%s"`, table) // #nosec G201 -- validated identifier
	if err := p.tx.QueryRowContext(p.ctx, q).Scan(&n); err != nil {
		return 0, fmt.Errorf("ingest: count %s: %w", table, err)
	}
	return n, nil
}

func (p *postgresSource) DetectVersion() (string, error) {
	return detectVersionFrom(p)
}

func (p *postgresSource) Close() error {
	_ = p.tx.Rollback() // read-only: nothing to commit
	p.cancel()
	return p.db.Close()
}

// kvPassword matches password=… and sslpassword=… in a libpq key=value DSN
// (quoted or bare, where a backslash escapes a space).
var kvPassword = regexp.MustCompile(`(?i)(password\s*=\s*)('(?:[^'\\]|\\.)*'|(?:\\.|\S)+)`)

// queryParam matches one parameter in the query of a URL.
var queryParam = regexp.MustCompile(`([?&])([^=&#]*)=[^&#]*`)

// RedactDSN strips the passwords from a postgres DSN (URL or key=value) for
// meta.json and logs.
func RedactDSN(dsn string) string {
	schemeEnd := strings.Index(dsn, "://")
	if s := strings.TrimSpace(dsn); !strings.HasPrefix(s, "postgres://") && !strings.HasPrefix(s, "postgresql://") {
		return kvPassword.ReplaceAllString(dsn, "${1}***")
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
	out := dsn
	if at := strings.LastIndexByte(authority[:end], '@'); at >= 0 {
		user := authority[:at]
		if strings.Contains(user, ":") {
			name := user[:strings.IndexByte(user, ':')]
			out = dsn[:schemeEnd+3] + name + ":***@" + authority[at+1:]
		}
	}
	// A password may also ride in the query string (?password=…, ?sslpassword=…),
	// where the name can be percent-encoded.
	return queryParam.ReplaceAllStringFunc(out, func(param string) string {
		name, _, _ := strings.Cut(param, "=")
		if plain, err := url.QueryUnescape(name[1:]); err == nil && strings.Contains(strings.ToLower(plain), "password") {
			return name + "=***"
		}
		return param
	})
}
