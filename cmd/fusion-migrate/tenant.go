package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"fusionpbx-migration/internal/devices"
	"fusionpbx-migration/internal/mapping"
)

// tenantFlags are the flags of every command that talks to a VoiceML
// account.
type tenantFlags struct {
	baseURL, accountSid, apiKeyFile *string
	execute, allowHTTP              *bool
	maxRPS                          *float64
}

// addTenantFlags adds them; a read-only command passes no executeHelp and
// gets no --execute.
func addTenantFlags(fs *flag.FlagSet, executeHelp string) *tenantFlags {
	t := &tenantFlags{
		baseURL:    fs.String("base-url", "", "VoiceML tenant REST base URL, e.g. https://node.us.voiceml.voicetel.com"),
		accountSid: fs.String("account-sid", "", "VoiceML AccountSid"),
		apiKeyFile: fs.String("api-key-file", "", "file containing the tenant API key (or set $VOICEML_API_KEY)"),
		allowHTTP:  fs.Bool("allow-insecure-http", false, "permit http:// base URLs (lab use only: credentials travel in clear text)"),
		maxRPS:     fs.Float64("max-rps", 0, "limit requests per second to the VoiceML API (0 = no limit)"),
	}
	if executeHelp != "" {
		t.execute = fs.Bool("execute", false, executeHelp)
	}
	return t
}

func (t *tenantFlags) target() mapping.Target {
	return mapping.Target{BaseURL: *t.baseURL, AccountSid: *t.accountSid, DryRun: !*t.execute}
}

// client checks the flags a live request needs and builds the client.
func (t *tenantFlags) client(cmd string) (*mapping.Client, error) {
	if *t.maxRPS < 0 {
		return nil, fmt.Errorf("%s: --max-rps must not be negative", cmd)
	}
	if *t.baseURL == "" || *t.accountSid == "" {
		return nil, fmt.Errorf("%s: contacting the tenant requires --base-url and --account-sid", cmd)
	}
	if err := checkURL("--base-url", *t.baseURL, *t.allowHTTP); err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	key, err := readAPIKey(*t.apiKeyFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	c := &mapping.Client{BaseURL: *t.baseURL, AccountSid: *t.accountSid, APIKey: key}
	if *t.maxRPS > 0 {
		c.MinInterval = time.Duration(float64(time.Second) / *t.maxRPS)
	}
	return c, nil
}

// appsClient builds the client for VoiceML Apps, which takes the same
// account credentials as the tenant REST API.
func (t *tenantFlags) appsClient(cmd, appsURL string) (*devices.Client, error) {
	if appsURL == "" || *t.accountSid == "" {
		return nil, fmt.Errorf("%s: desk phones require --apps-url and --account-sid", cmd)
	}
	if err := checkURL("--apps-url", appsURL, *t.allowHTTP); err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	key, err := readAPIKey(*t.apiKeyFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	return &devices.Client{BaseURL: appsURL, AccountSid: *t.accountSid, APIKey: key}, nil
}

// loadLedger reads the state ledger for a command that needs one of an
// earlier map run. mapping.LoadState takes a missing file for a first run.
func loadLedger(cmd, path string) (*mapping.State, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("%s: --state: %w", cmd, err)
	}
	return mapping.LoadState(path)
}
