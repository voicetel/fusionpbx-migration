package mapping

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
)

// Error codes VoiceML answers when a create names something that exists.
const (
	codeAlreadyMapped = 21231 // a list already associated with the domain
	codeDomainTaken   = 21232 // a *.vml.voice.tel name, unique across all accounts
	codeNameTaken     = 21240 // credential list or username (also: weak password)
)

// naturalKey says how to find a resource kind by what the plan calls it,
// when the ledger does not know its sid.
type naturalKey struct {
	list  string   // array key of the list response
	match []string // form field, response field, pairs that identify it
	// unique marks names the platform itself refuses to duplicate. The
	// other kinds are looked up before every create, because a second
	// create would silently succeed.
	unique bool
	fold   bool // names are compared ignoring case
}

var naturalKeys = map[string]naturalKey{
	"sip_domain":      {list: "domains", match: []string{"DomainName", "domain_name"}, unique: true, fold: true},
	"credential_list": {list: "credential_lists", match: []string{"FriendlyName", "friendly_name"}, unique: true},
	"credential":      {list: "credentials", match: []string{"Username", "username"}, unique: true, fold: true},
	"application":     {list: "applications", match: []string{"FriendlyName", "friendly_name"}},
	"ip_acl":          {list: "ip_access_control_lists", match: []string{"FriendlyName", "friendly_name"}},
	"ip_address": {list: "ip_addresses", match: []string{
		"IpAddress", "ip_address", "CidrPrefixLength", "cidr_prefix_length"}},
	"connection_policy": {list: "connection_policies", match: []string{"FriendlyName", "friendly_name"}},
	"policy_target":     {list: "targets", match: []string{"FriendlyName", "friendly_name"}},
	"byoc_trunk":        {list: "byoc_trunks", match: []string{"FriendlyName", "friendly_name"}},
}

// find returns the sid of the tenant's existing resource an op would
// create, or "".
func (e *Executor) find(op Op, path string, form url.Values) (string, error) {
	nk, ok := naturalKeys[op.Kind]
	if !ok {
		return "", nil
	}
	rows, cached := e.lists[path]
	if !cached {
		var err error
		if rows, err = e.Client.List(path, nk.list); err != nil {
			return "", fmt.Errorf("looking for an existing %s: %w", op.Kind, err)
		}
		if e.lists != nil {
			e.lists[path] = rows
		}
	}
	var sids []string
	for _, row := range rows {
		if nk.matches(row, form) {
			if sid := sidOf(row); sid != "" {
				sids = append(sids, sid)
			}
		}
	}
	switch len(sids) {
	case 0:
		return "", nil
	case 1:
	default:
		return "", fmt.Errorf("the tenant has %d resources that match this %s (%s); delete the extra ones and re-run",
			len(sids), op.Kind, strings.Join(sids, ", "))
	}
	for key, c := range e.State.Created {
		if c.Sid == sids[0] && key != op.Key && (e.planned == nil || e.planned[key]) {
			return "", fmt.Errorf("the matching %s %s already belongs to %q in the ledger; two parts of the plan use the same name (if extensions exchanged their numbers in FusionPBX, run map again)",
				op.Kind, sids[0], key)
		}
	}
	return sids[0], nil
}

func (nk naturalKey) matches(row map[string]any, form url.Values) bool {
	for i := 0; i < len(nk.match); i += 2 {
		want, got := form.Get(nk.match[i]), ""
		if v, ok := row[nk.match[i+1]]; ok && v != nil {
			got = fmt.Sprint(v)
		}
		if got != want && (!nk.fold || !strings.EqualFold(got, want)) {
			return false
		}
	}
	return true
}

// create makes the op's resource, or adopts the one that is already there.
// It never leaves a resource behind that the ledger does not know: a create
// whose outcome is unknown (a 5xx, a dropped connection) is followed by a
// lookup.
func (e *Executor) create(op Op, path string, form url.Values) OpResult {
	fail := func(err error) OpResult { return OpResult{Op: op, Status: "failed", Error: err.Error()} }

	if nk, ok := naturalKeys[op.Kind]; ok && !nk.unique {
		switch sid, err := e.find(op, path, form); {
		case err != nil:
			return fail(err)
		case sid != "":
			return e.adopt(op, path, form, sid, true)
		}
	}

	resp, err := e.Client.Create(path, form, e.idempotencyKey(op))
	if err != nil {
		dup := isCode(err, codeDomainTaken, codeNameTaken)
		if !dup && !outcomeUnknown(err) {
			return fail(err)
		}
		sid, findErr := e.find(op, path, form)
		switch {
		case findErr != nil:
			return fail(fmt.Errorf("%w; then %w", err, findErr))
		case sid != "":
			// After a duplicate answer it was there before this run. After an
			// unknown outcome it is most likely the one just requested; for
			// a kind with unique names that cannot be told apart, so it
			// counts as adopted, which a teardown leaves alone.
			return e.adopt(op, path, form, sid, dup || naturalKeys[op.Kind].unique)
		case isCode(err, codeDomainTaken):
			return fail(fmt.Errorf("%w (the name belongs to another VoiceML account: names under the SIP domain suffix are shared by all accounts; "+
				"choose a different label with --domain-label)", err))
		case dup:
			return fail(err)
		}
		// Not there after all: the create did not happen, so try once more.
		if resp, err = e.Client.Create(path, form, e.idempotencyKey(op)); err != nil {
			return fail(err)
		}
	}
	sid := sidOf(resp)
	if sid == "" {
		return fail(errors.New("response carried no sid"))
	}
	e.State.Created[op.Key] = created(op, path, sid)
	return OpResult{Op: op, Status: "created", Sid: sid}
}

// adopt records an existing resource and brings it in line with the plan.
// existed says that it was there before the migration.
func (e *Executor) adopt(op Op, path string, form url.Values, sid string, existed bool) OpResult {
	entry := created(op, path, sid)
	entry.Adopted = existed
	e.takeOver(op.Key, &entry)
	e.State.Created[op.Key] = entry
	if _, err := e.Client.Update(path+"/"+sid, updateForm(op.Kind, form)); err != nil {
		return OpResult{Op: op, Status: "failed", Sid: sid, Error: err.Error()}
	}
	return OpResult{Op: op, Status: "adopted", Sid: sid}
}

// takeOver removes the entry that the ledger has for the same resource under a
// key the plan no longer has: an extension deleted in FusionPBX and made again
// has a new uuid. The migration made the resource then, not the tenant.
func (e *Executor) takeOver(key string, entry *Created) {
	for old, c := range e.State.Created {
		if c.Sid != entry.Sid || old == key {
			continue
		}
		entry.Adopted, entry.Domain = c.Adopted, c.Domain
		delete(e.State.Created, old)
		was, isCredential := strings.CutPrefix(old, "credential:")
		if !isCredential {
			continue
		}
		delete(e.State.Passwords, was)
		if code, ok := e.State.Codes[was]; ok {
			delete(e.State.Codes, was)
			e.State.Codes[strings.TrimPrefix(key, "credential:")] = code
		}
	}
}

// idempotencyKey identifies one op of one run. It must not repeat across
// runs: VoiceML replays the stored answer for a day, which would hand back
// the sid of a resource deleted in between, or an old refusal.
func (e *Executor) idempotencyKey(op Op) string {
	if e.runID == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b) // never fails (crypto/rand)
		e.runID = hex.EncodeToString(b)
	}
	sum := sha256.Sum256([]byte(e.runID + "\x00" + op.Key + "\x00" + op.Kind))
	return "fusion-migrate-" + hex.EncodeToString(sum[:16])
}

// Existing is a planned resource the tenant already has.
type Existing struct {
	Op  Op
	Sid string
}

// CheckTenant looks up, without changing anything, which resources of a plan
// that are not in the ledger already exist on the tenant and would be
// adopted. A SIP domain name held by another account cannot be seen this
// way; it is refused when the domain is created, before anything else of
// that domain. What belongs to a resource that does not exist yet, such as the
// credentials of a new list, cannot exist either.
func (e *Executor) CheckTenant(plan *PlanResult) ([]Existing, error) {
	var out []Existing
	// The sids found stand in for the ledger's, to look below them. Many
	// credentials share a list, which is read once.
	look := &Executor{Client: e.Client, State: &State{Created: maps.Clone(e.State.Created)}, lists: map[string][]map[string]any{}, planned: plan.keys()}
	if look.State.Created == nil {
		look.State.Created = map[string]Created{}
	}
	for _, op := range plan.Ops {
		if _, known := e.State.Created[op.Key]; known || !op.Executable() || op.Key == "" {
			continue
		}
		path, err := look.resolveRefs(op.Path)
		if err != nil {
			continue // its parent is new
		}
		sid, err := look.find(op, path, op.Form)
		if err != nil {
			return out, err
		}
		if sid != "" {
			out = append(out, Existing{Op: op, Sid: sid})
			look.State.Created[op.Key] = created(op, path, sid)
		}
	}
	return out, nil
}

func isCode(err error, codes ...int) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, c := range codes {
		if ae.Code == c {
			return true
		}
	}
	return false
}

// outcomeUnknown reports whether a failed create may have taken effect: any
// failure that is not a definite refusal.
func outcomeUnknown(err error) bool {
	var ae *APIError
	return !errors.As(err, &ae) || ae.Status >= http.StatusInternalServerError
}

func isNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}
