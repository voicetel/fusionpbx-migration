package ingest

import (
	"database/sql"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestCheckAccess(t *testing.T) {
	p := DefaultPolicy()
	if err := p.checkAccess(map[string]bool{"v_users": true, "v_xml_cdr": true}); err != nil {
		t.Errorf("tables that are only counted: %v", err)
	}
	err := p.checkAccess(map[string]bool{"v_users": true, "v_ring_groups": true, "v_dialplans": true})
	if err == nil || !strings.Contains(err.Error(), "may not read v_dialplans, v_ring_groups:") {
		t.Errorf("err = %v", err)
	}
}

// TestPostgresLogin needs a real PostgreSQL. Point FUSION_MIGRATE_TEST_PG_DSN
// (a postgres:// URL of a superuser without a password) at an empty scratch
// database to run it.
func TestPostgresLogin(t *testing.T) {
	dsn := os.Getenv("FUSION_MIGRATE_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("FUSION_MIGRATE_TEST_PG_DSN not set; live PostgreSQL ingest not exercised")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`create table v_domains (domain_uuid text, domain_enabled boolean);
		create table v_ring_groups (ring_group_uuid text);
		create table v_users (user_uuid text);
		insert into v_domains values ('d-1', true); insert into v_ring_groups values ('r-1');
		create role ingest_test login; grant select on v_domains to ingest_test`)
	defer exec(`drop table v_domains, v_ring_groups, v_users; drop role ingest_test`)

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User("ingest_test")
	snapshot := func(policy Policy) (*Meta, error) {
		src, err := OpenWithPolicy(u.String(), policy)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = src.Close() }()
		return Snapshot(src, "test", t.TempDir())
	}
	if _, err := snapshot(DefaultPolicy()); err == nil || !strings.Contains(err.Error(), "may not read v_ring_groups:") {
		t.Fatalf("a table without permission: %v", err)
	}
	without := DefaultPolicy()
	without.Exclude = append(without.Exclude, "v_ring_groups")
	meta, err := snapshot(without)
	if err != nil || !slices.Equal(meta.Tables, []string{"v_domains"}) || !slices.Equal(meta.Unreadable, []string{"v_ring_groups", "v_users"}) || len(meta.Skipped) != 0 {
		t.Fatalf("left out on purpose: %+v, %v", meta, err)
	}
	exec(`grant select on v_ring_groups to ingest_test; alter table v_domains add logo_base64 text`)
	if meta, err = snapshot(DefaultPolicy()); err != nil || !slices.Equal(meta.Tables, []string{"v_domains", "v_ring_groups"}) {
		t.Fatalf("with permission: %+v, %v", meta, err)
	}
	if !slices.Equal(meta.DroppedMedia, []string{"v_domains.logo_base64"}) {
		t.Errorf("dropped columns: %q", meta.DroppedMedia)
	}
}
