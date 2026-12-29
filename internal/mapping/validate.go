package mapping

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"fusionpbx-migration/internal/model"
)

// VoiceML checks a SIP identity twice, with different rules. Creating the
// credential accepts any username up to 32 characters and any password that
// is strong enough; activating the credential in a VoiceML app with a
// provision code additionally requires the patterns below. A credential that
// passes only the first check is created without complaint and then fails
// when its user activates the app, so the plan applies both.
const maxUsername = 32

var (
	appUsername = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)
	appPassword = regexp.MustCompile(`^[A-Za-z0-9!@#$%^&*()_=+{}.,?\[\]-]{12,32}$`)
	sipLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// StrongPassword applies VoiceML's (Twilio's) SIP credential rule: at least
// 12 characters with a digit, an upper-case and a lower-case letter. The
// platform refuses weaker passwords with 21240.
func StrongPassword(p string) bool {
	var digit, upper, lower bool
	for _, r := range p {
		switch {
		case unicode.IsDigit(r):
			digit = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsLower(r):
			lower = true
		}
	}
	return utf8.RuneCountInString(p) >= 12 && digit && upper && lower
}

// CredentialCheck is the verdict on one enabled extension's SIP identity.
type CredentialCheck struct {
	// Refused says why the credential cannot be created ("" = it can).
	Refused string
	// AppProblem says why a credential that can be created cannot be
	// activated in a VoiceML app ("" = it can). A SIP phone configured with
	// the username and password is not affected.
	AppProblem string
}

// CheckCredentials judges every enabled extension, keyed by extension UUID.
// A document without credentials (the runtime document) is judged on
// usernames alone.
func CheckCredentials(cfg *model.Config) map[string]CredentialCheck {
	out := make(map[string]CredentialCheck, len(cfg.Extensions))
	taken := map[string]string{} // domain + folded username → the extension that has it
	for i := range cfg.Extensions {
		e := &cfg.Extensions[i]
		if !e.Enabled {
			continue
		}
		if e.Virtual {
			out[e.UUID] = CredentialCheck{Refused: "it is a virtual extension, which no phone may register as"}
			continue
		}
		c := CredentialCheck{Refused: credentialRefusal(e, cfg.Meta.SecretsStripped)}
		if c.Refused == "" {
			key := e.DomainUUID + "\x00" + strings.ToLower(e.Extension)
			if first, dup := taken[key]; dup {
				c.Refused = fmt.Sprintf("its name collides with extension %s in the same domain (VoiceML usernames ignore case); rename one of them in the source", first)
			} else {
				taken[key] = e.Extension
				c.AppProblem = appProblem(e, cfg.Meta.SecretsStripped)
			}
		}
		out[e.UUID] = c
	}
	return out
}

func credentialRefusal(e *model.Extension, noSecrets bool) string {
	switch {
	case e.Extension == "":
		return "it has no extension number"
	case utf8.RuneCountInString(e.Extension) > maxUsername:
		return fmt.Sprintf("its name is longer than VoiceML's %d-character SIP username limit", maxUsername)
	case noSecrets:
		return ""
	case e.Password == "":
		return "it has no password in the source; set one, or run map with --generate-passwords, and re-run"
	case !StrongPassword(e.Password):
		return "its FusionPBX password does not meet VoiceML's SIP credential rule (12+ characters with a digit, " +
			"an upper- and a lower-case letter); run map with --generate-passwords=weak, or set a strong password on the device and in the IR, and re-run"
	}
	return ""
}

func appProblem(e *model.Extension, noSecrets bool) string {
	var why []string
	if !appUsername.MatchString(e.Extension) {
		why = append(why, "the username may contain only letters and digits")
	}
	if !noSecrets && !appPassword.MatchString(e.Password) {
		why = append(why, "the password must be 12 to 32 characters from letters, digits and !@#$%^&*()_-=+[]{}.,?")
	}
	return strings.Join(why, "; ")
}

// DomainLabels resolves the SIP domain label of every FusionPBX domain
// (keyed by domain UUID): the operator's override, or one derived from the
// name. A domain whose label is unusable is in problems instead. Domains
// that resolve to the same label are all refused: which of them keeps it is
// the operator's choice.
func DomainLabels(cfg *model.Config, overrides map[string]string) (labels, problems map[string]string) {
	labels, problems = map[string]string{}, map[string]string{}
	byLabel := map[string][]*model.Domain{}
	for i := range cfg.Domains {
		d := &cfg.Domains[i]
		label := strings.ToLower(strings.TrimSpace(overrides[d.Name]))
		if label == "" {
			label = sanitizeLabel(d.Name)
		}
		if !sipLabel.MatchString(label) {
			problems[d.UUID] = fmt.Sprintf("SIP domain label %q is not usable (1 to 63 lower-case letters, digits and inner dashes); "+
				"choose one with --domain-label %s=<label>", label, d.Name)
			continue
		}
		byLabel[label] = append(byLabel[label], d)
	}
	for label, ds := range byLabel {
		if len(ds) == 1 {
			labels[ds[0].UUID] = label
			continue
		}
		names := make([]string, len(ds))
		for i, d := range ds {
			names[i] = d.Name
		}
		sort.Strings(names)
		for _, d := range ds {
			problems[d.UUID] = fmt.Sprintf("SIP domain label %q is shared by %s; give each its own with --domain-label %s=<label>",
				label, strings.Join(names, " and "), d.Name)
		}
	}
	return labels, problems
}

// planSIPNames is the full SIP domain name of every FusionPBX domain, by uuid:
// the one it has already, else its label with the suffix. A domain that can
// get none is in problems. Options that ask for another name than a domain has
// are an error.
func planSIPNames(cfg *model.Config, opts Options) (names, problems map[string]string, err error) {
	suffix := opts.SIPDomainSuffix
	opts.withDefaults()
	names = map[string]string{}
	owner := map[string]string{} // SIP domain name → FusionPBX domain name
	fresh := &model.Config{}
	for _, d := range cfg.Domains {
		have := strings.ToLower(opts.SIPDomainNames[d.UUID])
		if have == "" {
			fresh.Domains = append(fresh.Domains, d)
			continue
		}
		label, haveSuffix, _ := strings.Cut(have, ".")
		if l := strings.ToLower(strings.TrimSpace(opts.DomainLabels[d.Name])); l != "" {
			label = l
		}
		if suffix != "" {
			haveSuffix = strings.ToLower(suffix)
		}
		if want := label + "." + haveSuffix; want != have {
			return nil, nil, fmt.Errorf("mapping: %s has the SIP domain %s already, and VoiceML cannot rename it to %s: leave out --domain-label and --sip-domain-suffix for it, "+
				"or remove the migration with teardown and run map again; its phones and apps then need the new name", d.Name, have, want)
		}
		names[d.UUID], owner[have] = have, d.Name
	}
	labels, problems := DomainLabels(fresh, opts.DomainLabels)
	for _, d := range fresh.Domains {
		label, ok := labels[d.UUID]
		if !ok {
			continue
		}
		name := label + "." + opts.SIPDomainSuffix
		if other, taken := owner[strings.ToLower(name)]; taken {
			problems[d.UUID] = fmt.Sprintf("%s is already the SIP domain of %s; choose another label with --domain-label %s=<label>", name, other, d.Name)
			continue
		}
		names[d.UUID] = name
	}
	return names, problems, nil
}
