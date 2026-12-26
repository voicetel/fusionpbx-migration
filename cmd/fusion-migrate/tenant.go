package main

import (
	"flag"
	"fmt"
	"time"

	"fusionpbx-migration/internal/mapping"
)

// tenantFlags are the flags of every command that talks to a VoiceML
// account.
type tenantFlags struct {
	baseURL, accountSid, apiKeyFile *string
	execute, allowHTTP              *bool
	maxRPS                          *float64
}

func addTenantFlags(fs *flag.FlagSet, executeHelp string) *tenantFlags {
	return &tenantFlags{
		baseURL:    fs.String("base-url", "", "VoiceML tenant REST base URL, e.g. https://node.us.voiceml.voicetel.com"),
		accountSid: fs.String("account-sid", "", "VoiceML AccountSid"),
		apiKeyFile: fs.String("api-key-file", "", "file containing the tenant API key (or set $VOICEML_API_KEY)"),
		execute:    fs.Bool("execute", false, executeHelp),
		allowHTTP:  fs.Bool("allow-insecure-http", false, "permit http:// base URLs (lab use only: credentials travel in clear text)"),
		maxRPS:     fs.Float64("max-rps", 0, "limit requests per second to the VoiceML API (0 = no limit)"),
	}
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
