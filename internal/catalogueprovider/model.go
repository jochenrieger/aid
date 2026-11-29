// Package catalogueprovider defines the immutable private registration shared
// by the catalogue operator and its readers. Filesystem identity can add a
// refusal for overlapping paths.
// A valid record is not proof of filesystem ownership, locality, permissions,
// no-link confinement or directory continuity; callers must establish those
// properties through held directory handles before using a registration.
package catalogueprovider

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/names"
	"github.com/jochenrieger/aid/internal/pathmatch"
	"github.com/jochenrieger/aid/internal/setupstore"
)

const (
	Schema = "aid.catalogue-registration/1"
	// MaxBytes bounds the exact immutable registration bytes, including whitespace.
	MaxBytes = 16 * 1024
)

// Registration is a value description, not a filesystem capability. Nil root
// fields encode explicit nulls in external mode. Bundled mode requires all
// three root fields. None has no registration.
type Registration struct {
	Schema             string               `json:"schema"`
	HostID             string               `json:"hostId"`
	ProducerID         string               `json:"producerId"`
	Mode               string               `json:"mode"`
	StateDirectory     string               `json:"stateDirectory"`
	CatalogueDirectory string               `json:"catalogueDirectory"`
	CatalogueEvidence  setupstore.Evidence  `json:"catalogueEvidence"`
	RootID             *string              `json:"rootId"`
	WorkspaceRoot      *string              `json:"workspaceRoot"`
	RootEvidence       *setupstore.Evidence `json:"rootEvidence"`
}

// Expectations must come from the verified installation and explicit runtime
// selector, never desired setup state or values extracted from the record.
// Other configured paths/mode and actual directory evidence remain caller checks.
type Expectations struct {
	HostID         string
	StateDirectory string
	ProducerID     string
}

var (
	errRegistration = errors.New("catalogue-registration-invalid")
	errExpectation  = errors.New("catalogue-registration-expectations-invalid")
	errMismatch     = errors.New("catalogue-registration-selection-mismatch")
	errLayout       = errors.New("catalogue-registration-layout-invalid")
)

// validHostID matches state.Open's generated 32-byte raw base64url identity.
// It does not read or issue an installation identity.
func validHostID(id string) bool {
	if len(id) != 43 {
		return false
	}
	bits, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && len(bits) == 32
}

func canonicalAbsolute(value string) bool {
	return value != "" && len(value) <= setupstore.MaxPathInputBytes &&
		utf8.ValidString(value) && !strings.ContainsRune(value, 0) &&
		filepath.IsAbs(value) && filepath.Clean(value) == value
}

func validEvidence(e setupstore.Evidence) bool {
	at, err := time.Parse(time.RFC3339Nano, e.Birth)
	return e.Device > 0 && e.Device <= names.MaxRevision && e.Inode > 0 && e.Inode <= names.MaxRevision &&
		err == nil && !at.IsZero() && at.UTC().Format(time.RFC3339Nano) == e.Birth
}

// CapsuleDirectory returns only the fixed private capsule path. It neither
// inspects nor creates directories. Producer IDs are never arbitrary segments.
func CapsuleDirectory(stateDirectory, producerID string) (string, error) {
	if !canonicalAbsolute(stateDirectory) || !setupstore.ValidID(setupstore.PrefixProducer, producerID) {
		return "", errLayout
	}
	directory := filepath.Join(stateDirectory, "catalogue-providers", producerID)
	if !canonicalAbsolute(directory) {
		return "", errLayout
	}
	return directory, nil
}

// RegistrationPath returns the fixed immutable registration file path.
func RegistrationPath(stateDirectory, producerID string) (string, error) {
	return fixedChild(stateDirectory, producerID, "registration.json")
}

// CatalogueDirectory returns the fixed bundled catalogue child path.
func CatalogueDirectory(stateDirectory, producerID string) (string, error) {
	return fixedChild(stateDirectory, producerID, "catalogue")
}

func fixedChild(stateDirectory, producerID, child string) (string, error) {
	capsule, err := CapsuleDirectory(stateDirectory, producerID)
	if err != nil {
		return "", err
	}
	result := filepath.Join(capsule, child)
	if !canonicalAbsolute(result) {
		return "", errLayout
	}
	return result, nil
}

// Validate checks schema, mode, identity spelling, evidence and lexical path
// separation. It cannot prove that any path exists or is safe on disk. Runtime,
// home, temporary and system-root policy needs verified caller context as well.
func Validate(r Registration) error {
	if r.Schema != Schema || !validHostID(r.HostID) || !setupstore.ValidID(setupstore.PrefixProducer, r.ProducerID) ||
		!canonicalAbsolute(r.StateDirectory) || !canonicalAbsolute(r.CatalogueDirectory) || !validEvidence(r.CatalogueEvidence) {
		return errRegistration
	}
	switch r.Mode {
	case setupstore.ModeExternal:
		if r.RootID != nil || r.WorkspaceRoot != nil || r.RootEvidence != nil || pathmatch.Overlaps(r.StateDirectory, r.CatalogueDirectory) {
			return errRegistration
		}
	case setupstore.ModeBundled:
		if r.RootID == nil || !setupstore.ValidID(setupstore.PrefixRoot, *r.RootID) ||
			r.WorkspaceRoot == nil || !canonicalAbsolute(*r.WorkspaceRoot) ||
			r.RootEvidence == nil || !validEvidence(*r.RootEvidence) || pathmatch.Overlaps(r.StateDirectory, *r.WorkspaceRoot) ||
			pathmatch.Overlaps(r.CatalogueDirectory, *r.WorkspaceRoot) {
			return errRegistration
		}
		directory, err := CatalogueDirectory(r.StateDirectory, r.ProducerID)
		if err != nil || r.CatalogueDirectory != directory {
			return errRegistration
		}
	default:
		return errRegistration
	}
	return nil
}
