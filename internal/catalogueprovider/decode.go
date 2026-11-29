package catalogueprovider

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/setupstore"
)

// Encode validates a value and returns newly owned deterministic compact JSON
// in Registration field order, with explicit external nulls and no newline.
func Encode(r Registration) ([]byte, error) {
	if err := Validate(r); err != nil {
		return nil, err
	}
	data, err := json.Marshal(r)
	if err != nil || len(data) > MaxBytes {
		return nil, errRegistration
	}
	return data, nil
}

// Decode accepts one exact strict record bound to verified expectations. On
// success it returns independently owned values and the lowercase SHA-256 of
// the exact input bytes, including whitespace and member order. It retains no
// input slice or pointer. On refusal both results are empty and errors contain
// no supplied metadata. The digest is provenance, not filesystem proof.
func Decode(data []byte, expected Expectations) (Registration, string, error) {
	if !validHostID(expected.HostID) || !canonicalAbsolute(expected.StateDirectory) || !setupstore.ValidID(setupstore.PrefixProducer, expected.ProducerID) {
		return Registration{}, "", errExpectation
	}
	refuse := func() (Registration, string, error) { return Registration{}, "", errRegistration }
	if len(data) > MaxBytes {
		return refuse()
	}
	fields, err := names.StrictObject(data)
	if err != nil || !names.HasMembers(fields, "schema", "hostId", "producerId", "mode", "stateDirectory", "catalogueDirectory", "catalogueEvidence", "rootId", "workspaceRoot", "rootEvidence") || !validUnicodeEscapes(data) {
		return refuse()
	}
	var r Registration
	for _, field := range []struct {
		key string
		out *string
	}{
		{"schema", &r.Schema}, {"hostId", &r.HostID}, {"producerId", &r.ProducerID},
		{"mode", &r.Mode}, {"stateDirectory", &r.StateDirectory}, {"catalogueDirectory", &r.CatalogueDirectory},
	} {
		value, ok := names.StrictString(fields[field.key])
		if !ok {
			return refuse()
		}
		*field.out = value
	}
	var ok bool
	if r.CatalogueEvidence, ok = setupstore.DecodeEvidence(fields["catalogueEvidence"]); !ok {
		return refuse()
	}
	for _, field := range []struct {
		key string
		out **string
	}{{"rootId", &r.RootID}, {"workspaceRoot", &r.WorkspaceRoot}} {
		if !isNull(fields[field.key]) {
			value, ok := names.StrictString(fields[field.key])
			if !ok {
				return refuse()
			}
			*field.out = &value
		}
	}
	if !isNull(fields["rootEvidence"]) {
		evidence, ok := setupstore.DecodeEvidence(fields["rootEvidence"])
		if !ok {
			return refuse()
		}
		r.RootEvidence = &evidence
	}
	if Validate(r) != nil {
		return refuse()
	}
	if r.HostID != expected.HostID || r.StateDirectory != expected.StateDirectory || r.ProducerID != expected.ProducerID {
		return Registration{}, "", errMismatch
	}
	digest := sha256.Sum256(data)
	return r, hex.EncodeToString(digest[:]), nil
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

// StrictObject already checks raw UTF-8 and JSON syntax. encoding/json also
// silently replaces unpaired escaped UTF-16 surrogates; reject those before
// reading strings. Escaped backslashes and valid surrogate pairs stay valid.
func validUnicodeEscapes(data []byte) bool {
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if data[i] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code < 0xd800 || code > 0xdbff {
			continue
		}
		if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
			return false
		}
		low, _ := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}
