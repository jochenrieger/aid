package state

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
)

var errOperatorRead = errors.New("existing-operator-state-unavailable")

// operatorDirectory validates an existing installation without provisioning,
// repair or acquiring/creating its instance lock. Benign ancestor symlinks are
// resolved while symlinks at the state directory leaf itself are rejected. No
// pathname enters errors.
func operatorDirectory(directory string) (string, error) {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || strings.ContainsAny(directory, "\x00\r\n") {
		return "", errOperatorRead
	}
	canonical, err := existingDirectory(directory)
	if err != nil {
		return "", errOperatorRead
	}
	return canonical, nil
}

func canonicalSecret(value string) bool {
	data, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(data) == 32 && base64.RawURLEncoding.EncodeToString(data) == value
}

// ReadOperatorHostID reads only the existing installation identity, never the
// token. It accepts the exact installation schema and a canonical host ID.
func ReadOperatorHostID(directory string) (string, error) {
	canonical, err := operatorDirectory(directory)
	if err != nil {
		return "", errOperatorRead
	}
	data, err := readPrivate(filepath.Join(canonical, "installation.json"))
	if err != nil {
		return "", errOperatorRead
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return "", errOperatorRead
	}
	seen := map[string]bool{}
	var installation Installation
	for d.More() {
		t, err := d.Token()
		name, ok := t.(string)
		if err != nil || !ok || seen[name] {
			return "", errOperatorRead
		}
		seen[name] = true
		switch name {
		case "hostId":
			err = d.Decode(&installation.HostID)
		case "key":
			var raw json.RawMessage
			if d.Decode(&raw) != nil || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' {
				return "", errOperatorRead
			}
			var key []uint8
			err = json.Unmarshal(raw, &key)
			if err == nil && len(key) == 32 {
				copy(installation.Key[:], key)
			} else {
				return "", errOperatorRead
			}
		default:
			return "", errOperatorRead
		}
		if err != nil {
			return "", errOperatorRead
		}
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return "", errOperatorRead
	}
	if _, err := d.Token(); err != io.EOF || len(seen) != 2 || !canonicalSecret(installation.HostID) || installation.Key == [32]byte{} {
		return "", errOperatorRead
	}
	return installation.HostID, nil
}

// ReadOperatorToken is solely for explicit authenticated runtime readiness.
// The caller keeps this credential in memory, never diagnostics or child argv.
func ReadOperatorToken(directory string) (string, error) {
	canonical, err := operatorDirectory(directory)
	if err != nil {
		return "", errOperatorRead
	}
	data, err := readPrivate(filepath.Join(canonical, "auth.token"))
	if err != nil {
		return "", errOperatorRead
	}
	token := strings.TrimSuffix(string(data), "\n")
	if !canonicalSecret(token) {
		return "", errOperatorRead
	}
	return token, nil
}
