package catalogue

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestUnicodeFleetGlobs(t *testing.T) {
	cases := []struct {
		value, pattern string
		want           bool
	}{
		{"büro-app", "büro-*", true}, {"büro-app", "b?ro-*", true},
		{"büro-app", "b[ü]ro-*", true}, {"büro-app", "b[ä-ü]ro-*", true},
		{"büro-app", "b[!ü]ro-*", false}, {"büro-app", "b[!ä-ü]ro-*", false},
		{"文書-app", "文?-app", true}, {"🌿-app", "[🌿]-app", true},
		{"🌿-app", "?-app", true}, {"büro-app", "büro-*", false},
		{"büro-app", "büro-*", true}, {"folder/büro-app", "*/büro-*", true},
	}
	for _, c := range cases {
		if got := glob(c.value, c.pattern); got != c.want {
			t.Errorf("glob(%q,%q)=%v want%v", c.value, c.pattern, got, c.want)
		}
	}
}

func TestParseFleetSourceBoundedBytesOnly(t *testing.T) {
	for _, raw := range []string{"", "null", "~", "{}", "# existing empty source\n"} {
		v, err := ParseFleetSource([]byte(raw))
		if err != nil || v == nil || len(v) != 0 {
			t.Fatalf("present empty source lost: %q %v", raw, err)
		}
	}
	prefix := "schema: cag-fleet/1\n"
	raw := []byte(prefix + strings.Repeat(" ", FileLimit-len(prefix)))
	before := append([]byte(nil), raw...)
	if v, err := ParseFleetSource(raw); err != nil || v["schema"] != "cag-fleet/1" {
		t.Fatal("exact raw source cap refused")
	}
	if !bytes.Equal(raw, before) {
		t.Fatal("parser mutated captured bytes")
	}
	for _, raw := range []string{string(raw) + " ", "[broken", "[]", "schema: !unknown hidden-value", "schema: cag-fleet/1\n---\n{}", "\xff"} {
		_, err := ParseFleetSource([]byte(raw))
		var sourceErr *FleetSourceError
		if !errors.As(err, &sourceErr) || sourceErr.Code != "fleet-source-malformed" || err.Error() != messages["fleet-source-malformed"] {
			t.Fatal("malformed source not safely classified")
		}
	}
	_, err := ParseFleetSource([]byte("schema: !!bool maybe"))
	var sourceErr *FleetSourceError
	if !errors.As(err, &sourceErr) || sourceErr.Code != "collection-failed" || err.Error() != messages["collection-failed"] {
		t.Fatal("operational parser error conflated with malformed source")
	}
}
