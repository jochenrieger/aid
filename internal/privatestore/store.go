// Package privatestore factors the shared persistence, durability-uncertain
// reconciliation and close-under-lock lifecycle used by AID's single-writer
// private JSON state stores.
package privatestore

import (
	"errors"
	"sync"

	"github.com/jochenrieger/aid/internal/state"
)

// Persistence is the storage seam: the whole document, read once and replaced
// whole. Replace reports state.ErrNamesUncertain when the new content is
// visible and its durability is not known; any other error means the stored
// content is as it was.
type Persistence interface {
	Load() (data []byte, exists bool, err error)
	Replace(content []byte) error
}

// Reasons maps the fixed storage outcomes into the caller's reason type.
type Reasons[R ~string] struct {
	UnsafeFile          R
	Oversize            R
	Unreadable          R
	DurabilityUncertain R
}

// FileReason maps a state file opener or load error to the store's reason.
func FileReason[R ~string](err error, reasons Reasons[R]) R {
	switch {
	case errors.Is(err, state.ErrNamesUnsafe):
		return reasons.UnsafeFile
	case errors.Is(err, state.ErrNamesOversize):
		return reasons.Oversize
	default:
		return reasons.Unreadable
	}
}

// CommitErrors holds the caller-specific error values returned by Commit.
type CommitErrors struct {
	LimitExceeded  error
	WriteFailed    error
	WriteUncertain error
}

// Status is the detached availability, writability, persistence and revision
// snapshot common to all private stores.
type Status[R ~string] struct {
	Available  bool
	Writable   bool
	Persistent bool
	Reason     *R
	Revision   uint64
}

// ParseFunc parses and validates a persisted JSON document into its revision
// and in-memory value. A non-empty returned reason marks the document invalid.
type ParseFunc[T any, R ~string] func(data []byte) (revision uint64, value T, problem R)

// Core holds the synchronized state and persistence lifecycle for one private
// JSON document of type T. Callers that hold an outer mutation lock (such as
// setupstore) acquire it around Core operations.
type Core[T any, R ~string] struct {
	mu          sync.Mutex
	persistence Persistence
	reasons     Reasons[R]
	zero        func() T
	persistent  bool
	available   bool
	writable    bool
	reason      *R
	revision    uint64
	value       T
}

func zeroValue[T any](zero func() T) T {
	if zero != nil {
		return zero()
	}
	var empty T
	return empty
}

// NewMemory creates an available, writable in-memory store with no backing file.
func NewMemory[T any, R ~string](reasons Reasons[R], zero func() T) *Core[T, R] {
	return &Core[T, R]{
		reasons:   reasons,
		zero:      zero,
		available: true,
		writable:  true,
		value:     zeroValue(zero),
	}
}

// NewUnavailable creates an unavailable store serving reason and refusing writes.
func NewUnavailable[T any, R ~string](reasons Reasons[R], zero func() T, reason R, persistent bool) *Core[T, R] {
	r := reason
	return &Core[T, R]{
		reasons:    reasons,
		zero:       zero,
		persistent: persistent,
		reason:     &r,
		value:      zeroValue(zero),
	}
}

// OpenFile opens a private document via opener. When the platform is not
// persistent it falls back to an in-memory store; any other opener error
// produces an unavailable persistent store with the mapped reason.
func OpenFile[T any, R ~string](opener func() (*state.NamesFile, error), reasons Reasons[R], zero func() T, parse ParseFunc[T, R]) *Core[T, R] {
	file, err := opener()
	if errors.Is(err, state.ErrNamesNotPersistent) {
		return NewMemory(reasons, zero)
	}
	if err != nil {
		return NewUnavailable(reasons, zero, FileReason(err, reasons), true)
	}
	return Open(file, reasons, zero, parse)
}

// Open reads the document once from persistence. A missing document is an empty
// available store at revision 0. Load or parse failures yield an unavailable
// store without modifying disk state.
func Open[T any, R ~string](persistence Persistence, reasons Reasons[R], zero func() T, parse ParseFunc[T, R]) *Core[T, R] {
	data, exists, err := persistence.Load()
	if err != nil {
		return NewUnavailable(reasons, zero, FileReason(err, reasons), true)
	}
	c := &Core[T, R]{
		persistence: persistence,
		reasons:     reasons,
		zero:        zero,
		persistent:  true,
		available:   true,
		writable:    true,
		value:       zeroValue(zero),
	}
	if !exists {
		return c
	}
	revision, value, problem := parse(data)
	if problem != "" {
		return NewUnavailable(reasons, zero, problem, true)
	}
	c.revision, c.value = revision, value
	return c
}

// Lock acquires the store's memory mutex.
func (c *Core[T, R]) Lock() { c.mu.Lock() }

// Unlock releases the store's memory mutex.
func (c *Core[T, R]) Unlock() { c.mu.Unlock() }

// Close disables writes under the memory lock and runs onClose if non-nil.
// Existing data stays readable.
func (c *Core[T, R]) Close(onClose func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writable = false
	if onClose != nil {
		onClose()
	}
}

// Writable reports whether the store currently accepts edits.
func (c *Core[T, R]) Writable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.available && c.writable
}

// AvailableLocked reports whether the store is available. The caller holds Lock.
func (c *Core[T, R]) AvailableLocked() bool { return c.available }

// WritableLocked reports whether the store accepts edits. The caller holds Lock.
func (c *Core[T, R]) WritableLocked() bool { return c.available && c.writable }

// RevisionLocked returns the current revision. The caller holds Lock.
func (c *Core[T, R]) RevisionLocked() uint64 { return c.revision }

// ValueLocked returns the stored value. The caller holds Lock.
func (c *Core[T, R]) ValueLocked() T { return c.value }

// ValuePtrLocked returns a pointer to the stored value for in-place test setup
// or inspection while the caller holds Lock.
func (c *Core[T, R]) ValuePtrLocked() *T { return &c.value }

// SetRevisionLocked updates the stored revision. Intended for tests only.
func (c *Core[T, R]) SetRevisionLocked(revision uint64) { c.revision = revision }

// SetPersistence replaces the backing persistence seam. Intended for tests only.
func (c *Core[T, R]) SetPersistence(persistence Persistence) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.persistence = persistence
}

// StatusLocked returns a detached copy of the store's status header. The caller
// holds Lock.
func (c *Core[T, R]) StatusLocked() Status[R] {
	status := Status[R]{
		Available:  c.available,
		Writable:   c.available && c.writable,
		Persistent: c.persistent,
	}
	if c.reason != nil {
		r := *c.reason
		status.Reason = &r
	}
	if c.available {
		status.Revision = c.revision
	}
	return status
}

// CommitLocked persists encoded bytes and advances memory only after the
// complete temp-write, sync, rename and directory-sync sequence succeeds.
// On state.ErrNamesUncertain it reconciles memory from disk and disables
// further writes. The caller holds Lock.
func (c *Core[T, R]) CommitLocked(data []byte, limit int, nextRevision uint64, nextValue T, parse ParseFunc[T, R], errs CommitErrors) error {
	if limit > 0 && len(data) > limit {
		if errs.LimitExceeded != nil {
			return errs.LimitExceeded
		}
		return errs.WriteFailed
	}
	if c.persistence != nil {
		if err := c.persistence.Replace(data); errors.Is(err, state.ErrNamesUncertain) {
			c.reconcileLocked(parse)
			return errs.WriteUncertain
		} else if err != nil {
			return errs.WriteFailed
		}
	}
	c.revision, c.value = nextRevision, nextValue
	return nil
}

// reconcileLocked follows a rename whose directory sync failed: memory adopts
// whatever valid document disk now holds, and the store refuses further writes
// until reopened. Unreadable or invalid content leaves the store unavailable.
func (c *Core[T, R]) reconcileLocked(parse ParseFunc[T, R]) {
	reason := c.reasons.DurabilityUncertain
	c.writable, c.reason = false, &reason
	data, exists, err := c.persistence.Load()
	if err == nil && exists {
		if revision, value, problem := parse(data); problem == "" {
			c.revision, c.value = revision, value
			return
		}
	}
	c.available, c.revision, c.value = false, 0, zeroValue(c.zero)
}
