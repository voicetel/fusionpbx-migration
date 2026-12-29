package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
)

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	ir := fs.String("ir", "", "IR or runtime document")
	statePath := fs.String("state", "state.json", "the map phase's state ledger")
	source := fs.String("source-registrations", "", `file with the output of fs_cli -x "show registrations" on the FusionPBX server, to show what was online there and is missing now`)
	require := fs.String("require", "", "comma-separated extensions (or ext@domain) that must be registered; otherwise the command fails")
	watch := fs.Duration("watch", 0, "repeat at this interval until nothing is missing, e.g. 30s")
	out := fs.String("json", "", "optional path for the machine-readable result")
	tenant := addTenantFlags(fs, "")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("status: --ir is required\n\n%s", usage)
	}
	if err := keepInputs("status", "--json", *out, map[string]string{"--ir": *ir, "--state": *statePath, "--source-registrations": *source}); err != nil {
		return err
	}
	if *watch != 0 && *watch < 5*time.Second {
		return fmt.Errorf("status: --watch must be at least 5s")
	}
	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}
	state, err := loadLedger("status", *statePath)
	if err != nil {
		return err
	}
	var online map[string]bool
	if *source != "" {
		f, err := os.Open(*source)
		if err != nil {
			return fmt.Errorf("status: --source-registrations: %w", err)
		}
		online, err = mapping.SourceRegistrations(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("status: --source-registrations: %w", err)
		}
	}
	var required []string
	for _, r := range strings.Split(*require, ",") {
		if r = strings.TrimSpace(r); r != "" {
			required = append(required, r)
		}
	}
	client, err := tenant.client("status")
	if err != nil {
		return err
	}
	exec := &mapping.Executor{Target: mapping.Target{AccountSid: *tenant.accountSid}, State: state, Client: client}

	for {
		endpoints, err := exec.Endpoints(cfg, online)
		if err != nil {
			return fmt.Errorf("status: %w", err)
		}
		missing, err := mapping.NotRegistered(endpoints, required)
		if err != nil {
			return fmt.Errorf("status: --require: %w", err)
		}
		waiting := printEndpoints(endpoints)
		if len(required) > 0 {
			waiting = len(missing)
		}
		if *out != "" {
			raw, err := json.MarshalIndent(endpoints, "", "  ")
			if err != nil {
				return err
			}
			if err := model.WriteFileAtomic(*out, append(raw, '\n'), 0o600); err != nil {
				return err
			}
		}
		if waiting == 0 || *watch == 0 {
			if len(missing) > 0 {
				return fmt.Errorf("status: %d required extension(s) not registered: %s", len(missing), strings.Join(missing, ", "))
			}
			return nil
		}
		fmt.Printf("status: waiting for %d; next look in %v\n\n", waiting, *watch)
		time.Sleep(*watch)
	}
}

// printEndpoints prints the state of every extension and returns how many
// with a credential are not registered.
func printEndpoints(endpoints []mapping.Endpoint) int {
	count := map[string]int{}
	unexpected := 0
	for _, p := range endpoints {
		note := ""
		switch {
		case p.Unexpected:
			unexpected++
			note = "  (registered with a credential the migration did not create)"
		case p.WasOnline && p.Status != mapping.EndpointRegistered:
			note = "  (was registered on FusionPBX)"
		}
		if !p.Unexpected {
			count[p.Status]++
		}
		if p.LastSeen != "" {
			note = "  " + p.LastSeen + note
		}
		if p.UserAgent != "" {
			note = "  " + p.UserAgent + note
		}
		fmt.Printf("  %-13s %s%s\n", p.Status, p.Name(), note)
	}
	fmt.Printf("status: registered=%d expired=%d not-seen=%d not-migrated=%d unexpected=%d\n",
		count[mapping.EndpointRegistered], count[mapping.EndpointExpired], count[mapping.EndpointNever], count[mapping.EndpointNotMigrated], unexpected)
	return count[mapping.EndpointExpired] + count[mapping.EndpointNever]
}
