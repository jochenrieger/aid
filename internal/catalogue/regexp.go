package catalogue

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	js "github.com/santhosh-tekuri/jsonschema/v6"
)

const rxMatchTimeout = 100 * time.Millisecond

// The hook's bool-only interface cannot return an operational matcher error.
// Only this private panic is recovered at the validator boundary.
type rxFault struct{ reason string }

type rxMatcher interface {
	MatchString(string) (bool, error)
}

type pythonRegexp struct {
	pattern string
	matcher rxMatcher
}

func (r *pythonRegexp) String() string { return r.pattern }
func (r *pythonRegexp) MatchString(value string) bool {
	ok, err := r.matcher.MatchString(value)
	if err != nil {
		panic(rxFault{"regexp-match"})
	}
	return ok
}

func rxCompile(pattern string) (js.Regexp, error) {
	translated, err := rxTranslate(pattern)
	if err != nil {
		// Keep a real malformed-pattern compile failure distinct from a
		// syntactically accepted construct outside this adapter's subset.
		if _, compileErr := regexp2.Compile(pattern, regexp2.ECMAScript); compileErr != nil {
			return nil, &ErrValidatorUnavailable{Reason: "regexp-compile"}
		}
		return nil, &ErrValidatorUnavailable{Reason: "regexp-unsupported"}
	}
	re, err := regexp2.Compile(translated, regexp2.ECMAScript)
	if err != nil {
		return nil, &ErrValidatorUnavailable{Reason: "regexp-compile"}
	}
	re.MatchTimeout = rxMatchTimeout
	return &pythonRegexp{pattern: pattern, matcher: re}, nil
}

type rxRange struct{ lo, hi rune }
type rxSet []rxRange

// CPython 3.15 / Unicode 17: str.isspace(), not ECMAScript whitespace.
// Includes U+001C..001F; excludes U+FEFF. This explicit table is independent of
// the host Go/.NET Unicode tables and is verified exhaustively by the tests.
var rxPythonSpace = rxSet{
	{0x09, 0x0d}, {0x1c, 0x20}, {0x85, 0x85}, {0xa0, 0xa0},
	{0x1680, 0x1680}, {0x2000, 0x200a}, {0x2028, 0x2029},
	{0x202f, 0x202f}, {0x205f, 0x205f}, {0x3000, 0x3000},
}

func rxUnion(set rxSet) rxSet {
	set = append(rxSet(nil), set...)
	sort.Slice(set, func(i, j int) bool { return set[i].lo < set[j].lo })
	merged := rxSet{}
	for _, r := range set {
		if n := len(merged); n > 0 && r.lo <= merged[n-1].hi+1 {
			if r.hi > merged[n-1].hi {
				merged[n-1].hi = r.hi
			}
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

func rxComplement(set rxSet) rxSet {
	result, next := rxSet{}, rune(0)
	for _, r := range rxUnion(set) {
		if next < r.lo {
			result = append(result, rxRange{next, r.lo - 1})
		}
		next = r.hi + 1
	}
	if next <= utf8.MaxRune {
		result = append(result, rxRange{next, utf8.MaxRune})
	}
	return result
}

func rxClass(set rxSet) string {
	if len(set) == 0 {
		// An empty Python class set (for example [^\\s\\S]) is legal and
		// matches no rune. [] is not the equivalent regexp2 syntax.
		return "[^\\u0000-" + string(rune(utf8.MaxRune)) + "]"
	}
	// Emit actual scalar runes above the BMP. regexp2's \\u escape is exactly
	// four hex digits, whereas its rune-based matcher supports all scalars.
	quote := func(r rune) string {
		if r <= 0xffff {
			return fmt.Sprintf(`\u%04X`, r)
		}
		return string(r)
	}
	var out strings.Builder
	out.WriteByte('[')
	for _, r := range rxUnion(set) {
		out.WriteString(quote(r.lo))
		if r.lo != r.hi {
			out.WriteByte('-')
			out.WriteString(quote(r.hi))
		}
	}
	out.WriteByte(']')
	return out.String()
}

// rxEscape consumes one Python escape. Only the owner's audited syntax is
// supported. In particular Unicode word/digit classes, flags, backreferences,
// named groups and engine-specific extensions are refused rather than silently
// inheriting regexp2's different semantics.
func rxEscape(pattern []rune, at int, inClass bool) (rxSet, int, error) {
	if at+1 >= len(pattern) {
		return nil, at, fmt.Errorf("unfinished escape")
	}
	r := pattern[at+1]
	switch r {
	case 's':
		return append(rxSet(nil), rxPythonSpace...), at + 2, nil
	case 'S':
		return rxComplement(rxPythonSpace), at + 2, nil
	case 't', 'n', 'r', 'f', 'v', 'a':
		r = map[rune]rune{'t': '\t', 'n': '\n', 'r': '\r', 'f': '\f', 'v': '\v', 'a': '\a'}[r]
	case 'b':
		if !inClass {
			return nil, at, fmt.Errorf("word boundary unsupported")
		}
		r = '\b'
	case 'x', 'u', 'U':
		n := map[rune]int{'x': 2, 'u': 4, 'U': 8}[r]
		if at+2+n > len(pattern) {
			return nil, at, fmt.Errorf("unfinished character escape")
		}
		code, err := strconv.ParseUint(string(pattern[at+2:at+2+n]), 16, 32)
		if err != nil || code > utf8.MaxRune || code >= 0xd800 && code <= 0xdfff {
			return nil, at, fmt.Errorf("unsupported character escape")
		}
		return rxSet{{rune(code), rune(code)}}, at + 2 + n, nil
	default:
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return nil, at, fmt.Errorf("unsupported escape")
		}
	}
	return rxSet{{r, r}}, at + 2, nil
}

func rxBracket(pattern []rune, at int) (string, int, error) {
	i, negate := at+1, false
	if i < len(pattern) && pattern[i] == '^' {
		negate = true
		i++
	}
	first := i
	set := rxSet{}
	atom := func(pos int) (rxSet, int, error) {
		if pattern[pos] == '\\' {
			return rxEscape(pattern, pos, true)
		}
		return rxSet{{pattern[pos], pattern[pos]}}, pos + 1, nil
	}
	for i < len(pattern) {
		if pattern[i] == ']' && i != first {
			if negate {
				set = rxComplement(set)
			}
			return rxClass(set), i + 1, nil
		}
		left, next, err := atom(i)
		if err != nil {
			return "", i, err
		}
		if next+1 < len(pattern) && pattern[next] == '-' && pattern[next+1] != ']' {
			right, end, err := atom(next + 1)
			if err != nil || len(left) != 1 || len(right) != 1 || left[0].lo != left[0].hi || right[0].lo != right[0].hi || left[0].lo > right[0].lo {
				return "", i, fmt.Errorf("unsupported character range")
			}
			left, next = rxSet{{left[0].lo, right[0].lo}}, end
		}
		set = append(set, left...)
		i = next
	}
	return "", i, fmt.Errorf("unfinished character class")
}

func rxTranslate(pattern string) (string, error) {
	if !utf8.ValidString(pattern) {
		return "", fmt.Errorf("invalid pattern encoding")
	}
	input := []rune(pattern)
	var out strings.Builder
	for i := 0; i < len(input); {
		r := input[i]
		switch r {
		case '.':
			// Python's default dot excludes LF only. ECMAScript also excludes
			// CR and the Unicode line/paragraph separators.
			out.WriteString(`[^\n]`)
			i++
			continue
		case '$':
			// Python permits the position immediately before one final LF.
			// Express it explicitly so regexp2's ECMAScript anchor optimiser
			// does not turn that valid position into an absolute-end check.
			out.WriteString(`(?=\n?\z)`)
			i++
			continue
		case '\\':
			set, next, err := rxEscape(input, i, false)
			if err != nil {
				return "", err
			}
			out.WriteString(rxClass(set))
			i = next
			continue
		case '[':
			class, next, err := rxBracket(input, i)
			if err != nil {
				return "", err
			}
			out.WriteString(class)
			i = next
			continue
		case '(':
			if i+1 < len(input) && input[i+1] == '?' {
				if i+2 >= len(input) || !strings.ContainsRune(":!=", input[i+2]) {
					return "", fmt.Errorf("unsupported group")
				}
				out.WriteString(string(input[i : i+3]))
				i += 3
				continue
			}
		case '*', '+', '?', '}':
			if i+1 < len(input) && input[i+1] == '+' {
				return "", fmt.Errorf("possessive quantifier unsupported")
			}
		}
		out.WriteRune(r)
		i++
	}
	return out.String(), nil
}
