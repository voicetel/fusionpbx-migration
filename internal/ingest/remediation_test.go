package ingest

import (
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const policyDump = `CREATE TABLE public.v_domains (
	domain_uuid uuid NOT NULL,
	domain_name text
);
CREATE TABLE public.v_xml_cdr (
	xml_cdr_uuid uuid NOT NULL,
	caller_id_number text
);
CREATE TABLE public.v_recordings (
	recording_uuid uuid NOT NULL,
	recording_name text,
	recording_base64 text
);
COPY public.v_domains (domain_uuid, domain_name) FROM stdin;
d-1	pbx.example.com
\.
COPY public.v_xml_cdr (xml_cdr_uuid, caller_id_number) FROM stdin;
c-1	8025550102
c-2	2165550101
c-3	2165550105
\.
COPY public.v_recordings (recording_uuid, recording_name, recording_base64) FROM stdin;
r-1	greeting	` + "BIGBLOB" + `
\.
`

func writeDump(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dump.sql")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPGDumpPolicyCountsExcludedTablesAndDropsBase64(t *testing.T) {
	// A multi-megabyte row (beyond the old 16 MiB-capped scanner's comfort
	// zone in spirit) must stream without error.
	big := strings.Replace(policyDump, "BIGBLOB", strings.Repeat("A", 3<<20), 1)
	src, err := Open(writeDump(t, big))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	meta, err := Snapshot(src, "dump.sql", out)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Skipped["v_xml_cdr"] != 3 {
		t.Errorf("skipped = %v, want v_xml_cdr=3", meta.Skipped)
	}
	for _, tb := range meta.Tables {
		if tb == "v_xml_cdr" {
			t.Error("CDR rows were captured")
		}
	}
	if _, err := os.Stat(filepath.Join(out, "v_xml_cdr.json")); !os.IsNotExist(err) {
		t.Error("v_xml_cdr.json written")
	}
	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	rec := sd.Table("v_recordings")
	if len(rec) != 1 || rec[0]["recording_name"] != "greeting" {
		t.Fatalf("recordings = %v", rec)
	}
	// recording_base64 is in the media set now: its bytes are extracted to a
	// file and the column carries the relative path, never the base64.
	path := rec[0]["recording_base64"]
	if path == "" || strings.HasPrefix(path, "media/v_recordings/") == false {
		t.Errorf("recording_base64 not extracted to a media path: %q", path)
	}
	if strings.Contains(path, "AAAA") || strings.Contains(path, "==") {
		t.Errorf("recording_base64 still holds base64, not a path: %q", path)
	}

	// The snapshot carries credentials: private directory and files.
	if st, _ := os.Stat(out); st.Mode().Perm() != 0o700 {
		t.Errorf("snapshot dir mode = %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Join(out, "v_domains.json")); st.Mode().Perm() != 0o600 {
		t.Errorf("table file mode = %v", st.Mode().Perm())
	}
}

// Private data that the migration does not use stays out of the snapshot.
func TestDefaultPolicyLeavesOutPrivateTables(t *testing.T) {
	for _, table := range []string{"v_users", "v_user_passkeys", "v_databases", "v_settings", "v_messages", "v_message_media", "v_contact_phones"} {
		if DefaultPolicy().Captures(table) {
			t.Errorf("%s is captured", table)
		}
	}
	for _, table := range []string{"v_domain_settings", "v_default_settings", "v_device_settings"} {
		if !DefaultPolicy().Captures(table) {
			t.Errorf("%s is not captured", table)
		}
	}
}

func TestPolicyIncludeOverride(t *testing.T) {
	src, err := OpenWithPolicy(writeDump(t, policyDump), Policy{Exclude: DefaultExclude, Include: []string{"v_xml_cdr"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	rows, err := src.Rows("v_xml_cdr")
	if err != nil || len(rows) != 3 {
		t.Fatalf("included CDR rows = %d, %v", len(rows), err)
	}
}

func TestPGDumpRejectsInsertsAndTruncation(t *testing.T) {
	ins := "CREATE TABLE public.v_domains (\n\tdomain_uuid uuid\n);\nINSERT INTO public.v_domains VALUES ('d-1');\n"
	if _, err := Open(writeDump(t, ins)); err == nil || !strings.Contains(err.Error(), "--inserts") {
		t.Fatalf("INSERT dump: %v", err)
	}
	trunc := strings.TrimSuffix(policyDump, "\\.\n")
	if _, err := Open(writeDump(t, trunc)); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("truncated dump: %v", err)
	}
}

// A dump that ends between two COPY blocks, or in the header of one, has
// lost tables too. pg_dump's closing comment tells.
func TestPGDumpRejectsCutBetweenTables(t *testing.T) {
	const start, end = "--\n-- PostgreSQL database dump\n--\n\n", "--\n-- PostgreSQL database dump complete\n--\n\n"
	// The comments mean nothing in a row.
	body := strings.Replace(policyDump, "d-1\tpbx", "-- PostgreSQL database dump complete\tpbx", 1)
	last := strings.Index(body, "COPY public.v_recordings")

	for name, dump := range map[string]string{
		"whole":            start + body + end,
		"CRLF":             strings.ReplaceAll(start+body+end, "\n", "\r\n"),
		"two databases":    start + end + start + body + end,
		"without comments": body,
	} {
		src, err := Open(writeDump(t, dump))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		_ = src.Close()
	}
	for name, dump := range map[string]string{
		"between tables":     start + body[:last],
		"in a COPY header":   start + body[:last+30],
		"in the second dump": start + end + start + body[:last],
		"comment in a row":   start + "COPY public.audit_log (msg) FROM stdin;\n-- PostgreSQL database dump complete\n\\.\n" + body[:last],
	} {
		if _, err := Open(writeDump(t, dump)); err == nil || !strings.Contains(err.Error(), "truncated") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSQLiteOpenedReadOnly(t *testing.T) {
	dbPath := buildSQLiteFixture(t)
	src, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	db := src.(*sqliteSource).db
	if _, err := db.Exec(`insert into v_domains (domain_uuid) values ('x')`); err == nil {
		t.Fatal("ingest connection can write to the source database")
	}
	// And the file is untouched.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	var n int
	if err := raw.QueryRow(`select count(*) from v_domains`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("domains = %d %v", n, err)
	}
}

func TestIsPostgresDSNAndKeyValueRedaction(t *testing.T) {
	for dsn, want := range map[string]bool{
		"postgres://u:p@h/db":                  true,
		"host=db.example.com dbname=fusionpbx": true,
		"dbname=fusionpbx user=fusionpbx":      true,
		"/var/backups/fusionpbx.sql":           false,
		"fusionpbx.db":                         false,
		"weird=name.sql":                       false,
	} {
		if got := IsPostgresDSN(dsn); got != want {
			t.Errorf("IsPostgresDSN(%q) = %v", dsn, got)
		}
	}
	got := RedactDSN("host=h dbname=fusionpbx user=fusionpbx password='s3cr et'")
	if strings.Contains(got, "s3cr") {
		t.Errorf("key=value password leaked: %s", got)
	}
	got = RedactDSN("postgres://u@h/db?sslmode=require&password=hunter2")
	if strings.Contains(got, "hunter2") {
		t.Errorf("query password leaked: %s", got)
	}
}

func TestVoicemailMediaExtractedToFiles(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString([]byte("RIFF\x24\x00\x00\x00WAVEfmt "))
	dump := `CREATE TABLE public.v_voicemails (
	voicemail_uuid uuid NOT NULL,
	domain_uuid uuid,
	voicemail_id text
);
CREATE TABLE public.v_voicemail_messages (
	voicemail_message_uuid uuid NOT NULL,
	voicemail_uuid uuid,
	caller_id_number text,
	message_base64 text
);
CREATE TABLE public.v_voicemail_greetings (
	greeting_id uuid NOT NULL,
	domain_uuid uuid,
	greeting_filename text,
	greeting_base64 text
);
COPY public.v_voicemails (voicemail_uuid, domain_uuid, voicemail_id) FROM stdin;
v1	d1	1000
\.
COPY public.v_voicemail_messages (voicemail_message_uuid, voicemail_uuid, caller_id_number, message_base64) FROM stdin;
m1	v1	+12165550101	` + wav + `
\.
COPY public.v_voicemail_greetings (greeting_id, domain_uuid, greeting_filename, greeting_base64) FROM stdin;
g1	d1	greeting.wav	` + wav + `
\.
`
	src, err := Open(writeDump(t, dump))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	meta, err := Snapshot(src, "dump.sql", out)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Skipped["v_voicemail_messages"] != 0 {
		t.Fatal("voicemail messages were excluded by the default policy")
	}

	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	msg := sd.Table("v_voicemail_messages")
	if len(msg) != 1 {
		t.Fatalf("messages = %v", msg)
	}
	path := msg[0]["message_base64"]
	if path == "" || strings.Contains(path, "RIFF") || strings.HasSuffix(path, "==") {
		t.Fatalf("message_base64 not replaced by a media path: %q", path)
	}
	if !strings.HasPrefix(path, "media/v_voicemail_messages/") || !strings.HasSuffix(path, ".wav") {
		t.Errorf("media path shape = %q", path)
	}
	b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read extracted media: %v", err)
	}
	if string(b) != "RIFF\x24\x00\x00\x00WAVEfmt " {
		t.Errorf("extracted bytes = %q", b)
	}

	gr := sd.Table("v_voicemail_greetings")
	if len(gr) != 1 || !strings.HasSuffix(gr[0]["greeting_base64"], ".wav") {
		t.Errorf("greetings = %v", gr)
	}
	if gr[0]["greeting_filename"] != "greeting.wav" {
		t.Errorf("greeting filename = %q", gr[0]["greeting_filename"])
	}
}

func TestRecordingAndMailboxNameExtracted(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString([]byte("RIFF\x24\x00\x00\x00WAVEfmt "))
	dump := `CREATE TABLE public.v_recordings (
	recording_uuid uuid NOT NULL,
	recording_name text,
	recording_base64 text
);
CREATE TABLE public.v_voicemails (
	voicemail_uuid uuid NOT NULL,
	voicemail_id text,
	voicemail_name_base64 text
);
COPY public.v_recordings (recording_uuid, recording_name, recording_base64) FROM stdin;
r1	announcement	` + wav + `
\.
COPY public.v_voicemails (voicemail_uuid, voicemail_id, voicemail_name_base64) FROM stdin;
v1	1000	` + wav + `
\.
`
	src, err := Open(writeDump(t, dump))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	if _, err := Snapshot(src, "dump.sql", out); err != nil {
		t.Fatal(err)
	}
	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	rec := sd.Table("v_recordings")
	if len(rec) != 1 || !strings.HasPrefix(rec[0]["recording_base64"], "media/v_recordings/") {
		t.Errorf("recording_base64 not extracted to a media path: %v", rec)
	}
	vm := sd.Table("v_voicemails")
	if len(vm) != 1 || !strings.HasPrefix(vm[0]["voicemail_name_base64"], "media/v_voicemails/") {
		t.Errorf("voicemail_name_base64 not extracted to a media path: %v", vm)
	}
}

func TestPGDumpSkipsNonVCopyRowsWithoutParsingSQL(t *testing.T) {
	dump := `CREATE TABLE public.v_domains (
	domain_uuid uuid NOT NULL,
	domain_name text
);
CREATE TABLE public.audit_log (
	entry text
);
COPY public.audit_log (entry) FROM stdin;
INSERT INTO public.v_domains VALUES ('injected');
CREATE TABLE public.v_domains (
COPY public.v_domains FROM stdin;
not a table copy
\.
COPY public.v_domains (domain_uuid, domain_name) FROM stdin;
d-1	pbx.example.com
\.
`
	src, err := Open(writeDump(t, dump))
	if err != nil {
		t.Fatalf("non-v_ COPY rows were parsed as SQL: %v", err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	meta, err := Snapshot(src, "dump.sql", out)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := meta.Skipped["audit_log"]; ok {
		t.Errorf("non-v_ table leaked into skipped counts: %v", meta.Skipped)
	}
	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	domains := sd.Table("v_domains")
	if len(domains) != 1 || domains[0]["domain_uuid"] != "d-1" || domains[0]["domain_name"] != "pbx.example.com" {
		t.Fatalf("domains = %v", domains)
	}
}

func TestPGDumpSkipsUnrecognizedCopyAndGuardsShortInsert(t *testing.T) {
	// A COPY header whose table cannot be parsed still swallows its rows.
	dump := "CREATE TABLE public.v_domains (\n\tdomain_uuid uuid\n);\n" +
		"COPY \"weird-name\" (x) FROM stdin;\nINSERT INTO public.v_domains VALUES ('x');\n\\.\n" +
		"INSERT INTO \n"
	src, err := Open(writeDump(t, dump))
	if err != nil {
		t.Fatalf("unrecognized COPY block / short INSERT line: %v", err)
	}
	_ = src.Close()

	// A truncated skipped block is still reported as a truncated dump.
	_, err = Open(writeDump(t, "COPY public.audit_log (msg) FROM stdin;\nhello\n"))
	if err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("truncated non-v_ COPY: %v", err)
	}
}

// TestPGDumpBooleanColumnsConvertTF: FusionPBX master declares its flag
// columns boolean, whose pg_dump COPY values are t/f. With the CREATE TABLE
// types known, those columns must come out as true/false so enabled flags
// work and directory variables read ^true$ (task #51).
func TestPGDumpBooleanColumnsConvertTF(t *testing.T) {
	dump := `CREATE TABLE public.v_domains (
	domain_uuid uuid NOT NULL,
	domain_name text,
	domain_enabled boolean DEFAULT true
);
CREATE TABLE public.v_extensions (
	extension_uuid uuid NOT NULL,
	domain_uuid uuid,
	extension character varying(40) NOT NULL,
	"enabled" boolean DEFAULT true,
	do_not_disturb boolean DEFAULT false,
	follow_me_enabled boolean,
	caller_id_name character varying(80)
);
COPY public.v_domains (domain_uuid, domain_name, domain_enabled) FROM stdin;
d1	example.com	t
\.
COPY public.v_extensions (extension_uuid, domain_uuid, extension, "enabled", do_not_disturb, follow_me_enabled, caller_id_name) FROM stdin;
e1	d1	1000	t	f	t	Alice
e2	d1	1001	t	t	f	Bob
\.
`
	src, err := Open(writeDump(t, dump))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	if _, err := Snapshot(src, "dump.sql", out); err != nil {
		t.Fatal(err)
	}
	sd, err := LoadSnapshot(out)
	if err != nil {
		t.Fatal(err)
	}
	dom := sd.Table("v_domains")
	if len(dom) != 1 || dom[0]["domain_enabled"] != "true" {
		t.Fatalf("domain_enabled should read true, got %q", dom)
	}
	ext := sd.Table("v_extensions")
	if len(ext) != 2 {
		t.Fatalf("extensions = %v", ext)
	}
	// Quoted and unquoted boolean columns alike; NULL-free rows only here.
	for i, want := range []map[string]string{
		{"enabled": "true", "do_not_disturb": "false", "follow_me_enabled": "true"},
		{"enabled": "true", "do_not_disturb": "true", "follow_me_enabled": "false"},
	} {
		for col, wantVal := range want {
			if ext[i][col] != wantVal {
				t.Errorf("extension %d column %s = %q, want %q", i, col, ext[i][col], wantVal)
			}
		}
	}
	if ext[0]["caller_id_name"] != "Alice" {
		t.Errorf("text columns untouched: %q", ext[0]["caller_id_name"])
	}
}

// failingSource stops a snapshot at its last table.
type failingSource struct{ Source }

func (f failingSource) Rows(table string) ([]map[string]string, error) {
	if table == "v_recordings" {
		return nil, os.ErrDeadlineExceeded
	}
	return f.Source.Rows(table)
}

func TestSnapshotAfterStoppedRun(t *testing.T) {
	audio := "RIFF" + strings.Repeat("a", 500)
	src, err := Open(writeDump(t, strings.Replace(policyDump, "BIGBLOB", base64.StdEncoding.EncodeToString([]byte(audio)), 1)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out := t.TempDir()
	if _, err := Snapshot(src, "dump.sql", out); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(out, mediaDir, "v_recordings", "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("audio files = %v, %v", files, err)
	}
	if err := os.Truncate(files[0], 100); err != nil {
		t.Fatal(err)
	}
	if _, err := Snapshot(failingSource{src}, "dump.sql", out); err == nil {
		t.Fatal("the source did not fail")
	}
	if _, err := LoadSnapshot(out); err == nil {
		t.Error("an unfinished snapshot was loaded")
	}

	if src, err = Open(writeDump(t, strings.Replace(policyDump, "BIGBLOB", base64.StdEncoding.EncodeToString([]byte(audio)), 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := Snapshot(src, "dump.sql", out); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(files[0]); err != nil || string(got) != audio {
		t.Errorf("audio has %d bytes, want %d (%v)", len(got), len(audio), err)
	}
}
