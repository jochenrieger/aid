package model

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Identity's key is private installation state, separate from the visible host ID.
// JSON encoding a string tuple prevents separator ambiguity in natural keys.
type Identity struct {
	host string
	key  [32]byte
}

func NewIdentity(host string, key [32]byte) *Identity { return &Identity{host: host, key: key} }

func (i *Identity) ID(kind string, naturalKey ...string) string {
	var stack [256]byte
	data := appendJSONStringArray(stack[:0], i.host, kind, naturalKey)
	h := hmac.New(sha256.New, i.key[:])
	h.Write(data)
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0]))
}

func appendJSONStringArray(dst []byte, host, kind string, rest []string) []byte {
	dst = append(dst, '[')
	dst = appendJSONString(dst, host)
	dst = append(dst, ',')
	dst = appendJSONString(dst, kind)
	for _, s := range rest {
		dst = append(dst, ',')
		dst = appendJSONString(dst, s)
	}
	return append(dst, ']')
}

// appendJSONString formats s identically to encoding/json.Marshal(s), using a
// zero-allocation fast path for plain ASCII strings and falling back to
// json.Marshal for strings requiring escaping or UTF-8 sanitization.
func appendJSONString(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x80 || c == '\\' || c == '"' || c == '<' || c == '>' || c == '&' {
			encoded, _ := json.Marshal(s)
			return append(dst, encoded...)
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}
