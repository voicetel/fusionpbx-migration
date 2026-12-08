// Command fusion-migrate is the migration assistant CLI.
//
// Pipeline: ingest → model → map → report (see PLAN.md).
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"fusionpbx-migration/internal/ingest"
	"fusionpbx-migration/internal/model"
)

const usage = `fusion-migrate — FusionPBX → VoiceML migration assistant

Usage:
  fusion-migrate ingest  --source <dsn|file> --out <dir>     snapshot every v_* table to JSON
  fusion-migrate model   --snapshot <dir> --out <ir.json>    build the normalized IR
  fusion-migrate map     --ir <ir.json> --state <state.json> provision VoiceML resources
  fusion-migrate report  --state <state.json>                migration report

--source accepts a postgres:// DSN (live database), a SQLite .db file, or a
plain-text pg_dump .sql file. The backend is detected automatically.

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
	case "map", "report":
		fmt.Fprintf(os.Stderr, "fusion-migrate %s: not implemented yet (phase pending, see PLAN.md)\n", os.Args[1])
		os.Exit(1)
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
		baseline = "within 4.4.0-baseline..master"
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
