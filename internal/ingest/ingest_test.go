package ingest

import (
	"archive/tar"
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// buildSQLiteFixture creates a small FusionPBX-shaped SQLite database.
// Column sets mirror the baseline (4.4.0-baseline): note v_dialplan_details has
// NO dialplan_detail_enabled column there — absent columns must be treated
// as FusionPBX defaults by the model layer.
func buildSQLiteFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fusionpbx.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	stmts := []string{
		`create table v_software (software_uuid text primary key, software_name text, software_url text, software_version text)`,
		`insert into v_software values ('4d9dcca5-6407-41f6-b26d-f7793220cd04','FusionPBX','http://www.fusionpbx.com','4.5.11')`,
		`create table v_domains (domain_uuid text primary key, domain_parent_uuid text, domain_name text, domain_enabled text, domain_description text)`,
		`insert into v_domains values ('d-1',NULL,'pbx.example.com','true',NULL)`,
		`create table v_dialplans (domain_uuid text, dialplan_uuid text primary key, dialplan_context text, dialplan_name text, dialplan_number text, dialplan_continue text, dialplan_order text, dialplan_enabled text, dialplan_description text)`,
		`insert into v_dialplans values ('d-1','dp-1','public','local_extension','10','false','50','true','Local extensions')`,
		`create table v_dialplan_details (domain_uuid text, dialplan_uuid text, dialplan_detail_uuid text primary key, dialplan_detail_tag text, dialplan_detail_type text, dialplan_detail_data text, dialplan_detail_break text, dialplan_detail_inline text, dialplan_detail_group text, dialplan_detail_order text)`,
		`insert into v_dialplan_details values ('d-1','dp-1','dd-1','condition','destination_number','^1000$','','false','0','0')`,
		`insert into v_dialplan_details values ('d-1','dp-1','dd-2','action','bridge','user/1000@${domain_name}',NULL,'false','0','1')`,
		`create table v_default_settings (default_setting_uuid text primary key, default_setting_category text, default_setting_subcategory text, default_setting_name text, default_setting_value text, default_setting_enabled text)`,
		`insert into v_default_settings values ('ds-1','domain','template','name','default','true')`,
		`create table users (username text)`, // non-v_ table must be ignored
		`insert into users values ('admin')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return path
}

func TestSQLiteSnapshotRoundTrip(t *testing.T) {
	dbPath := buildSQLiteFixture(t)
	out := t.TempDir()

	src, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if src.Backend() != BackendSQLite {
		t.Fatalf("backend = %s, want sqlite", src.Backend())
	}
	meta, err := Snapshot(src, dbPath, out)
	if err != nil {
		t.Fatal(err)
	}
	_ = src.Close()

	if meta.Version != "4.5.11" {
		t.Errorf("version = %q, want 4.5.11", meta.Version)
	}
	if meta.Domains != 1 {
		t.Errorf("domains = %d, want 1", meta.Domains)
	}
	wantTables := []string{"v_default_settings", "v_dialplan_details", "v_dialplans", "v_domains", "v_software"}
	if strings.Join(meta.Tables, ",") != strings.Join(wantTables, ",") {
		t.Errorf("tables = %v, want %v", meta.Tables, wantTables)
	}

	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	details := sd.Table("v_dialplan_details")
	if len(details) != 2 {
		t.Fatalf("v_dialplan_details rows = %d, want 2", len(details))
	}
	if got := details[1]["dialplan_detail_data"]; got != "user/1000@${domain_name}" {
		t.Errorf("detail data = %q", got)
	}
	if got := details[1]["dialplan_detail_break"]; got != "" {
		t.Errorf("NULL break should snapshot as empty string, got %q", got)
	}
	if got := details[0]["dialplan_detail_type"]; got != "destination_number" {
		t.Errorf("detail type = %q", got)
	}
	if _, err := os.Stat(filepath.Join(out, "meta.json")); err != nil {
		t.Errorf("meta.json: %v", err)
	}
}

func TestSQLiteDetectVersionNoTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`create table v_domains (domain_uuid text primary key, domain_name text)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	src, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	v, err := src.DetectVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v != "" {
		t.Errorf("want empty version when v_software absent, got %q", v)
	}
}

// ---------------------------------------------------------------------------
// pg_dump plain-text parser
// ---------------------------------------------------------------------------

const sampleDump = `--
-- PostgreSQL database dump
--

SET statement_timeout = 0;

CREATE TABLE public.v_domains (
    domain_uuid uuid NOT NULL,
    domain_name character varying(255),
    domain_enabled character varying(255),
    domain_description text
);

CREATE TABLE public.v_software (
    software_uuid uuid NOT NULL,
    software_version character varying(255)
);

CREATE TABLE public.users (
    username character varying(255)
);

COPY public.v_domains (domain_uuid, domain_name, domain_enabled, domain_description) FROM stdin;
d-1	pbx.example.com	true	\N
d-2	tabs\tand\\slashes.example.com	false	has\nnewline
\.

COPY public.v_software (software_uuid, software_version) FROM stdin;
s-1	5.6.4
\.

COPY public.users (username) FROM stdin;
admin
\.

--
-- PostgreSQL database dump complete
--
`

func TestPGDumpParse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fusionpbx.sql")
	if err := os.WriteFile(path, []byte(sampleDump), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	if src.Backend() != BackendPGDump {
		t.Fatalf("backend = %s, want pgdump", src.Backend())
	}

	tables, err := src.Tables()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tables, ",") != "v_domains,v_software" {
		t.Fatalf("tables = %v", tables)
	}

	domains, err := src.Rows("v_domains")
	if err != nil {
		t.Fatal(err)
	}
	if len(domains) != 2 {
		t.Fatalf("domains rows = %d, want 2", len(domains))
	}
	if domains[0]["domain_description"] != "" {
		t.Errorf(`\N should decode to empty, got %q`, domains[0]["domain_description"])
	}
	if got := domains[1]["domain_name"]; got != "tabs\tand\\slashes.example.com" {
		t.Errorf("escapes: %q", got)
	}
	if got := domains[1]["domain_description"]; got != "has\nnewline" {
		t.Errorf(`\n escape: %q`, got)
	}

	v, err := src.DetectVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v != "5.6.4" {
		t.Errorf("version = %q, want 5.6.4", v)
	}
}

func TestPGDumpSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fusionpbx.sql")
	if err := os.WriteFile(path, []byte(sampleDump), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	meta, err := Snapshot(src, path, out)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Backend != BackendPGDump || meta.Domains != 2 || meta.Version != "5.6.4" {
		t.Fatalf("meta = %+v", meta)
	}
	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(sd.Table("v_domains")) != 2 {
		t.Fatalf("snapshot round trip lost rows")
	}
}

func TestOpenRejectsArchiveDumps(t *testing.T) {
	custom := []byte("PGDMP\x01\x0e\x00\x00\x00junk")
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, f := range []struct {
		name string
		body []byte
	}{
		{"toc.dat", custom},
		{"4001.dat", []byte("\\.\n")},
		{"restore.sql", []byte("CREATE TABLE public.v_domains (\n    domain_uuid uuid NOT NULL\n);\n" +
			"COPY public.v_domains (domain_uuid) FROM '$$PATH$$/4001.dat';\n")},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(f.body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"custom": custom, "tar": archive.Bytes()} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(path)
		if err == nil || !strings.Contains(err.Error(), "pg_restore") {
			t.Errorf("%s format: want pg_restore guidance, got %v", name, err)
		}
	}
}

func TestOpenMissingFile(t *testing.T) {
	if _, err := Open("/nonexistent/fusionpbx.db"); err == nil {
		t.Fatal("want error for missing file")
	}
}

func TestRedactDSN(t *testing.T) {
	got := RedactDSN("postgres://fusion:secret@db.example.com:5432/fusionpbx")
	if strings.Contains(got, "secret") {
		t.Fatalf("password not redacted: %s", got)
	}
	if got != "postgres://fusion:***@db.example.com:5432/fusionpbx" {
		t.Fatalf("unexpected redaction: %s", got)
	}
	// A password containing '@' must still redact correctly.
	got = RedactDSN("postgres://fusion:p@ss:word@db.example.com/fusionpbx?sslmode=require")
	if got != "postgres://fusion:***@db.example.com/fusionpbx?sslmode=require" {
		t.Fatalf("unexpected redaction: %s", got)
	}
	for dsn, want := range map[string]string{
		"postgres://u@h/db?sslkey=/k&sslpassword=s3cret&sslmode=require": "postgres://u@h/db?sslkey=/k&sslpassword=***&sslmode=require",
		"postgres://u@h/db?pass%77ord=s3cret":                            "postgres://u@h/db?pass%77ord=***",
		"postgresql://u:s3cret@h/db?password=s3cret":                     "postgresql://u:***@h/db?password=***",
		"host=h password=s3://cret dbname=d":                             "host=h password=*** dbname=d",
		`host=h password=s3\ cret dbname=d`:                              "host=h password=*** dbname=d",
		"host=h sslkey=/k sslpassword='s3 cret'":                         "host=h sslkey=/k sslpassword=***",
	} {
		if got := RedactDSN(dsn); got != want {
			t.Errorf("RedactDSN(%q) = %q, want %q", dsn, got, want)
		}
	}
	// No password: unchanged.
	if got := RedactDSN("postgres://fusion@db.example.com/fusionpbx"); got != "postgres://fusion@db.example.com/fusionpbx" {
		t.Fatalf("unexpected redaction: %s", got)
	}
}
