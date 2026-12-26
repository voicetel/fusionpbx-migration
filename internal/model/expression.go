package model

import (
	"errors"
	"regexp"
	"strings"
)

// astPattern are the letters of an Asterisk pattern (switch_ast2regex).
var astPattern = strings.NewReplacer("N", "[2-9]", "X", "[0-9]", "Z", "[1-9]", ".", ".*")

// CompileExpression compiles an expression as FreeSWITCH writes them
// (switch_regex_perform): a regular expression, /expression/flags with the
// flags i and s, or _pattern, an Asterisk pattern.
func CompileExpression(expr string) (*regexp.Regexp, error) {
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
	return regexp.Compile(expr)
}
