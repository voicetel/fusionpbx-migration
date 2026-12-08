// Package mapping provisions VoiceML resources from the IR and emits the
// fusion-runtime configuration document. Phase 3.
//
// Every created resource is recorded in a state file keyed by FusionPBX UUID,
// so re-runs update instead of duplicating, and teardown-by-state is possible.
package mapping

import "fusionpbx-migration/internal/model"

// Target describes the VoiceML tenant to provision into.
type Target struct {
	BaseURL    string // e.g. https://<node> (tenant REST API)
	AccountSid string
	APIKey     string
	DryRun     bool
}

// State is the idempotency ledger: FusionPBX UUID → created VoiceML sid.
type State struct {
	Created map[string]Created `json:"created"`
}

// Created records one provisioned VoiceML resource.
type Created struct {
	Kind string `json:"kind"` // sip_domain, credential_list, credential, application, phone_number, …
	Sid  string `json:"sid"`
}

// Provisioner maps IR → VoiceML. Not implemented until Phase 3.
type Provisioner struct {
	Target Target
	State  *State
}

// Run provisions everything in cfg and returns the updated state.
func (p *Provisioner) Run(_ *model.Config) error {
	return ErrNotImplemented
}

// ErrNotImplemented is returned until Phase 3 lands.
var ErrNotImplemented = errNotImplemented{}

type errNotImplemented struct{}

func (errNotImplemented) Error() string { return "mapping: not implemented yet (Phase 3)" }
