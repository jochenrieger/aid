//go:build darwin

package buildinfo

import catalogue "github.com/jochenrieger/aid/internal/catalogue"

// Use the actual shared engine's pure metadata API. No filesystem, clock,
// scan or worker is constructed. Engine presence grants no capabilities.
func catalogueEmbedded() bool {
	return catalogue.Capabilities()["snapshotSchema"] == "cag-catalogue/1"
}
