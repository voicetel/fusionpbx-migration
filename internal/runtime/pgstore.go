package runtime

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgresStore is a Store over PostgreSQL, chosen for fusion-runtime
// deployments because a FusionPBX site already runs PostgreSQL (the source
// it migrated from); no new infrastructure is needed. State lives in one
// table, keyed by tenant (an opaque label distinguishing co-hosted runtimes)
// and scope, so several tenants or independent test instances can share one
// database safely.
type PostgresStore struct {
	db *sql.DB
	// locks has connections of its own: a request holds one for as long as
	// it has its call locked, and must still get one to read and write.
	locks  *sql.DB
	tenant string
	// retryAt is when to try the database again after it failed (Unix
	// nanoseconds). Webhooks have seconds, not time for a timeout each.
	retryAt atomic.Int64
}

// The schema is created on first use; existing rows are never touched by
// the migration beyond upserts keyed on (tenant, scope).
const pgStoreSchema = `
CREATE TABLE IF NOT EXISTS fusion_runtime_state (
	tenant     text        NOT NULL,
	scope      text        NOT NULL,
	state      jsonb       NOT NULL,
	expires_at timestamptz,
	updated_at timestamptz NOT NULL,
	PRIMARY KEY (tenant, scope)
);`

const (
	pgScopeToggles = "toggles"

	pgTimeout    = 2 * time.Second  // of one statement or transaction
	pgLockWait   = 5 * time.Second  // for another instance to be done with a call
	pgRetryAfter = 10 * time.Second // after a failure

	// pgLock takes a lock that ends with its transaction, which a pooler in
	// front of PostgreSQL allows as well.
	pgLock = `SELECT pg_advisory_xact_lock(hashtextextended($1 || '/' || $2, 0))`
)

var errStoreAway = errors.New("database failed a moment ago; not tried")

// NewPostgresStore opens the database, verifies it and creates the state
// table when missing. tenant isolates co-hosted runtimes sharing a database.
func NewPostgresStore(ctx context.Context, dsn, tenant string) (*PostgresStore, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("runtime: store dsn: %w", err)
	}
	if tenant == "" {
		tenant = "default"
	}
	p := &PostgresStore{tenant: tenant}
	for _, db := range []struct {
		pool **sql.DB
		max  int
	}{{&p.db, 8}, {&p.locks, 16}} {
		if *db.pool, err = sql.Open("pgx", cfg.ConnString()); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("runtime: store open: %w", err)
		}
		(*db.pool).SetMaxOpenConns(db.max)
		(*db.pool).SetMaxIdleConns(2)
		(*db.pool).SetConnMaxLifetime(time.Hour)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := p.db.PingContext(ctx); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("runtime: store ping: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, pgStoreSchema); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("runtime: store schema: %w", err)
	}
	return p, nil
}

// Close releases the pools.
func (p *PostgresStore) Close() error {
	var errs []error
	for _, db := range []*sql.DB{p.db, p.locks} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	return errors.Join(errs...)
}

// try runs one database operation, unless the database failed just now.
func (p *PostgresStore) try(op func(context.Context) error) error {
	if time.Now().UnixNano() < p.retryAt.Load() {
		return errStoreAway
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgTimeout)
	defer cancel()
	err := op(ctx)
	p.failed(err)
	return err
}

// failed keeps requests off a database that does not answer. An error the
// server itself reports is an answer.
func (p *PostgresStore) failed(err error) {
	var answer *pgconn.PgError
	if err != nil && !errors.As(err, &answer) {
		p.retryAt.Store(time.Now().Add(pgRetryAfter).UnixNano())
	}
}

func pgSessionScope(callSid string) string { return "session:" + callSid }

// LockSession implements Store. The lock is a transaction's: it also ends
// when this process does.
func (p *PostgresStore) LockSession(callSid string) (func(), error) {
	if time.Now().UnixNano() < p.retryAt.Load() {
		return nil, errStoreAway
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgLockWait+pgTimeout)
	defer cancel()
	conn, err := p.locks.Conn(ctx)
	if err != nil {
		p.failed(err)
		return nil, err
	}
	// Plain statements, because a sql.Tx would end with ctx, which is for
	// getting the lock only, or have no limit at all.
	unlock := func() {
		ctx, cancel := context.WithTimeout(context.Background(), pgTimeout)
		defer cancel()
		if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
			p.failed(err)
			// Not back into the pool with the lock.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}
	_, err = conn.ExecContext(ctx, `BEGIN`)
	if err == nil {
		_, err = conn.ExecContext(ctx, `SELECT set_config('lock_timeout', $1, true)`, fmt.Sprint(pgLockWait.Milliseconds()))
	}
	if err == nil {
		_, err = conn.ExecContext(ctx, pgLock, p.tenant, pgSessionScope(callSid))
	}
	if err != nil {
		p.failed(err)
		unlock()
		return nil, err
	}
	return unlock, nil
}

// LoadSession implements Store.
func (p *PostgresStore) LoadSession(callSid string) (*sessionState, error) {
	var raw []byte
	err := p.try(func(ctx context.Context) error {
		err := p.db.QueryRowContext(ctx,
			`SELECT state FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2 AND (expires_at IS NULL OR expires_at > now())`,
			p.tenant, pgSessionScope(callSid)).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || raw == nil {
		return nil, err
	}
	var st sessionState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("runtime: store session %s: %w", callSid, err)
	}
	return &st, nil
}

// jsonbText is v as JSON that a jsonb column takes, whatever the database's
// encoding. A change that is refused would be queued ahead of all later ones.
// PostgreSQL refuses the NUL character, which is left out, and, unless its
// encoding is UTF-8, escapes of characters beyond ASCII, which go out as
// themselves; json.Marshal escapes U+2028, U+2029 and U+FFFD. It is a string
// because without prepared statements bytes would go out as bytea.
func jsonbText(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil || !bytes.Contains(raw, []byte(`\u`)) {
		return string(raw), err
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '\\' {
			out = append(out, raw[i])
			i++
			continue
		}
		size := 2 // another escape, such as that of a backslash before "u0000"
		if raw[i+1] == 'u' {
			size = 6
			r, err := strconv.ParseUint(string(raw[i+2:i+size]), 16, 16)
			if err != nil {
				return "", err
			}
			if r == 0 || r >= utf8.RuneSelf {
				if r != 0 {
					out = utf8.AppendRune(out, rune(r))
				}
				i += size
				continue
			}
		}
		out = append(out, raw[i:i+size]...)
		i += size
	}
	return string(out), nil
}

// SaveSession implements Store.
func (p *PostgresStore) SaveSession(s *sessionState, ttl time.Duration) error {
	raw, err := jsonbText(s)
	if err != nil {
		return err
	}
	return p.exec(
		`INSERT INTO fusion_runtime_state (tenant, scope, state, expires_at, updated_at)
		 VALUES ($1, $2, $3, now() + make_interval(secs => $4), now())
		 ON CONFLICT (tenant, scope) DO UPDATE
		 SET state = EXCLUDED.state, expires_at = EXCLUDED.expires_at, updated_at = now()`,
		p.tenant, pgSessionScope(s.CallSid), raw, int(ttl.Seconds()))
}

func (p *PostgresStore) exec(query string, args ...any) error {
	return p.try(func(ctx context.Context) error {
		_, err := p.db.ExecContext(ctx, query, args...)
		return err
	})
}

// DeleteSession implements Store.
func (p *PostgresStore) DeleteSession(callSid string) error {
	return p.exec(`DELETE FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2`,
		p.tenant, pgSessionScope(callSid))
}

// SweepSessions implements Store: expired rows are deleted, whether the
// owning process is still around or not.
func (p *PostgresStore) SweepSessions(time.Time) (int, error) {
	var n int64
	err := p.try(func(ctx context.Context) error {
		res, err := p.db.ExecContext(ctx,
			`DELETE FROM fusion_runtime_state WHERE tenant = $1 AND scope LIKE 'session:%' AND expires_at IS NOT NULL AND expires_at <= now()`,
			p.tenant)
		if err == nil {
			n, _ = res.RowsAffected()
		}
		return err
	})
	return int(n), err
}

// LoadToggles implements Store. The revision is the row's xmin, the
// transaction that wrote it.
func (p *PostgresStore) LoadToggles(known string) (*toggleState, string, error) {
	var raw []byte
	revision := known
	err := p.try(func(ctx context.Context) error {
		err := p.db.QueryRowContext(ctx,
			`SELECT state, xmin::text FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2 AND xmin::text <> $3`,
			p.tenant, pgScopeToggles, known).Scan(&raw, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || raw == nil {
		return nil, known, err
	}
	t, err := parseToggles(raw)
	return t, revision, err
}

// parseToggles reads a state with every map there to be written to.
func parseToggles(raw []byte) (*toggleState, error) {
	t, saved := newToggleState(), &toggleState{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, saved); err != nil {
			return nil, fmt.Errorf("runtime: store toggles: %w", err)
		}
	}
	t.adoptLocked(saved)
	return t, nil
}

// UpdateToggles implements Store. Toggles never expire.
func (p *PostgresStore) UpdateToggles(edit func(*toggleState)) (t *toggleState, revision string, err error) {
	err = p.try(func(ctx context.Context) error {
		tx, err := p.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		// A lock of its own, as there is no row to lock the first time.
		if _, err := tx.ExecContext(ctx, pgLock, p.tenant, pgScopeToggles); err != nil {
			return err
		}
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT state FROM fusion_runtime_state WHERE tenant = $1 AND scope = $2`,
			p.tenant, pgScopeToggles).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if t, err = parseToggles(raw); err != nil {
			return err
		}
		edit(t)
		state, err := jsonbText(t)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO fusion_runtime_state (tenant, scope, state, expires_at, updated_at)
			 VALUES ($1, $2, $3, NULL, now())
			 ON CONFLICT (tenant, scope) DO UPDATE
			 SET state = EXCLUDED.state, updated_at = now()
			 RETURNING xmin::text`,
			p.tenant, pgScopeToggles, state).Scan(&revision); err != nil {
			return err
		}
		return tx.Commit()
	})
	return t, revision, err
}
