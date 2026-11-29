package catalogue

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

func TestPythonRegexpPinnedWhitespace(t *testing.T) {
	// The 29 CPython 3.15 Unicode-17 whitespace scalars, specified independently
	// from the adapter's interval table. No host Unicode-version assumption.
	whitespace := "\t\n\v\f\r\u001c\u001d\u001e\u001f \u0085\u00a0\u1680" +
		"\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a" +
		"\u2028\u2029\u202f\u205f\u3000"
	if utf8.RuneCountInString(whitespace) != 29 {
		t.Fatal("incorrect test table")
	}
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if r >= 0xd800 && r <= 0xdfff {
			continue
		}
		got := false
		for _, interval := range rxPythonSpace {
			if interval.lo <= r && r <= interval.hi {
				got = true
				break
			}
		}
		if got != strings.ContainsRune(whitespace, r) {
			t.Fatalf("whitespace differs at U+%04X", r)
		}
	}
	// Exercise the actual matcher for all whitespace and the important adjacent
	// code points, including FEFF and supplementary characters.
	inputs := whitespace + "\x00\u001b!\u0084\u0086\u00a1\u167f\u1681\u180e\u200b\u2027\u202a\u202e\u2030\u205e\u2060\u2fff\u3001\ufeff😀\U0010ffff"
	for _, pattern := range []string{`^\s$`, `^[\s]$`, `^[^\S]$`, `^[\s\s]$`} {
		re, err := rxCompile(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range inputs {
			if got, want := re.MatchString(string(r)), strings.ContainsRune(whitespace, r); got != want {
				t.Errorf("%s U+%04X = %v, want %v", pattern, r, got, want)
			}
		}
	}
	for _, pattern := range []string{`^\S$`, `^[\S]$`, `^[^\s]$`, `^[\S\S]$`} {
		re, err := rxCompile(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range inputs {
			if got, want := re.MatchString(string(r)), !strings.ContainsRune(whitespace, r); got != want {
				t.Errorf("%s U+%04X = %v, want %v", pattern, r, got, want)
			}
		}
	}
}

func TestPythonRegexpSyntaxAwareClasses(t *testing.T) {
	cases := []struct {
		pattern, value string
		matched        bool
	}{
		{`^\\s$`, `\s`, true}, {`^\\S$`, `\S`, true},
		{`^\\s$`, "\u001c", false}, {`^[\\s]$`, `\`, true}, {`^[\\s]$`, `s`, true},
		{`^[\\s]$`, "\u001c", false}, {`^[^\\s]$`, "\u001c", true},
		{`^[^\\s]$`, `s`, false}, {`^[\sX]$`, "\u001e", true}, {`^[\sX]$`, "X", true},
		{`^[\sX]$`, "Y", false}, {`^[\s\S]$`, "\n", true}, {`^[\s\S]$`, "😀", true},
		{`^[^\s\S]$`, "😀", false}, {`^[^\s\S]*$`, "", true},
		{`^[a-z\s]$`, "a", true}, {`^[a-z\s]$`, "\u001c", true},
		{`^[a-z\s]$`, "\ufeff", false}, {`^[^a-z\s]$`, "\ufeff", true},
		{`^[^a-z\s]$`, "a", false}, {`^[^a-z\s]$`, "\u001c", false},
		{`^[^a-z\S]$`, "\u001c", true}, {`^[^a-z\S]$`, "\ufeff", false},
		{`^[\]\-\^\[]$`, "]", true}, {`^[\]\-\^\[]$`, "[", true},
		{`^[\]\-\^\[]$`, "-", true}, {`^[\]\-\^\[]$`, "^", true},
		{`^[]]$`, "]", true}, {`^[^]]$`, "]", false},
		{`^[\x1c-\x1f]$`, "\u001e", true}, {`^[\uFEFF]$`, "\ufeff", true},
		{`^\U0001F600$`, "😀", true}, {`^[😀-🙏]$`, "😁", true},
		{`^\.$`, ".", true}, {`^\.$`, "x", false},
		{`^.$`, "\r", true}, {`^.$`, "\u2028", true}, {`^.$`, "\n", false},
		{`^.$`, "😀", true}, {`^x$`, "x\n", true}, {`^x$(?![\s\S])`, "x\n", false},
		{`^\\s(?![\s\S])$`, `\s`, true},
	}
	for _, tc := range cases {
		t.Run(tc.pattern+"/"+tc.value, func(t *testing.T) {
			re, err := rxCompile(tc.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if got := re.MatchString(tc.value); got != tc.matched {
				t.Errorf("match = %v, want %v", got, tc.matched)
			}
			if re.String() != tc.pattern {
				t.Fatal("source pattern changed")
			}
		})
	}
}

func TestPythonRegexpRefusesUnsupportedConstructs(t *testing.T) {
	for _, pattern := range []string{`\w+`, `\d+`, `\bword\b`, `\p{L}`, `\Astart`, `\Zend`, `(?i)abc`, `(?s:.)`, `(?<=x)y`, `(?P<name>x)`, `(x)\1`, `(?>x)`, `a++`, `[a-\s]`, `\N{SPACE}`} {
		t.Run(pattern, func(t *testing.T) {
			_, err := rxCompile(pattern)
			var unavailable *ErrValidatorUnavailable
			if !errors.As(err, &unavailable) {
				t.Fatalf("unsupported regex not refused: %v", err)
			}
		})
	}
}

func TestPythonRegexpTimeoutConfiguration(t *testing.T) {
	re, err := rxCompile(`^\S(?:[\s\S]*\S)?$(?![\s\S])`)
	if err != nil {
		t.Fatal(err)
	}
	matcher := re.(*pythonRegexp).matcher.(*regexp2.Regexp)
	if matcher.MatchTimeout != rxMatchTimeout || matcher.MatchTimeout.Milliseconds() != 100 {
		t.Fatal("match timeout differs")
	}
}
