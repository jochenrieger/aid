// Package setupstore keeps AID's private setup choices in setup.json: the
// workspace title and registered root, the staged (desired) and the
// dashboard-confirmed (applied) catalogue provider, and the stable checkout
// bindings personal organization refers to. It is not an observation archive
// and grants no control authority. For workspace discovery the supervisor
// checks a read-only snapshot against the capsule and held directory identities.
// Shared metadata authoring
// separately requires explicit SourceDependencies and held source proof.
//
// Paths and directory evidence stay in this file and in authenticated setup
// answers. The store reads the filesystem through the Platform seam and
// explicitly injected native source dependencies, for registered directories
// and the bounded children of a registered root.
package setupstore

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBindings bounds the checkout bindings.
	MaxBindings = 2048
	// MaxRoots bounds the registered workspace roots.
	MaxRoots = 16
	// MaxExplicitFolders bounds the explicitly selected non-Git folders.
	MaxExplicitFolders = 512
	// MaxTitleBytes bounds the workspace title and a personal display name.
	MaxTitleBytes = 160
	// MaxLabelBytes bounds a namespace label.
	MaxLabelBytes = 80
	// MaxPathInputBytes bounds an absolute path a client supplies.
	MaxPathInputBytes = 1024
	// fileVersion is the version of setup.json.
	fileVersion = 3
)

// Modes of a catalogue provider.
const (
	ModeNone     = "none"
	ModeExternal = "external"
	ModeBundled  = "bundled"
)

// Modes is the closed set of provider modes.
var Modes = []string{ModeNone, ModeExternal, ModeBundled}

// Steps is the closed set of progress hints.
var Steps = []string{"prerequisites", "install", "login", "workspace", "projects", "done"}

// ID prefixes. A server-issued ID is a prefix and 22 base64url characters of
// 128 random bits. Clients never invent one.
const (
	PrefixRoot      = "rt_"
	PrefixProducer  = "pr_"
	PrefixBinding   = "bd_"
	PrefixNamespace = "ns_"
	PrefixCandidate = "cd_"
	PrefixPreview   = "pv_"
	prefixCursor    = "cu_"
)

// random is the source of identifiers. Only tests replace it.
var random = rand.Read

// NewID issues an identifier with the prefix.
func NewID(prefix string) (string, error) {
	var bits [16]byte
	if _, err := random(bits[:]); err != nil {
		return "", errors.New("randomness-unavailable")
	}
	return prefix + base64.RawURLEncoding.EncodeToString(bits[:]), nil
}

// ValidID reports whether id is a well-formed identifier of the prefix: the
// exact encoding of 128 bits, so two spellings never name one ID.
func ValidID(prefix, id string) bool {
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok || len(rest) != 22 {
		return false
	}
	bits, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	return err == nil && len(bits) == 16
}

// ValidText applies the contract's rule for a namespace label, a display name
// and the workspace title: 1 to maxBytes UTF-8 bytes, valid UTF-8, no Cc or Cf
// character, no U+FFFD and no surrounding Unicode White_Space. The server
// rejects and never trims.
func ValidText(text string, maxBytes int) bool {
	if text == "" || len(text) > maxBytes || !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if r == utf8.RuneError || unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	first, _ := utf8.DecodeRuneInString(text)
	last, _ := utf8.DecodeLastRuneInString(text)
	return !unicode.Is(unicode.White_Space, first) && !unicode.Is(unicode.White_Space, last)
}

// Evidence is the identity of one directory read through a no-follow handle:
// device and inode as in the existing directory identity convention, and the
// birth time. Equality of a record key never proves directory continuity;
// equal evidence does within the limits of the filesystem.
type Evidence struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	Birth  string `json:"birth"`
}

// birthText is the stored spelling of a birth time.
func birthText(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// Root is the registered workspace root.
type Root struct {
	RootID       string   `json:"rootId"`
	Path         string   `json:"path"`
	Evidence     Evidence `json:"evidence"`
	RegisteredAt string   `json:"registeredAt"`
}

// Workspace is the one workspace of an installation. A null title means the
// default "My workspace"; a null root means none is registered. When additional
// workspace folders are registered, Roots lists all of them with Roots[0]
// matching Root.
type Workspace struct {
	Title *string `json:"title"`
	Root  *Root   `json:"root"`
	Roots []Root  `json:"roots,omitempty"`
}

// AllRoots returns every registered workspace root in order, starting with the
// primary root.
func (w Workspace) AllRoots() []Root {
	if len(w.Roots) > 0 {
		out := make([]Root, len(w.Roots))
		copy(out, w.Roots)
		return out
	}
	if w.Root != nil {
		return []Root{*w.Root}
	}
	return nil
}

// ExplicitFolder is a user-selected folder below a registered root (for example
// a non-Git project directory) included explicitly in bundled discovery.
type ExplicitFolder struct {
	RootID       string   `json:"rootId"`
	RelativePath string   `json:"relativePath"`
	Path         string   `json:"path"`
	Evidence     Evidence `json:"evidence"`
	AddedAt      string   `json:"addedAt"`
}

// Provider is the desired catalogue provider, as staged by the user. It is
// configuration only: it changes a job solely through the operator's
// apply-setup. CatalogueDirectory and CatalogueEvidence are set for external
// mode; RootID for bundled mode, whose catalogue evidence stays null until the
// operator has prepared its producer-specific catalogue child. ProducerID is null for none.
type Provider struct {
	ProducerID         *string   `json:"producerId"`
	Mode               string    `json:"mode"`
	CatalogueDirectory *string   `json:"catalogueDirectory"`
	CatalogueEvidence  *Evidence `json:"catalogueEvidence"`
	RootID             *string   `json:"rootId"`
	StagedAt           string    `json:"stagedAt"`
}

// AppliedProvider is the last provider registration the dashboard confirmed
// against its own parsed serve configuration and current directory
// identities. It keeps its paths and evidence while another provider is
// staged; staging never overwrites it.
type AppliedProvider struct {
	ProducerID         *string   `json:"producerId"`
	Mode               string    `json:"mode"`
	CatalogueDirectory *string   `json:"catalogueDirectory"`
	CatalogueEvidence  *Evidence `json:"catalogueEvidence"`
	RootID             *string   `json:"rootId"`
	WorkspaceRoot      *string   `json:"workspaceRoot"`
	RootEvidence       *Evidence `json:"rootEvidence"`
	AppliedAt          string    `json:"appliedAt"`
}

// Binding is one registered checkout: a stable server-issued ID bound to the
// producer, record key, actual owner project ID (including a provisional ID),
// canonical path and directory evidence read at registration. One binding per
// (producerId, recordKey).
type Binding struct {
	BindingID    string   `json:"bindingId"`
	ProducerID   string   `json:"producerId"`
	RecordKey    string   `json:"recordKey"`
	ProjectID    *string  `json:"projectId"`
	Path         string   `json:"path"`
	Evidence     Evidence `json:"evidence"`
	RegisteredAt string   `json:"registeredAt"`
	Retired      bool     `json:"retired"`
	Main         bool     `json:"main,omitempty"`
}

// Progress is a resume hint only; every resume rechecks current conditions.
type Progress struct {
	LastStep string `json:"lastStep"`
}

// Setup is the payload of setup.json.
type Setup struct {
	Workspace       Workspace        `json:"workspace"`
	Provider        *Provider        `json:"provider"`
	AppliedProvider *AppliedProvider `json:"appliedProvider"`
	Bindings        []Binding        `json:"bindings"`
	ExplicitFolders []ExplicitFolder `json:"explicitFolders,omitempty"`
	Progress        Progress         `json:"progress"`
}

// emptySetup is the payload while nothing is saved.
func emptySetup() Setup {
	return Setup{Bindings: []Binding{}, Progress: Progress{LastStep: "workspace"}}
}

func cloneString(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	return &v
}

func cloneEvidence(e *Evidence) *Evidence {
	if e == nil {
		return nil
	}
	v := *e
	return &v
}

func (s Setup) clone() Setup {
	out := s
	out.Workspace.Title = cloneString(s.Workspace.Title)
	if s.Workspace.Root != nil {
		root := *s.Workspace.Root
		out.Workspace.Root = &root
	}
	if len(s.Workspace.Roots) > 0 {
		out.Workspace.Roots = append([]Root(nil), s.Workspace.Roots...)
	}
	if len(s.ExplicitFolders) > 0 {
		out.ExplicitFolders = append([]ExplicitFolder(nil), s.ExplicitFolders...)
	}
	if s.Provider != nil {
		p := *s.Provider
		p.ProducerID, p.CatalogueDirectory, p.CatalogueEvidence, p.RootID = cloneString(p.ProducerID), cloneString(p.CatalogueDirectory), cloneEvidence(p.CatalogueEvidence), cloneString(p.RootID)
		out.Provider = &p
	}
	if s.AppliedProvider != nil {
		a := *s.AppliedProvider
		a.ProducerID, a.CatalogueDirectory, a.CatalogueEvidence = cloneString(a.ProducerID), cloneString(a.CatalogueDirectory), cloneEvidence(a.CatalogueEvidence)
		a.RootID, a.WorkspaceRoot, a.RootEvidence = cloneString(a.RootID), cloneString(a.WorkspaceRoot), cloneEvidence(a.RootEvidence)
		out.AppliedProvider = &a
	}
	out.Bindings = make([]Binding, len(s.Bindings))
	for i, b := range s.Bindings {
		b.ProjectID = cloneString(b.ProjectID)
		out.Bindings[i] = b
	}
	return out
}

// The refusals of a setup operation. Their texts are the API's error codes.
var (
	ErrUnavailable    = errors.New("setup-unavailable")
	ErrConflict       = errors.New("revision-conflict")
	ErrRevisionLimit  = errors.New("revision-limit")
	ErrWriteFailed    = errors.New("setup-write-failed")
	ErrWriteUncertain = errors.New("setup-write-uncertain")

	ErrRootRefused       = errors.New("root-refused")
	ErrConfirmMismatch   = errors.New("confirmation-mismatch")
	ErrRootExists        = errors.New("root-exists")
	ErrRootUnknown       = errors.New("root-unknown")
	ErrRootChanged       = errors.New("root-changed")
	ErrCandidateUnknown  = errors.New("candidate-unknown")
	ErrCursorUnknown     = errors.New("cursor-unknown")
	ErrPathInvalid       = errors.New("path-invalid")
	ErrCandidateRefused  = errors.New("candidate-refused")
	ErrBindingLimit      = errors.New("binding-limit")
	ErrBindingUnknown    = errors.New("binding-unknown")
	ErrBindingRetired    = errors.New("binding-retired")
	ErrBindingNotRetired = errors.New("binding-not-retired")
	ErrBindingReferenced = errors.New("binding-referenced")
	ErrAlreadyBound      = errors.New("already-bound")
	ErrRecordAbsent      = errors.New("record-absent")
	ErrTitleInvalid      = errors.New("title-invalid")
	ErrProviderInvalid   = errors.New("provider-invalid")
	ErrRootRequired      = errors.New("root-required")
	ErrCatalogueRefused  = errors.New("catalogue-refused")
	ErrRootLimit         = errors.New("root-limit")
	ErrRootOverlap       = errors.New("root-overlap")
	ErrFolderExists      = errors.New("folder-exists")
	ErrFolderUnknown     = errors.New("folder-unknown")
	ErrFolderLimit       = errors.New("folder-limit")
)

// Refusal is an operation's error with the reason of a refused path or
// candidate, which the API answers alongside the code.
type Refusal struct {
	Err    error
	Reason string
}

func (r *Refusal) Error() string { return r.Err.Error() }
func (r *Refusal) Unwrap() error { return r.Err }

func refused(err error, reason string) error { return &Refusal{Err: err, Reason: reason} }
