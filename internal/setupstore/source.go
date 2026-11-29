package setupstore

import (
	"context"
	"errors"
	"os"

	"github.com/jochenrieger/aid/internal/platform"
)

const (
	SourceFileLimit       = 64 << 10
	MaxSourcePreviews     = 32
	MaxSourcePreviewBytes = 16 << 20
	MaxSourceFocusProofs  = 512
)

var (
	ErrSourceFields      = errors.New("fields-invalid")
	ErrSourceUnpatchable = errors.New("source-unpatchable")
	ErrSourceUnavailable = errors.New("source-unavailable")
	ErrSourceUnsafe      = errors.New("source-unsafe")
	ErrSourceOwner       = errors.New("source-owner")
	ErrExternalOwner     = errors.New("external-owner")
	ErrPreviewDrift      = errors.New("preview-drift")
	ErrPreviewExpired    = errors.New("preview-expired")
	ErrPreviewCapacity   = errors.New("preview-capacity")
)

// SourceDependencies must be explicitly supplied by the application. Authority
// must reprove its actual held selection and live worker, without calling a
// Store lock-taking method. Reader is the same platform directory reader used
// by the native catalogue, never a pathname writer or a caller-supplied root.
type SourceDependencies struct {
	Reader    platform.DirectoryReader
	fileIO    *sourceFileIO // private fault injection for synthetic authored-file tests
	Authority func(context.Context) (SourceAuthority, error)
}

// SourceAuthority is a current application proof, not desired settings. Context
// is a stable digest binding selection/registration and producer context. A
// changed context invalidates every prior preview even if the files match.
type SourceAuthority struct {
	Mode        string
	ProducerID  string
	Context     string
	Confirmed   bool
	WorkerOwned bool
}
type ProjectFields struct {
	Schema     string `json:"schema"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Org        string `json:"org"`
	Hosting    string `json:"hosting"`
	Phase      string `json:"phase"`
	Cadence    string `json:"cadence"`
	Importance string `json:"importance"`
	Entry      string `json:"entry"`
}
type FleetFields struct {
	Classification   string  `json:"classification"`
	DevelopmentState string  `json:"development_state"`
	Note             string  `json:"note"`
	WorkContext      *string `json:"work_context"`
}
type SourceRequest struct {
	RootID      string         `json:"rootId"`
	CandidateID string         `json:"candidateId"`
	Project     *ProjectFields `json:"project"`
	Fleet       *FleetFields   `json:"fleet"`
}
type SourcePreviewFile struct {
	Target       string  `json:"target"`
	RelativePath string  `json:"relativePath"`
	DigestBefore *string `json:"digestBefore"`
	Patch        string  `json:"patch"`
}
type SourceRefusal struct {
	Target string `json:"target"`
	Reason string `json:"reason"`
}
type SourcePreview struct {
	PreviewID    string              `json:"previewId"`
	ExpiresAt    string              `json:"expiresAt"`
	ApplyAllowed bool                `json:"applyAllowed"`
	Files        []SourcePreviewFile `json:"files"`
	Refusals     []SourceRefusal     `json:"refusals"`
}
type SourceResult struct {
	Target  string  `json:"target"`
	Outcome string  `json:"outcome"`
	Reason  *string `json:"reason"`
	// Visible explicitly distinguishes a published but durability-uncertain file
	// from a failure before publication. No raw filesystem diagnostic is emitted.
	Visible   bool `json:"visible"`
	published *platform.MetadataFileProof
}
type SourceApply struct {
	Results   []SourceResult `json:"results"`
	Refreshed bool           `json:"refreshed"`
}

// PreviewSource creates an immutable held source plan. Source-only operations
// do not change private setup revision. Unsupported builds refuse authoring.
func (s *Store) PreviewSource(ctx context.Context, request SourceRequest) (SourcePreview, error) {
	return s.previewSource(ctx, request)
}

// ApplySource consumes one preview attempt and never refreshes the catalogue.
func (s *Store) ApplySource(ctx context.Context, previewID string) (SourceApply, error) {
	return s.applySource(ctx, previewID)
}

// Per-store private fault injection avoids global races and production knobs.
type sourceFileIO struct {
	write func(*os.File, []byte) (int, error)
	sync  func(*os.File) error
}
