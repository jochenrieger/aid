package catalogue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"testing"
)

type syntheticDirEntry string

func (e syntheticDirEntry) Name() string             { return string(e) }
func (syntheticDirEntry) IsDir() bool                { return false }
func (syntheticDirEntry) Type() fs.FileMode          { return 0 }
func (syntheticDirEntry) Info() (fs.FileInfo, error) { return nil, errors.New("unused synthetic info") }

type syntheticDirectory struct {
	remaining, total, calls, closed int
	cancel                          context.CancelFunc
	err                             error
}

func (r *syntheticDirectory) Close() error { r.closed++; return nil }
func (r *syntheticDirectory) ReadDir(n int) ([]fs.DirEntry, error) {
	r.calls++
	if n != 128 {
		panic("unbounded directory read")
	}
	if r.cancel != nil {
		r.cancel()
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.remaining == 0 {
		return nil, io.EOF
	}
	count := min(n, r.remaining)
	out := make([]fs.DirEntry, count)
	for i := range out {
		out[i] = syntheticDirEntry(fmt.Sprintf("%05d", r.remaining-i))
	}
	r.remaining -= count
	return out, nil
}
func TestDirectoryEnumerationResourceBoundary(t *testing.T) {
	for _, count := range []int{0, 1, 128, 129, DirectoryEntryLimit, DirectoryEntryLimit + 1} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			reader := &syntheticDirectory{remaining: count, total: count}
			entries, err := readDirectoryEntries(context.Background(), reader, DirectoryEntryLimit)
			if reader.closed != 1 {
				t.Fatal("directory handle not closed exactly once")
			}
			if count > DirectoryEntryLimit {
				if !errors.Is(err, errDirectoryEntries) || entries != nil {
					t.Fatal("overflow published partial directory")
				}
				return
			}
			if err != nil || len(entries) != count {
				t.Fatalf("exact boundary refused: %v", err)
			}
			for i := 1; i < len(entries); i++ {
				if entries[i-1].Name() > entries[i].Name() {
					t.Fatal("enumeration not sorted")
				}
			}
		})
	}
}
func TestDirectoryCancellationAndErrorCloseHandle(t *testing.T) {
	for _, when := range []string{"before", "during", "error"} {
		t.Run(when, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reader := &syntheticDirectory{remaining: 1000}
			if when == "before" {
				cancel()
			}
			if when == "during" {
				reader.cancel = cancel
			}
			if when == "error" {
				reader.err = fs.ErrPermission
			}
			entries, err := readDirectoryEntries(ctx, reader, DirectoryEntryLimit)
			if err == nil || entries != nil || reader.closed != 1 {
				t.Fatal("failed enumeration escaped partial data or leaked handle")
			}
			if when == "before" && reader.calls != 0 {
				t.Fatal("canceled directory still read")
			}
			if when == "during" && reader.calls != 1 {
				t.Fatal("directory read continued after cancellation")
			}
		})
	}
}

type overflowDirectoryFS struct {
	OSFileSystem
	overflow bool
}

func (f *overflowDirectoryFS) ReadDir(ctx context.Context, p string) ([]fs.DirEntry, error) {
	if f.overflow {
		return nil, errDirectoryEntries
	}
	return f.OSFileSystem.ReadDir(ctx, p)
}
func TestDirectoryOverflowRetainsWholeSnapshot(t *testing.T) {
	req := rootRequest(t)
	fsys := &overflowDirectoryFS{}
	engine := testEngine(t, Options{FileSystem: fsys})
	first, err := engine.Collect(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.Previous = first.Snapshot
	fsys.overflow = true
	failed, err := engine.Collect(context.Background(), req)
	if ExitCode(err) != 1 || failed.Failure.Code != "discovery-budget" || !reflect.DeepEqual(first.Snapshot, failed.Snapshot) {
		t.Fatal("overflow replaced last-good snapshot")
	}
	req.Previous = nil
	empty, err := engine.Collect(context.Background(), req)
	if ExitCode(err) != 1 || empty.Snapshot != nil || empty.Directory != nil {
		t.Fatal("first overflow returned partial state")
	}
}

type partialErrorDirectory struct{ syntheticDirectory }

func (r *partialErrorDirectory) ReadDir(n int) ([]fs.DirEntry, error) {
	if r.calls == 1 {
		r.calls++
		return nil, fs.ErrPermission
	}
	return r.syntheticDirectory.ReadDir(n)
}
func TestDirectoryPartialReadErrorDiscardsEntries(t *testing.T) {
	reader := &partialErrorDirectory{syntheticDirectory: syntheticDirectory{remaining: 1000}}
	entries, err := readDirectoryEntries(context.Background(), reader, DirectoryEntryLimit)
	if !errors.Is(err, fs.ErrPermission) || entries != nil || reader.closed != 1 || reader.calls != 2 {
		t.Fatal("partial enumeration survived read failure or leaked handle")
	}
}

type oversizedDirectoryFS struct {
	OSFileSystem
	entries []fs.DirEntry
}

func (f *oversizedDirectoryFS) ReadDir(context.Context, string) ([]fs.DirEntry, error) {
	return f.entries, nil
}
func TestInjectedDirectorySizeEnforcedBeforeEntryProcessing(t *testing.T) {
	req := rootRequest(t)
	previous := snapshotFor(t, testEngine(t, Options{}), req)
	for _, count := range []int{DirectoryEntryLimit, DirectoryEntryLimit + 1} {
		for _, gitFirst := range []bool{false, true} {
			t.Run(fmt.Sprint(count, gitFirst), func(t *testing.T) {
				entries := make([]fs.DirEntry, count)
				for i := range entries {
					entries[i] = syntheticDirEntry(fmt.Sprint(i))
				}
				if gitFirst {
					entries[0] = syntheticDirEntry(".git")
				}
				engine := testEngine(t, Options{FileSystem: &oversizedDirectoryFS{entries: entries}})
				for _, retained := range []Object{nil, previous} {
					req.Previous = retained
					result, err := engine.Collect(context.Background(), req)
					if count == DirectoryEntryLimit {
						if err != nil {
							t.Fatalf("exact entry cap refused: %v", err)
						}
						continue
					}
					if ExitCode(err) != 1 || result.Failure.Code != "discovery-budget" || !reflect.DeepEqual(result.Snapshot, retained) {
						t.Fatal("injected overflow bypassed cap or changed last-good")
					}
					if retained == nil && result.Directory != nil {
						t.Fatal("overflow exposed partial directory")
					}
				}
			})
		}
	}
}
