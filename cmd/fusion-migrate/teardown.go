package main

import (
	"flag"
	"fmt"
	"os"

	"fusionpbx-migration/internal/devices"
	"fusionpbx-migration/internal/mapping"
)

func cmdTeardown(args []string) error {
	fs := flag.NewFlagSet("teardown", flag.ContinueOnError)
	statePath := fs.String("state", "", "the state ledger of the migration to undo")
	includeAdopted := fs.Bool("include-adopted", false, "also delete resources that were on the tenant before the migration")
	appsURL := fs.String("apps-url", "", "base URL of VoiceML Apps; needed when desk phones were imported")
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
	failed := 0
	if len(state.Devices) > 0 {
		im := &devices.Importer{State: state, DryRun: !*tenant.execute, Persist: exec.Persist}
		if *tenant.execute {
			if im.Client, err = tenant.appsClient("teardown", *appsURL); err != nil {
				return err
			}
			if state.AccountSid != *tenant.accountSid {
				return fmt.Errorf("teardown: the state ledger belongs to account %s", state.AccountSid)
			}
		}
		removed, err := im.Remove(*includeAdopted)
		for _, r := range removed {
			fmt.Printf("teardown: %-8s phone %s: %s\n", r.Status, r.Subject, r.Detail)
			if r.Status == "failed" {
				failed++
			}
		}
		if err != nil {
			return err
		}
		if failed > 0 {
			return fmt.Errorf("teardown: %d phone(s) could not be deleted; nothing else was touched", failed)
		}
	}
	results, runErr := exec.Teardown(*includeAdopted)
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
