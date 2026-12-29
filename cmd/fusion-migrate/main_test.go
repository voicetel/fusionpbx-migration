package main

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func fixtureDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fusionpbx.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		`create table v_software (software_version text)`,
		`insert into v_software values ('4.5.11')`,
		`create table v_domains (domain_uuid text, domain_name text, domain_enabled text)`,
		`insert into v_domains values ('d1','pbx.example.com','true')`,
		`create table v_extensions (extension_uuid text, domain_uuid text, extension text, password text, enabled text)`,
		`insert into v_extensions values ('e1','d1','1000','Strong-Pass-1','true')`,
		`create table v_xml_cdr (xml_cdr_uuid text, caller_id_number text)`,
		`insert into v_xml_cdr values ('c1','8025550102')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

func TestPipelineDryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	snap := filepath.Join(dir, "snapshot")
	ir := filepath.Join(dir, "ir.json")
	if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", snap}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(snap, "v_xml_cdr.json")); !os.IsNotExist(err) {
		t.Fatal("CDRs captured by default")
	}
	if err := cmdModel([]string{"--snapshot", snap, "--out", ir}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(ir)
	state := filepath.Join(dir, "state.json")
	runtimeOut := filepath.Join(dir, "runtime.json")
	if err := cmdMap([]string{"--ir", ir, "--state", state, "--runtime-out", runtimeOut,
		"--runtime-base-url", "https://fusion.example.com"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(ir)
	if string(before) != string(after) {
		t.Fatal("dry run rewrote the IR")
	}
	for _, p := range []string{state, runtimeOut} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("dry run wrote %s", p)
		}
	}
	if err := cmdReport([]string{"--ir", ir, "--out", filepath.Join(dir, "report.json")}); err != nil {
		t.Fatal(err)
	}
}

func TestMapExecuteGuards(t *testing.T) {
	dir := t.TempDir()
	ir := filepath.Join(dir, "ir.json")
	if err := os.WriteFile(ir, []byte(`{"domains":[{"uuid":"d1","name":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"https":       {"--ir", ir, "--execute", "--base-url", "http://api", "--account-sid", "AC1", "--runtime-base-url", "https://rt"},
		"runtime url": {"--ir", ir, "--execute", "--base-url", "https://api", "--account-sid", "AC1"},
		"overwrite":   {"--ir", ir, "--execute", "--base-url", "https://api", "--account-sid", "AC1", "--runtime-base-url", "https://rt", "--runtime-out", ir},
	}
	for name, args := range cases {
		if err := cmdMap(args); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestParseKeyValues(t *testing.T) {
	m, err := parseKeyValues("a=b, c=d", "x")
	if err != nil || m["a"] != "b" || m["c"] != "d" {
		t.Fatalf("%v %v", m, err)
	}
	if _, err := parseKeyValues("nokey", "x"); err == nil || !strings.Contains(err.Error(), "--x") {
		t.Errorf("malformed: %v", err)
	}
	if m, err := parseKeyValues("a = b,a=b", "x"); err != nil || len(m) != 1 || m["a"] != "b" {
		t.Errorf("same entry twice: %v %v", m, err)
	}
	if _, err := parseKeyValues("a=b,a=c", "x"); err == nil || !strings.Contains(err.Error(), "--x") {
		t.Errorf("two values for one key: %v", err)
	}
}

func TestMediaRequiresBucketRegionSnapshot(t *testing.T) {
	for name, args := range map[string][]string{
		"no bucket":   {"--ir", "ir.json", "--snapshot", "snap", "--region", "us-east-1"},
		"no region":   {"--ir", "ir.json", "--snapshot", "snap", "--bucket", "b"},
		"no snapshot": {"--ir", "ir.json", "--bucket", "b", "--region", "us-east-1"},
	} {
		if err := cmdMedia(args); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestDryRunNeverWritesGeneratedPasswords(t *testing.T) {
	dir := t.TempDir()
	snap, ir, state := filepath.Join(dir, "snapshot"), filepath.Join(dir, "ir.json"), filepath.Join(dir, "state.json")
	if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", snap}); err != nil {
		t.Fatal(err)
	}
	if err := cmdModel([]string{"--snapshot", snap, "--out", ir}); err != nil {
		t.Fatal(err)
	}
	if err := cmdMap([]string{"--ir", ir, "--state", state, "--generate-passwords", "all"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Error("the dry run wrote the ledger")
	}
	if err := cmdMap([]string{"--ir", ir, "--state", state, "--generate-passwords", "some"}); err == nil {
		t.Error("an unknown mode was accepted")
	}
}

func TestMissingLedgerIsRefused(t *testing.T) {
	dir := t.TempDir()
	ir, list := filepath.Join(dir, "ir.json"), filepath.Join(dir, "codes.csv")
	for path, text := range map[string]string{ir: `{"domains":[{"uuid":"d1","name":"x"}]}`, list: "earlier list"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("VOICEML_API_KEY", "key")
	common := []string{"--ir", ir, "--state", filepath.Join(dir, "typo.json"), "--base-url", "https://api.invalid", "--account-sid", "AC1"}
	for name, err := range map[string]error{
		"status":          cmdStatus(common),
		"codes":           cmdCodes(append(common, "--out", list, "--execute")),
		"codes (dry run)": cmdCodes(common),
	} {
		if err == nil || !strings.Contains(err.Error(), "--state") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if raw, _ := os.ReadFile(list); string(raw) != "earlier list" {
		t.Errorf("the list was overwritten: %q", raw)
	}
}

func TestMapRefusesAnotherAccountsLedgerBeforeSavingPasswords(t *testing.T) {
	dir := t.TempDir()
	ir := filepath.Join(dir, "ir.json")
	if err := os.WriteFile(ir, []byte(`{"domains":[{"uuid":"d1","name":"pbx.example.com"}],"extensions":[{"uuid":"e1","domain_uuid":"d1","extension":"1000","enabled":true}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state.json")
	before := []byte(`{"account_sid":"ACother","created":{}}`)
	if err := os.WriteFile(state, before, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOICEML_API_KEY", "key")
	err := cmdMap([]string{"--ir", ir, "--state", state, "--execute",
		"--base-url", "https://api.invalid", "--account-sid", "ACtest",
		"--runtime-base-url", "https://rt.invalid", "--generate-passwords", "all"})
	if err == nil || !strings.Contains(err.Error(), "belongs to account ACother") {
		t.Fatalf("err = %v", err)
	}
	after, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("another account's ledger was modified:\n got %s\nwant %s", after, before)
	}
}

// Flags after a stray argument would be ignored, so every command refuses one.
func TestStrayArgumentIsRefused(t *testing.T) {
	for name, cmd := range map[string]func([]string) error{
		"ingest": cmdIngest, "model": cmdModel, "map": cmdMap, "codes": cmdCodes, "devices": cmdDevices,
		"media": cmdMedia, "report": cmdReport, "status": cmdStatus, "teardown": cmdTeardown, "verify": cmdVerify,
	} {
		if err := cmd([]string{"false", "--execute"}); err == nil || !strings.Contains(err.Error(), `unexpected argument "false"`) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A dry run with --prune names what would go and leaves the ledger alone.
func TestMapPruneDryRun(t *testing.T) {
	dir := t.TempDir()
	ir, ledger := filepath.Join(dir, "ir.json"), filepath.Join(dir, "state.json")
	const state = `{"account_sid":"AC1","created":{
		"sip_domain:d1":{"kind":"sip_domain","sid":"SD1","path":"/SIP/Domains/SD1"},
		"credential:e1":{"kind":"credential","sid":"CR1","path":"/SIP/CredentialLists/CL1/Credentials/CR1"}}}`
	write := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(ledger, state)
	write(ir, `{"domains":[{"uuid":"d1","name":"x"}]}`)
	if err := cmdMap([]string{"--ir", ir, "--state", ledger, "--prune"}); err != nil {
		t.Fatal(err)
	}
	write(ir, `{"domains":[{"uuid":"d2","name":"y"}]}`)
	if err := cmdMap([]string{"--ir", ir, "--state", ledger, "--prune"}); err == nil || !strings.Contains(err.Error(), "none of the SIP domains") {
		t.Errorf("another site: %v", err)
	}
	if got, err := os.ReadFile(ledger); err != nil || string(got) != state {
		t.Errorf("the dry run changed the ledger: %s, %v", got, err)
	}
}

func TestIngestIncludeTableMustExist(t *testing.T) {
	dir := t.TempDir()
	snap := filepath.Join(dir, "snapshot")
	if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", snap, "--include-table", "v_xml_cdr"}); err != nil {
		t.Fatalf("existing include table refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(snap, "v_xml_cdr.json")); err != nil {
		t.Fatalf("included table not captured: %v", err)
	}
	if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", filepath.Join(dir, "typo"), "--include-table", "v_xml_crd"}); err == nil ||
		!strings.Contains(err.Error(), "--include-table") || !strings.Contains(err.Error(), "v_xml_crd") {
		t.Fatalf("unknown include table accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "typo", "meta.json")); !os.IsNotExist(err) {
		t.Error("snapshot was written despite a bad include table")
	}
}

func TestIngestExcludeTableMustExist(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"v_extensions", "v_ext*"} {
		snap := filepath.Join(dir, "snapshot")
		if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", snap, "--exclude-table", name}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(snap, "v_extensions.json")); !os.IsNotExist(err) {
			t.Errorf("%s: the table was captured", name)
		}
	}
	for _, name := range []string{"v_extension", "v_extn*"} {
		snap := filepath.Join(dir, "typo")
		if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", snap, "--exclude-table", "v_xml_cdr," + name}); err == nil ||
			!strings.Contains(err.Error(), "--exclude-table") || !strings.Contains(err.Error(), `"`+name+`"`) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(snap); !os.IsNotExist(err) {
			t.Errorf("%s: a snapshot was written", name)
		}
	}
}

func TestIngestRefusesSourceWithoutDomains(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "schema.sql")
	schema := "CREATE TABLE public.v_domains (\n    domain_uuid uuid NOT NULL,\n    domain_name text\n);\n"
	if err := os.WriteFile(dump, []byte(schema), 0o600); err != nil {
		t.Fatal(err)
	}
	err := cmdIngest([]string{"--source", dump, "--out", filepath.Join(dir, "snap")})
	if err == nil || !strings.Contains(err.Error(), "no FusionPBX domain") {
		t.Fatalf("a schema-only dump must be refused, got %v", err)
	}
}

// A new IR has none of the URLs that media wrote into the one it replaces.
func TestModelWarnsAboutLostAudioURLs(t *testing.T) {
	dir := t.TempDir()
	snap, ir := filepath.Join(dir, "snap"), filepath.Join(dir, "ir.json")
	if err := cmdIngest([]string{"--source", fixtureDB(t), "--out", snap}); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = w
		err = cmdModel([]string{"--snapshot", snap, "--out", ir})
		os.Stdout = stdout
		_ = w.Close()
		out, readErr := io.ReadAll(r)
		if err != nil || readErr != nil {
			t.Fatal(err, readErr)
		}
		return string(out)
	}
	if out := run(); strings.Contains(out, "WARNING") {
		t.Errorf("no IR before: %s", out)
	}
	if out := run(); strings.Contains(out, "WARNING") {
		t.Errorf("nothing was uploaded: %s", out)
	}
	uploaded := `{"voicemail_greetings":[{"migrated_url":"https://m/g"}],
		"voicemails":[{"name_url":"https://m/n","messages":[{"migrated_url":"https://m/m","intro_url":"https://m/i"},{}]}],
		"recordings":[{"migrated_url":"https://m/r"},{}]}`
	if err := os.WriteFile(ir, []byte(uploaded), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := run(); !strings.Contains(out, "URLs of 5 uploaded audio file(s)") {
		t.Errorf("want a warning about 5 files: %s", out)
	}
}

func TestOutputsDoNotReplaceInputs(t *testing.T) {
	dir := t.TempDir()
	ir, state := filepath.Join(dir, "ir.json"), filepath.Join(dir, "state.json")
	snap, suite := filepath.Join(dir, "snap"), filepath.Join(dir, "suite")
	link, irLink := filepath.Join(t.TempDir(), "dir"), filepath.Join(t.TempDir(), "ir.json")
	if err := errors.Join(os.Mkdir(snap, 0o700), os.MkdirAll(filepath.Join(suite, "cases"), 0o700), os.Symlink(dir, link), os.Symlink(ir, irLink)); err != nil {
		t.Fatal(err)
	}
	content := map[string]string{
		ir:                                      `{"domains":[{"uuid":"d1","name":"x"}]}`,
		state:                                   `{"account_sid":"AC1","created":{}}`,
		filepath.Join(snap, "meta.json"):        `{"tables":["v_domains"]}`,
		filepath.Join(snap, "v_domains.json"):   `[{"domain_uuid":"d1","domain_name":"x"}]`,
		filepath.Join(suite, "ir.json"):         `{"domains":[{"uuid":"d1","name":"x"}]}`,
		filepath.Join(suite, "cases", "a.json"): `{"call":{"domain_uuid":"d1","destination":"1"},"steps":[{"endpoint":"voice"}]}`,
	}
	for path, text := range content {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tenant := []string{"--ir", ir, "--execute", "--base-url", "https://127.0.0.1:1", "--account-sid", "AC1", "--runtime-base-url", "https://rt"}
	t.Setenv("VOICEML_API_KEY", "k")
	for name, tc := range map[string]struct {
		run  func([]string) error
		args []string
	}{
		"runtime document over the ledger": {cmdMap, append(tenant[:len(tenant):len(tenant)], "--state", state, "--runtime-out", dir+"/./state.json")},
		"runtime document over the IR":     {cmdMap, append(tenant[:len(tenant):len(tenant)], "--state", state, "--runtime-out", ir)},
		"ledger over the IR":               {cmdMap, append(tenant[:len(tenant):len(tenant)], "--state", ir)},
		"report over the IR":               {cmdReport, []string{"--ir", ir, "--out", ir}},
		"report over the ledger":           {cmdReport, []string{"--ir", ir, "--state", state, "--out", state}},
		"status over the IR":               {cmdStatus, []string{"--ir", ir, "--state", state, "--json", ir}},
		"status over the ledger":           {cmdStatus, []string{"--ir", ir, "--state", state, "--json", state}},
		"codes over the ledger":            {cmdCodes, []string{"--ir", ir, "--state", state, "--out", state}},
		"codes' ledger over the IR":        {cmdCodes, []string{"--ir", ir, "--state", ir}},
		"devices' ledger over the IR":      {cmdDevices, []string{"--ir", ir, "--state", ir}},

		"runtime document through a link to the directory": {cmdMap, append(tenant[:len(tenant):len(tenant)], "--state", state, "--runtime-out", filepath.Join(link, "state.json"))},
		"report through a link to the directory":           {cmdReport, []string{"--ir", ir, "--out", filepath.Join(link, "ir.json")}},
		"report over the IR that a link names":             {cmdReport, []string{"--ir", irLink, "--out", ir}},

		"IR over a table":        {cmdModel, []string{"--snapshot", snap, "--out", filepath.Join(snap, "v_domains.json")}},
		"IR over meta.json":      {cmdModel, []string{"--snapshot", snap, "--out", filepath.Join(link, "snap", "meta.json")}},
		"result over the suite":  {cmdVerify, []string{"--suite", suite, "--json", filepath.Join(suite, "ir.json")}},
		"result over a case":     {cmdVerify, []string{"--suite", suite, "--update", "--json", filepath.Join(suite, "cases", "a.json")}},
		"result among the cases": {cmdVerify, []string{"--suite", suite, "--json", filepath.Join(suite, "cases", "result.json")}},
	} {
		if err := tc.run(tc.args); err == nil || !strings.Contains(err.Error(), "would be overwritten") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for path, text := range content {
		if got, err := os.ReadFile(path); err != nil || string(got) != text {
			t.Errorf("%s changed: %s %v", path, got, err)
		}
	}
	// A new file next to the tables is fine, also the second time.
	for range 2 {
		if err := cmdModel([]string{"--snapshot", snap, "--out", filepath.Join(snap, "ir.json")}); err != nil {
			t.Error(err)
		}
	}
}
