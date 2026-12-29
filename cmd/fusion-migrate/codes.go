package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
)

func cmdCodes(args []string) error {
	fs := flag.NewFlagSet("codes", flag.ContinueOnError)
	ir := fs.String("ir", "", "IR JSON path (the model phase's output)")
	statePath := fs.String("state", "state.json", "the map phase's state ledger; the codes are recorded in it")
	out := fs.String("out", "", "where --execute writes the list to hand out (.csv or .json)")
	extensions := fs.String("extension", "", "comma-separated extensions (default: all)")
	renew := fs.Bool("renew", false, "revoke codes that are still valid and create new ones")
	tenant := addTenantFlags(fs, "actually create the codes (default: dry run)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("codes: --ir is required\n\n%s", usage)
	}
	ext := strings.ToLower(filepath.Ext(*out))
	if *tenant.execute && ext != ".csv" && ext != ".json" {
		return fmt.Errorf("codes: --execute requires --out with a .csv or .json file")
	}
	if err := keepInputs("codes", "--out", *out, map[string]string{"--ir": *ir, "--state": *statePath}); err != nil {
		return err
	}
	if err := keepInputs("codes", "--state", *statePath, map[string]string{"--ir": *ir}); err != nil {
		return err
	}
	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}
	state, err := loadLedger("codes", *statePath)
	if err != nil {
		return err
	}
	state.ApplyPasswords(cfg)

	exec := &mapping.Executor{Target: tenant.target(), State: state}
	if *tenant.execute {
		if exec.Client, err = tenant.client("codes"); err != nil {
			return err
		}
		exec.Persist = func(s *mapping.State) error { return s.Save(*statePath) }
	}
	results, runErr := exec.MintCodes(cfg, mapping.CodeOptions{Extensions: strings.Split(*extensions, ","), Renew: *renew})
	failed := 0
	for _, r := range results {
		fmt.Printf("codes: %-7s %s: %s\n", r.Status, r.Extension, r.Detail)
		if r.Status == "failed" {
			failed++
		}
	}
	if !*tenant.execute {
		fmt.Println("codes: dry run — nothing created or written; re-run with --execute")
		return runErr
	}
	// Written even after a failure: the codes that exist are in the ledger.
	list := state.Handovers(cfg, time.Now())
	if err := writeHandovers(*out, ext, list); err != nil {
		return err
	}
	fmt.Printf("codes: %d valid code(s) → %s (each signs an app in as its extension: hand them out privately)\n", len(list), *out)
	if runErr != nil {
		return runErr
	}
	if failed > 0 {
		return fmt.Errorf("codes: %d extension(s) failed; fix the cause and re-run", failed)
	}
	return nil
}

func writeHandovers(path, ext string, list []mapping.Handover) error {
	if ext == ".json" {
		if list == nil {
			list = []mapping.Handover{}
		}
		raw, err := json.MarshalIndent(list, "", "  ")
		if err != nil {
			return err
		}
		return model.WriteFileAtomic(path, append(raw, '\n'), 0o600)
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	rows := [][]string{{"extension", "name", "email", "sip_domain", "code", "expires"}}
	for _, h := range list {
		rows = append(rows, []string{h.Extension, plainCell(h.Name), plainCell(h.Email), h.Domain, h.Code, h.ExpiresAt.Format(time.DateOnly)})
	}
	if err := w.WriteAll(rows); err != nil {
		return err
	}
	return model.WriteFileAtomic(path, buf.Bytes(), 0o600)
}

// plainCell keeps a spreadsheet from running a name out of the PBX database
// as a formula.
func plainCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
