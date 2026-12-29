package runtime

import (
	"strings"

	"fusionpbx-migration/internal/model"
)

// Vars is the interpreter variable table, mirroring the FreeSWITCH channel
// variables that migrated actions read and write (set/export). Lookups fall
// back to the domain and global settings and the switch's global variables.
type Vars struct {
	channel map[string]string // per-call, writable
	domain  map[string]string // v_domain_settings (read-only)
	global  map[string]string // v_default_settings and v_vars (read-only)
	// coreGet reads the switch's live process-wide core variables (set_global,
	// seeded with v_vars/global settings); when non-nil it replaces the static
	// global lookup. nil in a standalone NewVars table.
	coreGet func(string) (string, bool)

	// directory resolves "<user>@<domain>" to a migrated extension for the
	// ${user_exists(…)} and ${user_data(…)} API expansions. nil disables
	// them (they are then left verbatim).
	directory func(user, domain string) *model.Extension
	// uuidRecord and strftime answer the API calls of those names. nil
	// leaves them verbatim.
	uuidRecord func(args string) (string, bool)
	strftime   func(format string) string
	strftimeTZ func(args string) string
	strepoch   func() string // the current time
	hash       func(args string) string
	// dialString, while set, changes the value of each variable that goes into
	// a dial string.
	dialString func(string) string
	// refs counts the references of the running Expand, nested ones included.
	refs, nested int
	// translations are the number translation profiles by name.
	translations map[string][]model.TranslationRule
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
	if v.coreGet != nil {
		return v.coreGet(name)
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

// maxExpandDepth bounds the recursion of Expand: a variable may refer to
// itself.
const maxExpandDepth = 20

// Expand replaces ${…} and $${…} in s as FreeSWITCH does
// (switch_channel_expand_variables):
//
//   - ${name} is a variable; its value is expanded in turn, and an unknown
//     one is empty. ${name:offset:length} takes a part of it, a negative
//     offset counting from the end.
//   - ${name args} and ${name(args)} are API calls, whose arguments are
//     expanded first. FusionPBX uses both forms. The runtime can answer
//     user_exists, user_data, sofia_contact and group_call from the migrated
//     directory, strftime, strepoch,
//     strftime_tz, regex, cond, translate, hash, and
//     uuid_record for the call itself; any other call needs live switch
//     state and is left verbatim (and logged), so that it surfaces instead
//     of silently vanishing.
func (v *Vars) Expand(s string) string {
	if v.nested == 0 {
		v.refs = 0
	}
	v.nested++
	defer func() { v.nested-- }()
	return v.expand(s, 0)
}

// maxReferences bounds the references that one Expand follows: values that
// refer to each other several times multiply on every level.
const maxReferences = 10000

// withoutReferences makes text from a caller harmless, as FreeSWITCH does for
// a caller profile (switch_var_clean_string): "${" becomes "%{".
func withoutReferences(s string) string {
	out, dollar := []byte(s), -1
	for i, c := range out {
		switch {
		case c == '$':
			dollar = i
		case dollar < 0 || c == '\\':
		default:
			if c == '{' {
				out[dollar] = '%'
			}
			dollar = -1
		}
	}
	return string(out)
}

func (v *Vars) expand(s string, depth int) string {
	if depth > maxExpandDepth {
		return s
	}
	var out strings.Builder
	for {
		start := strings.Index(s, "${")
		if start < 0 {
			break
		}
		end := closingBrace(s, start+2)
		if end < 0 {
			break
		}
		if v.refs++; v.refs > maxReferences {
			if v.refs == maxReferences+1 {
				logf("variables refer to each other more than %d times; the rest is left as it is", maxReferences)
			}
			break
		}
		inner := s[start+2 : end]
		out.WriteString(strings.TrimSuffix(s[:start], "$")) // $${name}
		s = s[end+1:]

		sep := strings.IndexAny(inner, " (")
		if sep <= 0 {
			out.WriteString(v.variable(v.expand(inner, depth+1), depth))
			continue
		}
		name, args, closing := inner[:sep], inner[sep+1:], ""
		if inner[sep] == '(' {
			args, closing = strings.TrimSuffix(args, ")"), ")"
		}
		args = v.expand(args, depth+1)
		if val, ok := v.api(name, args); ok {
			out.WriteString(val)
			continue
		}
		call := "${" + name + inner[sep:sep+1] + args + closing + "}"
		logf("unresolved API expansion %s left verbatim", call)
		out.WriteString(call)
	}
	out.WriteString(s)
	return out.String()
}

// closingBrace returns the index of the brace that ends the reference whose
// content starts at from, or -1.
func closingBrace(s string, from int) int {
	open := 1
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '{':
			open++
		case '}':
			if open--; open == 0 {
				return i
			}
		}
	}
	return -1
}

// variable resolves "name" or "name:offset[:length]".
func (v *Vars) variable(ref string, depth int) string {
	name, part, cut := strings.Cut(ref, ":")
	val, _ := v.Get(name)
	val = v.expand(val, depth+1)
	if v.dialString != nil {
		val = v.dialString(val)
	}
	if !cut {
		return val
	}
	from, count, _ := strings.Cut(part, ":")
	switch offset := atoiOr(from, 0); {
	case offset >= 0:
		if offset > len(val) {
			return ""
		}
		val = val[offset:]
	case offset >= -len(val):
		// Compare against -len(val) instead of negating offset: negating
		// math.MinInt overflows back to negative and would slice at a
		// negative index. An offset further from the start than the string
		// is long keeps the whole value, as FreeSWITCH does.
		val = val[len(val)+offset:]
	}
	if n := atoiOr(count, 0); n > 0 && n < len(val) {
		val = val[:n]
	}
	return val
}

// evaluatedAPIs are the API calls that api evaluates.
var evaluatedAPIs = map[string]bool{
	"cond": true, "group_call": true, "hash": true, "regex": true, "sofia_contact": true, "strepoch": true,
	"strftime": true, "strftime_tz": true, "translate": true,
	"user_data": true, "user_exists": true, "uuid_record": true,
}

// api evaluates an API call. ok=false leaves it verbatim.
func (v *Vars) api(name, args string) (string, bool) {
	switch {
	case name == "uuid_record" && v.uuidRecord != nil:
		return v.uuidRecord(args)
	case name == "strftime" && v.strftime != nil:
		return v.strftime(args), true
	case name == "strftime_tz" && v.strftimeTZ != nil:
		return v.strftimeTZ(args), true
	case name == "regex":
		return apiRegex(args), true
	case name == "cond":
		return apiCond(args), true
	case name == "strepoch" && v.strepoch != nil && strings.TrimSpace(args) == "":
		return v.strepoch(), true
	case name == "hash" && v.hash != nil:
		return v.hash(args), true
	case name == "translate":
		// FreeSWITCH prints "(null)" for a number no rule matches, which
		// nothing can dial either.
		number, _ := v.translate(args)
		return number, true
	case v.directory == nil:
		return "", false
	}
	f := strings.Fields(args)
	switch name {
	case "sofia_contact": // [<profile>/]<user>@<domain>[/<user agent>], for a bridge
		if profile, rest, ok := strings.Cut(args, "/"); ok && !strings.Contains(profile, "@") {
			args = rest
		}
		user, domain := v.userAt(args)
		domain, _, _ = strings.Cut(domain, "/")
		if v.directory(user, domain) == nil {
			return "error/user_not_registered", true
		}
		return "sofia/internal/" + user + "%" + domain, true
	case "group_call": // <group>@<domain>[+<how>], for a bridge
		group, domain := v.userAt(args)
		return "group/" + group + "@" + domain, true
	case "user_exists": // id <user> <domain>
		if len(f) == 3 && v.directory(f[1], f[2]) != nil {
			return "true", true
		}
		return "false", true // also when a part is empty, e.g. the caller's domain
	case "user_data": // <user>@<domain> var|attr|param <name>
		if len(f) < 3 {
			return "", true
		}
		user, domain := v.userAt(f[0])
		if x := v.directory(user, domain); x != nil {
			return directoryValue(x, f[1], f[2]), true
		}
		return "", true
	}
	return "", false
}

// userAt splits <user>@<domain>; without a domain it is the call's.
func (v *Vars) userAt(s string) (user, domain string) {
	user, domain, found := strings.Cut(strings.TrimSpace(s), "@")
	if !found {
		domain, _ = v.Get("domain_name")
	}
	return user, domain
}

// directoryValue reads a value of a user's directory entry. The params
// (password, …) never reach the runtime.
func directoryValue(x *model.Extension, kind, name string) string {
	switch kind {
	case "attr":
		switch name {
		case "id":
			return x.Extension
		case "number-alias":
			return x.NumberAlias
		}
	case "var":
		if strings.EqualFold(name, "extension_uuid") {
			return x.UUID
		}
		for k, val := range x.Vars {
			if strings.EqualFold(k, name) {
				return val
			}
		}
	}
	return ""
}
