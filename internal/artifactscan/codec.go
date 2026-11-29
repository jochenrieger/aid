package artifactscan

// The v1 codec uses WTF-8 internally: valid Unicode is UTF-8, lone JSON
// surrogates retain their three-byte surrogatepass representation. Filesystem
// bytes enter only through fsDecode/fsEncode. encoding/json would replace lone
// surrogates and invalidate historical member digests.
import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type object map[string]any

func cpAt(s string) (rune, int) {
	if len(s) >= 3 && s[0] == 0xed && s[1] >= 0xa0 && s[1] <= 0xbf && s[2]&0xc0 == 0x80 {
		return rune(s[0]&15)<<12 | rune(s[1]&63)<<6 | rune(s[2]&63), 3
	}
	return utf8.DecodeRuneInString(s)
}
func appendCP(b *strings.Builder, r rune) {
	if r >= 0xd800 && r <= 0xdfff {
		b.WriteByte(0xe0 | byte(r>>12))
		b.WriteByte(0x80 | byte(r>>6)&63)
		b.WriteByte(0x80 | byte(r)&63)
	} else {
		b.WriteRune(r)
	}
}
func fsDecode(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			appendCP(&b, 0xdc00+rune(s[0]))
		} else {
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}
func fsEncode(s string) (string, error) {
	var b strings.Builder
	for len(s) > 0 {
		r, n := cpAt(s)
		if r >= 0xdc80 && r <= 0xdcff {
			b.WriteByte(byte(r))
		} else if r >= 0xd800 && r <= 0xdfff {
			return "", fmt.Errorf("path contains a non-filesystem surrogate")
		} else if r == 0 {
			return "", fmt.Errorf("path contains NUL")
		} else {
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String(), nil
}
func pyLess(a, b string) bool {
	for len(a) > 0 && len(b) > 0 {
		ra, na := cpAt(a)
		rb, nb := cpAt(b)
		if ra != rb {
			return ra < rb
		}
		a = a[na:]
		b = b[nb:]
	}
	return len(a) < len(b)
}
func sortedKeys(m object) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return pyLess(ks[i], ks[j]) })
	return ks
}
func clone(m object) object {
	n := object{}
	for k, v := range m {
		n[k] = v
	}
	return n
}
func text(v any) string     { s, _ := v.(string); return s }
func obj(v any) object      { m, _ := v.(object); return m }
func arr(v any) []any       { a, _ := v.([]any); return a }
func flag(v any) bool       { b, _ := v.(bool); return b }
func num(i int) json.Number { return json.Number(strconv.Itoa(i)) }
func integer(v any) (*big.Int, bool) {
	n, ok := v.(json.Number)
	if !ok || strings.ContainsAny(string(n), ".eE") {
		return nil, false
	}
	z, ok := new(big.Int).SetString(string(n), 10)
	return z, ok
}
func zero(v any) bool { z, ok := integer(v); return ok && z.Sign() == 0 }
func intValue(v any) int {
	z, ok := integer(v)
	if !ok || !z.IsInt64() {
		return -1
	}
	return int(z.Int64())
}

// decodeJSON deliberately refuses nonfinite/overflowing floats and invalid UTF-8
// strings. Arbitrary integer tokens are retained exactly; there
// is no float64 roundtrip, including in unknown saved fields. Duplicate object
// keys retain the last value, as in Python. These malformed-input refusals are
// intentional departures from Python's permissive JSON extension.
func decodeJSON(ctx context.Context, b []byte) (any, error) {
	p := jsonParser{ctx: ctx, b: b}
	v, e := p.value(0)
	if e != nil {
		return nil, e
	}
	if e = p.space(); e != nil {
		return nil, e
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	if p.i != len(b) {
		return nil, fmt.Errorf("trailing JSON data")
	}
	return v, nil
}

type jsonParser struct {
	ctx     context.Context
	b       []byte
	i       int
	checked int
}

// Escapes and UTF-8 characters advance by several bytes, so an exact absolute
// offset can be skipped forever. Check when consumed work crosses the threshold.
func (p *jsonParser) checkpoint() error {
	if p.i-p.checked >= 4096 {
		p.checked = p.i
		return p.ctx.Err()
	}
	return nil
}
func (p *jsonParser) space() error {
	for p.i < len(p.b) && strings.ContainsRune(" \t\r\n", rune(p.b[p.i])) {
		if e := p.checkpoint(); e != nil {
			return e
		}
		p.i++
	}
	return nil
}
func (p *jsonParser) value(depth int) (any, error) {
	const maxDepth = 64
	if depth > maxDepth {
		return nil, fmt.Errorf("JSON nesting limit exceeded")
	}
	if e := p.ctx.Err(); e != nil {
		return nil, e
	}
	if e := p.space(); e != nil {
		return nil, e
	}
	if p.i >= len(p.b) {
		return nil, fmt.Errorf("unexpected end of JSON")
	}
	c := p.b[p.i]
	switch c {
	case '"':
		return p.str()
	case '{', '[':
		p.i++
		isObj := c == '{'
		m := object{}
		a := []any{}
		close := byte(']')
		if isObj {
			close = '}'
		}
		if e := p.space(); e != nil {
			return nil, e
		}
		if p.i < len(p.b) && p.b[p.i] == close {
			p.i++
			if isObj {
				return m, nil
			}
			return a, nil
		}
		for {
			if e := p.space(); e != nil {
				return nil, e
			}
			var k string
			if isObj {
				var e error
				k, e = p.str()
				if e != nil {
					return nil, e
				}
				if e := p.space(); e != nil {
					return nil, e
				}
				if p.i >= len(p.b) || p.b[p.i] != ':' {
					return nil, fmt.Errorf("expected colon")
				}
				p.i++
			}
			v, e := p.value(depth + 1)
			if e != nil {
				return nil, e
			}
			if isObj {
				m[k] = v
			} else {
				a = append(a, v)
			}
			if e := p.space(); e != nil {
				return nil, e
			}
			if p.i >= len(p.b) {
				return nil, fmt.Errorf("unterminated JSON container")
			}
			sep := p.b[p.i]
			p.i++
			if sep == close {
				break
			}
			if sep != ',' {
				return nil, fmt.Errorf("expected comma")
			}
		}
		if isObj {
			return m, nil
		}
		return a, nil
	case 't', 'f', 'n':
		for _, x := range []struct {
			s string
			v any
		}{{"true", true}, {"false", false}, {"null", nil}} {
			if bytes.HasPrefix(p.b[p.i:], []byte(x.s)) {
				p.i += len(x.s)
				return x.v, nil
			}
		}
		return nil, fmt.Errorf("invalid literal")
	default:
		return p.number()
	}
}

// Validate the JSON number grammar while consuming digits, rather than scanning
// a large token again with json.Valid, which has no cancellation seam. Preserve
// integer bytes exactly; only floating values need strconv's finite-value check.
func (p *jsonParser) number() (any, error) {
	start := p.i
	take := func(c byte) bool {
		if p.i < len(p.b) && p.b[p.i] == c {
			p.i++
			return true
		}
		return false
	}
	digits := func() error {
		begin := p.i
		for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
			if e := p.checkpoint(); e != nil {
				return e
			}
			p.i++
		}
		if p.i == begin {
			return fmt.Errorf("invalid number")
		}
		return nil
	}
	take('-')
	if !take('0') {
		if e := digits(); e != nil {
			return nil, e
		}
	}
	floating := false
	if take('.') {
		floating = true
		if e := digits(); e != nil {
			return nil, e
		}
	}
	if take('e') || take('E') {
		floating = true
		if !take('+') {
			take('-')
		}
		if e := digits(); e != nil {
			return nil, e
		}
	}
	if p.i < len(p.b) && strings.ContainsRune("-+0123456789.eE", rune(p.b[p.i])) {
		return nil, fmt.Errorf("invalid number")
	}
	if e := p.ctx.Err(); e != nil {
		return nil, e
	}
	s := string(p.b[start:p.i])
	if floating {
		f, e := strconv.ParseFloat(s, 64)
		if canceled := p.ctx.Err(); canceled != nil {
			return nil, canceled
		}
		if e != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, fmt.Errorf("nonfinite or overflowing JSON number refused")
		}
	}
	return json.Number(s), p.ctx.Err()
}
func (p *jsonParser) hex() (rune, error) {
	if p.i+4 > len(p.b) {
		return 0, fmt.Errorf("short Unicode escape")
	}
	v, e := strconv.ParseUint(string(p.b[p.i:p.i+4]), 16, 16)
	p.i += 4
	return rune(v), e
}
func (p *jsonParser) str() (string, error) {
	if p.i >= len(p.b) || p.b[p.i] != '"' {
		return "", fmt.Errorf("expected string")
	}
	p.i++
	var b strings.Builder
	for p.i < len(p.b) {
		if e := p.checkpoint(); e != nil {
			return "", e
		}
		c := p.b[p.i]
		p.i++
		if c == '"' {
			return b.String(), nil
		}
		if c < 32 {
			return "", fmt.Errorf("control in JSON string")
		}
		if c == '\\' {
			if p.i >= len(p.b) {
				break
			}
			c = p.b[p.i]
			p.i++
			switch c {
			case '"', '\\', '/':
				b.WriteByte(c)
			case 'b':
				b.WriteByte(8)
			case 'f':
				b.WriteByte(12)
			case 'n':
				b.WriteByte(10)
			case 'r':
				b.WriteByte(13)
			case 't':
				b.WriteByte(9)
			case 'u':
				r, e := p.hex()
				if e != nil {
					return "", e
				}
				if r >= 0xd800 && r <= 0xdbff && p.i+6 <= len(p.b) && string(p.b[p.i:p.i+2]) == "\\u" {
					save := p.i
					p.i += 2
					s, e := p.hex()
					if e != nil {
						return "", e
					}
					if s >= 0xdc00 && s <= 0xdfff {
						r = 0x10000 + (r-0xd800)*1024 + s - 0xdc00
					} else {
						p.i = save
					}
				}
				appendCP(&b, r)
			default:
				return "", fmt.Errorf("invalid escape")
			}
			continue
		}
		if c < 128 {
			b.WriteByte(c)
			continue
		}
		p.i--
		r, n := utf8.DecodeRune(p.b[p.i:])
		if r == utf8.RuneError && n == 1 {
			return "", fmt.Errorf("invalid UTF-8 in JSON")
		}
		b.Write(p.b[p.i : p.i+n])
		p.i += n
	}
	return "", fmt.Errorf("unterminated JSON string")
}

func encodeJSON(ctx context.Context, v any, pretty bool) ([]byte, error) {
	var b bytes.Buffer
	e := writeJSON(ctx, &b, v, pretty, 0)
	if e == nil {
		e = ctx.Err()
	}
	if e == nil && pretty {
		b.WriteByte('\n')
	}
	return b.Bytes(), e
}
func writeString(ctx context.Context, b *bytes.Buffer, s string) error {
	count := 0
	b.WriteByte('"')
	for len(s) > 0 {
		count++
		if count%4096 == 0 {
			if e := ctx.Err(); e != nil {
				return e
			}
		}
		r, n := cpAt(s)
		s = s[n:]
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(byte(r))
		case 8:
			b.WriteString(`\b`)
		case 12:
			b.WriteString(`\f`)
		case 10:
			b.WriteString(`\n`)
		case 13:
			b.WriteString(`\r`)
		case 9:
			b.WriteString(`\t`)
		default:
			if r < 32 || r > 126 {
				if r > 0xffff {
					r -= 0x10000
					fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+r/1024, 0xdc00+r%1024)
				} else {
					fmt.Fprintf(b, `\u%04x`, r)
				}
			} else {
				b.WriteByte(byte(r))
			}
		}
	}
	b.WriteByte('"')
	return ctx.Err()
}
func writeJSON(ctx context.Context, b *bytes.Buffer, v any, pretty bool, depth int) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	indent := func(d int) { b.WriteByte('\n'); b.WriteString(strings.Repeat("  ", d)) }
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		if e := writeString(ctx, b, x); e != nil {
			return e
		}
	case json.Number:
		for len(x) > 0 {
			if e := ctx.Err(); e != nil {
				return e
			}
			n := min(len(x), 4096)
			b.WriteString(string(x[:n]))
			x = x[n:]
		}
	case object:
		ks := sortedKeys(x)
		b.WriteByte('{')
		for i, k := range ks {
			if i > 0 {
				b.WriteByte(',')
			}
			if pretty {
				indent(depth + 1)
			}
			if e := writeString(ctx, b, k); e != nil {
				return e
			}
			b.WriteByte(':')
			if pretty {
				b.WriteByte(' ')
			}
			if e := writeJSON(ctx, b, x[k], pretty, depth+1); e != nil {
				return e
			}
		}
		if pretty && len(ks) > 0 {
			indent(depth)
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if pretty {
				indent(depth + 1)
			}
			if e := writeJSON(ctx, b, item, pretty, depth+1); e != nil {
				return e
			}
		}
		if pretty && len(x) > 0 {
			indent(depth)
		}
		b.WriteByte(']')
	default:
		return fmt.Errorf("unsupported JSON type %T", v)
	}
	return nil
}

func pythonRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for len(s) > 0 {
		r, n := cpAt(s)
		s = s[n:]
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r == rune(quote) {
				b.WriteByte('\\')
				b.WriteByte(quote)
			} else if !unicode.IsPrint(r) {
				if r <= 0xff {
					fmt.Fprintf(&b, `\x%02x`, r)
				} else if r <= 0xffff {
					fmt.Fprintf(&b, `\u%04x`, r)
				} else {
					fmt.Fprintf(&b, `\U%08x`, r)
				}
			} else {
				appendCP(&b, r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}
