package runtime

import (
	"strconv"
	"strings"
	"time"

	"fusionpbx-migration/internal/model"
)

// The API calls of mod_commands that need nothing but their text.

// apiRegex is regex: "<text>|<expression>[|<result>[|<flags>]]", or with
// another separator after "m:". Without a result it says whether the text
// matches. In the result %1 is a capture; a text that does not match is the
// result itself, "" with the flag n and "false" with b.
func apiRegex(args string) string {
	sep := byte('|')
	if len(args) > 2 && args[:2] == "m:" && strings.IndexByte("|~/", args[2]) >= 0 {
		sep, args = args[2], args[3:]
	}
	f := separate(args, sep, 4)
	if len(f) < 2 {
		return "-ERR"
	}
	var m []string
	re, err := model.CompileExpression(f[1])
	if err != nil {
		logf("invalid regex %q (%v); treating as no-match", f[1], err)
	} else {
		m = re.FindStringSubmatch(f[0])
	}
	switch {
	case len(f) == 2:
		return strconv.FormatBool(m != nil)
	case m != nil:
		return substituteCaptures(strings.ReplaceAll(f[2], "%", "$"), m)
	case len(f) == 4 && strings.Contains(f[3], "n"):
		return ""
	case len(f) == 4 && strings.Contains(f[3], "b"):
		return "false"
	}
	return f[0]
}

// apiCond is cond: "<a> <operator> <b> ? <then>[ : <else>]". Two texts are
// compared by == and != as such; otherwise a text counts as its length.
func apiCond(args string) string {
	const failed = "-ERR"
	a, aText, rest, ok := condOperand(args)
	if !ok {
		return failed
	}
	op := ""
	for _, o := range []string{"==", "!=", ">=", "<=", ">", "<"} {
		if strings.HasPrefix(rest, o) {
			op = o
			break
		}
	}
	if op == "" || len(rest) == len(op) {
		return failed
	}
	b, bText, rest, ok := condOperand(strings.TrimLeft(rest[len(op):], " "))
	if !ok || !strings.HasPrefix(rest, "?") {
		return failed
	}
	results := separate(rest[1:], ':', 2)
	if len(results) == 0 {
		return failed
	}

	x, y := condNumber(a, aText), condNumber(b, bText)
	var is bool
	switch op {
	case "==":
		is = x == y
	case "!=":
		is = x != y
	case ">=":
		is = x >= y
	case "<=":
		is = x <= y
	case ">":
		is = x > y
	case "<":
		is = x < y
	}
	if aText && bText && (op == "==" || op == "!=") {
		is = (a == b) == (op == "==")
	}
	switch {
	case is:
		return results[0]
	case len(results) == 2:
		return results[1]
	}
	return ""
}

// condOperand takes a word or a 'quoted text' off s. A word that is no number
// is a text, too. Both need a blank after them.
func condOperand(s string) (operand string, text bool, rest string, ok bool) {
	if quoted, isQuoted := strings.CutPrefix(s, "'"); isQuoted {
		for i := 0; i < len(quoted); i++ {
			switch {
			case quoted[i] == '\\' && i+1 < len(quoted) && (quoted[i+1] == '\\' || quoted[i+1] == '\''):
				i++
			case quoted[i] == '\'':
				rest = quoted[i+1:]
				return quoted[:i], true, strings.TrimLeft(rest, " "), strings.HasPrefix(rest, " ")
			}
		}
		return "", false, "", false
	}
	operand, rest, ok = strings.Cut(s, " ")
	digits := strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(operand, "-"), "+"), ".0123456789")
	return operand, digits != "", strings.TrimLeft(rest, " "), ok
}

// condNumber is the number that cond compares; atof makes 0 of an empty one.
func condNumber(s string, text bool) float64 {
	if text {
		return float64(len(s))
	}
	n, _ := strconv.ParseFloat(s, 64)
	return n
}

// apiStrftimeTZ is strftime_tz: "<zone> [<epoch>|]<format>". Without a zone
// it is GMT.
func apiStrftimeTZ(args string, now time.Time) string {
	zone, format, _ := strings.Cut(args, " ")
	now = now.UTC()
	if zone != "" {
		loc := loadLocation(zone)
		if loc == nil {
			return "-ERR Invalid timezone/format"
		}
		now = now.In(loc)
	}
	if epoch, rest, ok := strings.Cut(format, "|"); ok {
		format = rest
		if n := atoiOr(strings.TrimSpace(epoch), 0); n != 0 {
			now = time.Unix(int64(n), 0).In(now.Location())
		}
	}
	return apiStrftime(format, now)
}

// separate splits s at sep into at most limit parts, the last of which keeps
// what is left (switch_separate_string). Quotes and backslashes protect a
// separator and are removed, as are blanks around a part.
func separate(s string, sep byte, limit int) []string {
	var parts []string
	for s != "" && len(parts) < limit-1 {
		end, quoted := len(s), false
	scan:
		for i := 0; i < len(s); i++ {
			switch {
			case s[i] == '\\':
				i++
			case s[i] == '\'' && (quoted || strings.IndexByte(s[i+1:], '\'') >= 0):
				quoted = !quoted
			case s[i] == sep && !quoted:
				end = i
				break scan
			}
		}
		parts = append(parts, unquote(s[:end], sep))
		if end == len(s) {
			return parts
		}
		s = s[end+1:]
	}
	if s != "" {
		parts = append(parts, unquote(s, sep))
	}
	return parts
}

// unquote is switch_utils.c's cleanup_separated_string.
func unquote(s string, sep byte) string {
	s = strings.TrimLeft(s, " ")
	var out []byte
	end, quoted := 0, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && escaped(s[i+1], sep) != 0:
			i++
			out = append(out, escaped(s[i], sep))
			end = len(out)
		case c == '\'' && (quoted || strings.IndexByte(s[i+1:], '\'') >= 0):
			quoted = !quoted
			if quoted {
				end = len(out)
			}
		default:
			out = append(out, c)
			if c != ' ' || quoted {
				end = len(out)
			}
		}
	}
	return string(out[:end])
}

// escaped is the character that a backslash before c makes, or 0 for the two
// characters as they are (\d).
func escaped(c, sep byte) byte {
	switch c {
	case '\'', '"', '\\', sep:
		return c
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 's':
		return ' '
	case 't':
		return '\t'
	}
	return 0
}
