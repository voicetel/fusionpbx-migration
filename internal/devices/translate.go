package devices

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

const (
	maxSettingsBytes = 64 * 1024
	maxLinesBytes    = 256 * 1024
	maxSettingsDepth = 8
	maxSettingName   = 160
)

// Finding levels.
const (
	LevelInfo    = "info"
	LevelWarning = "warning"
	LevelError   = "error"
)

// Options configures device translation. The zero value is ready to use:
// built-in default substitutions are enabled and target transport/port
// defaults (tcp 7060; tls 7061) apply to additional lines.
type Options struct {
	// DisableDefaultSubstitutions turns off the built-in table for disabled
	// models and dangling aliases. Explicit Substitutions still apply.
	DisableDefaultSubstitutions bool
	// Substitutions overrides substitutions per source device_template value
	// (checked before built-in defaults and before verbatim catalogue lookup).
	// A value of "" explicitly blocks substitution for that source so the
	// source must stand on its own as a supported model or be reported.
	Substitutions map[string]string
	// Transport and Port are operator overrides applied to additional lines
	// (2+). When empty, the VoiceML SIP edge defaults apply: tcp on 7060, or
	// tls on 7061 — FusionPBX transport/port/server/proxy values are never
	// copied from source lines.
	Transport string
	Port      string
	// Now is the time whose year the daylight saving dates are for; zero means
	// the current time.
	Now time.Time
}

// Finding is one per-device translation observation. Level "error" findings
// with Scope "device" or "template" correspond to devices omitted from
// Document.Devices; line/key/setting findings describe rows omitted from or
// adjusted on a device that is still emitted.
type Finding struct {
	DeviceUUID string `json:"device_uuid,omitempty"`
	MAC        string `json:"mac,omitempty"`
	Scope      string `json:"scope"` // device, template, profile, line, key, setting
	Kind       string `json:"kind"`
	Ref        string `json:"ref,omitempty"`
	Level      string `json:"level"` // info, warning, error
	Message    string `json:"message"`
}

// Document is the deterministic offline device import document plus its
// per-device findings. Devices are sorted by canonical MAC; additional lines
// by line number; keys by category and ID; findings by stable keys.
type Document struct {
	CatalogueCommit string            `json:"catalogue_commit"`
	CatalogueSHA256 string            `json:"catalogue_sha256"`
	Devices         []DeviceRecord    `json:"devices"`
	Extensions      []ExtensionRecord `json:"extensions,omitempty"`
	PhoneBooks      []PhoneBookRecord `json:"phone_books,omitempty"`
	Findings        []Finding         `json:"findings,omitempty"`
}

// ExtensionRecord is one extension's desk-phone phone book entry in the
// offline document: its directory name and whether FusionPBX hides it from
// the phone book. The domain and credential SIDs are resolved at import time.
type ExtensionRecord struct {
	ExtensionUUID string `json:"extension_uuid"`
	DomainUUID    string `json:"domain_uuid"`
	Username      string `json:"username"`
	Name          string `json:"name"`
	Hidden        bool   `json:"hidden"`
}

// PhoneBookRecord is one domain's phone book switch in the offline document.
type PhoneBookRecord struct {
	DomainUUID string `json:"domain_uuid"`
	Enabled    bool   `json:"enabled"`
}

// DeviceRecord is one translated device before VoiceML domain/credential SIDs
// are looked up. Collection fields (additional_lines, keys, settings) are
// always non-null in JSON so a re-import replaces (rather than preserves)
// stale rows on the target and stays convergent.
type DeviceRecord struct {
	MAC             string           `json:"mac"`
	DeviceUUID      string           `json:"device_uuid"`
	DomainUUID      string           `json:"domain_uuid,omitempty"`
	ExtensionUUID   string           `json:"extension_uuid"` // line 1 extension
	TemplateID      string           `json:"template_id"`
	Enabled         bool             `json:"enabled"`
	AdditionalLines []AdditionalLine `json:"additional_lines"`
	Keys            map[string][]Key `json:"keys"`
	Settings        map[string]any   `json:"settings"`
}

// AdditionalLine is an additional (line 2+) SIP line with its resolved source
// extension UUID for the later ledger lookup.
type AdditionalLine struct {
	Number          int    `json:"number"`
	ExtensionUUID   string `json:"extension_uuid"`
	UserID          string `json:"user_id,omitempty"` // SIP username (extension number on target)
	DisplayName     string `json:"display_name,omitempty"`
	Label           string `json:"label,omitempty"`
	Transport       string `json:"transport,omitempty"`
	Port            string `json:"port,omitempty"`
	RegisterExpires string `json:"register_expires,omitempty"`
	SharedLine      string `json:"shared_line,omitempty"`
	LineKeys        string `json:"line_keys,omitempty"` // Polycom: keys the line occupies
	Enabled         bool   `json:"enabled"`
}

// Key is one programmable key in the target's shape.
type Key struct {
	ID        string `json:"id"`
	Category  string `json:"category,omitempty"`
	Vendor    string `json:"vendor,omitempty"`
	Type      string `json:"type,omitempty"`
	Subtype   string `json:"subtype,omitempty"`
	Line      string `json:"line,omitempty"`
	Value     string `json:"value,omitempty"`
	Extension string `json:"extension,omitempty"`
	Protected string `json:"protected,omitempty"`
	Label     string `json:"label,omitempty"`
	Icon      string `json:"icon,omitempty"`
}

// ImportPayload is the exact JSON body accepted by the machine import API
// (POST /api/provisioning/desk-phones/import in apps.voiceml.org).
type ImportPayload struct {
	Devices    []ImportDevice    `json:"devices"`
	Extensions []ImportExtension `json:"extensions,omitempty"`
	PhoneBooks []ImportPhoneBook `json:"phone_books,omitempty"`
}

// ImportExtension is one extension's phone book entry in the import API.
type ImportExtension struct {
	DomainSID string  `json:"domain_sid"`
	Username  string  `json:"username"`
	Name      *string `json:"name,omitempty"`
	Hidden    *bool   `json:"hidden,omitempty"`
}

// ImportPhoneBook is one domain's phone book switch in the import API.
type ImportPhoneBook struct {
	DomainSID string `json:"domain_sid"`
	Enabled   *bool  `json:"enabled"`
}

// ImportDevice carries only fields accepted by the import API (unknown fields
// are refused there by DisallowUnknownFields).
type ImportDevice struct {
	MAC             string           `json:"mac"`
	TemplateID      string           `json:"template_id"`
	DomainSID       string           `json:"domain_sid"`
	CredentialSID   string           `json:"credential_sid"`
	AllowedCIDRs    json.RawMessage  `json:"allowed_cidrs,omitempty"`
	Enabled         *bool            `json:"enabled"`
	AdditionalLines []ImportLine     `json:"additional_lines"`
	Keys            map[string][]Key `json:"keys"`
	Settings        map[string]any   `json:"settings"`
}

// ImportLine is one additional line bound to its VoiceML domain and credential.
type ImportLine struct {
	Number          int    `json:"number"`
	DomainSID       string `json:"domain_sid"`
	CredentialSID   string `json:"credential_sid"`
	UserID          string `json:"user_id,omitempty"`
	DisplayName     string `json:"display_name,omitempty"`
	Label           string `json:"label,omitempty"`
	Transport       string `json:"transport,omitempty"`
	Port            string `json:"port,omitempty"`
	RegisterExpires string `json:"register_expires,omitempty"`
	SharedLine      string `json:"shared_line,omitempty"`
	LineKeys        string `json:"line_keys,omitempty"` // Polycom: keys the line occupies
	Enabled         *bool  `json:"enabled"`
}

// defaultSubstitutions maps known-disabled models and known dangling upstream
// aliases to renderable stock models in the same vendor/family. Every applied
// substitution is reported per device and overridable via Options.Substitutions.
//
// Two entries deliberately map to "": atcom/ag198 is the only ATCOM model in
// the stock corpus and konftel/kt300ip has no Konftel model at all, so no
// same-vendor substitute exists. Mapping them cross-vendor would silently
// serve another manufacturer's configuration to the phone. An empty default
// leaves the device unmapped and reported until the operator supplies an
// explicit substitution.
var defaultSubstitutions = map[string]string{
	"atcom/ag198":         "",                    // no other ATCOM model in stock corpus — override required
	"grandstream/gxv3380": "grandstream/gxv3370", // disabled GXV3380 -> sibling GXV family
	"cisco/spa192":        "cisco/spa191",        // disabled SPA192 -> SPA191
	"grandstream/ht814":   "grandstream/ht8x1",   // disabled HT814 ATA -> HT8x1 ATA family
	"panasonic/utg200b":   "panasonic/ut136",     // disabled UTG template -> UT series model
	"panasonic/utg300b":   "panasonic/ut136",     // disabled UTG template -> UT series model
	"polycom/4.x":         "polycom/vvx450",      // disabled Polycom 4.x -> target's documented polycom fallback model
	"yealink/t29p":        "yealink/t29g",        // dangling alias -> T29G family
	"yealink/t41g":        "yealink/t41s",        // dangling alias -> T41S family
	"snom/370":            "snom/3xx",            // dangling alias -> 3xx series template
	"cisco/spa302d":       "cisco/spa303",        // dangling alias -> SPA30x family
	"konftel/kt300ip":     "",                    // no Konftel model in stock corpus — override required
}

// Translate converts the IR's device inventory into a deterministic device
// import document and per-device findings. It performs no network calls and
// never mutates cfg.
func Translate(cfg *model.Config, opts Options) (Document, error) {
	if cfg == nil {
		return Document{}, fmt.Errorf("devices: nil IR config")
	}
	opts.Transport, opts.Port = strings.ToLower(strings.TrimSpace(opts.Transport)), strings.TrimSpace(opts.Port)
	switch opts.Transport {
	case "", "udp", "tcp", "tls":
	default:
		return Document{}, fmt.Errorf("devices: --line-transport: %q is not one of udp, tcp, tls", opts.Transport)
	}
	if n, err := strconv.Atoi(opts.Port); opts.Port != "" && (err != nil || n < 1 || n > 65535) {
		return Document{}, fmt.Errorf("devices: --line-port: %q is not a port", opts.Port)
	}
	if len(opts.Substitutions) > 0 {
		used := map[string]bool{}
		for _, d := range cfg.Devices {
			used[strings.TrimSpace(d.Template)] = true
		}
		sources := make([]string, 0, len(opts.Substitutions))
		for source := range opts.Substitutions {
			sources = append(sources, source)
		}
		sort.Strings(sources)
		for _, source := range sources {
			if !used[source] {
				return Document{}, fmt.Errorf("devices: --model-override: no device uses device_template %q", source)
			}
		}
	}
	cat, err := loadCatalogue()
	if err != nil {
		return Document{}, err
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	inherited := inheritedSettings(cfg)
	clock, unknownZones := addClock(cfg, inherited, opts.Now)
	t := &translator{
		cat:          cat,
		devices:      make(map[string]model.Device, len(cfg.Devices)),
		profiles:     make(map[string]model.DeviceProfile, len(cfg.DeviceProfiles)),
		exts:         make(map[string]model.Extension, len(cfg.Extensions)),
		inherited:    inherited,
		clock:        clock,
		unknownZones: unknownZones,
		extNums:      map[string]string{},
		aliases:      map[string]string{},
		opts:         opts,
		seenMAC:      map[string]string{},
	}
	for _, p := range cfg.DeviceProfiles {
		t.profiles[p.UUID] = p
	}
	for _, e := range cfg.Extensions {
		t.exts[e.UUID] = e
		t.extNums[e.DomainUUID+"\x00"+e.Extension] = e.UUID
		if key := e.DomainUUID + "\x00" + e.NumberAlias; e.Enabled && e.NumberAlias != "" && t.aliases[key] == "" {
			t.aliases[key] = e.UUID
		}
	}

	for _, d := range cfg.Devices {
		t.devices[d.UUID] = d
	}
	for _, d := range cfg.Devices {
		if rec := t.translateDevice(d); rec != nil {
			t.records = append(t.records, *rec)
		}
	}

	doc := Document{
		CatalogueCommit: cat.meta.SourceCommit,
		CatalogueSHA256: cat.meta.ManifestSHA256,
		Devices:         t.records,
		Findings:        t.findings,
	}
	if doc.Devices == nil {
		doc.Devices = []DeviceRecord{}
	}
	for _, e := range cfg.Extensions {
		if e.Extension == "" || !e.Enabled || e.Virtual {
			continue
		}
		doc.Extensions = append(doc.Extensions, ExtensionRecord{
			ExtensionUUID: e.UUID,
			DomainUUID:    e.DomainUUID,
			Username:      e.Extension,
			Name:          extensionDirectoryName(e),
			Hidden:        !e.DirectoryVisible,
		})
	}
	sort.SliceStable(doc.Extensions, func(i, j int) bool {
		a, b := doc.Extensions[i], doc.Extensions[j]
		if a.DomainUUID != b.DomainUUID {
			return a.DomainUUID < b.DomainUUID
		}
		if a.Username != b.Username {
			return a.Username < b.Username
		}
		return a.ExtensionUUID < b.ExtensionUUID
	})
	for _, d := range cfg.Domains {
		doc.PhoneBooks = append(doc.PhoneBooks, PhoneBookRecord{
			DomainUUID: d.UUID,
			Enabled:    phoneBookEnabled(inherited[d.UUID]),
		})
	}
	sort.SliceStable(doc.PhoneBooks, func(i, j int) bool { return doc.PhoneBooks[i].DomainUUID < doc.PhoneBooks[j].DomainUUID })
	sort.SliceStable(doc.Devices, func(i, j int) bool { return doc.Devices[i].MAC < doc.Devices[j].MAC })
	sort.SliceStable(doc.Findings, func(i, j int) bool {
		a, b := doc.Findings[i], doc.Findings[j]
		if a.DeviceUUID != b.DeviceUUID {
			return a.DeviceUUID < b.DeviceUUID
		}
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Ref != b.Ref {
			return a.Ref < b.Ref
		}
		return a.Message < b.Message
	})
	return doc, nil
}

// extensionDirectoryName is the name FusionPBX's phone book shows for an
// extension. Older IR documents carry it only in the runtime variables.
func extensionDirectoryName(e model.Extension) string {
	if name := strings.TrimSpace(e.DirectoryName); name != "" {
		return name
	}
	if name := strings.TrimSpace(e.Vars["directory_full_name"]); name != "" {
		return name
	}
	return strings.Join(strings.Fields(e.EffectiveCIDName), " ")
}

// phoneBookEnabled reads FusionPBX's provision/contact_extensions boolean;
// FusionPBX ships it on, and a domain setting turns it off.
func phoneBookEnabled(settings map[string]string) bool {
	value, ok := settings["contact_extensions"]
	if !ok {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "t", "1", "yes", "on":
		return true
	default:
		return false
	}
}

type translator struct {
	cat          *targetCatalogue
	devices      map[string]model.Device
	profiles     map[string]model.DeviceProfile
	exts         map[string]model.Extension
	inherited    map[string]map[string]string // domain uuid → provisioning settings
	clock        map[string]map[string]string // calculated settings by domain; they win over profile and device
	unknownZones map[string]string
	extNums      map[string]string // domainUUID \x00 extension -> extension UUID
	aliases      map[string]string // domainUUID \x00 number alias -> extension UUID
	opts         Options
	seenMAC      map[string]string // canonical MAC -> device UUID emitted
	records      []DeviceRecord
	findings     []Finding
}

func (t *translator) note(d model.Device, mac, scope, kind, ref, level, msg string) {
	t.findings = append(t.findings, Finding{
		DeviceUUID: d.UUID, MAC: mac, Scope: scope, Kind: kind, Ref: ref, Level: level, Message: msg,
	})
}

// normalizeMAC matches target deskprovision.NormalizeMAC: strips separators
// (colon, hyphen, dot, space), lowercases, and requires 12 hex digits.
func normalizeMAC(input string) (string, bool) {
	cleaned := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "", " ", "").Replace(strings.TrimSpace(input)))
	if len(cleaned) != 12 {
		return "", false
	}
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return cleaned, true
}

func (t *translator) translateDevice(d model.Device) *DeviceRecord {
	mac, ok := normalizeMAC(d.MAC)
	if !ok {
		t.note(d, d.MAC, "device", "invalid_mac", "mac", LevelError, fmt.Sprintf("MAC %q is not 12 hexadecimal digits; device omitted from import", d.MAC))
		return nil
	}
	if mac == "000000000000" { // provision.php serves no such phone
		t.note(d, mac, "device", "placeholder_mac", mac, LevelWarning, "the MAC of zeros is that of no phone, only of a device others borrow; device omitted from import")
		return nil
	}
	if firstUUID, dup := t.seenMAC[mac]; dup {
		t.note(d, mac, "device", "duplicate_mac", mac, LevelError, fmt.Sprintf("canonical MAC is already used by device %s; this device omitted from import", firstUUID))
		return nil
	}

	d = t.borrowed(d, mac)
	templateID, ok := t.resolveTemplate(d, mac)
	if !ok {
		return nil
	}
	prof, profOK := t.profile(d, mac)
	extUUID, line1Msg := t.lineOne(d, mac)
	if extUUID == "" {
		return nil
	}
	if line1Msg != "" {
		t.note(d, mac, "line", "line1_override", "1", LevelWarning, line1Msg)
	}

	additional := t.additionalLines(d, mac)
	keys := t.flattenKeys(d, mac, templateID, prof, profOK)
	t.polycomLineKeys(d, mac, keys, additional)
	settings := t.flattenSettings(d, mac, templateID, prof, profOK)

	t.seenMAC[mac] = d.UUID
	return &DeviceRecord{
		MAC:             mac,
		DeviceUUID:      d.UUID,
		DomainUUID:      d.DomainUUID,
		ExtensionUUID:   extUUID,
		TemplateID:      templateID,
		Enabled:         d.Enabled,
		AdditionalLines: additional,
		Keys:            keys,
		Settings:        settings,
	}
}

// borrowed returns the phone as provision.php serves it while a user of
// another device is logged in on it (provision.php:769-805): only an enabled
// phone borrows, and it gets that device's lines, device keys and settings.
// When the alternate device is enabled it also gives its label, location,
// firmware version, profile and user, and its model template when the vendors
// match; otherwise the phone keeps its own template (and, when the alternate is
// disabled, all the others too).
func (t *translator) borrowed(d model.Device, mac string) model.Device {
	if !d.Enabled || d.AlternateUUID == "" || d.AlternateUUID == d.UUID {
		return d
	}
	alt, ok := t.devices[d.AlternateUUID]
	if !ok {
		t.note(d, mac, "device", "alternate_missing", d.AlternateUUID, LevelWarning,
			fmt.Sprintf("the phone uses the lines and keys of alternate device %s, which was not found in IR; imported with its own", d.AlternateUUID))
		return d
	}
	out := alt
	out.UUID, out.MAC, out.Vendor, out.Enabled, out.DomainUUID = d.UUID, d.MAC, d.Vendor, d.Enabled, d.DomainUUID
	if !alt.Enabled || !strings.EqualFold(strings.TrimSpace(d.Vendor), strings.TrimSpace(alt.Vendor)) {
		out.Template = d.Template
	}
	if !alt.Enabled {
		out.Label, out.Description, out.ProfileUUID = d.Label, d.Description, d.ProfileUUID
		out.UserUUID, out.Username = d.UserUUID, d.Username
		out.Location, out.Firmware = d.Location, d.Firmware
	}
	t.note(d, mac, "device", "alternate_applied", alt.UUID, LevelWarning,
		fmt.Sprintf("the phone (%q) is lent to the user of device %q and is imported with that device's lines, keys and settings; VoiceML has no hot desking, so give it back in FusionPBX before the export if it should have its own", d.Label, alt.Label))
	return out
}

func (t *translator) resolveTemplate(d model.Device, mac string) (string, bool) {
	source := strings.TrimSpace(d.Template)
	candidate := source
	why := ""

	if target, explicit := t.opts.Substitutions[source]; explicit {
		if target != "" {
			candidate, why = target, "operator override"
		}
	} else if !t.opts.DisableDefaultSubstitutions {
		if target, has := defaultSubstitutions[source]; has && target != "" {
			candidate, why = target, "built-in default substitution"
		}
	}

	if !t.cat.models[candidate] {
		msg := fmt.Sprintf("device_template %q is not a stock catalogue model ID (catalogue IDs are case-sensitive vendor/family); never guessed silently", source)
		if candidate != source {
			t.note(d, mac, "template", "template_substitution_invalid", source, LevelError,
				fmt.Sprintf("substitution target %q (for device_template %q) is not a stock catalogue model ID", candidate, source))
			return "", false
		}
		if fallback, legacy := t.cat.meta.LegacyTargets[source]; legacy {
			msg += fmt.Sprintf("; legacy manufacturer format retired, documented fallback is %q (supply an explicit substitution override to use it)", fallback)
		}
		t.note(d, mac, "template", "template_unmapped", source, LevelError, msg)
		return "", false
	}

	if t.cat.disabled[candidate] {
		reason := t.cat.meta.DisabledModels[candidate]
		if candidate != source {
			t.note(d, mac, "template", "template_substitution_invalid", source, LevelError,
				fmt.Sprintf("substitution target %q (for device_template %q) is a disabled model that never renders on the target: %s", candidate, source, reason))
			return "", false
		}
		msg := fmt.Sprintf("device_template %q is disabled and never renders on the target: %s", source, reason)
		if def, hasDefault := defaultSubstitutions[source]; hasDefault && def == "" {
			msg += "; no default same-vendor substitute exists in the stock corpus, supply an explicit substitution override"
		} else {
			msg += "; built-in substitutions are disabled or blocked — supply an explicit substitution override"
		}
		t.note(d, mac, "template", "template_disabled", source, LevelError, msg)
		return "", false
	}

	if candidate != source {
		t.note(d, mac, "template", "template_substituted", source, LevelInfo, fmt.Sprintf("device_template %q substituted with %q (%s)", source, candidate, why))
	}
	return candidate, true
}

func (t *translator) profile(d model.Device, mac string) (model.DeviceProfile, bool) {
	if d.ProfileUUID == "" {
		return model.DeviceProfile{}, false
	}
	prof, ok := t.profiles[d.ProfileUUID]
	if !ok {
		t.note(d, mac, "profile", "profile_missing", d.ProfileUUID, LevelWarning,
			fmt.Sprintf("profile %s referenced by device was not found in IR; profile keys and settings not applied", d.ProfileUUID))
		return model.DeviceProfile{}, false
	}
	if !prof.Enabled {
		t.note(d, mac, "profile", "profile_disabled", d.ProfileUUID, LevelInfo,
			fmt.Sprintf("profile %s is disabled; its keys and settings are applied all the same, as in FusionPBX", d.ProfileUUID))
	}
	if prof.DomainUUID != "" && d.DomainUUID != "" && prof.DomainUUID != d.DomainUUID {
		t.note(d, mac, "profile", "profile_domain_mismatch", d.ProfileUUID, LevelInfo,
			fmt.Sprintf("profile %s belongs to domain %s, not device domain %s; its keys and settings are applied all the same, as in FusionPBX", d.ProfileUUID, prof.DomainUUID, d.DomainUUID))
	}
	return prof, true
}

// lineDomain is the domain a line registers in.
func lineDomain(d model.Device, l model.DeviceLine) string {
	if l.DomainUUID != "" {
		return l.DomainUUID
	}
	return d.DomainUUID
}

// lineOne resolves the extension UUID backing line 1 and returns a summary of
// FusionPBX line-1 overrides the target cannot apply (empty when none).
func (t *translator) lineOne(d model.Device, mac string) (string, string) {
	var line1 *model.DeviceLine
	var msgs []string
	for i := range d.Lines {
		l := &d.Lines[i]
		n, err := strconv.Atoi(strings.TrimSpace(l.LineNumber))
		if err != nil || n < 1 {
			t.note(d, mac, "line", "invalid_line_number", l.LineNumber, LevelWarning, fmt.Sprintf("line_number %q is not a positive integer; line skipped", l.LineNumber))
			continue
		}
		if n == 1 {
			switch {
			case line1 == nil || !line1.Enabled && l.Enabled: // FusionPBX does not read disabled rows
				line1 = l
			case l.Enabled:
				t.note(d, mac, "line", "duplicate_line_number", "1", LevelWarning, "duplicate line 1 row ignored; first line 1 row used")
			}
		}
	}

	var extUUID string
	domain := d.DomainUUID
	if line1 != nil {
		extUUID = t.resolveLineExtUUID(d, *line1)
		domain = lineDomain(d, *line1)
		if !line1.Enabled {
			msgs = append(msgs, "source line 1 is disabled but the target always provisions line 1 enabled")
		}
	} else {
		extUUID = t.fallbackExtUUID(d)
		t.note(d, mac, "line", "line1_missing_row", "1", LevelWarning, "device has no explicit line 1 row; line 1 resolved from device user fields")
	}
	if extUUID == "" {
		userID := d.UserUUID
		if line1 != nil {
			userID = line1.UserID
		}
		t.note(d, mac, "device", "missing_extension", "1", LevelError,
			fmt.Sprintf("device line 1 does not resolve to an extension in domain %s (user_id %q); target line 1 has no credential to use, device omitted", domain, userID))
		return "", ""
	}
	if domain != d.DomainUUID {
		t.note(d, mac, "line", "line1_other_domain", "1", LevelWarning,
			fmt.Sprintf("line 1 registers in domain %s, not in the phone's domain %s; in VoiceML the phone belongs to the domain of line 1, whose provisioning username and password it needs", domain, d.DomainUUID))
	}
	extUsername := ""
	if ext, ok := t.exts[extUUID]; ok {
		extUsername = ext.Extension
	}
	if line1 != nil {
		if dn := strings.TrimSpace(line1.DisplayName); dn != "" && dn != extUsername && dn != line1.Extension {
			msgs = append(msgs, fmt.Sprintf("display_name=%q (target uses username %q)", line1.DisplayName, extUsername))
		}
		if tr := strings.ToLower(strings.TrimSpace(line1.SIPTransport)); tr != "" && tr != "tcp" {
			msgs = append(msgs, fmt.Sprintf("sip_transport=%q (target uses tcp)", line1.SIPTransport))
		}
		if port := strings.TrimSpace(line1.SIPPort); port != "" && port != sourceLinePort && port != defaultLinePort("tcp") {
			msgs = append(msgs, fmt.Sprintf("sip_port=%q (target uses 7060)", line1.SIPPort))
		}
		switch shared := strings.TrimSpace(string(line1.SharedLine)); shared {
		case "", "private", "0":
		default:
			msgs = append(msgs, fmt.Sprintf("shared_line=%q (target uses private)", shared))
		}
		for _, proxy := range []string{line1.OutboundProxyPrimary, line1.OutboundProxySecondary} {
			if p := strings.TrimSpace(proxy); p != "" {
				msgs = append(msgs, fmt.Sprintf("outbound_proxy=%q (not copied; target uses domain)", proxy))
			}
		}
	}
	if len(msgs) == 0 {
		return extUUID, ""
	}
	sort.Strings(msgs)
	return extUUID, "line 1 has FusionPBX overrides not applied (fixed target defaults): " + strings.Join(msgs, "; ")
}

// resolveLineExtUUID finds the extension of a line in the domain it registers
// in, and never the same number of another one.
func (t *translator) resolveLineExtUUID(d model.Device, l model.DeviceLine) string {
	domain := lineDomain(d, l)
	if l.ExtensionUUID != "" {
		if ext, ok := t.exts[l.ExtensionUUID]; ok && ext.DomainUUID == domain {
			return l.ExtensionUUID
		}
	}
	if l.UserID != "" {
		if ext, ok := t.exts[l.UserID]; ok && ext.DomainUUID == domain {
			return ext.UUID
		}
		if id, ok := t.extNums[domain+"\x00"+l.UserID]; ok {
			return id
		}
		return t.aliases[domain+"\x00"+l.UserID]
	}
	return ""
}

func (t *translator) fallbackExtUUID(d model.Device) string {
	if d.UserUUID != "" {
		if ext, ok := t.exts[d.UserUUID]; ok && ext.DomainUUID == d.DomainUUID {
			return ext.UUID
		}
	}
	if d.Username != "" {
		if id, ok := t.extNums[d.DomainUUID+"\x00"+d.Username]; ok {
			return id
		}
	}
	return ""
}

func (t *translator) additionalLines(d model.Device, mac string) []AdditionalLine {
	type numbered struct {
		idx int
		n   int
	}
	order := make([]numbered, 0, len(d.Lines))
	for i, l := range d.Lines {
		n, err := strconv.Atoi(strings.TrimSpace(l.LineNumber))
		if err == nil && n >= 2 {
			order = append(order, numbered{i, n})
		}
	}
	sort.SliceStable(order, func(a, b int) bool { return order[a].n < order[b].n })

	seenNum := map[int]bool{}
	out := make([]AdditionalLine, 0, len(order))
	for _, item := range order {
		l := d.Lines[item.idx]
		if !l.Enabled {
			t.note(d, mac, "line", "line_disabled", strconv.Itoa(item.n), LevelInfo,
				fmt.Sprintf("line %d (user_id %q) is disabled; not sent, as FusionPBX leaves it out of the phone's configuration", item.n, l.UserID))
			continue
		}
		if seenNum[item.n] {
			t.note(d, mac, "line", "duplicate_line_number", strconv.Itoa(item.n), LevelWarning,
				fmt.Sprintf("duplicate line number %d skipped", item.n))
			continue
		}
		seenNum[item.n] = true

		extUUID := t.resolveLineExtUUID(d, l)
		ext := t.exts[extUUID]
		if extUUID == "" {
			t.note(d, mac, "line", "line_missing_extension", strconv.Itoa(item.n), LevelWarning,
				fmt.Sprintf("line %d user_id %q did not resolve to a migrated extension in domain %s; additional line skipped", item.n, l.UserID, lineDomain(d, l)))
			continue
		}

		transport := strings.TrimSpace(t.opts.Transport)
		port := strings.TrimSpace(t.opts.Port)
		if port == "" {
			port = defaultLinePort(transportOrDefault(transport))
		}
		if tr := strings.TrimSpace(l.SIPTransport); tr != "" && !strings.EqualFold(tr, transportOrDefault(transport)) {
			t.note(d, mac, "line", "line_transport_defaulted", strconv.Itoa(item.n), LevelInfo,
				fmt.Sprintf("line %d source sip_transport %q not copied; using target transport %q", item.n, l.SIPTransport, transportOrDefault(transport)))
		}
		if p := strings.TrimSpace(l.SIPPort); p != "" && p != port && p != sourceLinePort {
			t.note(d, mac, "line", "line_port_defaulted", strconv.Itoa(item.n), LevelInfo,
				fmt.Sprintf("line %d source sip_port %q not copied; using target port %q", item.n, l.SIPPort, port))
		}
		if strings.TrimSpace(l.OutboundProxyPrimary) != "" || strings.TrimSpace(l.OutboundProxySecondary) != "" {
			t.note(d, mac, "line", "line_proxy_dropped", strconv.Itoa(item.n), LevelInfo,
				fmt.Sprintf("line %d source outbound proxy not copied; target uses domain and credential", item.n))
		}

		userID := ext.Extension
		if userID == "" {
			userID = l.UserID
		}
		if auth := strings.TrimSpace(l.AuthID); auth != "" && auth != userID {
			t.note(d, mac, "line", "line_auth_id_dropped", strconv.Itoa(item.n), LevelInfo,
				fmt.Sprintf("line %d source auth_id %q not copied: a VoiceML credential authenticates as its username %q", item.n, auth, userID))
		}
		candidate := AdditionalLine{
			Number:          item.n,
			ExtensionUUID:   extUUID,
			UserID:          userID,
			DisplayName:     l.DisplayName,
			Label:           l.Label,
			Transport:       transport,
			Port:            port,
			RegisterExpires: l.RegisterExpires,
			SharedLine:      strings.TrimSpace(string(l.SharedLine)),
			Enabled:         l.Enabled,
		}
		candidateLines := make([]AdditionalLine, len(out), len(out)+1)
		copy(candidateLines, out)
		candidateLines = append(candidateLines, candidate)
		encoded, _ := json.Marshal(candidateLines)
		if len(encoded) > maxLinesBytes {
			t.note(d, mac, "line", "line_payload_too_large", strconv.Itoa(item.n), LevelWarning,
				fmt.Sprintf("adding line %d would push additional lines payload over the 256 KiB target limit; line skipped", item.n))
			continue
		}
		out = append(out, candidate)
	}
	return out
}

func transportOrDefault(v string) string {
	if v == "" {
		return "tcp"
	}
	return v
}

// sourceLinePort is what FusionPBX saves for a line whose port nobody chose.
const sourceLinePort = "5060"

// defaultLinePort is the VoiceML SIP edge port for additional lines: 7060
// (UDP/TCP), or 7061 (TLS).
func defaultLinePort(transport string) string {
	if strings.EqualFold(strings.TrimSpace(transport), "tls") {
		return "7061"
	}
	return "7060"
}

func (t *translator) flattenKeys(d model.Device, mac, templateID string, prof model.DeviceProfile, profOK bool) map[string][]Key {
	type entry struct {
		cat string
		key model.DeviceKey
	}
	merged := map[string]entry{}
	var order []string
	deviceVendor, _, _ := strings.Cut(templateID, "/")

	// A profile can have keys for several vendors, with the same ids:
	// provision.php selects those of the phone's vendor before it merges.
	apply := func(keys []model.DeviceKey, origin string) {
		for _, k := range keys {
			cat := strings.TrimSpace(k.Category)
			ref := cat + "/" + k.ID
			if !targetKeyCategories[cat] || strings.TrimSpace(k.ID) == "" {
				t.note(d, mac, "key", "key_dropped", ref, LevelWarning,
					fmt.Sprintf("%s key (id=%q) has invalid category or empty id for target; dropped", origin, k.ID))
				continue
			}
			if !keyVendorAllowed(deviceVendor, k.Vendor) {
				t.note(d, mac, "key", "foreign_vendor_key", ref, LevelInfo,
					fmt.Sprintf("%s key %s is for %q phones; not applied to a %s template, as in FusionPBX", origin, ref, k.Vendor, deviceVendor))
				continue
			}
			if !allSafeText(k.ID, k.Vendor, k.Type, k.Subtype, k.Line, k.Value, k.Extension, k.Label, k.Icon) {
				t.note(d, mac, "key", "key_dropped", ref, LevelWarning,
					fmt.Sprintf("%s key %s contains control characters rejected by target; dropped", origin, ref))
				continue
			}
			ck := k
			ck.Category = cat
			mk := cat + "\x00" + k.ID
			if _, exists := merged[mk]; !exists {
				order = append(order, mk)
			}
			merged[mk] = entry{cat: cat, key: ck}
		}
	}

	if profOK {
		apply(prof.Keys, "profile")
	}
	apply(d.Keys, "device")

	out := make(map[string][]Key)
	for _, mk := range order {
		e := merged[mk]
		protected := "false"
		if e.key.Protected {
			protected = "true"
		}
		out[e.cat] = append(out[e.cat], Key{
			ID: e.key.ID, Category: e.cat, Vendor: e.key.Vendor, Type: e.key.Type, Subtype: e.key.Subtype,
			Line: e.key.Line, Value: e.key.Value, Extension: e.key.Extension, Protected: protected,
			Label: t.labelText(d, e.key), Icon: e.key.Icon,
		})
	}
	for cat := range out {
		sort.SliceStable(out[cat], func(i, j int) bool { return keyIDLess(out[cat][i].ID, out[cat][j].ID) })
	}
	t.reportDeadKeys(d, mac, out)
	return out
}

// settingEffectiveName is the template variable a setting assigns. In
// v_device_settings that is the subcategory (device_setting_name holds the
// type: text, boolean, …); profile settings only have a name.
func settingEffectiveName(s model.DeviceSetting) string {
	if s.Subcategory != "" {
		return s.Subcategory
	}
	if s.Name != "" {
		return s.Name
	}
	return s.Category
}

// flattenSettings merges what FusionPBX's provision.php assigns to the
// phone's template, each level overriding the one before: the enabled
// settings of category "provision" (default, then domain), the profile's and
// the device's. A disabled row is not there: it does not hide the same
// setting of a lower level.
func (t *translator) flattenSettings(d model.Device, mac, templateID string, prof model.DeviceProfile, profOK bool) map[string]any {
	merged := t.inheritedFor(d, mac, templateID)
	apply := func(settings []model.DeviceSetting, origin string) {
		for _, s := range settings {
			name := settingEffectiveName(s)
			_, calculated := t.clock[d.DomainUUID][name]
			switch {
			case !s.Enabled:
				t.note(d, mac, "setting", "setting_dropped", name, LevelInfo,
					fmt.Sprintf("%s setting %q is disabled; not applied", origin, name))
			case serverOwnedSettings[name]:
				t.note(d, mac, "setting", "setting_dropped", name, LevelInfo,
					fmt.Sprintf("%s setting %q is decided by VoiceML; not applied", origin, name))
			case calculated:
				t.note(d, mac, "setting", "setting_dropped", name, LevelInfo,
					fmt.Sprintf("%s setting %q is overridden by the value for the domain's time zone, as in FusionPBX", origin, name))
			default:
				merged[name] = s.Value
			}
		}
	}
	if profOK {
		apply(prof.Settings, "profile")
	}
	apply(d.Settings, "device")
	// provision.php assigns these columns first and the settings after them.
	for name, value := range map[string]string{
		"device_label": d.Label, "device_location": d.Location, "firmware_version": d.Firmware,
	} {
		if _, exists := merged[name]; !exists && value != "" {
			merged[name] = value
		}
	}
	if strings.TrimSpace(d.Description) != "" {
		t.note(d, mac, "device", "description_dropped", "device_description", LevelInfo,
			fmt.Sprintf("device_description %q has no home setting on the target; reported rather than silently dropped", d.Description))
	}

	names := make([]string, 0, len(merged))
	for name := range merged {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make(map[string]any, len(names))
	for _, name := range names {
		val := merged[name]
		if reason := checkSettingValue(name, val, t.cat); reason != "" {
			t.note(d, mac, "setting", "setting_dropped", name, LevelWarning,
				fmt.Sprintf("setting %q dropped: %s", name, reason))
			continue
		}
		candidate := make(map[string]any, len(out)+1)
		for k, v := range out {
			candidate[k] = v
		}
		candidate[name] = val
		encoded, _ := json.Marshal(candidate)
		if len(encoded) > maxSettingsBytes {
			t.note(d, mac, "setting", "setting_dropped", name, LevelWarning,
				fmt.Sprintf("setting %q dropped: adding it would push settings payload over the 64 KiB target limit", name))
			continue
		}
		out[name] = val
	}
	return out
}

func checkSettingValue(name string, value any, cat *targetCatalogue) string {
	if len(name) == 0 || len(name) > maxSettingName {
		return "name is empty or exceeds 160 characters"
	}
	if !cat.settings[name] {
		return "setting name is not accepted by the target allowlist (global names or template-declared vendor settings only)"
	}
	if s, ok := value.(string); ok && strings.ContainsAny(s, "{}") {
		return "string value contains '{' or '}' (rejected by the target)"
	}
	if jsonDepth(value, 0) > maxSettingsDepth {
		return "value exceeds maximum JSON depth 8"
	}
	return ""
}

// jsonDepth mirrors target validJSONValue depth counting: scalar at level L
// has depth L, and a container at level L gives its children level L+1.
func jsonDepth(v any, level int) int {
	maxD := level
	switch typed := v.(type) {
	case []any:
		for _, item := range typed {
			if d := jsonDepth(item, level+1); d > maxD {
				maxD = d
			}
		}
	case map[string]any:
		for _, item := range typed {
			if d := jsonDepth(item, level+1); d > maxD {
				maxD = d
			}
		}
	}
	return maxD
}

// keyVendorAllowed mirrors target fusionKeyAllowed (vendor comparison against
// the template's vendor prefix, with Escene's programmable variant accepted).
func keyVendorAllowed(deviceVendor, keyVendor string) bool {
	kv := strings.TrimSpace(keyVendor)
	if kv == "" || strings.EqualFold(kv, deviceVendor) {
		return true
	}
	return strings.EqualFold(deviceVendor, "escene") && strings.EqualFold(kv, "escene programmable")
}

func allSafeText(values ...string) bool {
	for _, s := range values {
		for _, r := range s {
			if r == 0x7f || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') {
				return false
			}
		}
	}
	return true
}

func keyIDLess(a, b string) bool {
	na, errA := strconv.Atoi(a)
	nb, errB := strconv.Atoi(b)
	if errA == nil && errB == nil && na != nb {
		return na < nb
	}
	return a < b
}

// BuildImportPayload converts a Document into the exact JSON request body for
// POST /api/provisioning/desk-phones/import by resolving each device's line-1
// extension UUID (and additional lines' extension UUIDs) to VoiceML domain SID
// and credential SID pairs via resolve. Devices or additional lines whose
// extension cannot be resolved (for example skipped by `map` for a weak
// password or invalid username) are omitted and returned as findings.
func BuildImportPayload(doc Document, resolve func(extensionUUID string) (domainSID, credentialSID string, ok bool)) (ImportPayload, []Finding) {
	out := ImportPayload{Devices: make([]ImportDevice, 0, len(doc.Devices))}
	var findings []Finding

	for _, rec := range doc.Devices {
		domainSID, credSID, ok := "", "", false
		if resolve != nil {
			domainSID, credSID, ok = resolve(rec.ExtensionUUID)
		}
		if !ok || domainSID == "" || credSID == "" {
			findings = append(findings, Finding{
				DeviceUUID: rec.DeviceUUID, MAC: rec.MAC, Scope: "device", Kind: "unresolved_credential",
				Ref: rec.ExtensionUUID, Level: LevelError,
				Message: fmt.Sprintf("line 1 extension %s did not resolve to a provisioned domain SID and credential SID; device skipped at import", rec.ExtensionUUID),
			})
			continue
		}

		lines := make([]ImportLine, 0, len(rec.AdditionalLines))
		for _, al := range rec.AdditionalLines {
			dSID, cSID, lineOK := "", "", false
			if resolve != nil {
				dSID, cSID, lineOK = resolve(al.ExtensionUUID)
			}
			if !lineOK || dSID == "" || cSID == "" {
				findings = append(findings, Finding{
					DeviceUUID: rec.DeviceUUID, MAC: rec.MAC, Scope: "line", Kind: "unresolved_credential",
					Ref: strconv.Itoa(al.Number), Level: LevelWarning,
					Message: fmt.Sprintf("additional line %d extension %s did not resolve to a provisioned domain SID and credential SID; line skipped at import", al.Number, al.ExtensionUUID),
				})
				continue
			}
			enabled := al.Enabled
			lines = append(lines, ImportLine{
				Number: al.Number, DomainSID: dSID, CredentialSID: cSID, UserID: al.UserID,
				DisplayName: al.DisplayName, Label: al.Label, Transport: al.Transport, Port: al.Port,
				RegisterExpires: al.RegisterExpires, SharedLine: al.SharedLine, LineKeys: al.LineKeys, Enabled: &enabled,
			})
		}

		enabled := rec.Enabled
		settings := rec.Settings
		if settings == nil {
			settings = map[string]any{}
		}
		keys := rec.Keys
		if keys == nil {
			keys = map[string][]Key{}
		}
		out.Devices = append(out.Devices, ImportDevice{
			MAC: rec.MAC, TemplateID: rec.TemplateID, DomainSID: domainSID, CredentialSID: credSID,
			Enabled: &enabled, AdditionalLines: lines, Keys: keys, Settings: settings,
		})
	}
	domainSIDs := map[string]string{}
	for _, rec := range doc.Extensions {
		domainSID, credSID, ok := "", "", false
		if resolve != nil {
			domainSID, credSID, ok = resolve(rec.ExtensionUUID)
		}
		if !ok || domainSID == "" || credSID == "" || rec.Username == "" {
			continue
		}
		name, hidden := rec.Name, rec.Hidden
		out.Extensions = append(out.Extensions, ImportExtension{
			DomainSID: domainSID, Username: rec.Username, Name: &name, Hidden: &hidden,
		})
		if _, known := domainSIDs[rec.DomainUUID]; !known {
			domainSIDs[rec.DomainUUID] = domainSID
		}
	}
	for _, rec := range doc.PhoneBooks {
		domainSID := domainSIDs[rec.DomainUUID]
		if domainSID == "" {
			continue
		}
		enabled := rec.Enabled
		out.PhoneBooks = append(out.PhoneBooks, ImportPhoneBook{DomainSID: domainSID, Enabled: &enabled})
	}
	if len(findings) == 0 {
		return out, nil
	}
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.DeviceUUID != b.DeviceUUID {
			return a.DeviceUUID < b.DeviceUUID
		}
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		return a.Ref < b.Ref
	})
	return out, findings
}
