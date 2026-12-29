package runtime

import (
	"strings"
	"unicode"
)

// Callers choose their own name, and over SIP their number too. A dial string
// is parsed after its variables are expanded, so a name with a bracket, a quote
// or a comma in it could close the value it stands in and add targets: calls
// that the site pays for. FreeSWITCH has the same problem, for which FusionPBX's
// scripts got resources/functions/dial_string.lua.

// dialStringName is dial_string_name: the name without control characters and
// those with a meaning in a dial string, ":_:" included.
func dialStringName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`"$%',;<=>[\]{|}`, r) {
			return -1
		}
		return r
	}, name)
	return strings.ReplaceAll(name, ":_:", "")
}

// callerNumber is a calling party's number or user without what no telephone
// number has and a dial string or a transfer gives a meaning.
func callerNumber(number string) string {
	return strings.Join(strings.Fields(dialStringName(number)), "")
}

// inDialString makes a value fit for a dial string where it has the caller's
// name in it or is a part of that name.
func inDialString(value, callerName string) string {
	safe := dialStringName(callerName)
	switch {
	case safe == callerName || value == "":
		return value
	case strings.Contains(callerName, value):
		return dialStringName(value)
	case len(callerName) < 4: // too short to add a target
		return value
	}
	return strings.ReplaceAll(value, callerName, safe)
}

// expandDialString is Expand for data that is parsed as a dial string next.
func (e *exec) expandDialString(data string) string {
	e.vars.dialString = func(value string) string { return inDialString(value, e.sess.CallerName) }
	defer func() { e.vars.dialString = nil }()
	return e.vars.Expand(data)
}
