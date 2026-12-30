package runtime

import (
	"strings"
	"unicode"
	"unicode/utf8"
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

// minNamePart is the length from which text that a value shares with the
// caller's name counts as a part of it. Less is too short to add a target, and
// may be the dialplan's own.
const minNamePart = 3

// inDialString makes a value fit for a dial string where it has the caller's
// name or a part of that name in it.
func inDialString(value, callerName string) string {
	switch {
	case dialStringName(callerName) == callerName:
		return value
	case strings.Contains(callerName, value):
		return dialStringName(value)
	}
	var b strings.Builder
	for value != "" {
		n := sharedStart(value, callerName)
		if n < minNamePart {
			_, n = utf8.DecodeRuneInString(value)
			b.WriteString(value[:n])
		} else {
			b.WriteString(dialStringName(value[:n]))
		}
		value = value[n:]
	}
	return b.String()
}

// sharedStart is the length of the longest start of value that is in name.
func sharedStart(value, name string) (n int) {
	for n < len(value) {
		_, size := utf8.DecodeRuneInString(value[n:])
		at := strings.Index(name, value[:n+size])
		if at < 0 {
			break
		}
		name = name[at:] // a longer start is not found before a shorter one
		n += size
	}
	return n
}

// expandDialString is Expand for data that is parsed as a dial string next.
func (e *exec) expandDialString(data string) string {
	e.vars.dialString = func(value string) string { return inDialString(value, e.sess.CallerName) }
	defer func() { e.vars.dialString = nil }()
	return e.vars.Expand(data)
}
