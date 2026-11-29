//go:build !darwin

package buildinfo

// The unchanged owner's OS adapter is Unix-specific. Unsupported consumers
// neither link that adapter nor claim an embedded engine/provenance proof.
func catalogueEmbedded() bool { return false }
