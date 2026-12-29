// Package mapping provisions VoiceML resources from the IR and emits the
// fusion-runtime configuration document. Phase 3.
//
// Every created resource is recorded in a state file keyed by FusionPBX UUID,
// so re-runs update instead of duplicating, and Teardown can undo exactly that.
package mapping

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Target describes the VoiceML tenant to provision into.
type Target struct {
	BaseURL    string // e.g. https://<node> (tenant REST API)
	AccountSid string
	DryRun     bool
}

// State is the idempotency ledger: plan key → created VoiceML resource.
type State struct {
	// AccountSid is the account the sids belong to. A ledger is never used
	// against another account.
	AccountSid string             `json:"account_sid,omitempty"`
	Created    map[string]Created `json:"created"`
	// Passwords are the SIP passwords this tool generated, by extension
	// UUID. They exist nowhere else in readable form.
	Passwords map[string]GeneratedPassword `json:"passwords,omitempty"`
	// Codes are the app provision codes created so far, by extension UUID.
	Codes map[string]ProvisionCode `json:"codes,omitempty"`
	// Devices are the desk phones imported into VoiceML Apps, by MAC.
	Devices map[string]ImportedDevice `json:"devices,omitempty"`
	// ProvisioningAccess holds the credentials phones download their
	// configuration with, by FusionPBX domain UUID.
	ProvisioningAccess map[string]AccessCredential `json:"provisioning_access,omitempty"`
}

// ImportedDevice is a desk phone in VoiceML Apps.
type ImportedDevice struct {
	DeviceUUID string `json:"device_uuid"`       // FusionPBX device
	Adopted    bool   `json:"adopted,omitempty"` // it was there before the migration
}

// AccessCredential protects the configuration files of a domain's phones.
type AccessCredential struct {
	Domain string `json:"domain"`
	// DomainSid is the SIP domain it was set for. One that was made again
	// has another sid, and no credential.
	DomainSid string `json:"domain_sid,omitempty"`
	Username  string `json:"username"`
	Password  string `json:"password"`
}

// Created records one provisioned VoiceML resource.
type Created struct {
	Kind string `json:"kind"` // sip_domain, credential_list, credential, application, …
	Sid  string `json:"sid"`
	Name string `json:"name,omitempty"` // a SIP domain's full name
	Path string `json:"path,omitempty"` // account-relative; empty for phone numbers
	// Adopted marks a resource that was on the tenant before the migration.
	Adopted bool `json:"adopted,omitempty"`
	// Domain is the sid of the SIP domain an ACL is mapped to.
	Domain string `json:"domain,omitempty"`
	// Previous is a phone number's routing before the migration.
	Previous *PhoneRouting `json:"previous,omitempty"`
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
	var s struct {
		State
		CallFlow json.RawMessage `json:"call_flow_status"` // only fusion-runtime's state has it
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("mapping: parsing state %s: %w", path, err)
	}
	if s.CallFlow != nil {
		return nil, fmt.Errorf("mapping: %s is the state file of fusion-runtime, not a migration ledger", path)
	}
	if s.Created == nil {
		s.Created = map[string]Created{}
	}
	return &s.State, nil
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
	Status string `json:"status"` // created, adopted, updated, applied, skipped, failed, planned
	Sid    string `json:"sid,omitempty"`
	Error  string `json:"error,omitempty"`
	Note   string `json:"note,omitempty"` // done, with something left to check
}

// RunResult summarizes an executor run.
type RunResult struct {
	Results []OpResult `json:"results"`
	Created int        `json:"created"`
	Adopted int        `json:"adopted"` // already on the tenant, now in the ledger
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

	runID   string          // see idempotencyKey
	planned map[string]bool // the ledger keys of the plan being run
	// lists keeps the lists read so far, by path; nil reads them again.
	lists map[string][]map[string]any
}

// Run executes every op in order, resolving {state:<key>} refs from the
// ledger. A failed op is recorded and Run continues — the plan is ordered
// so children of a failed parent are skipped rather than corrupting the
// ledger. Run fills cfg.Provisioned.
func (e *Executor) Run(plan *PlanResult, cfg *model.Config, opts Options) (*RunResult, error) {
	if plan == nil {
		return nil, fmt.Errorf("mapping: nil plan")
	}
	opts.withDefaults()
	out := &RunResult{}
	if err := e.bindAccount(); err != nil {
		return nil, err
	}

	e.planned = plan.keys()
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
		key := op.ledgerKey()
		prev := e.State.Created[key]
		res := e.execute(op)
		out.Results = append(out.Results, res)
		switch res.Status {
		case "created":
			out.Created++
		case "adopted":
			out.Adopted++
		case "updated":
			out.Updated++
		case "applied":
			out.Applied++
		case "skipped":
			out.Skipped++
		case "failed":
			out.Failed++
		}
		if e.Persist != nil && (len(e.State.Created) != before || e.State.Created[key] != prev) {
			if err := e.Persist(e.State); err != nil {
				return out, fmt.Errorf("mapping: persisting the state ledger after %s: %w (resources created so far are recorded up to the previous op)", op.Kind, err)
			}
		}
	}

	fillProvisioned(cfg, plan, e.State, e.Target, opts)
	return out, nil
}

// bindAccount ties the ledger to the target account and refuses one that
// belongs to another. A dry run binds nothing.
func (e *Executor) bindAccount() error {
	if e.Target.DryRun {
		return nil
	}
	if owner := e.State.AccountSid; owner != "" && owner != e.Target.AccountSid {
		return fmt.Errorf("mapping: the state ledger belongs to account %s, not %s; use a separate --state file per account", owner, e.Target.AccountSid)
	}
	e.State.AccountSid = e.Target.AccountSid
	return nil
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
	var form url.Values
	if err == nil {
		form, err = e.resolveForm(op.Form)
	}
	if err == nil && op.Needs != "" {
		_, err = e.resolveRefs("{state:" + op.Needs + "}")
	}
	if err != nil {
		// The parent's own failure is the one to report and fix.
		return OpResult{Op: op, Status: "skipped", Error: err.Error()}
	}

	if op.Key == "" {
		// A domain mapping has no sid of its own to record: it is asserted
		// on every run, and "already associated" is what we want to hear.
		if _, err := e.Client.Update(path, form); err != nil && !isCode(err, codeAlreadyMapped) {
			return OpResult{Op: op, Status: "failed", Error: err.Error()}
		}
		note := ""
		if key := op.ledgerKey(); key != "" {
			domainSid := strings.TrimPrefix(strings.TrimSuffix(path, "/"+aclSurface), "/SIP/Domains/")
			if note, err = e.moveACL(key, domainSid); err != nil {
				return OpResult{Op: op, Status: "failed", Error: err.Error()}
			}
		}
		return OpResult{Op: op, Status: "applied", Note: note}
	}

	if prev := e.State.Created[op.Key]; prev.Sid != "" {
		// The updated resource is the one addressed: its sid does not
		// change, whatever the response body carries.
		resp, err := e.Client.Update(path+"/"+prev.Sid, updateForm(op.Kind, form))
		switch {
		case err == nil && renumbered(op, resp):
			if err := e.dropRenumbered(op.Key, prev, path); err != nil {
				return OpResult{Op: op, Status: "failed", Sid: prev.Sid, Error: err.Error()}
			}
			return e.newLogin(e.create(op, path, form), true)
		case err == nil:
			next := created(op, path, prev.Sid)
			next.Adopted, next.Domain = prev.Adopted, prev.Domain
			note := ""
			if name, _ := resp["domain_name"].(string); name != "" && !strings.EqualFold(name, next.Name) {
				// Up to v0.4.4 a run with another label recorded that one.
				note = fmt.Sprintf("the ledger had the name %s for the SIP domain %s; it is corrected, so give fusion-runtime the new runtime document", next.Name, name)
				next.Name = name
			}
			e.State.Created[op.Key] = next
			return OpResult{Op: op, Status: "updated", Sid: prev.Sid, Note: note}
		case !isNotFound(err):
			return OpResult{Op: op, Status: "failed", Sid: prev.Sid, Error: err.Error()}
		}
		// Deleted on the tenant since the last run: make it again.
		delete(e.State.Created, op.Key)
		return e.newLogin(e.create(op, path, form), true)
	}
	return e.newLogin(e.create(op, path, form), false)
}

// newLogin notes what a new credential asks for when it replaces one, or when
// desk phones were imported already: they refer to a credential by its sid, and
// the one they have may have gone in an earlier run.
func (e *Executor) newLogin(res OpResult, replaced bool) OpResult {
	made := res.Status == "created" || res.Status == "adopted"
	if made && res.Op.Kind == "credential" && (replaced || len(e.State.Devices) > 0) {
		res.Note = res.Op.Note + " has a new login: run devices again for its desk phone in VoiceML Apps and codes for its app, and configure any other phone by hand"
	}
	return res
}

// renumbered reports whether a credential's username is no longer the
// extension's number: FusionPBX changed it since. A username cannot be updated.
func renumbered(op Op, resp map[string]any) bool {
	username, _ := resp["username"].(string)
	return op.Kind == "credential" && username != "" && !strings.EqualFold(username, op.Form.Get("Username"))
}

// dropRenumbered removes the credential of an extension's former number, with
// its code, to make way for the new one. One that was on the tenant before the
// migration only leaves the ledger.
func (e *Executor) dropRenumbered(key string, old Created, path string) error {
	if !old.Adopted {
		if err := e.Client.Delete(path + "/" + old.Sid); err != nil && !isNotFound(err) {
			return fmt.Errorf("the extension's number changed, and the login of the old one could not be deleted: %w", err)
		}
	}
	delete(e.State.Created, key)
	delete(e.State.Codes, strings.TrimPrefix(key, "credential:"))
	return nil
}

// created is the ledger entry of an op's resource.
func created(op Op, collection, sid string) Created {
	return Created{Kind: op.Kind, Sid: sid, Name: op.Form.Get("DomainName"), Path: collection + "/" + sid}
}

// SIPDomainNames are the names of the SIP domains in the ledger, by FusionPBX
// domain uuid.
func (s *State) SIPDomainNames() map[string]string {
	names := map[string]string{}
	for key, c := range s.Created {
		if uuid, ok := strings.CutPrefix(key, "sip_domain:"); ok && c.Name != "" {
			names[uuid] = c.Name
		}
	}
	return names
}

// updateForm is the part of a create form an update of the kind accepts. A SIP
// domain keeps its name.
func updateForm(kind string, form url.Values) url.Values {
	if kind == "sip_domain" {
		form = maps.Clone(form)
		form.Del("DomainName")
		return form
	}
	keep, ok := updateFields[kind]
	if !ok {
		return form
	}
	out := url.Values{}
	for _, k := range keep {
		if v, has := form[k]; has {
			out[k] = v
		}
	}
	return out
}

// executePhone looks up the IncomingPhoneNumber sid by E.164 and updates
// its voice routing. Migration never claims numbers: a lookup miss is a
// skip with a clear reason (the DID has not been ported to the tenant yet).
func (e *Executor) executePhone(op Op) OpResult {
	number := op.Form.Get("PhoneNumber")

	entry, note := e.State.Created[op.Key], ""
	known := entry.Sid != ""
	if !known {
		q := url.Values{"PhoneNumber": {number}}
		resp, err := e.Client.Get("/IncomingPhoneNumbers", q)
		if err != nil {
			return OpResult{Op: op, Status: "failed", Error: err.Error()}
		}
		row := numberRow(resp, number)
		if sidOf(row) == "" {
			return OpResult{Op: op, Status: "skipped",
				Error: number + " is not an IncomingPhoneNumber on this tenant (port/claim it first, then re-run)"}
		}
		entry = Created{Kind: op.Kind, Sid: sidOf(row)}
		// With a lost ledger the number already points at the runtime, and
		// what it did before is not known any more.
		if assigned := op.Form.Get("VoiceUrl"); row["voice_url"] != assigned {
			entry.Previous = routingOf(row, assigned)
		}
		// It may be an announcement for outages, so it stays.
		if fallback, _ := row["voice_fallback_url"].(string); fallback != "" {
			note = fmt.Sprintf("%s keeps its VoiceFallbackUrl %s, which gets its calls when fusion-runtime fails; remove it by hand if it belongs to the former setup", number, fallback)
		}
		// Before the change: when its answer is lost, the next run finds the
		// number pointing at the runtime and cannot tell what it did before.
		e.State.Created[op.Key] = entry
		if err := e.persist(); err != nil {
			return OpResult{Op: op, Status: "failed", Sid: entry.Sid, Error: err.Error()}
		}
	}

	form := url.Values{}
	for k, v := range op.Form {
		if k != "PhoneNumber" {
			form[k] = v
		}
	}
	// A number bound to an application ignores its VoiceUrl.
	form.Set("VoiceApplicationSid", "")

	_, err := e.Client.Update("/IncomingPhoneNumbers/"+entry.Sid, form)
	if isNotFound(err) && known {
		// Released since the last run, and possibly claimed again.
		delete(e.State.Created, op.Key)
		return e.executePhone(op)
	}
	if err != nil {
		res := OpResult{Op: op, Status: "failed", Sid: entry.Sid, Error: err.Error()}
		if !known && refused(err) {
			delete(e.State.Created, op.Key)
			if err := e.persist(); err != nil {
				res.Error += "; " + err.Error()
			}
		}
		return res
	}
	if entry.Previous != nil {
		previous := *entry.Previous
		previous.Assigned = op.Form.Get("VoiceUrl")
		entry.Previous = &previous
	}
	e.State.Created[op.Key] = entry
	return OpResult{Op: op, Status: "updated", Sid: entry.Sid, Note: note}
}

// refused reports whether VoiceML answered that it did not make a change. After
// any other failure the change may have been made.
func refused(err error) bool {
	var answer *APIError
	return errors.As(err, &answer) && answer.Status < 500 && answer.Status != http.StatusTooManyRequests
}

// resolveRefs substitutes every {state:<key>} with the recorded sid. An
// unresolved ref means the parent op failed; the child is skipped rather
// than being posted with a broken reference.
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

// sidOf extracts the "sid" field from a response body ("" when absent).
func sidOf(resp map[string]any) string {
	sid, _ := resp["sid"].(string)
	return sid
}

// numberRow finds the IncomingPhoneNumbers list row whose phone_number is
// exactly the requested E.164 number (nil when absent). The list filter is a
// pattern match on Twilio-compatible APIs, so the first row is not
// necessarily the number.
func numberRow(resp map[string]any, number string) map[string]any {
	list, _ := resp["incoming_phone_numbers"].([]any)
	for _, item := range list {
		if row, _ := item.(map[string]any); row["phone_number"] == number {
			return row
		}
	}
	return nil
}

// fillProvisioned records the VoiceML side of the migration on the IR's
// Provisioned section (dry runs fill names without sids). The sids are the
// ledger's: a resource whose update failed is still there, and leaving it out
// would take a working trunk or domain from the runtime.
func fillProvisioned(cfg *model.Config, plan *PlanResult, state *State, t Target, opts Options) {
	if cfg == nil {
		return
	}
	p := &cfg.Provisioned
	p.AccountSid = t.AccountSid
	p.APIBaseURL = t.BaseURL
	p.RuntimeBaseURL = opts.RuntimeBaseURL
	p.SIPDomains = maps.Clone(plan.SIPDomains)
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
	for _, op := range plan.Ops {
		if op.Executable() && op.Key != "" && !t.DryRun {
			byKey[op.Key] = state.Created[op.Key].Sid
		}
	}
	for _, d := range cfg.Domains {
		if key := "sip_domain:" + d.UUID; byKey[key] != "" {
			setSid(&p.SIPDomains, d.Name, state.Created[key].Name)
		}
		setSid(&p.SIPDomainSids, d.UUID, byKey["sip_domain:"+d.UUID])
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
	for _, g := range cfg.Gateways {
		setSid(&p.ByocTrunks, g.UUID, byKey["byoc_trunk:"+g.UUID])
	}
	for number := range plan.Phones {
		setSid(&p.PhoneNumbers, number, byKey["phone:"+number])
	}
}

// Leftover is a resource from an earlier run that the plan no longer has.
type Leftover struct {
	Key  string // in the ledger
	Kind string
	Name string // what it stands for in FusionPBX, as far as that is known
	Path string
}

// Leftovers lists what the ledger records and the plan does not contain. map
// deletes it only when asked to (Prune), so that a disabled extension can still register, and an
// address removed from an ACL can still call. Phone numbers are not listed:
// they keep their routing in a run without the flag that assigns them.
func (s *State) Leftovers(plan *PlanResult, cfg *model.Config) []Leftover {
	planned := plan.keys()
	names := map[string]string{}
	for _, x := range cfg.Extensions {
		names[x.UUID] = "extension " + x.Extension
	}
	for _, g := range cfg.Gateways {
		names[g.UUID] = "gateway " + g.Name
	}
	for _, d := range cfg.Domains {
		names[d.UUID] = "domain " + d.Name
	}
	for _, a := range cfg.ACLs {
		names[a.UUID] = "ACL " + a.Name
	}
	var out []Leftover
	for _, key := range slices.Sorted(maps.Keys(s.Created)) {
		c := s.Created[key]
		if planned[key] || c.Kind == "phone_number" {
			continue
		}
		_, id, _ := strings.Cut(key, ":")
		uuid, address, _ := strings.Cut(id, ":") // ip_address:<acl>:<cidr>
		name := names[uuid]
		if name == "" {
			name = uuid + " (no longer in FusionPBX)"
		}
		path := c.Path
		if path == "" {
			path = c.Sid
		}
		out = append(out, Leftover{Key: key, Kind: c.Kind, Name: strings.TrimSpace(name + " " + address), Path: path})
	}
	return out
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
