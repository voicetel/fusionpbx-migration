package model

import "testing"

func TestCompileExpression(t *testing.T) {
	for _, tc := range []struct {
		expr, subject string
		want          bool
	}{
		{`^(\d{3})$`, "911", true},
		{`/^sales$/i`, "SALES", true},
		{`/^sales$/`, "SALES", false},
		{`/^a.b$/s`, "a\nb", true},
		{`/^a/b$/`, "a/b", true},
		{`_1NXXNXXXXXX`, "18029886911", true},
		{`_1NXXNXXXXXX`, "11029886911", false},
		{`_1NXXNXXXXXX`, "180298869110", false},
		{`_9.`, "9", true},
		{`_[1-3]Z`, "21", true},
		{`_[1-3]Z`, "20", false},
	} {
		re, err := CompileExpression(tc.expr)
		if err != nil {
			t.Errorf("%s: %v", tc.expr, err)
			continue
		}
		if got := re.MatchString(tc.subject); got != tc.want {
			t.Errorf("%s on %q: %v, want %v", tc.expr, tc.subject, got, tc.want)
		}
	}
	for _, expr := range []string{`/^sales$`, `^(?!911)`, `(`} {
		if _, err := CompileExpression(expr); err == nil {
			t.Errorf("%s compiles", expr)
		}
	}
}
