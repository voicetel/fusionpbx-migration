package mapping

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"slices"

	"fusionpbx-migration/internal/model"
)

// PasswordMode selects the extensions that get a generated SIP password.
// Each mode includes the ones before it.
type PasswordMode string

const (
	PasswordsNone    PasswordMode = "none"
	PasswordsMissing PasswordMode = "missing" // no password in the source
	PasswordsWeak    PasswordMode = "weak"    // …or one VoiceML refuses
	PasswordsAll     PasswordMode = "all"     // every enabled extension
)

// ParsePasswordMode reads a --generate-passwords value.
func ParsePasswordMode(s string) (PasswordMode, error) {
	m := PasswordMode(s)
	if !slices.Contains([]PasswordMode{PasswordsNone, PasswordsMissing, PasswordsWeak, PasswordsAll}, m) {
		return "", fmt.Errorf("mapping: %q is not one of none, missing, weak, all", s)
	}
	return m, nil
}

// GeneratedPassword is a SIP password this tool chose. The name is there
// for the person who has to type it into a hand-configured device.
type GeneratedPassword struct {
	Extension string `json:"extension"` // <extension>@<FusionPBX domain>
	Password  string `json:"password"`
}

// GeneratePasswords replaces, in cfg, the SIP passwords of the extensions
// mode selects, and records them in the ledger. A password already in the
// ledger is used again whatever the mode, so a re-run never rotates one and
// never falls back to the source's. The caller saves the ledger before it
// sends any of them.
func (s *State) GeneratePasswords(cfg *model.Config, mode PasswordMode) {
	domains := map[string]string{}
	for _, d := range cfg.Domains {
		domains[d.UUID] = d.Name
	}
	for i := range cfg.Extensions {
		e := &cfg.Extensions[i]
		if _, have := s.Passwords[e.UUID]; have || !e.Enabled || e.Virtual || !mode.selects(e.Password) {
			continue
		}
		if s.Passwords == nil {
			s.Passwords = map[string]GeneratedPassword{}
		}
		s.Passwords[e.UUID] = GeneratedPassword{
			Extension: e.Extension + "@" + domains[e.DomainUUID],
			Password:  newPassword(),
		}
	}
	s.ApplyPasswords(cfg)
}

func (m PasswordMode) selects(password string) bool {
	switch m {
	case PasswordsMissing:
		return password == ""
	case PasswordsWeak:
		return !StrongPassword(password)
	case PasswordsAll:
		return true
	}
	return false
}

// ApplyPasswords puts the ledger's generated passwords into cfg.
func (s *State) ApplyPasswords(cfg *model.Config) {
	for i := range cfg.Extensions {
		if g, ok := s.Passwords[cfg.Extensions[i].UUID]; ok {
			cfg.Extensions[i].Password = g.Password
		}
	}
}

// Letters and digits only, without the ones that look alike: the password
// passes through phone configuration templates of every vendor, and people
// may have to type it.
const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"

// newPassword returns a password that satisfies both VoiceML rules (see
// validate.go).
func newPassword() string {
	for {
		b := make([]byte, 24)
		for i := range b {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(passwordAlphabet))))
			if err != nil {
				panic(err) // crypto/rand does not fail on supported systems
			}
			b[i] = passwordAlphabet[n.Int64()]
		}
		if p := string(b); StrongPassword(p) {
			return p
		}
	}
}
