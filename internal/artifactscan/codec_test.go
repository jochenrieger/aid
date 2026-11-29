package artifactscan

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode"
)

func decode(t *testing.T, s string) any {
	t.Helper()
	v, e := decodeJSON(context.Background(), []byte(s))
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func encoded(t *testing.T, v any) string {
	t.Helper()
	b, e := encodeJSON(context.Background(), v, false)
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}
func TestCodecPythonCanonicalGolden(t *testing.T) {
	m := decode(t, `[{"path":"/fixture/task/query-\udcff.sql","relative_path":"query-\udcff.sql","type":"sql","dev":1,"ino":2,"size":3,"mtime_ns":-1}]`)
	want := `[{"dev":1,"ino":2,"mtime_ns":-1,"path":"/fixture/task/query-\udcff.sql","relative_path":"query-\udcff.sql","size":3,"type":"sql"}]`
	if got := encoded(t, m); got != want {
		t.Fatalf("%s", got)
	}
	d, e := digest(context.Background(), arr(m))
	if e != nil || d != "230bb51f5b35197d809583135a61d751e0bab03ca2752c8e8d04229302ca48b5" {
		t.Fatal(d, e)
	}
	if got := bundleID("files", "/fixture/task/query-\xff.sql"); got != "aa-7b063daf99b53b81" {
		t.Fatal(got)
	}
}
func TestCodecLosslessStringsNumbersUnknownFields(t *testing.T) {
	s := `{"unknown":{"\ud800":"\udfff","pair":"\ud83d\ude80","nfc":"\u00e9","nfd":"e\u0301"},"integers":[9007199254740993,18446744073709551615,-9223372036854775809,123456789012345678901234567890],"escaped":"\u0000\b\f\n\r\t\"\\/<>&\u007f\u2028\u2029"}`
	v := decode(t, s)
	one := encoded(t, v)
	two := encoded(t, decode(t, one))
	if one != two {
		t.Fatal(one, two)
	}
	for _, n := range []string{"9007199254740993", "18446744073709551615", "-9223372036854775809", "123456789012345678901234567890"} {
		if !strings.Contains(one, n) {
			t.Fatal(one)
		}
	}
	if !strings.Contains(one, `"\ud800":"\udfff"`) {
		t.Fatal(one)
	}
	if !strings.Contains(one, `\ud83d\ude80`) {
		t.Fatal(one)
	}
	if strings.Contains(one, `\u003c`) {
		t.Fatal("HTML escaping is not canonical")
	}
}
func TestCodecFilesystemRoundtripOrdering(t *testing.T) {
	for _, s := range []string{"a\xff\xc0\x80\xed\xa0\x80\xf0\x9f\x9a\x80", "é/e\u0301", "\xfe\xff"} {
		decoded := fsDecode(s)
		raw, e := fsEncode(decoded)
		if e != nil || raw != s {
			t.Fatalf("%x %x %v", s, raw, e)
		}
		again := decode(t, encoded(t, decoded)).(string)
		if again != decoded {
			t.Fatalf("%x != %x", again, decoded)
		}
	}
	if !pyLess(fsDecode("\xff"), "🚀") {
		t.Fatal("decoded code point order, not raw byte order")
	}
	lone := decode(t, `"\ud800"`).(string)
	if _, e := fsEncode(lone); e == nil {
		t.Fatal("unencodable surrogate accepted as filesystem path")
	}
}
func TestCodecMalformedRefusals(t *testing.T) {
	for _, s := range []string{`NaN`, `Infinity`, `1e9999`, `{"x":-Infinity}`, `"` + string([]byte{255}) + `"`, `[1,]`, `01`, `"\uZZZZ"`, strings.Repeat("[", 514) + "0" + strings.Repeat("]", 513)} {
		if _, e := decodeJSON(context.Background(), []byte(s)); e == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	if got := encoded(t, decode(t, `{"a":1,"a":2}`)); got != `{"a":2}` {
		t.Fatal(got)
	}
	if v := decode(t, `[1.0,1e2,1e-300]`); len(arr(v)) != 3 {
		t.Fatal(v)
	}
	if _, ok := integer(json.Number("1.0")); ok {
		t.Fatal("float became integer")
	}
	if _, ok := integer(true); ok {
		t.Fatal("bool became integer")
	}
}
func TestPythonStringSemantics(t *testing.T) {
	t.Log("pinned Go Unicode", unicode.Version)
	for _, v := range []struct{ in, want string }{{".sql", ""}, {"..sql", ""}, {"a.", "."}, {"a.İ", ".i\u0307"}, {"a.ΟΣ", ".ος"}, {"a.ΟΣΑ", ".οσα"}, {"a.BASH", ".bash"}, {"a.ªΣ", ".ªς"}, {"a.A՟Σ", ".a՟ς"}} {
		if got := suffix(v.in); got != v.want {
			t.Errorf("%q => %q want %q", v.in, got, v.want)
		}
	}
	for _, v := range []string{"\x1c\x1d\x1e\x1f", "\u0085\u00a0\u2029"} {
		if !pyBlank(v) {
			t.Fatal(v)
		}
	}
	if pyBlank("\u200b") {
		t.Fatal("zero-width-space stripped")
	}
}

// Cancellation is checked within a single large string, not only between JSON
// values, so rendering retained unknown fields also remains cancellable.
type countedContext struct {
	context.Context
	remaining int
}

func (c *countedContext) Err() error {
	c.remaining--
	if c.remaining <= 0 {
		return context.Canceled
	}
	return nil
}
func TestCodecCancellationInsideStrings(t *testing.T) {
	s := strings.Repeat("x", 200000)
	ctx := &countedContext{Context: context.Background(), remaining: 4}
	if _, e := encodeJSON(ctx, s, false); e != context.Canceled {
		t.Fatal(e)
	}
	ctx = &countedContext{Context: context.Background(), remaining: 4}
	if _, e := decodeJSON(ctx, []byte(`"`+s+`"`)); e != context.Canceled {
		t.Fatal(e)
	}
}

func TestPythonErrorPathQuoting(t *testing.T) {
	for _, v := range []struct{ in, want string }{{"/fixture/a\nλ.sql", "'/fixture/a\\nλ.sql'"}, {fsDecode("/fixture/a\xff.sql"), "'/fixture/a\\udcff.sql'"}, {"/fixture/a'quote.sql", `"/fixture/a'quote.sql"`}, {"/fixture/\u0085\u200b.sql", "'/fixture/\\x85\\u200b.sql'"}} {
		if got := pythonRepr(v.in); got != v.want {
			t.Fatalf("%q want %q", got, v.want)
		}
	}
}

// Regression for R1: checkpoints must follow consumed work, because escapes
// and UTF-8 characters can step over every absolute offset divisible by 4096.
func TestCodecCancellationR1TokenAlignment(t *testing.T) {
	for _, unit := range []string{`\u1234`, `\ud83d\ude80`, `\ud800x`, `\n`, "λ", "€", "🚀"} {
		for _, prefix := range []string{"", "   "} {
			t.Run(encodingLabel(unit, prefix), func(t *testing.T) {
				input := prefix + `"` + strings.Repeat(unit, 200000) + `"`
				ctx := &countedContext{Context: context.Background(), remaining: 4}
				p := jsonParser{ctx: ctx, b: []byte(input), i: len(prefix)}
				_, e := p.str()
				if e != context.Canceled {
					t.Fatalf("token did not cancel: err=%v checks-left=%d offset=%d bytes=%d", e, ctx.remaining, p.i, len(input))
				}
				if p.i > 20000 {
					t.Fatalf("cancellation checked too late: offset=%d bytes=%d", p.i, len(input))
				}
			})
		}
	}
}
func encodingLabel(unit, prefix string) string {
	return encodedLabel(unit) + "/prefix-" + string(rune('0'+len(prefix)))
}
func encodedLabel(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestCodecCancellationR1WhitespaceAndNumbers(t *testing.T) {
	for name, input := range map[string]string{
		"leading-space":    strings.Repeat(" \t\r\n", 300000) + "null",
		"trailing-space":   "null" + strings.Repeat(" \t\r\n", 300000),
		"integer":          strings.Repeat("1", 1200000),
		"negative-integer": "-" + strings.Repeat("1", 1200000),
		"fraction":         "0." + strings.Repeat("1", 1200000),
		"exponent":         "1e" + strings.Repeat("0", 1200000),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := &countedContext{Context: context.Background(), remaining: 4}
			_, e := decodeJSON(ctx, []byte(input))
			if e != context.Canceled {
				t.Fatalf("uninterrupted token: err=%v checks-left=%d bytes=%d", e, ctx.remaining, len(input))
			}
		})
	}
}
func TestCodecCancellationR1BeforeDecoderSuccess(t *testing.T) {
	for _, input := range []string{`null`, `true`, `false`, `0`, `""`, `[]`, `{}`, `"\u1234"`} {
		t.Run(input, func(t *testing.T) {
			ctx := &countedContext{Context: context.Background(), remaining: 2}
			if _, e := decodeJSON(ctx, []byte(input)); e != context.Canceled {
				t.Fatalf("decoder succeeded at cancellation boundary: %v", e)
			}
		})
	}
}
func TestCodecCancellationR1NumberEncoding(t *testing.T) {
	ctx := &countedContext{Context: context.Background(), remaining: 4}
	if _, e := encodeJSON(ctx, json.Number(strings.Repeat("1", 1200000)), false); e != context.Canceled {
		t.Fatalf("number encoding bypassed checkpoints: %v", e)
	}
}

func TestCodecCancellationR1RealContext(t *testing.T) {
	input := []byte(`"` + strings.Repeat(`\u1234`, 3000000) + `"`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); time.Sleep(time.Millisecond); cancel() }()
	begin := time.Now()
	_, e := decodeJSON(ctx, input)
	<-done
	if e != context.Canceled {
		t.Fatalf("decode completed after real cancellation: err=%v context=%v elapsed=%v bytes=%d", e, ctx.Err(), time.Since(begin), len(input))
	}
	t.Logf("real cancellation returned %v after %v for %d bytes", e, time.Since(begin), len(input))
}

func TestCodecCancellationR1NumberGrammarAndExactTokens(t *testing.T) {
	count := 0
	for _, sign := range []string{"", "-", "+"} {
		for _, whole := range []string{"", "0", "00", "01", "1", "10", "9"} {
			for _, fraction := range []string{"", ".", ".0", ".01", "..1"} {
				for _, exponent := range []string{"", "e", "e0", "E+2", "e-2", "e+", "e--2", "e0e0"} {
					s := sign + whole + fraction + exponent
					v, e := decodeJSON(context.Background(), []byte(s))
					if (e == nil) != json.Valid([]byte(s)) {
						t.Fatalf("number grammar differs for %q: %v", s, e)
					}
					if e == nil {
						n, ok := v.(json.Number)
						if !ok || string(n) != s {
							t.Fatalf("numeric token changed: %q -> %#v", s, v)
						}
					}
					count++
				}
			}
		}
	}
	for _, s := range []string{"-0", "18446744073709551616", "-9223372036854775809", strings.Repeat("1234567890", 2000)} {
		v, e := decodeJSON(context.Background(), []byte(s))
		if e != nil || v != json.Number(s) {
			t.Fatalf("exact integer changed: bytes=%d err=%v", len(s), e)
		}
		b, e := encodeJSON(context.Background(), v, false)
		if e != nil || string(b) != s {
			t.Fatalf("exact integer encoding changed: bytes=%d err=%v", len(s), e)
		}
	}
	t.Logf("%d numeric grammar cases and four exact integer roundtrips passed", count)
}
