package setupstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jochenrieger/aid/internal/state"
)

func TestReadSnapshotStrictMissingCorruptAndDetached(t *testing.T) {
	f := bundledFixture(t)
	before := append([]byte(nil), f.file.data...)
	v, err := readSnapshot(f.file, testHost)
	if err != nil || !v.Available || v.Writable || v.Setup == nil {
		t.Fatal(v, err)
	}
	*v.Setup.Provider.ProducerID = "mutated"
	if string(f.file.data) != string(before) || !ValidID(PrefixProducer, *f.store.View().Setup.Provider.ProducerID) {
		t.Fatal("snapshot retained mutable state")
	}
	for _, kind := range []string{"missing", "unreadable", "corrupt", "foreign", "trailing"} {
		t.Run(kind, func(t *testing.T) {
			file := &memoryFile{data: before, exists: true}
			host := testHost
			switch kind {
			case "missing":
				file.exists = false
			case "unreadable":
				file.loadErr = errors.New("synthetic private detail")
			case "corrupt":
				file.data = []byte("{}")
			case "foreign":
				host = "different"
			case "trailing":
				file.data = append(append([]byte(nil), before...), []byte(" {}")...)
			}
			got, e := readSnapshot(file, host)
			if !errors.Is(e, ErrUnavailable) || got.Available || got.Setup != nil || file.replaced != 0 {
				t.Fatal("bad snapshot became applicable", got, e)
			}
		})
	}
}
func TestReadSnapshotExistingStateOnlyNoTokenOrInstance(t *testing.T) {
	if !state.NamesPersistent() {
		t.Skip("native private document reads unavailable")
	}
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	directory := filepath.Join(base, "missing")
	if _, e = ReadSnapshot(directory, testHost); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	if _, e = os.Stat(directory); !os.IsNotExist(e) {
		t.Fatal("snapshot provisioned state")
	}
	if e = os.Mkdir(directory, 0700); e != nil {
		t.Fatal(e)
	}
	if _, e = ReadSnapshot(directory, testHost); !errors.Is(e, ErrUnavailable) {
		t.Fatal("missing setup became empty choice", e)
	}
	entries, e := os.ReadDir(directory)
	if e != nil || len(entries) != 0 {
		t.Fatal("read created state files")
	}
	f := bundledFixture(t)
	if e = os.WriteFile(filepath.Join(directory, state.SetupName), f.file.data, 0600); e != nil {
		t.Fatal(e)
	}
	// Deliberately unusable credential and instance names cannot affect this read.
	for _, name := range []string{"auth.token", "instance.lock"} {
		if e = os.Mkdir(filepath.Join(directory, name), 0700); e != nil {
			t.Fatal(e)
		}
	}
	v, e := ReadSnapshot(directory, testHost)
	if e != nil || v.Revision != f.store.View().Revision || v.Writable {
		t.Fatal(v, e)
	}
	entries, e = os.ReadDir(directory)
	if e != nil || len(entries) != 3 {
		t.Fatal("snapshot created or repaired files")
	}
}
