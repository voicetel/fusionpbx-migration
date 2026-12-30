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
		// FreeSWITCH ignores flags other than i and s.
		{`/^b$/m`, "a\nb", false},
		{`/^a b$/x`, "ab", false},
		{`/^a b$/x`, "a b", true},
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
		{`^(?!911)[[:digit:]]+$`, "123", true},
		{`^(?!911)\d+$`, "\u0661\u0662", false}, // Arabic digits
		// What looks like an escape the fallback engine does not know.
		{`^(?!911)\Q\h\E\d$`, `\h1`, true},
		{`^(?!911)\Q\h`, `\h`, true},
		{`^(?!911)\\h$`, `\h`, true},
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
	for _, expr := range []string{`/^sales$`, `(`, `^(?!x)(`,
		`^\h*\d$`, `^9\K(\d+)$`, `^(\d)\g1$`, `^(?!911)\Qa\E\R$`, `^(?!911)[\h]$`} {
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
	named, err := CompileExpression(`^(?!911)(?P<area>\d{3})(\d{7})$`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := named.FindStringSubmatch("2125550101"), []string{"2125550101", "212", "5550101"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("named captures = %q, want %q", got, want)
	}
	greedy, err := CompileExpression(`/^(a.+?)(b+)$/u`)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := greedy.FindStringSubmatch("a1bb"), []string{"a1bb", "a1", "bb"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("captures with the ignored flag u = %q, want %q", got, want)
	}
}
