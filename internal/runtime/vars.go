package runtime

import (
	"log"
	"regexp"
	"strings"
)

// Vars is the interpreter variable table, mirroring the FreeSWITCH channel
// variables that migrated actions read and write (set/export). Lookups fall
// back to the domain and global settings captured at ingest.
type Vars struct {
	channel map[string]string // per-call, writable
	domain  map[string]string // v_domain_settings (read-only)
	global  map[string]string // v_default_settings (read-only)
}

// NewVars builds a variable table for one call. channel is seeded with the
// call's intrinsic variables (destination_number, caller_id_number, …).
func NewVars(channel, domain, global map[string]string) *Vars {
	v := &Vars{
		channel: map[string]string{},
		domain:  domain,
		global:  global,
	}
	for k, val := range channel {
		v.channel[k] = val
	}
	return v
}

// Get resolves a variable: channel, then domain, then global.
func (v *Vars) Get(name string) (string, bool) {
	if val, ok := v.channel[name]; ok {
		return val, true
	}
	if val, ok := v.domain[name]; ok {
		return val, true
	}
	if val, ok := v.global[name]; ok {
		return val, true
	}
	return "", false
}

// Set writes a channel variable (set/export actions).
func (v *Vars) Set(name, value string) { v.channel[name] = value }

// Snapshot copies the writable channel variables (for per-call state).
func (v *Vars) Snapshot() map[string]string {
	out := make(map[string]string, len(v.channel))
	for k, val := range v.channel {
		out[k] = val
	}
	return out
}

// varPattern matches ${name} and $${name}. FusionPBX/FreeSWITCH also support
// ${name(arg)} API expansion (e.g. ${user_data(...)}, ${regex(...)}); those
// are recognized and left unexpanded here, logged for the report, because they
// require live switch state we do not have at webhook time.
var varPattern = regexp.MustCompile(`\$\$?\{([^}]*)\}`)

// Expand replaces ${var} and $${var} occurrences in s. Unknown variables
// expand to the empty string (FreeSWITCH behavior). API-style expansions
// containing "(" are left verbatim and logged, since resolving them needs
// live directory/user data the webhook does not have.
func (v *Vars) Expand(s string) string {
	if !strings.Contains(s, "$") {
		return s
	}
	return varPattern.ReplaceAllStringFunc(s, func(m string) string {
		inner := m[strings.Index(m, "{")+1 : len(m)-1]
		if strings.Contains(inner, "(") {
			// API expansion (user_data, regex, sofia_contact, …): cannot be
			// resolved without live switch state. Leave verbatim and log so it
			// surfaces in the migration report instead of silently vanishing.
			log.Printf("[fusion-runtime] unresolved API expansion %q left verbatim", m)
			return m
		}
		if val, ok := v.Get(inner); ok {
			return val
		}
		return ""
	})
}
