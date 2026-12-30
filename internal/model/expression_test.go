package model

import (
	"reflect"
	"testing"
)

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
		{`/^b$/m`, "a\nb", true},
		{`/^b$/`, "a\nb", false},
		{`/^a b$/x`, "ab", true},
		{`_1NXXNXXXXXX`, "18025550102", true},
		{`_1NXXNXXXXXX`, "11025550102", false},
		{`_1NXXNXXXXXX`, "180255501020", false},
		{`_9.`, "9", true},
		{`_[1-3]Z`, "21", true},
		{`_[1-3]Z`, "20", false},
		// PCRE-only syntax FreeSWITCH accepts and RE2 rejects.
		{`(?!900)\d{10}`, "12125551234", true},
		{`(?!900)\d{10}`, "9005551234", false},
		{`^a(?:b|c)*+$`, "abcb", true},
		{`^(a)\1$`, "aa", true},
		{`^(a)\1$`, "ab", false},
		{`/^(a.+)b$/u`, "a1b2b", true},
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
	for _, expr := range []string{`/^sales$`, `(`, `^(?!x)(`} {
		if _, err := CompileExpression(expr); err == nil {
			t.Errorf("%s compiles", expr)
		}
	}
}

func TestCompileExpressionCaptures(t *testing.T) {
	re, err := CompileExpression(`^(?!900)(a)\1(b)$`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := re.FindStringSubmatch("aab"), []string{"aab", "a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("captures = %q, want %q", got, want)
	}
	ungreedy, err := CompileExpression(`/^(a.+)(b+)$/u`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ungreedy.FindStringSubmatch("a1b2bb"), []string{"a1b2bb", "a1b2", "bb"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ungreedy captures = %q, want %q", got, want)
	}
}
