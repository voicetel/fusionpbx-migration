package mapping

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// PhoneRouting is what a phone number did before map pointed it at
// fusion-runtime.
type PhoneRouting struct {
	VoiceURL             string `json:"voice_url"`
	VoiceMethod          string `json:"voice_method"`
	VoiceApplicationSid  string `json:"voice_application_sid"`
	StatusCallback       string `json:"status_callback"`
	StatusCallbackMethod string `json:"status_callback_method"`

	// Assigned is the VoiceUrl map set. A number that points elsewhere by
	// now was changed by someone else and is left alone.
	Assigned string `json:"assigned"`
}

func routingOf(row map[string]any, assigned string) *PhoneRouting {
	get := func(k string) string { v, _ := row[k].(string); return v }
	return &PhoneRouting{
		VoiceURL:             get("voice_url"),
		VoiceMethod:          get("voice_method"),
		VoiceApplicationSid:  get("voice_application_sid"),
		StatusCallback:       get("status_callback"),
		StatusCallbackMethod: get("status_callback_method"),
		Assigned:             assigned,
	}
}

func (p *PhoneRouting) form() url.Values {
	f := url.Values{
		"VoiceUrl":            {p.VoiceURL},
		"VoiceApplicationSid": {p.VoiceApplicationSid},
		"StatusCallback":      {p.StatusCallback},
	}
	if p.VoiceMethod != "" {
		f.Set("VoiceMethod", p.VoiceMethod)
	}
	if p.StatusCallbackMethod != "" {
		f.Set("StatusCallbackMethod", p.StatusCallbackMethod)
	}
	return f
}

// TeardownResult is the outcome for one ledger entry or mapping.
type TeardownResult struct {
	Key    string
	Status string // planned, deleted, restored, kept, failed
	Detail string
}

// teardownOrder deletes children before parents and SIP domains last.
var teardownOrder = []string{"credential", "credential_list", "ip_address", "ip_acl",
	"byoc_trunk", "policy_target", "connection_policy", "application", "sip_domain"}

// credentialSurfaces are the domain mappings of a credential list.
var credentialSurfaces = []string{
	"CredentialListMappings",
	"Auth/Calls/CredentialListMappings",
	"Auth/Registrations/CredentialListMappings",
}

const aclSurface = "IpAccessControlListMappings"

// Teardown undoes what the ledger records and nothing else: phone numbers
// get their former routing back, then codes, mappings and resources are
// deleted. Resources that existed before the migration and were adopted are
// kept unless includeAdopted is set. Each entry leaves the ledger as it is
// done, so an interrupted teardown continues where it stopped. The error is
// one that ends the run.
func (e *Executor) Teardown(includeAdopted bool) ([]TeardownResult, error) {
	if err := e.bindAccount(); err != nil {
		return nil, err
	}
	t := &teardown{e: e, includeAdopted: includeAdopted}
	for _, step := range []func() error{t.phones, t.codes, t.mappings, t.resources} {
		if err := step(); err != nil {
			return t.out, err
		}
	}
	if !e.Target.DryRun && len(e.State.Created) == 0 && len(e.State.Devices) == 0 {
		e.State.ProvisioningAccess = nil // went with the domains
		e.State.AccountSid = ""          // an empty ledger belongs to nobody
		return t.out, e.persist()
	}
	return t.out, nil
}

type teardown struct {
	e              *Executor
	includeAdopted bool
	// prune, when set, limits the run to these ledger keys; a value is the
	// reason to keep that one all the same.
	prune map[string]string
	out   []TeardownResult
}

func (t *teardown) note(key, status, detail string) {
	t.out = append(t.out, TeardownResult{Key: key, Status: status, Detail: detail})
}

// kept reports whether an entry's resource stays: one the migration only
// adopted or, in a prune, one that is not to go.
func (t *teardown) kept(key string, c Created) bool {
	if t.prune != nil {
		if reason, listed := t.prune[key]; !listed || reason != "" {
			return true
		}
	}
	return c.Adopted && !t.includeAdopted
}

// remove deletes one path; done runs when it is gone (404 included).
func (t *teardown) remove(key, path string, done func()) error {
	if t.e.Target.DryRun {
		t.note(key, "planned", "DELETE "+path)
		return nil
	}
	if err := t.e.Client.Delete(path); err != nil && !isNotFound(err) {
		t.note(key, "failed", err.Error())
		return nil
	}
	done()
	t.note(key, "deleted", path)
	return t.e.persist()
}

// keysOf returns the ledger keys of a kind, sorted.
func (t *teardown) keysOf(kind string) []string {
	var keys []string
	for k, c := range t.e.State.Created {
		if c.Kind == kind {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func (t *teardown) phones() error {
	for _, key := range t.keysOf("phone_number") {
		c := t.e.State.Created[key]
		if t.e.Target.DryRun {
			t.note(key, "planned", "restore the routing from before the migration")
			continue
		}
		status, detail, err := t.restorePhone(c)
		if err != nil {
			t.note(key, "failed", err.Error())
			continue
		}
		delete(t.e.State.Created, key)
		t.note(key, status, detail)
		if err := t.e.persist(); err != nil {
			return err
		}
	}
	return nil
}

func (t *teardown) restorePhone(c Created) (status, detail string, err error) {
	path := "/IncomingPhoneNumbers/" + c.Sid
	if c.Previous == nil {
		return "kept", "its routing from before the migration is not in the ledger; check its VoiceUrl by hand", nil
	}
	row, err := t.e.Client.Get(path, nil)
	switch {
	case isNotFound(err):
		return "kept", "no longer on the tenant", nil
	case err != nil:
		return "", "", err
	}
	if now, _ := row["voice_url"].(string); now != c.Previous.Assigned {
		return "kept", "its VoiceUrl was changed after the migration", nil
	}
	if _, err := t.e.Client.Update(path, c.Previous.form()); err != nil {
		return "", "", err
	}
	return "restored", "VoiceUrl " + orNone(c.Previous.VoiceURL), nil
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func (t *teardown) codes() error {
	state := t.e.State
	uuids := make([]string, 0, len(state.Codes))
	for uuid := range state.Codes {
		uuids = append(uuids, uuid)
	}
	slices.Sort(uuids)
	for _, uuid := range uuids {
		c := state.Codes[uuid]
		cred, tracked := state.Created["credential:"+uuid]
		key := "code:" + uuid
		switch {
		case tracked && cred.Path != "" && cred.Sid == c.CredentialSid:
			if err := t.remove(key, cred.Path+"/ProvisionCodes/"+c.Sid, func() { delete(state.Codes, uuid) }); err != nil {
				return err
			}
		case tracked && cred.Path == "" && cred.Sid == c.CredentialSid:
			// The credential is still in the ledger but lacks its path, so
			// resources() cannot delete it either: its code may still be live.
			// Keep it in the ledger so a later run (after map refreshes the
			// path) can still revoke it.
			if t.e.Target.DryRun {
				t.note(key, "planned", "keep the code record until the credential's ledger path is refreshed")
			} else {
				t.note(key, "kept", "its credential's ledger entry has no path, so the code was not revoked; run map --execute to refresh the ledger, then tear down again")
			}
		default:
			// The credential is not in this ledger or was replaced by a new
			// SID (the old credential and its codes are gone): drop only the
			// stale ledger row, with a result and an immediate persist.
			if t.e.Target.DryRun {
				t.note(key, "planned", "remove the stale provision-code record from the ledger")
				continue
			}
			delete(state.Codes, uuid)
			t.note(key, "deleted", "its credential is no longer tracked in this ledger; removed the stale code record")
			if err := t.e.persist(); err != nil {
				return err
			}
		}
	}
	return nil
}

// mappings unmaps lists from domains. It matters when one side stays: a
// mapping between two adopted resources is not ours to remove, because it
// may have been there before.
func (t *teardown) mappings() error {
	for _, dk := range t.keysOf("sip_domain") {
		domain := t.e.State.Created[dk]
		lists := map[string][]string{"credential_list:" + strings.TrimPrefix(dk, "sip_domain:"): credentialSurfaces}
		for _, ak := range t.keysOf("ip_acl") {
			lists[ak] = []string{aclSurface}
		}
		keys := make([]string, 0, len(lists))
		for k := range lists {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, lk := range keys {
			list, ok := t.e.State.Created[lk]
			if !ok || t.kept(dk, domain) && t.kept(lk, list) {
				continue
			}
			for _, surface := range lists[lk] {
				path := "/SIP/Domains/" + domain.Sid + "/" + surface + "/" + list.Sid
				if err := t.remove(fmt.Sprintf("mapping %s → %s", lk, dk), path, func() {}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (t *teardown) resources() error {
	state := t.e.State
	for _, kind := range teardownOrder {
		for _, key := range t.keysOf(kind) {
			c := state.Created[key]
			reason, listed := t.prune[key]
			switch {
			case t.prune != nil && !listed:
				continue // the plan has it
			case reason != "":
				t.note(key, "kept", reason)
				continue
			case t.kept(key, c) && t.prune != nil:
				t.note(key, "kept", "it existed before the migration; delete it by hand if it is not needed")
				continue
			case t.kept(key, c):
				t.note(key, "kept", "it existed before the migration, which updated its settings (--include-adopted deletes it)")
				continue
			case c.Path == "" && t.prune != nil:
				t.note(key, "failed", "the ledger is from an older version and lacks its path; delete "+c.Sid+" by hand")
				continue
			case c.Path == "":
				t.note(key, "failed", "the ledger is from an older version and lacks its path; run map --execute once to refresh it")
				continue
			}
			err := t.remove(key, c.Path, func() {
				delete(state.Created, key)
				if uuid, ok := strings.CutPrefix(key, "credential:"); ok {
					delete(state.Passwords, uuid)
					if t.prune != nil {
						delete(state.Codes, uuid) // went with the credential
					}
				}
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}
