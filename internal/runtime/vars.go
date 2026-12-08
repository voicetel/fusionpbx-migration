package runtime

import (
	"regexp"
	"strings"

	"fusionpbx-migration/internal/model"
)

// Vars is the interpreter variable table, mirroring the FreeSWITCH channel
// variables that migrated actions read and write (set/export). Lookups fall
// back to the domain and global settings captured at ingest.
type Vars struct {
	channel map[string]string // per-call, writable
	domain  map[string]string // v_domain_settings (read-only)
	global  map[string]string // v_default_settings (read-only)

	// directory resolves "<user>@<domain>" to a migrated extension for the
	// ${user_exists(…)} and ${user_data(…)} API expansions. nil disables
	// them (they are then left verbatim).
	directory func(user, domain string) *model.Extension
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

// Unset removes a channel variable (unset action).
func (v *Vars) Unset(name string) { delete(v.channel, name) }

// Snapshot copies the writable channel variables (for per-call state).
func (v *Vars) Snapshot() map[string]string {
	out := make(map[string]string, len(v.channel))
	for k, val := range v.channel {
		out[k] = val
	}
	return out
}

// varPattern matches ${name} and $${name} (no nesting inside the braces).
var varPattern = regexp.MustCompile(`\$\$?\{([^{}]*)\}`)

// Expand replaces ${var} and $${var} occurrences in s. Unknown variables
// expand to the empty string (FreeSWITCH behavior). Inner references are
// expanded first, so ${user_data(${destination_number}@${domain_name} var
// x)} resolves. The API expansions the runtime can answer from the migrated
// directory — user_exists and user_data — are evaluated; any other
// ${api(args)} form needs live switch state and is left verbatim (and
// logged) so it surfaces instead of silently vanishing.
func (v *Vars) Expand(s string) string {
	for pass := 0; pass < 8 && strings.Contains(s, "${"); pass++ {
		changed := false
		s = varPattern.ReplaceAllStringFunc(s, func(m string) string {
			inner := m[strings.Index(m, "{")+1 : len(m)-1]
			if strings.Contains(inner, "(") {
				if val, ok := v.api(inner); ok {
					changed = true
					return val
				}
				return m
			}
			changed = true
			if val, ok := v.Get(inner); ok {
				return val
			}
			return ""
		})
		if !changed {
			break
		}
	}
	return s
}

// api evaluates a ${name(args)} expansion. ok=false leaves it verbatim.
func (v *Vars) api(inner string) (string, bool) {
	name, args, found := strings.Cut(inner, "(")
	if !found || !strings.HasSuffix(args, ")") {
		return "", false
	}
	name = strings.TrimSpace(name)
	args = strings.TrimSpace(strings.TrimSuffix(args, ")"))
	if v.directory == nil {
		logf("unresolved API expansion ${%s} left verbatim", inner)
		return "", false
	}
	switch name {
	case "user_exists":
		// user_exists id <user> <domain>
		f := strings.Fields(args)
		if len(f) == 3 {
			if v.directory(f[1], f[2]) != nil {
				return "true", true
			}
			return "false", true
		}
	case "user_data":
		// user_data <user>@<domain> var|param <name>
		f := strings.Fields(args)
		if len(f) == 3 {
			user, domain, _ := strings.Cut(f[0], "@")
			x := v.directory(user, domain)
			if x == nil {
				return "", true
			}
			if f[1] == "param" {
				return "", true // directory params (password, …) never migrate to the runtime
			}
			return x.Vars[f[2]], true
		}
	}
	logf("unresolved API expansion ${%s} left verbatim", inner)
	return "", false
}
