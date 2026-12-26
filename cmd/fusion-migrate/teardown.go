package main

import (
	"flag"
	"fmt"
	"os"

	"fusionpbx-migration/internal/mapping"
)

func cmdTeardown(args []string) error {
	fs := flag.NewFlagSet("teardown", flag.ContinueOnError)
	statePath := fs.String("state", "", "the state ledger of the migration to undo")
	includeAdopted := fs.Bool("include-adopted", false, "also delete resources that were on the tenant before the migration")
	tenant := addTenantFlags(fs, "actually delete (default: dry run)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *statePath == "" {
		return fmt.Errorf("teardown: --state is required\n\n%s", usage)
	}
	if _, err := os.Stat(*statePath); err != nil {
		return fmt.Errorf("teardown: --state: %w", err)
	}
	state, err := mapping.LoadState(*statePath)
	if err != nil {
		return err
	}
	exec := &mapping.Executor{Target: tenant.target(), State: state}
	if *tenant.execute {
		if exec.Client, err = tenant.client("teardown"); err != nil {
			return err
		}
		exec.Persist = func(s *mapping.State) error { return s.Save(*statePath) }
	}
	results, runErr := exec.Teardown(*includeAdopted)
	failed := 0
	for _, r := range results {
		fmt.Printf("teardown: %-8s %s: %s\n", r.Status, r.Key, r.Detail)
		if r.Status == "failed" {
			failed++
		}
	}
	if runErr != nil {
		return runErr
	}
	if !*tenant.execute {
		fmt.Println("teardown: dry run — nothing changed; re-run with --execute")
		return nil
	}
	if failed > 0 {
		return fmt.Errorf("teardown: %d step(s) failed; fix the cause and re-run", failed)
	}
	fmt.Printf("teardown: done; %d ledger entries left\n", len(state.Created))
	return nil
}
