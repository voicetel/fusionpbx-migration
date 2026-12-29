package main

import (
	"flag"
	"fmt"

	"fusionpbx-migration/internal/devices"
	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
)

func cmdDevices(args []string) error {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	ir := fs.String("ir", "", "IR JSON path (the model phase's output; the runtime document lacks settings that hold passwords)")
	statePath := fs.String("state", "state.json", "the map phase's state ledger; the phones are recorded in it")
	appsURL := fs.String("apps-url", "", "base URL of VoiceML Apps, which serves the phones")
	access := fs.String("provisioning-access", "auto", "credential that phones download their configuration with: auto (the one FusionPBX uses, else a generated one), generate, none")
	cidrs := fs.String("allowed-cidr", "", "comma-separated networks the phones may fetch their configuration from (at most 16; without it a new phone is unrestricted and one already imported keeps its networks; 0.0.0.0/0,::/0 admits everybody again)")
	models := fs.String("model-override", "", "comma-separated source/model=target/model template choices")
	noDefaults := fs.Bool("no-default-models", false, "do not replace templates that VoiceML cannot render with a similar model")
	transport := fs.String("line-transport", "", "SIP transport of lines 2 and up: udp, tcp or tls (default tcp)")
	port := fs.String("line-port", "", "SIP port of lines 2 and up (default 7060, or 7061 with TLS)")
	tenant := addTenantFlags(fs, "actually import the phones (default: dry run)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *ir == "" {
		return fmt.Errorf("devices: --ir is required\n\n%s", usage)
	}
	if err := keepInputs("devices", "--state", *statePath, map[string]string{"--ir": *ir}); err != nil {
		return err
	}
	mode, err := devices.ParseAccessMode(*access)
	if err != nil {
		return fmt.Errorf("devices: --provisioning-access: %w", err)
	}
	overrides, err := parseKeyValues(*models, "model-override")
	if err != nil {
		return err
	}
	var allowedCIDRs []string
	if list := splitList(*cidrs); len(list) > 0 {
		allowedCIDRs, err = devices.NormalizeAllowedCIDRs(list)
		if err != nil {
			return fmt.Errorf("devices: --allowed-cidr: %w", err)
		}
	}
	cfg, err := model.Load(*ir)
	if err != nil {
		return err
	}
	if cfg.Meta.SecretsStripped {
		return fmt.Errorf("devices: %s is a runtime document and lacks settings the phones need; use the IR", *ir)
	}
	state, err := mapping.LoadState(*statePath)
	if err != nil {
		return err
	}
	doc, err := devices.Translate(cfg, devices.Options{Substitutions: overrides, DisableDefaultSubstitutions: *noDefaults,
		Transport: *transport, Port: *port})
	if err != nil {
		return err
	}
	im := &devices.Importer{State: state, DryRun: !*tenant.execute, Account: *tenant.accountSid, Access: mode, AllowedCIDRs: allowedCIDRs}
	if *tenant.execute {
		if im.Client, err = tenant.appsClient("devices", *appsURL); err != nil {
			return err
		}
		im.Persist = func(s *mapping.State) error { return s.Save(*statePath) }
	}
	for _, f := range doc.Findings {
		if f.Level != devices.LevelInfo {
			fmt.Printf("devices: %-7s %s: %s\n", f.Level, f.MAC, f.Message)
		}
	}
	results, runErr := im.Run(cfg, doc)
	failed := 0
	for _, r := range results {
		fmt.Printf("devices: %-9s %s: %s\n", r.Status, r.Subject, r.Detail)
		if r.Status == "failed" {
			failed++
		}
	}
	fmt.Printf("devices: %d phone(s) in the source, %d can be imported\n", len(cfg.Devices), len(doc.Devices))
	if runErr != nil {
		return runErr
	}
	if !*tenant.execute {
		fmt.Println("devices: dry run — nothing changed; re-run with --execute")
		return nil
	}
	if failed > 0 {
		return fmt.Errorf("devices: %d phone(s) refused; fix the cause and re-run", failed)
	}
	return nil
}
