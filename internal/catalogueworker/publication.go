//go:build !windows

package catalogueworker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	catalogue "github.com/jochenrieger/aid/internal/catalogue"
	"github.com/jochenrieger/aid/internal/platform"
)

const stateSchema = "aid.catalogue-state/1"
const ownerSchema = "aid.catalogue-producer/1"

type owner struct {
	Schema       string `json:"schema"`
	Registration Config `json:"registration"`
}
type attempt struct {
	Success bool   `json:"success"`
	At      string `json:"attempted_at"`
}

// The sole private source of truth is one envelope. directory.json is a
// replaceable projection of it. A crash between the two renames is reconciled
// from this envelope before any new collection. No independently saved base
// can be mixed with a snapshot of another generation.
type envelope struct {
	Schema       string                 `json:"schema"`
	Registration Config                 `json:"registration"`
	Snapshot     catalogue.Object       `json:"snapshot"`
	Attempt      attempt                `json:"attempt"`
	FleetSource  *catalogue.FleetSource `json:"fleetSource,omitempty"`
	Failure      *catalogue.Failure     `json:"failure"`
}

func readPrivate(h platform.CatalogueDirectory, name string, limit int) ([]byte, error) {
	// Atomic replacement makes an already-open file a valid snapshot even
	// if a newer publication has since taken over its directory entry.
	f, o := h.OpenRegular(name)
	if o != platform.Found {
		return nil, outcome(o)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(limit) || info.Mode()&(0077|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
		return nil, ErrOwnership
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Getuid()) {
		return nil, ErrOwnership
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(b) > limit {
		return nil, ErrOwnership
	}
	return b, nil
}
func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return ErrOwnership
	}
	var more any
	if d.Decode(&more) != io.EOF {
		return ErrOwnership
	}
	return nil
}
func (w *Worker) fault(stage string) error {
	if w.deps.Fault != nil && w.deps.Fault(stage) != nil {
		return ErrPublication
	}
	return nil
}
func (w *Worker) revalidate(ctx context.Context) error {
	root, err := held(ctx, w.deps.Reader, w.cfg.WorkspaceRoot, w.cfg.RootEvidence)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return w.identityError()
	}
	root.Close()
	current, err := held(ctx, w.deps.Reader, w.cfg.CatalogueDirectory, w.cfg.CatalogueEvidence)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return w.identityError()
	}
	current.Close()
	// Check the retained write handle too, including localfs/owner/mode drift.
	i, o := w.dir.Identity()
	if o != platform.Found || !i.Local || evidence(i) != w.cfg.CatalogueEvidence || i.Perm&0022 != 0 {
		return w.identityError()
	}
	if w.claimed {
		b, err := readPrivate(w.dir, ownerName, 8192)
		if err != nil {
			return ErrOwnership
		}
		var current owner
		if decode(b, &current) != nil || current.Schema != ownerSchema || current.Registration != w.cfg {
			return ErrOwnership
		}
	}
	return ctx.Err()
}
func (w *Worker) atomic(ctx context.Context, name string, b []byte) error {
	if err := w.revalidate(ctx); err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ErrPublication
	}
	tmp := ".native-" + hex.EncodeToString(nonce[:]) + ".tmp"
	f, o := w.dir.CreateExclusive(tmp)
	if o != platform.Found {
		return ErrPublication
	}
	defer w.dir.Unlink(tmp)
	if err := w.fault(name + ":write"); err != nil {
		f.Close()
		return err
	}
	n, err := f.Write(b)
	if err != nil || n != len(b) {
		f.Close()
		return ErrPublication
	}
	if err = w.fault(name + ":fsync"); err != nil {
		f.Close()
		return err
	}
	if f.Sync() != nil {
		f.Close()
		return ErrPublication
	}
	if f.Close() != nil {
		return ErrPublication
	}
	if err = w.revalidate(ctx); err != nil {
		return err
	}
	if err = w.fault(name + ":rename"); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if w.dir.Replace(tmp, name) != platform.Found {
		return ErrPublication
	}
	if err = w.fault(name + ":sync"); err != nil {
		return ErrUncertain
	}
	if w.dir.Sync() != platform.Found {
		return ErrUncertain
	}
	return nil
}
func (w *Worker) claim(ctx context.Context) error {
	entries, temporary, valid := publicationEntries(ctx, w.dir)
	if !valid {
		return ErrOwnership
	}
	b, err := readPrivate(w.dir, ownerName, 8192)
	claimed := err == nil
	if claimed {
		var o owner
		if decode(b, &o) != nil || o.Schema != ownerSchema || o.Registration != w.cfg {
			return ErrOwnership
		}
	} else if !errors.Is(err, fs.ErrNotExist) || len(entries) != 0 {
		// Only a confirmed empty catalogue may acquire its first marker.
		return ErrOwnership
	}
	// The catalogue inode lock excludes another writer while we remove
	// private staging files left by an interrupted publication.
	if len(temporary) != 0 {
		if err := w.revalidate(ctx); err != nil {
			return err
		}
		for _, name := range temporary {
			if w.dir.Unlink(name) != platform.Found {
				return ErrPublication
			}
		}
		if w.dir.Sync() != platform.Found {
			return ErrUncertain
		}
	}
	if claimed {
		return nil
	}

	b, err = json.Marshal(owner{ownerSchema, w.cfg})
	if err != nil {
		return ErrOwnership
	}
	return w.atomic(ctx, ownerName, b)
}

// Validate through the imported engine with an already cancelled context.
// The owner's pure validation runs before filesystem access and never echoes
// an invalid previous snapshot. This also reconstructs the base projection.
func validatedBase(engine Engine, root string, snapshot catalogue.Object) (catalogue.Object, bool) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, _ := engine.CaptureFailure(ctx, root, snapshot, "collection-failed")
	return result.Directory, result.Snapshot != nil && result.Directory != nil && result.Failure != nil && result.Failure.Code != "request-invalid"
}
func (w *Worker) load(engine Engine) (*envelope, error) {
	b, err := readPrivate(w.dir, stateName, catalogue.StateLimit+16384)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrOwnership
	}
	var e envelope
	if decode(b, &e) != nil || e.Schema != stateSchema || e.Registration != w.cfg {
		return nil, ErrOwnership
	}
	if _, err := time.Parse(time.RFC3339Nano, e.Attempt.At); err != nil {
		return nil, ErrOwnership
	}
	if e.Attempt.Success && e.Failure != nil {
		return nil, ErrOwnership
	}
	if !e.Attempt.Success && (e.Failure == nil || *e.Failure != *safeFailure(e.Failure)) {
		return nil, ErrOwnership
	}
	if e.FleetSource != nil {
		digest, err := hex.DecodeString(e.FleetSource.SHA256)
		if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != e.FleetSource.SHA256 || e.FleetSource.Path != filepath.Join(w.cfg.WorkspaceRoot, "fleet.yml") {
			return nil, ErrOwnership
		}
	}

	if _, ok := validatedBase(engine, w.cfg.WorkspaceRoot, e.Snapshot); !ok {
		return nil, ErrOwnership
	}
	return &e, nil
}
func projection(base catalogue.Object, a attempt, failure *catalogue.Failure) ([]byte, error) {
	// base was reconstructed/returned by the owner and is never decorated with
	// observations, controls or inferred project fields.
	base["last_attempt"] = map[string]any{"success": a.Success, "attempted_at": a.At, "errors": []any{}}
	if !a.Success {
		base["last_attempt"].(map[string]any)["errors"] = []any{safeFailure(failure).Message}
	}
	b, err := json.Marshal(base)
	if err != nil || len(b) > projectionLimit {
		return nil, ErrPublication
	}
	return b, nil
}
func (w *Worker) publish(ctx context.Context, e *envelope, base catalogue.Object) error {
	b, err := json.Marshal(e)
	if err != nil || len(b) > catalogue.StateLimit+16384 {
		return ErrPublication
	}
	snapshot, err := json.Marshal(e.Snapshot)
	if err != nil || len(snapshot) > catalogue.StateLimit {
		return ErrPublication
	}
	p, err := projection(base, e.Attempt, e.Failure)
	if err != nil {
		return err
	}
	if len(b)+len(p) > resultLimit {
		return ErrPublication
	}
	if err = w.atomic(ctx, stateName, b); err != nil {
		return err
	}
	// Even if projection fails, state is authoritative. Reconcile before the
	// next attempt. Do not report a fresh projection or discard the old one.
	return w.atomic(ctx, directoryName, p)
}

// Adapter diagnostics are the owner's closed safe vocabulary, never persisted
// parser, syscall or injected error text. A corrupt message is never echoed.
func safeFailure(f *catalogue.Failure) *catalogue.Failure {
	messages := map[string]string{
		"fleet-invalid":            "Fleet configuration is invalid.",
		"fleet-source-malformed":   "Fleet source could not be parsed.",
		"fleet-source-unavailable": "Fleet source is unavailable.",
		"discovery-budget":         "Discovery directory budget exceeded.",
		"project-budget":           "Project budget exceeded.",
		"record-budget":            "Record budget exceeded.",
		"cache-budget":             "Metadata cache budget exceeded.",
		"source-containment":       "Project registration escapes the authorized root.",
		"collection-failed":        "Catalogue collection failed.",
		"validator-unavailable":    "Catalogue validator is unavailable.",
	}
	code := "collection-failed"
	if f != nil {
		if _, ok := messages[f.Code]; ok {
			code = f.Code
		}
	}
	return &catalogue.Failure{Code: code, Message: messages[code]}
}
