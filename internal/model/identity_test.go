package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestIdentityKeysAndProcessIncarnations(t *testing.T) {
	key := [32]byte{1}
	ids := NewIdentity("host", key)
	first := ids.ID("process", "boot", "101", "start-one")
	if first != ids.ID("process", "boot", "101", "start-one") || first == ids.ID("process", "boot", "101", "start-two") || first == ids.ID("process", "another-boot", "101", "start-one") {
		t.Fatal("unstable or reused process identity")
	}
	if first == NewIdentity("host", [32]byte{2}).ID("process", "boot", "101", "start-one") || first == NewIdentity("other", key).ID("process", "boot", "101", "start-one") {
		t.Fatal("identity not installation bound")
	}
	if ids.ID("key", "a|b", "c") == ids.ID("key", "a", "b|c") {
		t.Fatal("tuple collision")
	}
	if len(first) != 64 || strings.Contains(first, "start-one") {
		t.Fatal(first)
	}
}

func TestIdentityIDByteForByteMatchesJSONMarshal(t *testing.T) {
	key := [32]byte{7, 11, 13, 17, 19, 23, 29, 31}
	reference := func(host, kind string, parts ...string) string {
		data, err := json.Marshal(append([]string{host, kind}, parts...))
		if err != nil {
			t.Fatalf("json.Marshal failed: %v", err)
		}
		h := hmac.New(sha256.New, key[:])
		h.Write(data)
		return hex.EncodeToString(h.Sum(nil))
	}
	cases := []struct {
		name  string
		host  string
		kind  string
		parts []string
	}{
		{"plain ascii", "host-1", "process", []string{"boot-1", "101", "2026-10-01T12:00:00Z"}},
		{"empty parts", "host-1", "kind", nil},
		{"empty strings", "", "", []string{"", ""}},
		{"quotes and backslashes", `host"1\a`, `kind\n"b"`, []string{`c:\path\"quoted"`, `a\b`}},
		{"html escapes", "host", "route", []string{"<img src=x>", "a&b", "x>y"}},
		{"control chars", "host", "ctl", []string{"\x00\x01\x08\x0c\n\r\t\x1f"}},
		{"unicode and line separators", "host-ü", "label", []string{"日本語", "line\u2028sep\u2029end", "rocket🚀"}},
		{"invalid utf8", "host", "raw", []string{string([]byte{0xff, 0xfe, 'a', 0x80})}},
		{"long exceeds stack buffer", "host", "long", []string{strings.Repeat("a", 400), strings.Repeat("b", 400)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ids := NewIdentity(tc.host, key)
			got := ids.ID(tc.kind, tc.parts...)
			want := reference(tc.host, tc.kind, tc.parts...)
			if got != want {
				t.Fatalf("ID mismatch: got %s, want %s", got, want)
			}
		})
	}
}
