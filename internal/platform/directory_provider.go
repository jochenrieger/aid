package platform

import "os"

// ProviderDirectory is the narrow authority for private provider capsules.
// It is deliberately separate from catalogue readers and worker file writes.
// All names are single held-relative components. Publication never replaces
// an existing entry. Protection checks ACL grants on the actual held object.
// ProtectedFile additionally requires a current-user, single-link 0600 regular
// file. It is intended for the immutable registration, not catalogue files.
// Unsupported builds do not implement this capability.
type ProviderDirectory interface {
	CatalogueDirectory
	MkdirExclusive(string) Outcome
	PublishNoReplace(stage, final string) Outcome
	Protected() Outcome
	ProtectedFile(*os.File) Outcome
}
