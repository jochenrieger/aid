//go:build !windows

package catalogueworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"path/filepath"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
)

// CaptureFleet reads the exact lexical source once. Absence is determined by
// Lstat, so a broken link is unavailable rather than absent. Hashing and the
// owner parser consume the same bounded bytes. On failure, provenance contains
// a raw digest when a complete bounded capture was available.
func CaptureFleet(ctx context.Context, f catalogue.FileSystem, root string) (catalogue.Object, *catalogue.FleetSource, string) {
	p := filepath.Join(root, "fleet.yml")
	if ctx.Err() != nil {
		return nil, nil, "collection-failed"
	}
	if _, err := f.Lstat(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ""
		}
		return nil, nil, "fleet-source-unavailable"
	}
	file, err := f.Open(p)
	if err != nil {
		return nil, nil, "fleet-source-unavailable"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, "fleet-source-unavailable"
	}
	if info.Size() > catalogue.FileLimit {
		return nil, nil, "fleet-source-malformed"
	}
	raw, err := io.ReadAll(io.LimitReader(file, catalogue.FileLimit+1))
	if ctx.Err() != nil {
		return nil, nil, "collection-failed"
	}
	if err != nil {
		return nil, nil, "fleet-source-unavailable"
	}
	if len(raw) > catalogue.FileLimit {
		return nil, nil, "fleet-source-malformed"
	}
	hash := sha256.Sum256(raw)
	source := &catalogue.FleetSource{Path: p, SHA256: hex.EncodeToString(hash[:])}
	fleet, err := catalogue.ParseFleetSource(raw)
	if err != nil {
		var e *catalogue.FleetSourceError
		if errors.As(err, &e) {
			return nil, source, e.Code
		}
		return nil, source, "fleet-source-malformed"
	}
	return fleet, source, ""
}
