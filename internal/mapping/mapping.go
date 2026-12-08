// Package mapping provisions VoiceML resources from the IR and emits the
// fusion-runtime configuration document. Phase 3.
//
// Every created resource is recorded in a state file keyed by FusionPBX UUID,
// so re-runs update instead of duplicating, and teardown-by-state is possible.
package mapping

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Target describes the VoiceML tenant to provision into.
type Target struct {
	BaseURL    string // e.g. https://<node> (tenant REST API)
	AccountSid string
	APIKey     string
	DryRun     bool
}

// State is the idempotency ledger: plan key → created VoiceML resource.
type State struct {
	Created map[string]Created `json:"created"`
}

// Created records one provisioned VoiceML resource.
type Created struct {
	Kind string `json:"kind"` // sip_domain, credential_list, credential, application, …
	Sid  string `json:"sid"`
}

// LoadState reads a state ledger; a missing file yields an empty ledger.
func LoadState(path string) (*State, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &State{Created: map[string]Created{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mapping: reading state %s: %w", path, err)
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("mapping: parsing state %s: %w", path, err)
	}
	if s.Created == nil {
		s.Created = map[string]Created{}
	}
	return &s, nil
}

// Save writes the ledger atomically (temp file + rename).
func (s *State) Save(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// OpResult is the outcome of one op, for the report and CLI output.
type OpResult struct {
	Op     Op     `json:"op"`
	Status string `json:"status"` // created, updated, applied, skipped, failed, planned
	Sid    string `json:"sid,omitempty"`
	Error  string `json:"error,omitempty"`
}

// RunResult summarizes an executor run.
type RunResult struct {
	Results []OpResult `json:"results"`
	Created int        `json:"created"`
	Updated int        `json:"updated"`
	Applied int        `json:"applied"` // keyless idempotent assertions (domain mappings)
	Skipped int        `json:"skipped"`
	Failed  int        `json:"failed"`
}

// Executor runs a plan against a VoiceML tenant (or records it, dry run).
type Executor struct {
	Target Target
	State  *State
	Client *Client // nil in dry runs
}

// Run executes every op in order, resolving {state:<key>} refs from the
// ledger. A failed op is recorded and Run continues — the plan is ordered
// so children of a failed parent fail (or skip) individually rather than
// corrupting the ledger. Run never mutates cfg.
func (e *Executor) Run(plan *PlanResult, cfg *model.Config, opts Options) (*RunResult, error) {
	if plan == nil {
		return nil, fmt.Errorf("mapping: nil plan")
	}
	opts.withDefaults()
	out := &RunResult{}

	for _, op := range plan.Ops {
		if !op.Executable() {
			out.Results = append(out.Results, OpResult{Op: op, Status: "skipped"})
			out.Skipped++
			continue
		}
		if e.Target.DryRun {
			out.Results = append(out.Results, OpResult{Op: op, Status: "planned"})
			continue
		}
		res := e.execute(op)
		out.Results = append(out.Results, res)
		switch res.Status {
		case "created":
			out.Created++
		case "updated":
			out.Updated++
		case "applied":
			out.Applied++
		case "skipped":
			out.Skipped++
		case "failed":
			out.Failed++
		}
	}

	fillProvisioned(cfg, plan, out, e.Target, opts)
	return out, nil
}

// execute runs one op: phone_number ops resolve the tenant sid by lookup
// first; ops whose state key already exists take the update path
// (POST to the resource's own path — the Twilio-compatible upsert).
func (e *Executor) execute(op Op) OpResult {
	if e.Client == nil {
		return OpResult{Op: op, Status: "failed", Error: "no client for live run"}
	}

	if op.Kind == "phone_number" {
		return e.executePhone(op)
	}

	path, err := e.resolvePath(op)
	if err != nil {
		return OpResult{Op: op, Status: "failed", Error: err.Error()}
	}

	if op.Key != "" {
		if prev, ok := e.State.Created[op.Key]; ok && prev.Sid != "" {
			// Update path: the resource's own URL (leaf sid appended), form
			// unchanged. Mappings and other keyless ops never land here.
			resp, err := e.Client.Post(path+"/"+prev.Sid, op.Form)
			if err != nil {
				return OpResult{Op: op, Status: "failed", Sid: prev.Sid, Error: err.Error()}
			}
			return OpResult{Op: op, Status: "updated", Sid: sidOf(resp, prev.Sid)}
		}
	}

	resp, err := e.Client.Post(path, op.Form)
	if err != nil {
		return OpResult{Op: op, Status: "failed", Error: err.Error()}
	}
	sid := sidOf(resp, "")
	if op.Key == "" {
		// Server-side idempotent assertion (domain mappings): success is
		// "applied", never a state-ledger create.
		return OpResult{Op: op, Status: "applied", Sid: sid}
	}
	if sid == "" {
		return OpResult{Op: op, Status: "failed", Error: "response carried no sid"}
	}
	e.State.Created[op.Key] = Created{Kind: op.Kind, Sid: sid}
	return OpResult{Op: op, Status: "created", Sid: sid}
}

// executePhone looks up the IncomingPhoneNumber sid by E.164 and updates
// its voice routing. Migration never claims numbers: a lookup miss is a
// skip with a clear reason (the DID has not been ported to the tenant yet).
func (e *Executor) executePhone(op Op) OpResult {
	number := op.Form.Get("PhoneNumber")

	sid := ""
	if prev, ok := e.State.Created[op.Key]; ok {
		sid = prev.Sid
	}
	if sid == "" {
		q := url.Values{"PhoneNumber": {number}}
		resp, err := e.Client.Get("/IncomingPhoneNumbers", q)
		if err != nil {
			return OpResult{Op: op, Status: "failed", Error: err.Error()}
		}
		sid = firstNumberSid(resp)
		if sid == "" {
			return OpResult{Op: op, Status: "skipped",
				Error: number + " is not an IncomingPhoneNumber on this tenant (port/claim it first, then re-run)"}
		}
	}

	form := url.Values{}
	for k, v := range op.Form {
		if k != "PhoneNumber" {
			form[k] = v
		}
	}
	resp, err := e.Client.Post("/IncomingPhoneNumbers/"+sid, form)
	if err != nil {
		return OpResult{Op: op, Status: "failed", Sid: sid, Error: err.Error()}
	}
	e.State.Created[op.Key] = Created{Kind: op.Kind, Sid: sid}
	return OpResult{Op: op, Status: "updated", Sid: sidOf(resp, sid)}
}

// resolvePath substitutes every {state:<key>} with the recorded sid. An
// unresolved ref means the parent op failed; the child is skipped rather
// than posted to a broken path.
func (e *Executor) resolvePath(op Op) (string, error) {
	return e.resolveRefs(op.Path, op)
}

func (e *Executor) resolveRefs(s string, op Op) (string, error) {
	for {
		start := strings.Index(s, "{state:")
		if start < 0 {
			return s, nil
		}
		end := strings.Index(s[start:], "}")
		if end < 0 {
			return "", fmt.Errorf("unterminated state ref in %q", op.Path)
		}
		key := s[start+len("{state:") : start+end]
		prev, ok := e.State.Created[key]
		if !ok || prev.Sid == "" {
			return "", fmt.Errorf("unresolved parent %q (its op failed or has not run)", key)
		}
		s = s[:start] + prev.Sid + s[start+end+1:]
	}
}

// sidOf extracts the "sid" field from a response body, falling back to def.
func sidOf(resp map[string]any, def string) string {
	if resp == nil {
		return def
	}
	if sid, ok := resp["sid"].(string); ok && sid != "" {
		return sid
	}
	return def
}

// firstNumberSid reads an IncomingPhoneNumbers LIST envelope.
func firstNumberSid(resp map[string]any) string {
	if resp == nil {
		return ""
	}
	list, _ := resp["incoming_phone_numbers"].([]any)
	if len(list) == 0 {
		return ""
	}
	row, _ := list[0].(map[string]any)
	sid, _ := row["sid"].(string)
	return sid
}

// fillProvisioned records the VoiceML side of the migration on a copy of
// the IR's Provisioned section (dry runs fill names without sids).
func fillProvisioned(cfg *model.Config, plan *PlanResult, res *RunResult, t Target, opts Options) {
	if cfg == nil {
		return
	}
	p := &cfg.Provisioned
	p.AccountSid = t.AccountSid
	p.RuntimeBaseURL = opts.RuntimeBaseURL
	p.SIPDomains = plan.SIPDomains
	setSid := func(dst *map[string]string, key, sid string) {
		if sid == "" {
			return
		}
		if *dst == nil {
			*dst = map[string]string{}
		}
		(*dst)[key] = sid
	}
	byKey := map[string]string{}
	for _, r := range res.Results {
		if r.Status == "failed" || r.Sid == "" {
			continue
		}
		if r.Op.Key != "" {
			byKey[r.Op.Key] = r.Sid
		}
	}
	for _, d := range cfg.Domains {
		setSid(&p.Applications, d.UUID, byKey["application:"+d.UUID])
		setSid(&p.CredentialLists, d.UUID, byKey["credential_list:"+d.UUID])
	}
	for _, e := range cfg.Extensions {
		setSid(&p.Extensions, e.UUID, e.Extension)
	}
	for _, q := range cfg.Queues {
		setSid(&p.Queues, q.UUID, byKey["queue:"+q.UUID])
	}
	for _, acl := range cfg.ACLs {
		setSid(&p.ACLs, acl.UUID, byKey["ip_acl:"+acl.UUID])
	}
	for number := range opts.PhoneAssignments {
		setSid(&p.PhoneNumbers, number, byKey["phone:"+number])
	}
}

// RuntimeConfig is the fusion-runtime document: the IR with Provisioned
// filled in. It is written by WriteRuntimeConfig via model.Save (same
// format fusion-runtime loads).
func WriteRuntimeConfig(path string, cfg *model.Config) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return model.Save(path, cfg)
}
