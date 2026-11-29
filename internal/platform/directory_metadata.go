package platform

import (
	"os"
	"time"
)

// MetadataFileProof describes an already-open source file. MetadataFile rejects
// foreign ownership, links, hard links, ACLs, extended attributes other than bounded system provenance, file flags,
// special permission bits and group/other write permissions. It reads no bytes.
type MetadataFileProof struct {
	Identity DirectoryIdentity
	Size     int64
	Modified time.Time
	// Provenance is the one supported system xattr, bounded to 4096 bytes and
	// copied exactly to a replacement. It never enters a response or log.
	Provenance string
}

// MetadataDirectory is a narrow optional capability for explicitly authorized
// source authoring. No portable pathname fallback exists. Parent proof checks
// ordinary owned permissions, locality and unsupported metadata. Publication
// is held-parent optimistic validation, not exclusion of external editors.
type MetadataDirectory interface {
	CatalogueDirectory
	MetadataParent() Outcome
	MetadataFile(*os.File) (MetadataFileProof, Outcome)
	// PrepareMetadata retains supported mode/provenance on an owned exclusive
	// temporary. Callers must still verify its exact inode before publication.
	PrepareMetadata(*os.File, MetadataFileProof) Outcome
	// PublishMetadataNoReplace atomically refuses an existing destination.
	PublishMetadataNoReplace(stage, final string) Outcome
}
