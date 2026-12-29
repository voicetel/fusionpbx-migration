package mapping

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

// ProvisionCode is a single-use code that signs a VoiceML app in as an
// extension. VoiceML shows it once and cannot list it again, so the ledger
// is its only record.
type ProvisionCode struct {
	Sid           string    `json:"sid"`
	Code          string    `json:"code"`
	ExpiresAt     time.Time `json:"expires_at"`
	Extension     string    `json:"extension"`
	Domain        string    `json:"domain"`         // SIP domain name
	CredentialSid string    `json:"credential_sid"` // the credential it signs in with
}

// CodeResult is the outcome for one extension.
type CodeResult struct {
	ExtensionUUID string
	Extension     string // <extension>@<SIP domain>
	Status        string // minted, valid, planned, skipped, failed
	Detail        string
}

// CodeOptions steer MintCodes.
type CodeOptions struct {
	// Extensions limits the run to these numbers ("" entries ignored; empty
	// = all).
	Extensions []string
	// Renew replaces codes that have not expired. VoiceML does not say
	// whether a code was used, so a second code for the same extension is
	// something the operator asks for.
	Renew bool
	Now   func() time.Time // default time.Now
}

// errProvisioningOff stops a run: no extension can get a code.
var errProvisioningOff = errors.New("VoiceML answers that device provisioning is not enabled on this platform; no codes can be created")

// MintCodes creates a provision code for every migrated extension that can
// use one and has none that is still valid. It needs the ledger of a
// completed map run. A dry run only says what would happen.
func (e *Executor) MintCodes(cfg *model.Config, o CodeOptions) ([]CodeResult, error) {
	if err := e.bindAccount(); err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	for _, name := range o.Extensions {
		if name = strings.TrimSpace(name); name != "" && !slices.ContainsFunc(cfg.Extensions, func(x model.Extension) bool { return x.Enabled && x.Extension == name }) {
			return nil, fmt.Errorf("mapping: --extension: no enabled extension %q in the IR", name)
		}
	}
	checks := CheckCredentials(cfg)
	var out []CodeResult
	for i := range cfg.Extensions {
		x := &cfg.Extensions[i]
		if !x.Enabled || !wanted(o.Extensions, x.Extension) {
			continue
		}
		r, err := e.mintCode(x, checks[x.UUID], o)
		out = append(out, r)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func wanted(names []string, name string) bool {
	names = slices.DeleteFunc(slices.Clone(names), func(s string) bool { return strings.TrimSpace(s) == "" })
	return len(names) == 0 || slices.ContainsFunc(names, func(s string) bool { return strings.TrimSpace(s) == name })
}

// mintCode handles one extension. The error is one that ends the run.
func (e *Executor) mintCode(x *model.Extension, check CredentialCheck, o CodeOptions) (CodeResult, error) {
	domain := e.State.Created["sip_domain:"+x.DomainUUID].Name
	list := e.State.Created["credential_list:"+x.DomainUUID].Sid
	cred := e.State.Created["credential:"+x.UUID].Sid
	r := CodeResult{ExtensionUUID: x.UUID, Extension: x.Extension + "@" + domain}
	result := func(status, detail string) CodeResult {
		r.Status, r.Detail = status, detail
		return r
	}
	switch {
	case check.Refused != "":
		r.Extension = x.Extension
		return result("skipped", "it has no VoiceML credential: "+check.Refused), nil
	case check.AppProblem != "":
		return result("skipped", "a VoiceML app cannot sign in with it: "+check.AppProblem), nil
	case domain == "" || list == "" || cred == "":
		r.Extension = x.Extension
		return result("skipped", "it has no VoiceML credential in the ledger; run map --execute first"), nil
	}

	old, have := e.State.Codes[x.UUID]
	current := have && e.State.usable(x, old, o.Now())
	if current && !o.Renew {
		return result("valid", "code already created, valid until "+old.ExpiresAt.Format(time.DateOnly)), nil
	}
	if e.Target.DryRun {
		return result("planned", "a code would be created"), nil
	}

	path := "/SIP/CredentialLists/" + list + "/Credentials/" + cred + "/ProvisionCodes"
	if current {
		if err := e.Client.Delete(path + "/" + old.Sid); err != nil && !isNotFound(err) {
			return result("failed", "revoking the previous code: "+err.Error()), nil
		}
		delete(e.State.Codes, x.UUID)
	}
	// If the answer is lost, so is the code: it cannot be looked up. The
	// next run creates another, and the lost one expires unused.
	resp, err := e.Client.Create(path, url.Values{"Domain": {domain}}, e.idempotencyKey(Op{Key: "code:" + x.UUID}))
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusServiceUnavailable {
			return result("failed", err.Error()), errors.Join(errProvisioningOff, e.persist())
		}
		return result("failed", err.Error()), e.persist()
	}
	code, _ := resp["code"].(string)
	expiry, _ := resp["expires_at"].(string)
	expires, timeErr := time.Parse(time.RFC3339, expiry)
	if sidOf(resp) == "" || code == "" || timeErr != nil {
		return result("failed", "the response carried no usable code"), e.persist()
	}
	if e.State.Codes == nil {
		e.State.Codes = map[string]ProvisionCode{}
	}
	e.State.Codes[x.UUID] = ProvisionCode{Sid: sidOf(resp), Code: code, ExpiresAt: expires,
		Extension: x.Extension, Domain: domain, CredentialSid: cred}
	return result("minted", "valid until "+expires.Format(time.DateOnly)), e.persist()
}

func (e *Executor) persist() error {
	if e.Persist == nil {
		return nil
	}
	if err := e.Persist(e.State); err != nil {
		return fmt.Errorf("mapping: persisting the state ledger: %w", err)
	}
	return nil
}

// Handover is one line of the list that goes to whoever sets the apps up.
type Handover struct {
	Extension string    `json:"extension"`
	Name      string    `json:"name"`
	Email     string    `json:"email"` // the mailbox's notification address
	Domain    string    `json:"sip_domain"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

// usable reports whether a code signs an app in as the extension at now: not
// when it was made for a credential or a SIP domain that has been replaced.
func (s *State) usable(x *model.Extension, c ProvisionCode, now time.Time) bool {
	return c.ExpiresAt.After(now) && c.CredentialSid == s.Created["credential:"+x.UUID].Sid &&
		c.Domain == s.Created["sip_domain:"+x.DomainUUID].Name
}

// Handovers lists the ledger's codes that are usable at now, in extension
// order. A disabled extension's is not handed out, though it may still work.
func (s *State) Handovers(cfg *model.Config, now time.Time) []Handover {
	mail := map[string]string{}
	for _, v := range cfg.Voicemails {
		mail[v.DomainUUID+"\x00"+v.Extension] = v.MailTo
	}
	var out []Handover
	for i := range cfg.Extensions {
		x := &cfg.Extensions[i]
		c, ok := s.Codes[x.UUID]
		if !ok || !x.Enabled || !s.usable(x, c, now) {
			continue
		}
		out = append(out, Handover{Extension: x.Extension, Name: x.EffectiveCIDName,
			Email: mail[x.DomainUUID+"\x00"+x.Extension], Domain: c.Domain, Code: c.Code, ExpiresAt: c.ExpiresAt})
	}
	slices.SortStableFunc(out, func(a, b Handover) int {
		return strings.Compare(a.Domain+"\x00"+a.Extension, b.Domain+"\x00"+b.Extension)
	})
	return out
}
