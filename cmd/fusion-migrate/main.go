// Command fusion-migrate is the migration assistant CLI.
//
// Pipeline: ingest → model → map → report (see PLAN.md).
package main

import (
	"fmt"
	"os"
)

const usage = `fusion-migrate — FusionPBX → VoiceML migration assistant

Usage:
  fusion-migrate ingest  --source <dsn|file> --out <dir>     snapshot every v_* table to JSON
  fusion-migrate model   --snapshot <dir> --out <ir.json>    build the normalized IR
  fusion-migrate map     --ir <ir.json> --state <state.json> provision VoiceML resources
  fusion-migrate report  --state <state.json>                migration report

See PLAN.md for the phase plan and docs/mapping-matrix.md for feature coverage.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "ingest", "model", "map", "report":
		fmt.Fprintf(os.Stderr, "fusion-migrate %s: not implemented yet (phase pending, see PLAN.md)\n", os.Args[1])
		os.Exit(1)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}
