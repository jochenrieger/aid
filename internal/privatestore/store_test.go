package privatestore

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jochenrieger/aid/internal/state"
)

type testReason string

const (
	reasonUnsafe     testReason = "unsafe-file"
	reasonOversize   testReason = "oversize"
	reasonUnreadable testReason = "unreadable"
	reasonMalformed  testReason = "malformed"
	reasonUncertain  testReason = "durability-uncertain"
)

var testReasons = Reasons[testReason]{
	UnsafeFile:          reasonUnsafe,
	Oversize:            reasonOversize,
	Unreadable:          reasonUnreadable,
	DurabilityUncertain: reasonUncertain,
}

type sampleDoc struct {
	Revision uint64 `json:"revision"`
	Value    string `json:"value"`
}

func parseSample(data []byte) (uint64, string, testReason) {
	var doc sampleDoc
	if err := json.Unmarshal(data, &doc); err != nil || doc.Value == "" {
		return 0, "", reasonMalformed
	}
	return doc.Revision, doc.Value, ""
}

type memPersistence struct {
	data       []byte
	exists     bool
	loadErr    error
	replaceErr error
}

func (m *memPersistence) Load() ([]byte, bool, error) {
	if m.loadErr != nil {
		return nil, false, m.loadErr
	}
	return append([]byte(nil), m.data...), m.exists, nil
}

func (m *memPersistence) Replace(content []byte) error {
	if errors.Is(m.replaceErr, state.ErrNamesUncertain) {
		m.data = append([]byte(nil), content...)
		m.exists = true
		return m.replaceErr
	}
	if m.replaceErr != nil {
		return m.replaceErr
	}
	m.data = append([]byte(nil), content...)
	m.exists = true
	return nil
}

func TestFileReasonMapsStorageErrors(t *testing.T) {
	if got := FileReason(state.ErrNamesUnsafe, testReasons); got != reasonUnsafe {
		t.Fatalf("got %q, want %q", got, reasonUnsafe)
	}
	if got := FileReason(state.ErrNamesOversize, testReasons); got != reasonOversize {
		t.Fatalf("got %q, want %q", got, reasonOversize)
	}
	if got := FileReason(errors.New("io"), testReasons); got != reasonUnreadable {
		t.Fatalf("got %q, want %q", got, reasonUnreadable)
	}
}

func TestOpenFileFallbackAndUnavailable(t *testing.T) {
	mem := OpenFile(func() (*state.NamesFile, error) {
		return nil, state.ErrNamesNotPersistent
	}, testReasons, nil, parseSample)
	mem.Lock()
	status := mem.StatusLocked()
	mem.Unlock()
	if !status.Available || !status.Writable || status.Persistent || status.Reason != nil {
		t.Fatalf("unexpected memory fallback status: %+v", status)
	}

	bad := OpenFile(func() (*state.NamesFile, error) {
		return nil, state.ErrNamesUnsafe
	}, testReasons, nil, parseSample)
	bad.Lock()
	status = bad.StatusLocked()
	bad.Unlock()
	if status.Available || status.Writable || !status.Persistent || status.Reason == nil || *status.Reason != reasonUnsafe {
		t.Fatalf("unexpected unsafe status: %+v", status)
	}
}

func TestCommitAndDurabilityUncertainReconciliation(t *testing.T) {
	errLimit := errors.New("limit")
	errFailed := errors.New("failed")
	errUncertain := errors.New("uncertain")
	errs := CommitErrors{LimitExceeded: errLimit, WriteFailed: errFailed, WriteUncertain: errUncertain}

	t.Run("readable after uncertain write stays available read-only", func(t *testing.T) {
		p := &memPersistence{replaceErr: state.ErrNamesUncertain}
		c := Open(p, testReasons, nil, parseSample)
		payload, _ := json.Marshal(sampleDoc{Revision: 1, Value: "updated"})
		c.Lock()
		err := c.CommitLocked(payload, 1024, 1, "updated", parseSample, errs)
		status := c.StatusLocked()
		val := c.ValueLocked()
		c.Unlock()
		if !errors.Is(err, errUncertain) {
			t.Fatalf("got %v, want %v", err, errUncertain)
		}
		if !status.Available || status.Writable || status.Revision != 1 || val != "updated" || status.Reason == nil || *status.Reason != reasonUncertain {
			t.Fatalf("unexpected reconciled state: status=%+v val=%q", status, val)
		}
	})

	t.Run("unreadable after uncertain write becomes unavailable with zero value", func(t *testing.T) {
		p := &memPersistence{replaceErr: state.ErrNamesUncertain}
		c := Open(p, testReasons, func() string { return "empty" }, parseSample)
		p.loadErr = errors.New("disk read failed")
		payload, _ := json.Marshal(sampleDoc{Revision: 1, Value: "updated"})
		c.Lock()
		err := c.CommitLocked(payload, 1024, 1, "updated", parseSample, errs)
		status := c.StatusLocked()
		val := c.ValueLocked()
		c.Unlock()
		if !errors.Is(err, errUncertain) {
			t.Fatalf("got %v, want %v", err, errUncertain)
		}
		if status.Available || status.Writable || status.Revision != 0 || val != "empty" || status.Reason == nil || *status.Reason != reasonUncertain {
			t.Fatalf("unexpected unavailable state: status=%+v val=%q", status, val)
		}
	})

	t.Run("limit and pre-rename failures leave memory untouched", func(t *testing.T) {
		p := &memPersistence{replaceErr: state.ErrNamesWriteFailed}
		c := Open(p, testReasons, nil, parseSample)
		payload, _ := json.Marshal(sampleDoc{Revision: 1, Value: "ok"})
		c.Lock()
		if err := c.CommitLocked(payload, 2, 1, "ok", parseSample, errs); !errors.Is(err, errLimit) {
			t.Fatalf("limit err = %v", err)
		}
		if err := c.CommitLocked(payload, 1024, 1, "ok", parseSample, errs); !errors.Is(err, errFailed) {
			t.Fatalf("write err = %v", err)
		}
		if c.RevisionLocked() != 0 || c.ValueLocked() != "" || !c.WritableLocked() {
			t.Fatalf("memory changed after refused write")
		}
		c.Unlock()
	})
}

func TestCloseDisablesWritesAndRunsHook(t *testing.T) {
	c := NewMemory(testReasons, func() string { return "init" })
	hookCalled := false
	c.Close(func() { hookCalled = true })
	if !hookCalled {
		t.Fatal("onClose hook was not called")
	}
	if c.Writable() {
		t.Fatal("store remained writable after Close")
	}
	c.Lock()
	status := c.StatusLocked()
	c.Unlock()
	if !status.Available || status.Writable {
		t.Fatalf("unexpected post-close status: %+v", status)
	}
}
