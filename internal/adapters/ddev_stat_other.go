//go:build !unix

package adapters

import "os"

// socketStat has no owner or file identity to report on this system; the
// engine endpoint is then never accepted.
func socketStat(os.FileInfo) (socketFacts, bool) { return socketFacts{}, false }
