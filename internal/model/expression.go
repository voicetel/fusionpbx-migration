package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	regexp2 "github.com/dlclark/regexp2/v2"
)

// astPattern are the letters of an Asterisk pattern (switch_ast2regex).
var astPattern = strings.NewReplacer("N", "[2-9]", "X", "[0-9]", "Z", "[1-9]", ".", ".*")

// pcreMatchTimeout bounds a fallback backtracking match. FreeSWITCH evaluates
// these with PCRE, which can take exponential time on a hostile expression;
// dialplan conditions are small, and treating a timeout as no-match keeps a
// call from hanging.
const pcreMatchTimeout = 100 * time.Millisecond

// Expression is a compiled dialplan expression. Expressions RE2 accepts use
// Go's constant-time engine; PCRE-only syntax (look-around, backreferences,
// possessive quantifiers) uses a pure-Go PCRE-compatible engine as fallback.
type Expression struct {
	re2  *regexp.Regexp
	pcre *regexp2.Regexp
}

// MatchString reports whether the expression matches subject.
func (e *Expression) MatchString(subject string) bool {
	if e == nil {
		return false
	}
	if e.re2 != nil {
		return e.re2.MatchString(subject)
	}
	matched, err := e.pcre.MatchString(subject)
	return err == nil && matched
}

// FindStringSubmatch returns the whole match and capture groups (index 0 is
// the whole match), or nil when the expression does not match.
func (e *Expression) FindStringSubmatch(subject string) []string {
	if e == nil {
		return nil
	}
	if e.re2 != nil {
		return e.re2.FindStringSubmatch(subject)
	}
	match, err := e.pcre.FindStringMatch(subject)
	if err != nil || match == nil {
		return nil
	}
	groups := match.Groups()
	captures := make([]string, len(groups))
	for i := range groups {
		captures[i] = groups[i].String()
	}
	return captures
}

// escapes finds the escapes of an expression; \Q...\E is one.
var escapes = regexp.MustCompile(`(?s)\\(?:Q.*?(?:\\E|$)|.)`)

// unknownEscape is the first escape that the fallback engine takes for the
// letter itself, "" for none. To PCRE it is something else (\h, \K, \R, \g1) or
// an error.
func unknownEscape(expr string) string {
	for _, esc := range escapes.FindAllString(expr, -1) {
		if strings.Contains("CEFHIJKLMNORTUVXYghijlmoqvy", esc[1:2]) {
			return esc
		}
	}
	return ""
}

// CompileExpression compiles an expression as FreeSWITCH writes them
// (switch_regex_perform): a regular expression, /expression/flags with the
// flags i (caseless) and s (dotall), or _pattern, an Asterisk pattern.
// FreeSWITCH ignores any other flag. Expressions RE2 cannot compile fall back to
// a PCRE-compatible engine; an error is returned for one that it does not
// compile either or would misread.
func CompileExpression(expr string) (*Expression, error) {
	if pattern, ok := strings.CutPrefix(expr, "_"); ok {
		expr = "^" + astPattern.Replace(pattern) + "$"
	}
	if rest, ok := strings.CutPrefix(expr, "/"); ok {
		end := strings.LastIndexByte(rest, '/')
		if end < 0 {
			return nil, errors.New("the closing / is missing")
		}
		flags := ""
		for _, f := range []string{"i", "s"} {
			if strings.Contains(rest[end+1:], f) {
				flags += f
			}
		}
		if expr = rest[:end]; flags != "" {
			expr = "(?" + flags + ")" + expr
		}
	}
	re2, re2Err := regexp.Compile(expr)
	if re2Err == nil {
		return &Expression{re2: re2}, nil
	}
	if esc := unknownEscape(expr); esc != "" {
		return nil, fmt.Errorf("not valid RE2 (%v), and %s is not supported", re2Err, esc)
	}
	// Without RE2 the engine follows .NET: it misreads [[:digit:]] and numbers
	// named groups after the others.
	pcre, pcreErr := regexp2.Compile(expr, regexp2.RE2, regexp2.OptionMaintainCaptureOrder())
	if pcreErr != nil {
		return nil, fmt.Errorf("not valid RE2 (%v) or PCRE (%v)", re2Err, pcreErr)
	}
	pcre.MatchTimeout = pcreMatchTimeout
	return &Expression{pcre: pcre}, nil
}
