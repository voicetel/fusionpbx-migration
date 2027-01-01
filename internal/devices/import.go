package devices

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"

	"fusionpbx-migration/internal/mapping"
	"fusionpbx-migration/internal/model"
)

// AccessMode says what protects the phones' configuration files. They hold
// SIP passwords; without a credential, whoever knows or guesses a phone's
// MAC address can download them.
type AccessMode string

const (
	// AccessAuto takes over the username and password phones already use for
	// FusionPBX, and generates a password where there is none VoiceML takes.
	AccessAuto AccessMode = "auto"
	// AccessGenerate always generates one.
	AccessGenerate AccessMode = "generate"
	// AccessNone leaves the domains as they are.
	AccessNone AccessMode = "none"
)

// ParseAccessMode reads a --provisioning-access value.
func ParseAccessMode(s string) (AccessMode, error) {
	m := AccessMode(s)
	if !slices.Contains([]AccessMode{AccessAuto, AccessGenerate, AccessNone}, m) {
		return "", fmt.Errorf("%q is not one of auto, generate, none", s)
	}
	return m, nil
}

// Importer creates the phones of a translated document in VoiceML Apps and
// records them in the state ledger of the map phase.
type Importer struct {
	Client  *Client // nil in a dry run
	State   *mapping.State
	DryRun  bool
	Account string
	Persist func(*mapping.State) error
	Access  AccessMode
	// AllowedCIDRs restricts every imported phone to these networks (nil =
	// leave as it is).
	AllowedCIDRs []string
}

// Result is the outcome for one phone or one domain's access credential.
type Result struct {
	Subject string // MAC address, or "access <domain>"
	Status  string // planned, created, updated, unchanged, warning, skipped, failed
	Detail  string
}

// Batches stay well below the API's 1000 phones and 8 MiB.
const (
	maxBatch      = 200
	maxBatchBytes = 4 << 20
)

// MaxAllowedCIDRs is the most networks one phone's allowed_cidrs may hold.
const MaxAllowedCIDRs = 16

// NormalizeAllowedCIDRs validates a --allowed-cidr list the way VoiceML Apps
// does: bare IPs become /32 or /128, prefixes are masked, duplicates are
// removed and the result is sorted. More than 16 networks or a malformed
// value is refused before any request.
func NormalizeAllowedCIDRs(list []string) ([]string, error) {
	if len(list) > MaxAllowedCIDRs {
		return nil, fmt.Errorf("at most %d networks (got %d)", MaxAllowedCIDRs, len(list))
	}
	seen := map[string]bool{}
	for _, raw := range list {
		field := strings.TrimSpace(raw)
		if field == "" {
			continue
		}
		if addr, err := netip.ParseAddr(field); err == nil {
			addr = addr.Unmap()
			seen[netip.PrefixFrom(addr, addr.BitLen()).String()] = true
			continue
		}
		p, err := netip.ParsePrefix(field)
		if err != nil {
			return nil, fmt.Errorf("%q is not an IP address or CIDR", field)
		}
		seen[p.Masked().String()] = true
	}
	if len(seen) == 0 {
		return nil, nil // no list given: leave the phones' existing restrictions alone
	}
	out := make([]string, 0, len(seen))
	for cidr := range seen {
		out = append(out, cidr)
	}
	sort.Strings(out)
	return out, nil
}

// Run imports the document. Per-phone failures are in the results; the error
// is one that ended the run.
func (im *Importer) Run(cfg *model.Config, doc Document) ([]Result, error) {
	if !im.DryRun && im.State.AccountSid != im.Account {
		return nil, fmt.Errorf("devices: the state ledger belongs to account %q, not %s; run map --execute with it first", im.State.AccountSid, im.Account)
	}
	payload, findings := BuildImportPayload(doc, im.resolve(cfg))
	uuids := map[string]string{} // MAC → FusionPBX device
	for _, rec := range doc.Devices {
		uuids[rec.MAC] = rec.DeviceUUID
	}
	var out []Result
	for _, f := range findings {
		if f.Level == LevelError {
			out = append(out, Result{f.MAC, "skipped", "its extension has no VoiceML credential in the ledger; see the report, fix it and run map --execute first"})
		} else {
			// The phone is still imported; only this additional line is left
			// out, so do not report the phone itself as skipped.
			out = append(out, Result{f.MAC, "warning", fmt.Sprintf("line %s: its extension has no VoiceML credential in the ledger; the phone is imported without it", f.Ref)})
		}
	}
	if im.AllowedCIDRs != nil {
		cidrs, err := NormalizeAllowedCIDRs(im.AllowedCIDRs)
		if err != nil {
			return out, fmt.Errorf("devices: --allowed-cidr: %w", err)
		}
		if cidrs == nil {
			cidrs = []string{}
		}
		raw, err := json.Marshal(cidrs)
		if err != nil {
			return out, err
		}
		for i := range payload.Devices {
			payload.Devices[i].AllowedCIDRs = raw
		}
	}
	chunks := importListChunks(payload)
	if len(payload.Devices) == 0 {
		if im.DryRun || len(chunks) == 0 {
			return out, nil
		}
		domains := domainNamesBySID(cfg, im.State)
		for _, chunk := range chunks {
			answer, warning, err := im.Client.importLists(chunk.extensions, chunk.phoneBooks)
			if err != nil {
				out = append(out, Result{"phone book", "failed", err.Error()})
				return out, err
			}
			if warning != "" {
				out = append(out, Result{"zero-touch", "warning", warning})
			}
			var done bool
			out, done = appendListResults(out, domains, chunk, answer)
			if done {
				break
			}
		}
		return out, nil
	}

	existing := map[string]bool{}
	foreign := map[string]bool{} // SIP domains with phones this ledger does not know
	adopted := map[string]bool{} // SIP domains with phones that were there before the migration
	if !im.DryRun {
		remote, err := im.Client.list()
		if err != nil {
			return out, err
		}
		for _, r := range remote {
			existing[r.MAC] = true
			if d, ours := im.State.Devices[r.MAC]; !ours {
				foreign[r.DomainSID] = true
			} else if d.Adopted {
				adopted[r.DomainSID] = true
			}
		}
	}

	// Access first: a phone's file must not be downloadable, not even for
	// the seconds until the credential is set.
	access, err := im.setAccess(cfg, payload.Devices, foreign, adopted)
	out = append(out, access...)
	if err != nil {
		return out, err
	}
	for _, r := range access {
		if r.Status == "failed" {
			return out, fmt.Errorf("devices: no phones imported, because %s has no provisioning credential (--provisioning-access=none imports without one)", strings.TrimPrefix(r.Subject, "access "))
		}
	}

	domains := domainNamesBySID(cfg, im.State)
	nextChunk, listsDone := 0, false
	for _, batch := range batches(payload.Devices) {
		if im.DryRun {
			for _, d := range batch {
				status := "a new phone"
				if _, ok := im.State.Devices[d.MAC]; ok {
					status = "imported before; would be updated"
				}
				out = append(out, Result{d.MAC, "planned", d.TemplateID + ", " + status})
			}
			continue
		}
		added, err := im.record(batch, uuids, existing)
		if err != nil {
			return out, err
		}
		var lists *importLists
		if nextChunk < len(chunks) && !listsDone {
			lists = &chunks[nextChunk]
			nextChunk++
		}
		results, warning, listAnswer, err := im.Client.importOrDowngrade(batch, lists)
		if err != nil {
			if refusal(err) {
				for mac := range added { // refused: none was made
					delete(im.State.Devices, mac)
				}
				err = errors.Join(err, im.persist())
			}
			return out, err
		}
		if warning != "" {
			out = append(out, Result{"zero-touch", "warning", warning})
		}
		if lists != nil {
			var done bool
			out, done = appendListResults(out, domains, *lists, listAnswer)
			if done {
				listsDone = true
			}
		}
		// Match results to the requested phones by MAC, never by position:
		// the API returns the MAC of every result, and an unexpected order
		// must not record one phone's outcome under another's MAC.
		byMAC := make(map[string]importResult, len(results))
		requested := make(map[string]bool, len(batch))
		for _, d := range batch {
			requested[d.MAC] = true
		}
		for _, r := range results {
			mac := strings.ToLower(strings.TrimSpace(r.MAC))
			if mac != "" && !requested[mac] {
				out = append(out, Result{mac, "failed", "the import API returned a result for a phone that was not requested"})
				continue
			}
			if mac != "" {
				if _, dup := byMAC[mac]; dup {
					out = append(out, Result{mac, "failed", "the import API returned more than one result for this phone"})
					continue
				}
			}
			byMAC[mac] = r
		}
		for _, d := range batch {
			r, ok := byMAC[d.MAC]
			if !ok {
				out = append(out, Result{d.MAC, "failed", "the import API returned no result for this phone"})
				continue
			}
			detail := strings.Join(append([]string{d.TemplateID}, r.Warnings...), "; ")
			if r.Result != "created" && r.Result != "updated" {
				if added[d.MAC] && r.Result != resultUnknown {
					delete(im.State.Devices, d.MAC)
				}
				out = append(out, Result{d.MAC, "failed", r.Reason})
				continue
			}
			im.State.Devices[d.MAC] = mapping.ImportedDevice{DeviceUUID: uuids[d.MAC], Adopted: im.State.Devices[d.MAC].Adopted}
			out = append(out, Result{d.MAC, r.Result, detail})
		}
		if err := im.persist(); err != nil {
			return out, err
		}
	}
	if im.DryRun || listsDone {
		return out, nil
	}
	for ; nextChunk < len(chunks); nextChunk++ {
		chunk := chunks[nextChunk]
		answer, warning, err := im.Client.importLists(chunk.extensions, chunk.phoneBooks)
		if err != nil {
			out = append(out, Result{"phone book", "failed", err.Error()})
			return out, err
		}
		if warning != "" {
			out = append(out, Result{"zero-touch", "warning", warning})
		}
		var done bool
		out, done = appendListResults(out, domains, chunk, answer)
		if done {
			break
		}
	}
	return out, nil
}

const maxImportListItems = 1000

// importListChunks splits the phone book lists into requests the import API
// accepts: at most 1000 extensions and 1000 phone books per request.
func importListChunks(payload ImportPayload) []importLists {
	n := max((len(payload.Extensions)+maxImportListItems-1)/maxImportListItems,
		(len(payload.PhoneBooks)+maxImportListItems-1)/maxImportListItems)
	chunks := make([]importLists, 0, n)
	for i := 0; i < n; i++ {
		var chunk importLists
		start := i * maxImportListItems
		if start < len(payload.Extensions) {
			chunk.extensions = payload.Extensions[start:min(start+maxImportListItems, len(payload.Extensions))]
		}
		if start < len(payload.PhoneBooks) {
			chunk.phoneBooks = payload.PhoneBooks[start:min(start+maxImportListItems, len(payload.PhoneBooks))]
		}
		chunks = append(chunks, chunk)
	}
	return chunks
}

func domainNamesBySID(cfg *model.Config, state *mapping.State) map[string]string {
	names := map[string]string{}
	for _, d := range cfg.Domains {
		names[d.UUID] = d.Name
	}
	out := map[string]string{}
	if state == nil {
		return out
	}
	for key, c := range state.Created {
		uuid, ok := strings.CutPrefix(key, "sip_domain:")
		if !ok || c.Sid == "" {
			continue
		}
		if name := names[uuid]; name != "" {
			out[c.Sid] = name
		}
	}
	return out
}

func extensionEntrySubject(domains map[string]string, domainSID, username string) string {
	name := domains[domainSID]
	if name == "" {
		name = domainSID
	}
	return "phone book entry " + username + "@" + name
}

func phoneBookSubject(domains map[string]string, domainSID string) string {
	name := domains[domainSID]
	if name == "" {
		name = domainSID
	}
	return "phone book " + name
}

// appendListResults reports refused or unconfirmed phone book rows. Saved and
// unchanged rows stay quiet, as a site can have many extensions; done is true
// when this VoiceML Apps ignores the lists, so further chunks are not sent.
func appendListResults(out []Result, domains map[string]string, sent importLists, answer importListAnswer) ([]Result, bool) {
	if answer.unsupported {
		out = append(out, Result{"phone book", "warning",
			"this VoiceML Apps version does not import extension names or phone book switches; run devices again after its update"})
		return out, true
	}
	ignored := false
	if len(sent.extensions) > 0 {
		if !answer.extensionsPresent {
			ignored = true
		} else {
			requested := map[string]bool{}
			for _, item := range sent.extensions {
				requested[item.DomainSID+"\x00"+item.Username] = true
			}
			byKey := map[string]importExtensionResult{}
			for _, r := range answer.extensions {
				key := r.DomainSID + "\x00" + r.Username
				if !requested[key] {
					out = append(out, Result{extensionEntrySubject(domains, r.DomainSID, r.Username), "failed",
						"the import API returned a result for an extension that was not requested"})
					continue
				}
				if _, dup := byKey[key]; dup {
					out = append(out, Result{extensionEntrySubject(domains, r.DomainSID, r.Username), "failed",
						"the import API returned more than one result for this phone book entry"})
					continue
				}
				byKey[key] = r
			}
			for _, item := range sent.extensions {
				subject := extensionEntrySubject(domains, item.DomainSID, item.Username)
				r, ok := byKey[item.DomainSID+"\x00"+item.Username]
				if !ok {
					out = append(out, Result{subject, "failed", "the import API returned no result for this phone book entry"})
					continue
				}
				switch r.Result {
				case "saved", "unchanged":
				case "refused":
					out = append(out, Result{subject, "failed", r.Reason})
				default:
					out = append(out, Result{subject, "failed", fmt.Sprintf("unexpected import result %q", r.Result)})
				}
			}
		}
	}
	if len(sent.phoneBooks) > 0 {
		if !answer.phoneBooksPresent {
			ignored = true
		} else {
			requested := map[string]bool{}
			for _, item := range sent.phoneBooks {
				requested[item.DomainSID] = true
			}
			bySID := map[string]importPhoneBookResult{}
			for _, r := range answer.phoneBooks {
				if !requested[r.DomainSID] {
					out = append(out, Result{phoneBookSubject(domains, r.DomainSID), "failed",
						"the import API returned a result for a phone book that was not requested"})
					continue
				}
				if _, dup := bySID[r.DomainSID]; dup {
					out = append(out, Result{phoneBookSubject(domains, r.DomainSID), "failed",
						"the import API returned more than one result for this phone book"})
					continue
				}
				bySID[r.DomainSID] = r
			}
			for _, item := range sent.phoneBooks {
				subject := phoneBookSubject(domains, item.DomainSID)
				r, ok := bySID[item.DomainSID]
				if !ok {
					out = append(out, Result{subject, "failed", "the import API returned no result for this phone book"})
					continue
				}
				switch r.Result {
				case "saved", "unchanged":
				case "refused":
					out = append(out, Result{subject, "failed", r.Reason})
				default:
					out = append(out, Result{subject, "failed", fmt.Sprintf("unexpected import result %q", r.Result)})
				}
			}
		}
	}
	if ignored {
		out = append(out, Result{"phone book", "warning",
			"this VoiceML Apps ignored the extension names or phone book switches; run devices again after its update"})
	}
	return out, ignored
}

// record puts the phones of a batch that the ledger does not have into it, and
// returns their MACs. That comes before the request: when its answer is lost, the
// next run finds the phones on the account and cannot tell who made them.
func (im *Importer) record(batch []ImportDevice, uuids map[string]string, existing map[string]bool) (map[string]bool, error) {
	if im.State.Devices == nil {
		im.State.Devices = map[string]mapping.ImportedDevice{}
	}
	added := map[string]bool{}
	for _, d := range batch {
		if _, known := im.State.Devices[d.MAC]; !known {
			added[d.MAC] = true
			im.State.Devices[d.MAC] = mapping.ImportedDevice{DeviceUUID: uuids[d.MAC], Adopted: existing[d.MAC]}
		}
	}
	if len(added) == 0 {
		return added, nil
	}
	return added, im.persist()
}

// resolve finds the SIP domain and credential map made for an extension.
func (im *Importer) resolve(cfg *model.Config) func(string) (string, string, bool) {
	domainOf := map[string]string{}
	for _, x := range cfg.Extensions {
		domainOf[x.UUID] = x.DomainUUID
	}
	return func(extension string) (string, string, bool) {
		domain := im.State.Created["sip_domain:"+domainOf[extension]].Sid
		credential := im.State.Created["credential:"+extension].Sid
		return domain, credential, domain != "" && credential != ""
	}
}

func (im *Importer) persist() error {
	if im.Persist == nil {
		return nil
	}
	if err := im.Persist(im.State); err != nil {
		return fmt.Errorf("devices: persisting the state ledger: %w", err)
	}
	return nil
}

func batches(in []ImportDevice) [][]ImportDevice {
	var out [][]ImportDevice
	size := 0
	for _, d := range in {
		raw, _ := json.Marshal(d)
		if n := len(out); n == 0 || len(out[n-1]) == maxBatch || size+len(raw) > maxBatchBytes {
			out, size = append(out, nil), 0
		}
		out[len(out)-1] = append(out[len(out)-1], d)
		size += len(raw)
	}
	return out
}

var (
	accessUsername = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	accessPassword = regexp.MustCompile(`^[!#-&(-\[\]-~]{12,128}$`) // printable, no space, quote or backslash
)

// setAccess gives every SIP domain that gets phones a provisioning
// credential, once: a later run keeps the one in the ledger. VoiceML Apps has
// it by the domain's sid, so a domain that was made again gets it again.
func (im *Importer) setAccess(cfg *model.Config, phones []ImportDevice, foreign, adopted map[string]bool) ([]Result, error) {
	if im.Access == AccessNone {
		return []Result{{"access", "skipped", "WARNING: --provisioning-access=none: unless the domain already has a credential, anyone who knows a phone's MAC address can download its SIP password"}}, nil
	}
	settings := inheritedSettings(cfg)
	var out []Result
	for _, d := range cfg.Domains {
		sid := im.State.Created["sip_domain:"+d.UUID].Sid
		if sid == "" || !slices.ContainsFunc(phones, func(p ImportDevice) bool { return p.DomainSID == sid }) {
			continue
		}
		subject := "access " + d.Name
		known, have := im.State.ProvisioningAccess[d.UUID]
		if have && known.DomainSid == sid {
			out = append(out, Result{subject, "unchanged", "the credential in the ledger stays in force"})
			continue
		}
		// Phones that were there before are in the ledger after the first run,
		// but they still have the credential of the domain, which is not. One
		// that is in the ledger is known to them.
		if foreign[sid] || adopted[sid] && !have {
			out = append(out, Result{subject, "skipped", "the domain already served phones before this migration, and a new credential would lock them out; make sure it has one"})
			continue
		}
		username, password := sourceAccess(d, cfg.Domains, settings[d.UUID])
		how := "same username and password as on FusionPBX: the phones only need the new address"
		if !asksPhones(settings[d.UUID]) {
			how = "username and password from FusionPBX, which does not ask phones for them: they have to be entered on the phones"
		}
		if have {
			username, password = known.Username, known.Password
			how = "username and password from the ledger, set again because they were not on record for this SIP domain"
		} else if im.Access == AccessGenerate || password == "" {
			password = ""
			how = "generated password, in the state ledger: it has to be entered on the phones"
		}
		if username == "" {
			username = "provision"
		}
		if im.DryRun {
			out = append(out, Result{subject, "planned", how})
			continue
		}
		password, accessWarning, err := im.Client.setAccess(sid, username, password)
		if err != nil {
			out = append(out, Result{subject, "failed", err.Error()})
			continue
		}
		if im.State.ProvisioningAccess == nil {
			im.State.ProvisioningAccess = map[string]mapping.AccessCredential{}
		}
		im.State.ProvisioningAccess[d.UUID] = mapping.AccessCredential{Domain: d.Name, DomainSid: sid, Username: username, Password: password}
		if err := im.persist(); err != nil {
			return out, err
		}
		out = append(out, Result{subject, "created", how})
		if accessWarning != "" {
			out = append(out, Result{"zero-touch", "warning", accessWarning})
		}
	}
	return out, nil
}

// asksPhones tells whether FusionPBX's provision/index.php asks phones for the
// username and password, given a username.
func asksPhones(settings map[string]string) bool {
	switch settings["http_auth_type"] {
	case "", "digest", "basic":
		return settings["http_auth_enabled"] == "true"
	}
	return false
}

// sourceAccess returns the credential FusionPBX asks phones for, as far as
// VoiceML accepts it.
func sourceAccess(d model.Domain, all []model.Domain, settings map[string]string) (username, password string) {
	if u := settings["http_auth_username"]; accessUsername.MatchString(u) {
		username = u
	}
	// The password is stored with type array (several can be valid).
	password = d.Settings["provision/http_auth_password/array"]
	for i := 0; password == "" && i < len(all); i++ {
		password = all[i].Settings["global.provision/http_auth_password/array"]
	}
	if password == "" {
		password = settings["http_auth_password"]
	}
	if username == "" || !mapping.StrongPassword(password) || !accessPassword.MatchString(password) {
		return username, ""
	}
	return username, password
}

// Remove deletes the imported phones, for a teardown. Phones that were on
// the account before stay unless includeAdopted is set.
func (im *Importer) Remove(includeAdopted bool) ([]Result, error) {
	macs := make([]string, 0, len(im.State.Devices))
	for mac := range im.State.Devices {
		macs = append(macs, mac)
	}
	slices.Sort(macs)
	var out []Result
	for _, mac := range macs {
		switch {
		case im.State.Devices[mac].Adopted && !includeAdopted:
			out = append(out, Result{mac, "kept", "it was on the account before the migration, which updated it"})
			continue
		case im.DryRun:
			out = append(out, Result{mac, "planned", "delete the phone"})
			continue
		}
		if err := im.Client.remove(mac); err != nil {
			out = append(out, Result{mac, "failed", err.Error()})
			continue
		}
		delete(im.State.Devices, mac)
		if err := im.persist(); err != nil {
			return out, err
		}
		out = append(out, Result{mac, "deleted", "desk phone"})
	}
	return out, nil
}
