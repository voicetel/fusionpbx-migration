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
	raw, err := os.ReadFile(path) // #nosec G304 -- operator-supplied path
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

// Save writes the ledger atomically (temp file + fsync + rename), 0600.
func (s *State) Save(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return model.WriteFileAtomic(path, append(raw, '\n'), 0o600)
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
	// Persist, when set, is called after every ledger change so a crash or
	// interrupt mid-run never forgets a created resource (which would be
	// duplicated on the next run). A persist failure aborts the run.
	Persist func(*State) error
}

// Run executes every op in order, resolving {state:<key>} refs from the
// ledger. A failed op is recorded and Run continues — the plan is ordered
// so children of a failed parent fail individually rather than corrupting
// the ledger. Run fills cfg.Provisioned.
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
		before := len(e.State.Created)
		prevSid := e.State.Created[op.Key].Sid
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
		if e.Persist != nil && (len(e.State.Created) != before || e.State.Created[op.Key].Sid != prevSid) {
			if err := e.Persist(e.State); err != nil {
				return out, fmt.Errorf("mapping: persisting the state ledger after %s: %w (resources created so far are recorded up to the previous op)", op.Kind, err)
			}
		}
	}

	fillProvisioned(cfg, plan, out, e.Target, opts)
	return out, nil
}

// updateFields lists, per kind, the form fields a Twilio-compatible update
// accepts; others are dropped from the update POST (a credential's
// Username, for one, is immutable).
var updateFields = map[string][]string{
	"credential": {"Password"},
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

	path, err := e.resolveRefs(op.Path)
	if err != nil {
		return OpResult{Op: op, Status: "failed", Error: err.Error()}
	}
	form, err := e.resolveForm(op.Form)
	if err != nil {
		return OpResult{Op: op, Status: "failed", Error: err.Error()}
	}

	if op.Key != "" {
		if prev, ok := e.State.Created[op.Key]; ok && prev.Sid != "" {
			if keep, ok := updateFields[op.Kind]; ok {
				filtered := url.Values{}
				for _, k := range keep {
					if v, has := form[k]; has {
						filtered[k] = v
					}
				}
				form = filtered
			}
			// The updated resource is the one addressed: its sid does not
			// change, whatever the response body carries.
			if _, err := e.Client.Update(path+"/"+prev.Sid, form); err != nil {
				return OpResult{Op: op, Status: "failed", Sid: prev.Sid, Error: err.Error()}
			}
			return OpResult{Op: op, Status: "updated", Sid: prev.Sid}
		}
	}

	resp, err := e.Client.Post(path, form)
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
		sid = numberSid(resp, number)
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
	if _, err := e.Client.Update("/IncomingPhoneNumbers/"+sid, form); err != nil {
		return OpResult{Op: op, Status: "failed", Sid: sid, Error: err.Error()}
	}
	e.State.Created[op.Key] = Created{Kind: op.Kind, Sid: sid}
	return OpResult{Op: op, Status: "updated", Sid: sid}
}

// resolveRefs substitutes every {state:<key>} with the recorded sid. An
// unresolved ref means the parent op failed; the child fails rather than
// being posted with a broken reference.
func (e *Executor) resolveRefs(s string) (string, error) {
	for {
		start := strings.Index(s, "{state:")
		if start < 0 {
			return s, nil
		}
		end := strings.Index(s[start:], "}")
		if end < 0 {
			return "", fmt.Errorf("unterminated state ref in %q", s)
		}
		key := s[start+len("{state:") : start+end]
		prev, ok := e.State.Created[key]
		if !ok || prev.Sid == "" {
			return "", fmt.Errorf("unresolved parent %q (its op failed or has not run)", key)
		}
		s = s[:start] + prev.Sid + s[start+end+1:]
	}
}

// resolveForm resolves {state:…} refs inside form values (mapping ops carry
// the parent sid in the body, e.g. CredentialListSid).
func (e *Executor) resolveForm(in url.Values) (url.Values, error) {
	out := make(url.Values, len(in))
	for k, vs := range in {
		for _, v := range vs {
			r, err := e.resolveRefs(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = append(out[k], r)
		}
	}
	return out, nil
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

// numberSid finds the IncomingPhoneNumbers list row whose phone_number is
// exactly the requested E.164 number. The list filter is a pattern match on
// Twilio-compatible APIs, so the first row is not necessarily the number.
func numberSid(resp map[string]any, number string) string {
	if resp == nil {
		return ""
	}
	list, _ := resp["incoming_phone_numbers"].([]any)
	for _, item := range list {
		row, _ := item.(map[string]any)
		if pn, _ := row["phone_number"].(string); pn == number {
			sid, _ := row["sid"].(string)
			return sid
		}
	}
	return ""
}

// fillProvisioned records the VoiceML side of the migration on the IR's
// Provisioned section (dry runs fill names without sids).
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
	planned := map[string]bool{}
	for _, op := range plan.Ops {
		if op.Executable() && op.Kind == "credential" {
			planned[op.Key] = true
		}
	}
	for _, e := range cfg.Extensions {
		key := "credential:" + e.UUID
		if byKey[key] != "" || (t.DryRun && planned[key]) {
			setSid(&p.Extensions, e.UUID, e.Extension)
		}
	}
	for _, acl := range cfg.ACLs {
		setSid(&p.ACLs, acl.UUID, byKey["ip_acl:"+acl.UUID])
	}
	for number := range plan.Phones {
		setSid(&p.PhoneNumbers, number, byKey["phone:"+number])
	}
}

// WriteRuntimeConfig writes the fusion-runtime document: the IR with
// Provisioned filled in and every credential the runtime does not need
// stripped (model.StripSecrets). The file is 0600 and written atomically.
func WriteRuntimeConfig(path string, cfg *model.Config) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return model.Save(path, model.StripSecrets(cfg))
}
