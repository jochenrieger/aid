// Package catalogueworker owns an explicitly registered private catalogue's
// single writer. It does not select modes, register roots, install anything,
// run subprocesses, or expose an observation or HTTP service.
package catalogueworker

import (
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/pathmatch"
	"github.com/jochenrieger/aid/internal/platform"
	"github.com/jochenrieger/aid/internal/setupstore"
)

var (
	ErrCollection    = errors.New("Catalogue collection failed.")
	ErrConfiguration = errors.New("Catalogue registration is invalid.")
	ErrIdentity      = errors.New("Catalogue registration changed.")
	ErrOwnership     = errors.New("Catalogue producer ownership refused.")
	ErrPublication   = errors.New("Catalogue publication failed.")
	ErrUncertain     = errors.New("Catalogue publication durability is uncertain.")
	ErrClosed        = errors.New("Catalogue worker is closed.")
	ErrRunning       = errors.New("Catalogue worker already ran.")
	ErrUnsupported   = errors.New("Catalogue filesystem is unsupported.")
)

const (
	Interval        = 300 * time.Second
	AttemptTimeout  = 30 * time.Second
	StaleAfter      = 900 * time.Second // Reader policy remains with the existing reader.
	projectionLimit = 4 << 20
	resultLimit     = 40 << 20
)

// RootSpec describes an additional registered workspace root verified on every
// attempt alongside Config.WorkspaceRoot without mutating the producer owner record.
type RootSpec struct {
	RootID   string              `json:"rootId"`
	Path     string              `json:"path"`
	Evidence setupstore.Evidence `json:"evidence"`
}

func (r RootSpec) valid(cfg Config) bool {
	if !setupstore.ValidID(setupstore.PrefixRoot, r.RootID) {
		return false
	}
	if !filepath.IsAbs(r.Path) || filepath.Clean(r.Path) != r.Path || len(r.Path) > 1024 || r.Path == "/" || cloud(r.Path) {
		return false
	}
	if pathmatch.Overlaps(cfg.StateDirectory, r.Path) || pathmatch.Overlaps(cfg.CatalogueDirectory, r.Path) || pathmatch.Overlaps(cfg.WorkspaceRoot, r.Path) {
		return false
	}
	if r.Evidence.Device == 0 || r.Evidence.Inode == 0 {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, r.Evidence.Birth); err != nil {
		return false
	}
	return true
}

// ExplicitFolderSpec describes a user-consented folder below a registered root,
// carrying its recorded directory identity so replacement or symlink substitution
// is refused on every collection attempt.
type ExplicitFolderSpec struct {
	RootID       string              `json:"rootId"`
	RelativePath string              `json:"relativePath"`
	Path         string              `json:"path"`
	Evidence     setupstore.Evidence `json:"evidence"`
}

func (f ExplicitFolderSpec) valid() bool {
	if !setupstore.ValidID(setupstore.PrefixRoot, f.RootID) {
		return false
	}
	parts, ok := setupstore.RelativePath(f.RelativePath)
	if !ok || strings.Join(parts, "/") != f.RelativePath {
		return false
	}
	if !filepath.IsAbs(f.Path) || filepath.Clean(f.Path) != f.Path || len(f.Path) > 4096 || cloud(f.Path) {
		return false
	}
	if f.Evidence.Device == 0 || f.Evidence.Inode == 0 {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, f.Evidence.Birth); err != nil {
		return false
	}
	return true
}

// Config must come from confirmed setup registration, never a discovered path.
// StateDirectory/catalogue-providers/ProducerID/catalogue must already exist. No constructor creates it.
type Config struct {
	HostID             string              `json:"hostId"`
	ProducerID         string              `json:"producerId"`
	RootID             string              `json:"rootId"`
	WorkspaceRoot      string              `json:"workspaceRoot"`
	StateDirectory     string              `json:"stateDirectory"`
	CatalogueDirectory string              `json:"catalogueDirectory"`
	RootEvidence       setupstore.Evidence `json:"rootEvidence"`
	CatalogueEvidence  setupstore.Evidence `json:"catalogueEvidence"`
}

func (c Config) valid() bool {
	if c.HostID == "" || len(c.HostID) > 128 || strings.ContainsAny(c.HostID, "/\\\x00\r\n") || !setupstore.ValidID(setupstore.PrefixProducer, c.ProducerID) || !setupstore.ValidID(setupstore.PrefixRoot, c.RootID) {
		return false
	}
	for _, p := range []string{c.WorkspaceRoot, c.StateDirectory, c.CatalogueDirectory} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || len(p) > 1024 || p == "/" || cloud(p) {
			return false
		}
	}
	if c.CatalogueDirectory != filepath.Join(c.StateDirectory, "catalogue-providers", c.ProducerID, "catalogue") || pathmatch.Overlaps(c.StateDirectory, c.WorkspaceRoot) || pathmatch.Overlaps(c.CatalogueDirectory, c.WorkspaceRoot) {
		return false
	}
	for _, e := range []setupstore.Evidence{c.RootEvidence, c.CatalogueEvidence} {
		if e.Device == 0 || e.Inode == 0 {
			return false
		}
		if _, err := time.Parse(time.RFC3339Nano, e.Birth); err != nil {
			return false
		}
	}
	return true
}
func within(root, p string) bool {
	_, ok := pathmatch.Relative(root, p)
	return ok
}

func cloud(p string) bool {
	for parent := p; filepath.Dir(parent) != parent; parent = filepath.Dir(parent) {
		if pathmatch.Equal(filepath.Base(parent), "CloudStorage") && pathmatch.Equal(filepath.Base(filepath.Dir(parent)), "Library") {
			return true
		}
	}
	return false
}

func evidence(i platform.DirectoryIdentity) setupstore.Evidence {
	return setupstore.Evidence{Device: i.Device, Inode: i.Inode, Birth: i.Birth.UTC().Format(time.RFC3339Nano)}
}

type Timer interface {
	C() <-chan time.Time
	Stop() bool
}
type Clock interface {
	Now() time.Time
	NewTimer(time.Duration) Timer
}
type realClock struct{}

func (realClock) Now() time.Time                 { return time.Now() }
func (realClock) NewTimer(d time.Duration) Timer { return timer{time.NewTimer(d)} }

type timer struct{ *time.Timer }

func (t timer) C() <-chan time.Time { return t.Timer.C }
