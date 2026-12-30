// Command fusion-migrate is the migration assistant CLI.
//
// Pipeline: ingest → model → map → report (see PLAN.md).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"fusionpbx-migration/internal/ingest"
	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/media"
	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/report"
	"fusionpbx-migration/internal/verify"
	"fusionpbx-migration/internal/version"
)

const usage = `fusion-migrate — FusionPBX → VoiceML migration assistant

Usage:
  fusion-migrate ingest  --source <dsn|file> --out <dir>     snapshot the v_* configuration tables to JSON
  fusion-migrate model   --snapshot <dir> --out <ir.json>    build the normalized IR
  fusion-migrate map     --ir <ir.json> --state <state.json> provision VoiceML resources
  fusion-migrate codes   --ir <ir.json> --state <state.json> --out <codes.csv>  create app provision codes
  fusion-migrate devices --ir <ir.json> --state <state.json> --apps-url <url>  import the desk phones
  fusion-migrate media   --ir <ir.json> --snapshot <dir>     upload extracted audio (voicemail, recordings) to S3
  fusion-migrate report  --ir <ir.json> [--out report.json]  migration report
  fusion-migrate status  --ir <ir.json> --state <state.json> show which extensions have registered
  fusion-migrate teardown --state <state.json>               undo what map and codes created
  fusion-migrate verify  --suite <dir> [--update]            replay call scenarios against the runtime
  fusion-migrate version                                     print the version

--source accepts a PostgreSQL DSN (postgres://… or "host=… dbname=…"; keep
the password in PGPASSWORD or ~/.pgpass, not on the command line), a SQLite
.db file, or a plain-text pg_dump .sql file. The backend is detected
automatically. History, logs, media blobs and portal-credential tables
(CDRs, fax, mail queues, v_users, …) are counted but not captured; voicemail
message and greeting audio is extracted to files instead of inlined — see
--include-table and the media command. Snapshots, the IR and the state
ledger hold SIP credentials: they are written 0600 and must not be committed
or shared.

map runs as a DRY RUN by default: it prints the ordered provisioning plan and
writes nothing anywhere. Pass --execute with --base-url (https),
--account-sid, --runtime-base-url (https) and an API key (--api-key-file or
$VOICEML_API_KEY) to provision for real; it then writes the state ledger
after every created resource and the fusion-runtime document to
--runtime-out. That document has no passwords, but it holds the PINs callers
enter (voicemail, conference, call flow): keep it private as well. What earlier
runs created and the plan no longer has is listed and stays, unless --prune is
given; phone numbers and what was on the tenant before are never pruned.

codes creates a single-use code per migrated extension that signs a VoiceML
app (browser, mobile, desktop) in, and writes the list to hand out (.csv or
.json, 0600). It is a dry run without --execute. Codes expire after 30 days:
run it close to the cutover. A re-run creates codes only where none is valid;
--renew replaces them, --extension limits the run.

devices imports the FusionPBX desk phones with their lines, keys and settings
into VoiceML Apps, which serves them the same vendor templates. Run it after
map --execute. It is a dry run without --execute and can be repeated.

media uploads the extracted audio (voicemail messages and greetings, the
recording library, mailbox names) to an S3 bucket and records each file's URL
(migrated_url) in the IR, so the runtime can <Play> greetings and messages.
It needs --bucket, --region and the snapshot directory the audio was
extracted into. FusionPBX keeps recordings and voicemail in files unless told
otherwise: --recordings and --voicemail name copies of its recordings and
storage/voicemail directories.

status only reads: it lists the SIP registrations of the migrated extensions.
--require fails the command when a named extension is not registered, --watch
repeats until nothing is missing.

teardown restores the voice routing of the phone numbers and deletes the
resources recorded in the state ledger, and only those. Resources that were on
the tenant before the migration are kept unless --include-adopted is given. It
is a dry run without --execute.

verify replays a scenario suite (<suite>/ir.json + <suite>/cases/*.json)
against the fusion-runtime interpreter and compares the emitted TwiML
byte-for-byte. --update rewrites each case's expect from the observed output
(review the diff before committing). Exit status is 1 on any mismatch.

See PLAN.md for the phase plan and docs/mapping-matrix.md for feature coverage.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "ingest":
		if err := cmdIngest(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "model":
		if err := cmdModel(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "map":
		if err := cmdMap(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "codes":
		if err := cmdCodes(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "devices":
		if err := cmdDevices(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "media":
		if err := cmdMedia(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "report":
		if err := cmdReport(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "status":
		if err := cmdStatus(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "teardown":
		if err := cmdTeardown(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "verify":
		if err := cmdVerify(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	case "version", "-version", "--version":
		fmt.Println("fusion-migrate", version.String())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

// parseArgs parses a command's flags and refuses other arguments. Parsing stops
// at the first of those, and the flags after it would be lost without a word.
func parseArgs(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s: unexpected argument %q (write --flag=false to turn a flag off, and lists without spaces)", fs.Name(), fs.Arg(0))
	}
	return nil
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "fusion-migrate: %v\n", err)
	os.Exit(1)
}

func cmdIngest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	source := fs.String("source", "", "PostgreSQL DSN, SQLite .db file, or plain pg_dump .sql file")
	out := fs.String("out", "snapshot", "output directory for table JSON + meta.json (created 0700)")
	include := fs.String("include-table", "", "comma-separated tables to capture despite the default exclusions (e.g. v_xml_cdr)")
	exclude := fs.String("exclude-table", "", "comma-separated extra tables (or prefix*) to count but not capture")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *source == "" {
		return fmt.Errorf("ingest: --source is required\n\n%s", usage)
	}

	policy := ingest.DefaultPolicy()
	policy.Include = splitList(*include)
	excluded := splitList(*exclude)
	policy.Exclude = append(policy.Exclude, excluded...)
	src, err := ingest.OpenWithPolicy(*source, policy)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	if err := checkTableFlags(src, policy.Include, excluded); err != nil {
		return err
	}

	desc := *source
	if ingest.IsPostgresDSN(desc) {
		desc = ingest.RedactDSN(desc)
	}
	meta, err := ingest.Snapshot(src, desc, *out)
	if err != nil {
		return err
	}

	ver := meta.Version
	if ver == "" {
		ver = "(not recorded — v_software row absent)"
	}
	fmt.Printf("ingest: %s backend, FusionPBX %s, %d domains\n", meta.Backend, ver, meta.Domains)
	fmt.Printf("ingest: %d tables → %s (+ meta.json)\n", len(meta.Tables), *out)
	if len(meta.Tables) > 0 {
		fmt.Printf("ingest: tables: %s\n", strings.Join(meta.Tables, ", "))
	}
	if len(meta.Skipped) > 0 {
		skipped := make([]string, 0, len(meta.Skipped))
		for t, n := range meta.Skipped {
			skipped = append(skipped, fmt.Sprintf("%s(%d)", t, n))
		}
		sort.Strings(skipped)
		fmt.Printf("ingest: counted but not captured (policy): %s\n", strings.Join(skipped, ", "))
	}
	if len(meta.Unreadable) > 0 {
		fmt.Printf("ingest: not captured (policy) and not counted, the database login may not read them: %s\n", strings.Join(meta.Unreadable, ", "))
	}
	for _, m := range meta.DamagedMedia {
		fmt.Printf("ingest: WARNING: audio left out, it is not valid base64: %s\n", m)
	}
	if len(meta.DroppedMedia) > 0 {
		fmt.Printf("ingest: WARNING: left out, columns with files that this version does not know: %s\n", strings.Join(meta.DroppedMedia, ", "))
	}
	if len(meta.MissingMedia) > 0 {
		fmt.Printf("ingest: WARNING: the database has no such audio columns: %s\n", strings.Join(meta.MissingMedia, ", "))
	}
	fmt.Printf("ingest: the snapshot contains SIP credentials — keep %s private and delete it after cutover\n", *out)
	if meta.Domains == 0 {
		return fmt.Errorf("ingest: the source has no FusionPBX domain, so there is nothing to migrate — " +
			"is it a schema-only dump, a dump of some tables, or another database?")
	}
	return nil
}

// checkTableFlags refuses names that match no table of the source. A misspelled
// one would leave out what was asked for, or capture what was to be left out.
func checkTableFlags(src ingest.Source, include, exclude []string) error {
	tables, err := src.Tables()
	if err != nil {
		return err
	}
	for _, name := range include {
		if !slices.Contains(tables, name) {
			return fmt.Errorf("ingest: --include-table: no table %q in the source", name)
		}
	}
	for _, name := range exclude {
		only := ingest.Policy{Exclude: []string{name}}
		if !slices.ContainsFunc(tables, func(t string) bool { return !only.Captures(t) }) {
			return fmt.Errorf("ingest: --exclude-table: no table %q in the source", name)
		}
	}
	return nil
}

func cmdModel(args []string) error {
	fs := flag.NewFlagSet("model", flag.ContinueOnError)
	snapshot := fs.String("snapshot", "", "snapshot directory written by ingest")
	out := fs.String("out", "ir.json", "output IR JSON path")
	only := fs.String("domain", "", "comma-separated FusionPBX domains to keep (default: all); one IR per VoiceML account")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *snapshot == "" {
		return fmt.Errorf("model: --snapshot is required\n\n%s", usage)
	}

	if err := keepFiles("model", "--out", *out, "--snapshot", *snapshot, "meta.json", "v_*.json"); err != nil {
		return err
	}

	sd, err := ingest.LoadSnapshot(*snapshot)
	if err != nil {
		return err
	}
	cfg, err := model.Build(sd)
	if err != nil {
		return err
	}
	all := len(cfg.Domains)
	if names := splitList(*only); len(names) > 0 {
		if cfg, err = model.SelectDomains(cfg, names); err != nil {
			return fmt.Errorf("model: --domain: %w", err)
		}
	}
	lost := 0 // audio whose URL only the replaced IR has
	if old, err := model.Load(*out); err == nil {
		lost = uploadedAudio(old)
	}
	if err := model.Save(*out, cfg); err != nil {
		return err
	}

	ver := cfg.Meta.FusionVersion
	if ver == "" {
		ver = "(not recorded)"
	}
	baseline := "OUT OF RANGE — verify the install before trusting this IR"
	if cfg.Meta.BaselineOK {
		baseline = "within the supported range, 4.5.11 to master"
	}
	fmt.Printf("model: FusionPBX %s (%s)\n", ver, baseline)
	fmt.Printf("model: %d domains, %d extensions, %d dialplans (%d time conditions)\n",
		len(cfg.Domains), len(cfg.Extensions), len(cfg.Dialplans), len(cfg.TimeConds))
	fmt.Printf("model: %d IVR menus, %d ring groups, %d call flows, %d queues, %d conferences\n",
		len(cfg.IVRMenus), len(cfg.RingGroups), len(cfg.CallFlows), len(cfg.Queues), len(cfg.Conferences))
	fmt.Printf("model: %d gateways, %d voicemails, %d recordings, %d follow-me, %d call blocks\n",
		len(cfg.Gateways), len(cfg.Voicemails), len(cfg.Recordings), len(cfg.FollowMes), len(cfg.CallBlocks))
	fmt.Printf("model: %d MOH playlists, %d PIN numbers, %d ACLs, %d unmapped rows/tables\n",
		len(cfg.MusicOnHold), len(cfg.PINNumbers), len(cfg.ACLs), len(cfg.Unmapped))
	if len(cfg.Domains) > 1 {
		fmt.Println("model: NOTE: these domains go to one VoiceML account together; if they are different customers, build one IR for each with --domain")
	} else if all > 1 {
		fmt.Printf("model: 1 of %d domains; use a separate --state file and fusion-runtime for each\n", all)
	}
	fmt.Printf("model: IR written to %s\n", *out)
	if lost > 0 {
		fmt.Printf("model: WARNING: the IR it replaces had the URLs of %d uploaded audio file(s), the new one has none: run media again, with the options of the first time, before map; without it greetings, recordings and migrated messages do not play\n", lost)
	}
	return nil
}

// uploadedAudio counts the audio of an IR that media gave a URL.
func uploadedAudio(cfg *model.Config) int {
	n := 0
	count := func(url string) {
		if url != "" {
			n++
		}
	}
	for _, g := range cfg.VoicemailGreetings {
		count(g.MigratedURL)
	}
	for _, box := range cfg.Voicemails {
		count(box.NameURL)
		for _, m := range box.Messages {
			count(m.MigratedURL)
			count(m.IntroURL)
		}
	}
	for _, r := range cfg.Recordings {
		count(r.MigratedURL)
	}
	return n
}

func cmdMedia(args []string) error {
	fs := flag.NewFlagSet("media", flag.ContinueOnError)
	ir := fs.String("ir", "ir.json", "IR JSON path (the model phase's output)")
	snapshot := fs.String("snapshot", "", "snapshot directory the audio was extracted into")
	recordings := fs.String("recordings", "", "copy of the FusionPBX recordings directory (<domain>/<file>), for a library that is not in the database")
	voicemail := fs.String("voicemail", "", "copy of the FusionPBX voicemail directory (storage/voicemail), for voicemail that is not in the database")
	bucket := fs.String("bucket", "", "S3 bucket to upload the audio into")
	region := fs.String("region", "", "S3 region of the bucket")
	prefix := fs.String("prefix", "", "optional key prefix inside the bucket")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *bucket == "" || *region == "" || *snapshot == "" && *recordings == "" && *voicemail == "" {
		return fmt.Errorf("media: --bucket, --region and one of --snapshot, --recordings and --voicemail are required\n\n%s", usage)
	}

	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}

	ctx := context.Background()
	putter, err := media.NewS3Putter(ctx, *bucket, *region)
	if err != nil {
		return err
	}
	var n int
	var upErr error
	if *snapshot != "" {
		n, upErr = media.Upload(ctx, cfg, *snapshot, putter, *prefix)
	}
	for _, tree := range []struct {
		dir    string
		upload func(context.Context, *model.Config, string, media.Putter, string) (int, []string, error)
	}{{*recordings, media.UploadRecordings}, {*voicemail, media.UploadVoicemail}} {
		if tree.dir == "" || upErr != nil {
			continue
		}
		uploaded, missing, err := tree.upload(ctx, cfg, tree.dir, putter, *prefix)
		n, upErr = n+uploaded, err
		for _, name := range missing {
			fmt.Printf("media: %s is not in %s\n", name, tree.dir)
		}
	}
	if n > 0 {
		// After a failure too: the next run continues where this one stopped.
		if err := model.Save(*ir, cfg); err != nil {
			return errors.Join(upErr, err)
		}
	}
	if upErr != nil {
		return fmt.Errorf("media: stopped after %d object(s); re-run to continue: %w", n, upErr)
	}
	if n == 0 {
		fmt.Println("media: nothing uploaded")
		return nil
	}
	fmt.Printf("media: uploaded %d object(s) to s3://%s and wrote migrated_url back to %s\n", n, *bucket, *ir)
	return nil
}

func cmdMap(args []string) error {
	fs := flag.NewFlagSet("map", flag.ContinueOnError)
	ir := fs.String("ir", "", "path to the IR JSON written by model")
	statePath := fs.String("state", "state.json", "state ledger: what this tool created, for re-runs and teardown")
	tenant := addTenantFlags(fs, "actually provision (default: dry run, prints the plan and writes nothing)")
	runtimeBase := fs.String("runtime-base-url", "", "public https base URL of fusion-runtime, e.g. https://fusion.example.com")
	sipSuffix := fs.String("sip-domain-suffix", "", "VoiceML SIP domain suffix (default vml.voice.tel)")
	domainLabels := fs.String("domain-label", "", "comma-separated name=label overrides for the labels of new SIP domains; later runs keep the name a domain has")
	assignPhones := fs.String("assign-phone", "", "comma-separated E164=domainUUIDorName; point existing tenant DIDs at the runtime")
	assignDests := fs.Bool("assign-destinations", false, "also point every inbound destination's DID (v_destinations) at the runtime")
	clientDomain := fs.String("client-domain", "", "FusionPBX domain whose SIP domain is created first: VoiceML sends calls for Voice SDK clients (client:<identity>) to the account's first one")
	listCallerIDs := fs.String("list-caller-id", "", "comma-separated domainName=E164: the number the domain's VoiceML apps send texts from; it must be on the tenant")
	mapACL := fs.String("map-acl", "", "comma-separated aclName=domainName: opt a FusionPBX ACL into credential-free SIP-domain IP auth")
	mapGateway := fs.String("map-gateway", "", "comma-separated gatewayNameOrUUID=byoc: send calls through a FusionPBX gateway to its carrier over a BYOC trunk, not over VoiceML's carrier")
	runtimeOut := fs.String("runtime-out", "runtime.json", "where --execute writes the fusion-runtime document (no passwords; it does hold caller PINs)")
	genPasswords := fs.String("generate-passwords", "none", "choose a new SIP password for extensions: missing (none in the source), weak (missing or refused by VoiceML), all, or none; kept in the --state ledger and reused by later runs")
	checkTenant := fs.Bool("check-tenant", false, "dry run only: look up (read-only) which planned resources already exist on the tenant and would be adopted")
	prune := fs.Bool("prune", false, "delete the resources of earlier runs that this plan no longer has (listed as left over); needs the flags of the earlier runs, and --execute to do it")
	showForm := fs.Bool("show-form", false, "print plan form values (Password redacted)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("map: --ir is required\n\n%s", usage)
	}
	if err := errors.Join(
		keepInputs("map", "--state", *statePath, map[string]string{"--ir": *ir}),
		keepInputs("map", "--runtime-out", *runtimeOut, map[string]string{"--ir": *ir, "--state": *statePath}),
	); err != nil {
		return err
	}

	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}

	pwMode, err := mapping.ParsePasswordMode(*genPasswords)
	if err != nil {
		return fmt.Errorf("map: --generate-passwords: %w", err)
	}
	labels, err := parseKeyValues(*domainLabels, "domain-label")
	if err != nil {
		return err
	}
	phones, err := parseKeyValues(*assignPhones, "assign-phone")
	if err != nil {
		return err
	}
	callerIDs, err := parseKeyValues(*listCallerIDs, "list-caller-id")
	if err != nil {
		return err
	}
	acls, err := parseKeyValues(*mapACL, "map-acl")
	if err != nil {
		return err
	}
	gateways, err := parseKeyValues(*mapGateway, "map-gateway")
	if err != nil {
		return err
	}
	opts := mapping.Options{
		RuntimeBaseURL:     *runtimeBase,
		SIPDomainSuffix:    *sipSuffix,
		DomainLabels:       labels,
		ListCallerIDs:      callerIDs,
		ClientDomain:       *clientDomain,
		PhoneAssignments:   phones,
		AssignDestinations: *assignDests,
		ACLDomains:         acls,
		Gateways:           gateways,
	}

	execute := tenant.execute
	target := tenant.target()
	var client *mapping.Client
	if *execute || *checkTenant {
		if client, err = tenant.client("map"); err != nil {
			return err
		}
	}
	if *execute {
		if *runtimeBase == "" {
			return fmt.Errorf("map: --execute requires --runtime-base-url (every VoiceUrl points at fusion-runtime)")
		}
		if err := checkURL("--runtime-base-url", *runtimeBase, *tenant.allowHTTP); err != nil {
			return fmt.Errorf("map: %w", err)
		}
	}

	state, err := mapping.LoadState(*statePath)
	if err != nil {
		return err
	}
	// Refuse another account's ledger before password generation writes to it.
	if *execute && state.AccountSid != "" && state.AccountSid != *tenant.accountSid {
		return fmt.Errorf("map: the state ledger belongs to account %s, not %s; use a separate --state file per account", state.AccountSid, *tenant.accountSid)
	}
	state.GeneratePasswords(cfg, pwMode)
	opts.Generated = state.Passwords
	opts.SIPDomainNames = state.SIPDomainNames()

	plan, err := mapping.Plan(cfg, opts)
	if err != nil {
		return err
	}
	if *prune {
		if err := state.CheckPrune(plan); err != nil {
			return err
		}
	}
	if *execute && len(state.Passwords) > 0 {
		// Before the first one is sent: a password lost after its credential
		// was created cannot be recovered.
		if err := state.Save(*statePath); err != nil {
			return err
		}
	}

	exec := &mapping.Executor{Target: target, State: state, Client: client}
	if *execute {
		exec.Persist = func(s *mapping.State) error { return s.Save(*statePath) }
	}

	res, runErr := exec.Run(plan, cfg, opts)
	mode := "DRY RUN"
	if *execute {
		mode = "EXECUTE"
	}
	fmt.Printf("map: %s — %d ops (%s)\n", mode, len(plan.Ops), describeTarget(target))
	printPlan(plan, *showForm)
	if res != nil {
		printResults(res)
	}
	leftovers := state.Leftovers(plan, cfg)
	printLeftovers(leftovers, *prune)
	if runErr != nil {
		return runErr
	}

	if !*execute {
		if *checkTenant {
			if err := printExisting(exec, plan); err != nil {
				return err
			}
		}
		if *prune {
			if err := runPrune(exec, plan, cfg); err != nil {
				return err
			}
		}
		fmt.Println("map: dry run — nothing written; re-run with --execute to provision and write the runtime document")
		return nil
	}
	if err := state.Save(*statePath); err != nil {
		return err
	}
	fmt.Printf("map: state ledger → %s\n", *statePath)
	if err := mapping.WriteRuntimeConfig(*runtimeOut, cfg); err != nil {
		return err
	}
	fmt.Printf("map: fusion-runtime document (no passwords, but caller PINs: keep it private) → %s\n", *runtimeOut)

	if res.Failed > 0 {
		if *prune && len(leftovers) > 0 {
			fmt.Println("map: nothing was pruned, because of the failures")
		}
		return fmt.Errorf("map: %d op(s) failed; fix the cause and re-run (state makes it idempotent)", res.Failed)
	}
	if *prune {
		return runPrune(exec, plan, cfg)
	}
	return nil
}

// runPrune deletes, or in a dry run names, what the plan no longer has.
func runPrune(exec *mapping.Executor, plan *mapping.PlanResult, cfg *model.Config) error {
	results, err := exec.Prune(plan, cfg)
	failed := 0
	for _, r := range results {
		fmt.Printf("map: prune: %-8s %s: %s\n", r.Status, r.Key, r.Detail)
		if r.Status == "failed" {
			failed++
		}
	}
	if err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("map: %d resource(s) could not be pruned; fix the cause and re-run", failed)
	}
	return nil
}

// checkURL requires an absolute https URL (http only with the lab override).
func checkURL(flagName, raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s %q is not an absolute URL", flagName, raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowHTTP {
			fmt.Fprintf(os.Stderr, "WARNING: %s uses http — API keys and SIP passwords travel in clear text\n", flagName)
			return nil
		}
		return fmt.Errorf("%s must be https (credentials travel on it); --allow-insecure-http overrides for lab use", flagName)
	}
	return fmt.Errorf("%s %q: unsupported scheme %q", flagName, raw, u.Scheme)
}

// keepInputs refuses to write path, the value of flag, over a file the command
// reads. inputs are the paths of those files by flag.
func keepInputs(cmd, flag, path string, inputs map[string]string) error {
	for name, input := range inputs {
		if path != "" && input != "" && samePath(path, input) {
			return fmt.Errorf("%s: %s must not be the %s file, %s: it would be overwritten", cmd, flag, name, input)
		}
	}
	return nil
}

// keepFiles is keepInputs for the files of dir, the value of the flag name,
// whose names match one of patterns.
func keepFiles(cmd, flag, path, name, dir string, patterns ...string) error {
	base := filepath.Base(path)
	for _, pattern := range patterns {
		if ok, err := filepath.Match(pattern, base); err != nil || !ok {
			continue
		}
		return keepInputs(cmd, flag, path, map[string]string{name: filepath.Join(dir, base)})
	}
	return nil
}

// samePath reports whether writing out would replace the file read as in. The
// new file is renamed to out, which follows links to directories, but replaces
// a link in the place of the file itself.
func samePath(out, in string) bool {
	target := resolveDir(out)
	if target == resolveDir(in) {
		return true
	}
	file, err := filepath.EvalSymlinks(in)
	return err == nil && target == resolveDir(file)
}

// resolveDir is the absolute path without links to directories.
func resolveDir(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	ir := fs.String("ir", "", "IR JSON path (the map phase's enriched output)")
	out := fs.String("out", "", "optional path for the machine-readable JSON report")
	statePath := fs.String("state", "", "the map phase's state ledger: also report the extensions whose password was generated")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("report: --ir is required\n\n%s", usage)
	}
	if err := keepInputs("report", "--out", *out, map[string]string{"--ir": *ir, "--state": *statePath}); err != nil {
		return err
	}

	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}
	var ledger *mapping.State
	if *statePath != "" {
		if ledger, err = loadLedger("report", *statePath); err != nil {
			return err
		}
	}
	rep := report.Build(cfg, ledger, time.Now())
	fmt.Print(rep.Text())

	if *out != "" {
		buf, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fmt.Errorf("report: marshal: %w", err)
		}
		if err := model.WriteFileAtomic(*out, append(buf, '\n'), 0o600); err != nil {
			return fmt.Errorf("report: write %s: %w", *out, err)
		}
		fmt.Printf("report: JSON written to %s\n", *out)
	}
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	suite := fs.String("suite", "", "scenario suite directory (ir.json + cases/*.json)")
	update := fs.Bool("update", false, "rewrite each case's expect from the observed TwiML")
	out := fs.String("json", "", "optional path for the machine-readable result JSON")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *suite == "" {
		return fmt.Errorf("verify: --suite is required\n\n%s", usage)
	}

	if err := errors.Join(
		keepFiles("verify", "--json", *out, "--suite", *suite, "ir.json"),
		keepFiles("verify", "--json", *out, "--suite", filepath.Join(*suite, "cases"), "*"),
	); err != nil {
		return err
	}

	res, err := verify.RunSuite(*suite, *update)
	if err != nil {
		return err
	}
	for _, r := range res.Results {
		switch {
		case r.Err != "":
			fmt.Printf("FAIL %s: %s\n", r.Scenario, r.Err)
		case r.Pass:
			fmt.Printf("PASS %s step %d (%s)\n", r.Scenario, r.Step, r.Endpoint)
		default:
			fmt.Printf("FAIL %s step %d (%s)\n  want: %s\n  got:  %s\n",
				r.Scenario, r.Step, r.Endpoint, r.Want, r.Got)
		}
	}
	verb := "failed"
	if res.Failed > 0 {
		verb = "FAILED"
	}
	fmt.Printf("verify: %d scenario(s), %d step(s) passed, %d %s",
		res.Scenarios, res.Passed, res.Failed, verb)
	if res.Updated > 0 {
		fmt.Printf(", %d case file(s) updated", res.Updated)
	}
	fmt.Println()

	if *out != "" {
		buf, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return fmt.Errorf("verify: marshal: %w", err)
		}
		if err := model.WriteFileAtomic(*out, append(buf, '\n'), 0o600); err != nil {
			return fmt.Errorf("verify: write %s: %w", *out, err)
		}
		fmt.Printf("verify: JSON written to %s\n", *out)
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d step(s) failed", res.Failed)
	}
	return nil
}

func describeTarget(t mapping.Target) string {
	if t.DryRun {
		return "no tenant contacted"
	}
	return t.AccountSid + " @ " + t.BaseURL
}

func printPlan(plan *mapping.PlanResult, showForm bool) {
	for i, op := range plan.Ops {
		if !op.Executable() {
			fmt.Printf("  %3d. SKIP  %-16s %s\n", i+1, op.Kind, op.SkipReason)
			continue
		}
		path := op.Path
		if op.Note != "" {
			path += "  (" + op.Note + ")"
		}
		fmt.Printf("  %3d. %-6s %-16s %s\n", i+1, op.Method, op.Kind, path)
		if op.Warning != "" {
			fmt.Printf("         WARNING: %s\n", op.Warning)
		}
		if showForm {
			for _, k := range sortedKeys(op.Form) {
				v := op.Form.Get(k)
				if strings.EqualFold(k, "Password") {
					v = "[redacted]"
				}
				fmt.Printf("         %s=%s\n", k, v)
			}
		}
	}
}

func printExisting(exec *mapping.Executor, plan *mapping.PlanResult) error {
	existing, err := exec.CheckTenant(plan)
	for _, x := range existing {
		fmt.Printf("map: already on the tenant, --execute would adopt and update it: %s %s (%s)\n", x.Op.Kind, x.Sid, x.Op.Key)
	}
	if err != nil {
		return fmt.Errorf("map: --check-tenant: %w", err)
	}
	fmt.Printf("map: --check-tenant: %d planned resource(s) already exist\n", len(existing))
	return nil
}

func printResults(res *mapping.RunResult) {
	fmt.Printf("map: created=%d adopted=%d updated=%d applied=%d skipped=%d failed=%d\n",
		res.Created, res.Adopted, res.Updated, res.Applied, res.Skipped, res.Failed)
	for _, r := range res.Results {
		switch r.Status {
		case "failed":
			fmt.Printf("map: FAILED %s %s: %s\n", r.Op.Method, r.Op.Kind, r.Error)
		case "skipped":
			if r.Error != "" {
				fmt.Printf("map: skipped %s: %s\n", r.Op.Kind, r.Error)
			}
		case "created", "adopted", "updated":
			fmt.Printf("map: %s %s → %s\n", r.Status, r.Op.Kind, r.Sid)
		}
		if r.Note != "" {
			fmt.Printf("map: note: %s\n", r.Note)
		}
	}
}

func printLeftovers(list []mapping.Leftover, prune bool) {
	if len(list) == 0 {
		return
	}
	fate := "They stay active on VoiceML; add the flag that was left out, or delete them with --prune"
	if prune {
		fate = "If one is missing because a flag was left out, add the flag"
	}
	fmt.Printf("map: %d resource(s) of earlier runs are not in this plan. %s:\n", len(list), fate)
	for _, l := range list {
		fmt.Printf("map: left over %s %s → %s\n", l.Kind, l.Name, l.Path)
	}
}

func readAPIKey(file string) (string, error) {
	if file != "" {
		if st, err := os.Stat(file); err == nil && st.Mode().Perm()&0o077 != 0 {
			fmt.Fprintf(os.Stderr, "WARNING: %s is readable by other users (mode %v); chmod 600 it\n", file, st.Mode().Perm())
		}
		raw, err := os.ReadFile(file) // #nosec G304 -- operator-supplied path
		if err != nil {
			return "", fmt.Errorf("reading --api-key-file: %w", err)
		}
		key := strings.TrimSpace(string(raw))
		if key == "" {
			return "", fmt.Errorf("--api-key-file %s is empty", file)
		}
		return key, nil
	}
	if key := strings.TrimSpace(os.Getenv("VOICEML_API_KEY")); key != "" {
		return key, nil
	}
	return "", fmt.Errorf("an API key is needed: pass it via --api-key-file or $VOICEML_API_KEY")
}

// parseKeyValues parses "a=b,c=d" into a map. Entries without '=' (or with
// an empty key) are an error naming the flag, and so is a key with two
// different values, of which only one could be used.
func parseKeyValues(s, flagName string) (map[string]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return nil, fmt.Errorf("malformed --%s entry %q (want key=value)", flagName, part)
		}
		if first, dup := out[k]; dup && first != v {
			return nil, fmt.Errorf("--%s has two values for %q, %q and %q; only one is possible", flagName, k, first, v)
		}
		out[k] = v
	}
	return out, nil
}

func sortedKeys(v url.Values) []string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
