// Command fusion-migrate is the migration assistant CLI.
//
// Pipeline: ingest → model → map → report (see PLAN.md).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"fusionpbx-migration/internal/ingest"
	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
	"fusionpbx-migration/internal/report"
	"fusionpbx-migration/internal/verify"
)

const usage = `fusion-migrate — FusionPBX → VoiceML migration assistant

Usage:
  fusion-migrate ingest  --source <dsn|file> --out <dir>     snapshot every v_* table to JSON
  fusion-migrate model   --snapshot <dir> --out <ir.json>    build the normalized IR
  fusion-migrate map     --ir <ir.json> --state <state.json> provision VoiceML resources
  fusion-migrate report  --ir <ir.json> [--out report.json]  migration report
  fusion-migrate verify  --suite <dir> [--update]            replay call scenarios against the runtime

--source accepts a postgres:// DSN (live database), a SQLite .db file, or a
plain-text pg_dump .sql file. The backend is detected automatically.

map runs as a DRY RUN by default: it prints the ordered provisioning plan and
writes nothing to the tenant. Pass --execute with --base-url, --account-sid
and an API key (--api-key-file or $VOICEML_API_KEY) to provision for real.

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
	case "report":
		if err := cmdReport(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "verify":
		if err := cmdVerify(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "fusion-migrate: %v\n", err)
	os.Exit(1)
}

func cmdIngest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	source := fs.String("source", "", "postgres DSN, SQLite .db file, or plain pg_dump .sql file")
	out := fs.String("out", "snapshot", "output directory for table JSON + meta.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *source == "" {
		return fmt.Errorf("ingest: --source is required\n\n%s", usage)
	}

	src, err := ingest.Open(*source)
	if err != nil {
		return err
	}
	defer src.Close()

	desc := *source
	if strings.HasPrefix(desc, "postgres://") || strings.HasPrefix(desc, "postgresql://") {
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
	return nil
}

func cmdModel(args []string) error {
	fs := flag.NewFlagSet("model", flag.ContinueOnError)
	snapshot := fs.String("snapshot", "", "snapshot directory written by ingest")
	out := fs.String("out", "ir.json", "output IR JSON path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *snapshot == "" {
		return fmt.Errorf("model: --snapshot is required\n\n%s", usage)
	}

	sd, err := ingest.LoadSnapshot(*snapshot)
	if err != nil {
		return err
	}
	cfg, err := model.Build(sd)
	if err != nil {
		return err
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
		baseline = "within ce872e84..master"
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
	fmt.Printf("model: IR written to %s\n", *out)
	return nil
}

func cmdMap(args []string) error {
	fs := flag.NewFlagSet("map", flag.ContinueOnError)
	ir := fs.String("ir", "", "path to the IR JSON written by model")
	statePath := fs.String("state", "state.json", "state ledger (idempotent re-runs, teardown-by-state)")
	baseURL := fs.String("base-url", "", "VoiceML tenant REST base URL, e.g. https://node.us.voiceml.voicetel.com")
	accountSid := fs.String("account-sid", "", "VoiceML AccountSid to provision into")
	apiKeyFile := fs.String("api-key-file", "", "file containing the tenant API key (or set $VOICEML_API_KEY)")
	execute := fs.Bool("execute", false, "actually provision (default: dry run, prints the plan)")
	runtimeBase := fs.String("runtime-base-url", "", "public base URL of fusion-runtime, e.g. https://fusion.example.com:8090")
	sipSuffix := fs.String("sip-domain-suffix", "", "VoiceML SIP domain suffix (default vml.voice.tel)")
	domainLabels := fs.String("domain-label", "", "comma-separated name=label overrides for SIP domain labels")
	assignPhones := fs.String("assign-phone", "", "comma-separated E164=domainUUIDorName; point existing tenant DIDs at the runtime")
	runtimeOut := fs.String("runtime-out", "", "where to write the enriched IR for fusion-runtime (default: --ir path)")
	showForm := fs.Bool("show-form", false, "print plan form values (Password redacted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("map: --ir is required\n\n%s", usage)
	}

	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}

	labels, err := parseKeyValues(*domainLabels, "domain-label")
	if err != nil {
		return err
	}
	phones, err := parseKeyValues(*assignPhones, "assign-phone")
	if err != nil {
		return err
	}
	opts := mapping.Options{
		RuntimeBaseURL:   *runtimeBase,
		SIPDomainSuffix:  *sipSuffix,
		DomainLabels:     labels,
		PhoneAssignments: phones,
	}

	plan, err := mapping.Plan(cfg, opts)
	if err != nil {
		return err
	}

	target := mapping.Target{
		BaseURL:    *baseURL,
		AccountSid: *accountSid,
		DryRun:     !*execute,
	}
	if *execute {
		key, err := readAPIKey(*apiKeyFile)
		if err != nil {
			return err
		}
		if target.BaseURL == "" || target.AccountSid == "" {
			return fmt.Errorf("map: --execute requires --base-url and --account-sid")
		}
		target.APIKey = key
	}

	state, err := mapping.LoadState(*statePath)
	if err != nil {
		return err
	}

	exec := &mapping.Executor{Target: target, State: state}
	if *execute {
		exec.Client = &mapping.Client{
			BaseURL:    target.BaseURL,
			AccountSid: target.AccountSid,
			APIKey:     target.APIKey,
		}
	}

	res, err := exec.Run(plan, cfg, opts)
	if err != nil {
		return err
	}

	mode := "DRY RUN"
	if *execute {
		mode = "EXECUTE"
	}
	fmt.Printf("map: %s — %d ops (%s)\n", mode, len(plan.Ops), describeTarget(target))
	printPlan(plan, *showForm)
	printResults(res)

	if *execute {
		if err := state.Save(*statePath); err != nil {
			return err
		}
		fmt.Printf("map: state ledger → %s\n", *statePath)
	}

	out := *runtimeOut
	if out == "" {
		out = *ir
	}
	if err := mapping.WriteRuntimeConfig(out, cfg); err != nil {
		return err
	}
	fmt.Printf("map: runtime config (IR + provisioned) → %s\n", out)

	if res.Failed > 0 {
		return fmt.Errorf("map: %d op(s) failed; fix the cause and re-run (state makes it idempotent)", res.Failed)
	}
	return nil
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	ir := fs.String("ir", "", "IR JSON path (the map phase's enriched output)")
	out := fs.String("out", "", "optional path for the machine-readable JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("report: --ir is required\n\n%s", usage)
	}

	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}
	rep := report.Build(cfg, time.Now())
	fmt.Print(rep.Text())

	if *out != "" {
		buf, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fmt.Errorf("report: marshal: %w", err)
		}
		if err := os.WriteFile(*out, append(buf, '\n'), 0o600); err != nil {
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *suite == "" {
		return fmt.Errorf("verify: --suite is required\n\n%s", usage)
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
	verb := "passed"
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
		if err := os.WriteFile(*out, append(buf, '\n'), 0o600); err != nil {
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

func printResults(res *mapping.RunResult) {
	fmt.Printf("map: created=%d updated=%d applied=%d skipped=%d failed=%d\n",
		res.Created, res.Updated, res.Applied, res.Skipped, res.Failed)
	for _, r := range res.Results {
		switch r.Status {
		case "failed":
			fmt.Printf("map: FAILED %s %s: %s\n", r.Op.Method, r.Op.Kind, r.Error)
		case "skipped":
			if r.Error != "" {
				fmt.Printf("map: skipped %s: %s\n", r.Op.Kind, r.Error)
			}
		case "created", "updated":
			fmt.Printf("map: %s %s → %s\n", r.Status, r.Op.Kind, r.Sid)
		}
	}
}

func readAPIKey(file string) (string, error) {
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("map: reading --api-key-file: %w", err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	if key := strings.TrimSpace(os.Getenv("VOICEML_API_KEY")); key != "" {
		return key, nil
	}
	return "", fmt.Errorf("map: --execute needs an API key via --api-key-file or $VOICEML_API_KEY")
}

// parseKeyValues parses "a=b,c=d" into a map. Entries without '=' (or with
// an empty key) are an error naming the flag.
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
		if !ok || k == "" {
			return nil, fmt.Errorf("map: malformed --%s entry %q (want key=value)", flagName, part)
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
