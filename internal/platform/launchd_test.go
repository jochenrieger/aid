package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

type fakeDefinitionHandle struct {
	info                                        definitionMetadata
	remote                                      bool
	children                                    map[string]*fakeDefinitionHandle
	names                                       []string
	position                                    int
	data                                        []byte
	reader                                      *bytes.Reader
	infoError, openError, namesError, readError error
	afterRead                                   func()
	onChildInfo                                 func(string)
	onOpen                                      func(string)
	reads                                       int
}

func (f *fakeDefinitionHandle) Close() error                      { return nil }
func (f *fakeDefinitionHandle) Local() bool                       { return !f.remote }
func (f *fakeDefinitionHandle) Info() (definitionMetadata, error) { return f.info, f.infoError }
func (f *fakeDefinitionHandle) Names(n int) ([]string, error) {
	if f.namesError != nil {
		return nil, f.namesError
	}
	if f.position == len(f.names) {
		return nil, io.EOF
	}
	end := min(f.position+n, len(f.names))
	out := f.names[f.position:end]
	f.position = end
	return out, nil
}
func (f *fakeDefinitionHandle) ChildInfo(name string) (definitionMetadata, error) {
	if f.onChildInfo != nil {
		f.onChildInfo(name)
	}
	child := f.children[name]
	if child == nil {
		return definitionMetadata{}, fs.ErrNotExist
	}
	return child.info, child.infoError
}
func (f *fakeDefinitionHandle) OpenChild(name string, _ bool) (definitionHandle, error) {
	if f.onOpen != nil {
		f.onOpen(name)
	}
	child := f.children[name]
	if child == nil {
		return nil, fs.ErrNotExist
	}
	if child.openError != nil {
		return nil, child.openError
	}
	child.reader = bytes.NewReader(child.data)
	return child, nil
}
func (f *fakeDefinitionHandle) Read(b []byte) (int, error) {
	f.reads++
	if f.readError != nil {
		return 0, f.readError
	}
	n, err := f.reader.Read(b)
	if f.afterRead != nil {
		f.afterRead()
	}
	return n, err
}

func definitionFake(t *testing.T) (*definitionInspector, *fakeDefinitionHandle, *fakeDefinitionHandle, *fakeDefinitionHandle) {
	t.Helper()
	home := &fakeDefinitionHandle{info: definitionMetadata{directory: true, device: 1, inode: 1, uid: 501}, children: map[string]*fakeDefinitionHandle{}}
	library := &fakeDefinitionHandle{info: definitionMetadata{directory: true, device: 1, inode: 2, uid: 501}, children: map[string]*fakeDefinitionHandle{}}
	directory := &fakeDefinitionHandle{info: definitionMetadata{directory: true, device: 1, inode: 3, uid: 501}, children: map[string]*fakeDefinitionHandle{}}
	home.children["Library"] = library
	library.children["LaunchAgents"] = directory
	inspector := &definitionInspector{account: func() (definitionAccount, error) {
		return definitionAccount{uid: 501, euid: 501, home: "/synthetic-home"}, nil
	}, openHome: func(name string) (definitionHandle, error) {
		if name != "/synthetic-home" {
			t.Fatal("scope escaped")
		}
		return home, nil
	}}
	return inspector, home, library, directory
}
func definitionFakeFile(directory *fakeDefinitionHandle, name string, data []byte) *fakeDefinitionHandle {
	file := &fakeDefinitionHandle{info: definitionMetadata{regular: true, device: 1, inode: uint64(len(directory.children) + 4), uid: 501, size: int64(len(data))}, data: data}
	directory.children[name] = file
	directory.names = append(directory.names, name)
	return file
}
func definitionHasIssue(issues []string, want string) bool {
	for _, issue := range issues {
		if issue == want {
			return true
		}
	}
	return false
}

func TestDefinitionInspectorBoundedPrivateFacts(t *testing.T) {
	inspector, _, _, directory := definitionFake(t)
	definitionFakeFile(directory, "private-file.plist", []byte("private-authored-content"))
	definitionFakeFile(directory, "ignored.txt", []byte("not-read"))
	out := inspector.InspectDefinitions(context.Background())
	if out.Availability != model.OK || !out.Complete || out.Scope == nil || out.Scope.UID != 501 || out.Scope.HomeInode != 1 || out.Scope.DirectoryInode != 3 || len(out.Entries) != 1 || out.Entries[0].Present == nil || !*out.Entries[0].Present || string(out.Entries[0].Data) != "private-authored-content" {
		t.Fatal("verified inspection lost private evidence")
	}
	if directory.children["ignored.txt"].reads != 0 {
		t.Fatal("noncandidate read")
	}
	encoded, _ := json.Marshal(out)
	if string(encoded) != "{}" {
		t.Fatal("private inspection was serializable")
	}
}

func TestDefinitionInspectorAccountAndLocalityRefusal(t *testing.T) {
	for name, change := range map[string]func(*definitionInspector, *fakeDefinitionHandle, *fakeDefinitionHandle){
		"root": func(d *definitionInspector, _, _ *fakeDefinitionHandle) {
			d.account = func() (definitionAccount, error) {
				return definitionAccount{uid: 0, euid: 0, home: "/synthetic-home"}, nil
			}
		},
		"effective-uid": func(d *definitionInspector, _, _ *fakeDefinitionHandle) {
			d.account = func() (definitionAccount, error) {
				return definitionAccount{uid: 501, euid: 502, home: "/synthetic-home"}, nil
			}
		},
		"relative-home": func(d *definitionInspector, _, _ *fakeDefinitionHandle) {
			d.account = func() (definitionAccount, error) {
				return definitionAccount{uid: 501, euid: 501, home: "relative"}, nil
			}
		},
		"home-owner":     func(_ *definitionInspector, h, _ *fakeDefinitionHandle) { h.info.uid = 502 },
		"remote-home":    func(_ *definitionInspector, h, _ *fakeDefinitionHandle) { h.remote = true },
		"library-link":   func(_ *definitionInspector, _, l *fakeDefinitionHandle) { l.info.directory = false },
		"remote-library": func(_ *definitionInspector, _, l *fakeDefinitionHandle) { l.remote = true },
	} {
		t.Run(name, func(t *testing.T) {
			d, h, l, _ := definitionFake(t)
			change(d, h, l)
			out := d.InspectDefinitions(context.Background())
			if out.Availability != model.OutOfScope || out.Complete || len(out.Entries) != 0 {
				t.Fatal("unsafe scope accepted")
			}
		})
	}
	out := (&definitionInspector{}).InspectDefinitions(context.Background())
	if out.Availability != model.Unavailable || !definitionHasIssue(out.Issues, "definition-inspector-missing") {
		t.Fatal("missing dependencies defaulted to host reads")
	}
}

func TestDefinitionInspectorAbsentVersusDeniedAndFailure(t *testing.T) {
	for _, name := range []string{"Library", "LaunchAgents"} {
		d, h, l, _ := definitionFake(t)
		if name == "Library" {
			delete(h.children, name)
		} else {
			delete(l.children, name)
		}
		out := d.InspectDefinitions(context.Background())
		if out.Availability != model.OK || !out.Complete || len(out.Entries) != 0 {
			t.Fatal("verified absent directory was not empty")
		}
	}
	for _, stage := range []string{"home", "library", "directory", "enumeration"} {
		t.Run(stage, func(t *testing.T) {
			d, h, l, dir := definitionFake(t)
			switch stage {
			case "home":
				d.openHome = func(string) (definitionHandle, error) { return nil, fs.ErrPermission }
			case "library":
				l.openError = fs.ErrPermission
			case "directory":
				dir.openError = fs.ErrPermission
			case "enumeration":
				dir.namesError = errors.New("private-error")
			}
			out := d.InspectDefinitions(context.Background())
			if out.Availability != model.Unavailable || out.Complete || len(out.Entries) != 0 || strings.Contains(strings.Join(out.Issues, ","), "private") {
				t.Fatal("failure became complete empty or leaked")
			}
			_ = h
		})
	}
}

func TestDefinitionInspectorRejectsChangedAndSpecialEntries(t *testing.T) {
	for name, change := range map[string]func(*fakeDefinitionHandle, *fakeDefinitionHandle){
		"symlink-or-fifo":     func(_ *fakeDefinitionHandle, f *fakeDefinitionHandle) { f.info.regular = false },
		"unreadable":          func(_ *fakeDefinitionHandle, f *fakeDefinitionHandle) { f.openError = fs.ErrPermission },
		"read-failure":        func(_ *fakeDefinitionHandle, f *fakeDefinitionHandle) { f.readError = fs.ErrPermission },
		"remote-file":         func(_ *fakeDefinitionHandle, f *fakeDefinitionHandle) { f.remote = true },
		"swapped-before-open": func(dir *fakeDefinitionHandle, f *fakeDefinitionHandle) { dir.onOpen = func(string) { f.info.inode++ } },
		"modified-during-read": func(_ *fakeDefinitionHandle, f *fakeDefinitionHandle) {
			f.afterRead = func() { f.info.modified = time.Unix(2, 0) }
		},
		"swapped-after-read": func(dir *fakeDefinitionHandle, f *fakeDefinitionHandle) {
			f.afterRead = func() { replacement := *f; replacement.info.inode++; dir.children["candidate.plist"] = &replacement }
		},
	} {
		t.Run(name, func(t *testing.T) {
			d, _, _, dir := definitionFake(t)
			f := definitionFakeFile(dir, "candidate.plist", []byte("authored"))
			change(dir, f)
			out := d.InspectDefinitions(context.Background())
			if out.Availability != model.Partial || out.Complete || len(out.Entries) != 1 || out.Entries[0].Present != nil || out.Entries[0].Data != nil || len(out.Entries[0].Issues) != 1 {
				t.Fatal("unverified entry supplied current presence or declarations")
			}
			if name == "symlink-or-fifo" && f.reads != 0 {
				t.Fatal("special file read")
			}
		})
	}
}

func TestDefinitionInspectorDirectoryAndHomeReplacement(t *testing.T) {
	for _, where := range []string{"home", "library", "directory"} {
		t.Run(where, func(t *testing.T) {
			d, h, l, dir := definitionFake(t)
			f := definitionFakeFile(dir, "candidate.plist", []byte("authored"))
			f.afterRead = func() {
				switch where {
				case "home":
					replacement := *h
					replacement.info.inode = 20
					d.openHome = func(string) (definitionHandle, error) { return &replacement, nil }
				case "library":
					replacement := *l
					replacement.info.inode = 20
					h.children["Library"] = &replacement
				case "directory":
					replacement := *dir
					replacement.info.inode = 20
					l.children["LaunchAgents"] = &replacement
				}
			}
			out := d.InspectDefinitions(context.Background())
			if out.Availability != model.OutOfScope || len(out.Entries) != 0 || out.Complete {
				t.Fatal("changed namespace retained observations")
			}
		})
	}
}

func TestDefinitionInspectorAbsentDirectoryRecheck(t *testing.T) {
	d, h, l, _ := definitionFake(t)
	delete(l.children, "LaunchAgents")
	checks := 0
	l.onChildInfo = func(name string) {
		if name == "LaunchAgents" {
			checks++
			if checks == 2 {
				l.children[name] = &fakeDefinitionHandle{info: definitionMetadata{directory: true, device: 1, inode: 20}}
			}
		}
	}
	out := d.InspectDefinitions(context.Background())
	if out.Availability != model.Unavailable || out.Complete {
		t.Fatal("racing directory absence became complete empty")
	}
	_ = h
}

func TestDefinitionInspectorCancellationDuringFinalHomeCheck(t *testing.T) {
	for _, scope := range []string{"normal", "absent-library", "absent-launch-agents"} {
		t.Run(scope, func(t *testing.T) {
			d, home, library, _ := definitionFake(t)
			if scope == "absent-library" {
				delete(home.children, "Library")
			}
			if scope == "absent-launch-agents" {
				delete(library.children, "LaunchAgents")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			openHome := d.openHome
			calls := 0
			d.openHome = func(name string) (definitionHandle, error) {
				calls++
				if calls == 2 {
					cancel()
				}
				return openHome(name)
			}
			out := d.InspectDefinitions(ctx)
			if calls != 2 || ctx.Err() == nil {
				t.Fatal("final home recheck did not cancel")
			}
			if out.Complete || out.Availability == model.OK || !definitionHasIssue(out.Issues, "definition-canceled") {
				t.Fatal("canceled final recheck established a complete inventory")
			}
		})
	}
}

func TestDefinitionInspectorCancellationDuringFinalDirectoryCheck(t *testing.T) {
	d, home, _, directory := definitionFake(t)
	definitionFakeFile(directory, "candidate.plist", []byte("authored"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	openHome := d.openHome
	calls := 0
	d.openHome = func(name string) (definitionHandle, error) {
		calls++
		if calls == 2 {
			home.onChildInfo = func(string) { cancel() }
		}
		return openHome(name)
	}
	out := d.InspectDefinitions(ctx)
	if ctx.Err() == nil || out.Complete || out.Availability == model.OK || !definitionHasIssue(out.Issues, "definition-canceled") {
		t.Fatal("canceled directory recheck established complete inventory")
	}
	if len(out.Entries) != 1 || out.Entries[0].Present == nil {
		t.Fatal("verified earlier evidence was lost instead of qualified incomplete")
	}
}

func TestDefinitionInspectorWorkBounds(t *testing.T) {
	t.Run("entries", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		for i := 0; i < DefinitionMaxEntries+1; i++ {
			dir.names = append(dir.names, fmt.Sprintf("ignored-%d", i))
		}
		out := d.InspectDefinitions(context.Background())
		if out.Complete || !definitionHasIssue(out.Issues, "definition-entry-limit") || dir.position > DefinitionMaxEntries+1 {
			t.Fatal("entry bound ignored")
		}
	})
	t.Run("exact-entries", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		for i := 0; i < DefinitionMaxEntries; i++ {
			dir.names = append(dir.names, fmt.Sprintf("ignored-%d", i))
		}
		out := d.InspectDefinitions(context.Background())
		if out.Availability != model.OK || !out.Complete || definitionHasIssue(out.Issues, "definition-entry-limit") {
			t.Fatalf("exact entry count marked limited: %+v", out)
		}
	})
	t.Run("candidates", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		for i := 0; i < DefinitionMaxFiles+1; i++ {
			definitionFakeFile(dir, fmt.Sprintf("%d.plist", i), nil)
		}
		out := d.InspectDefinitions(context.Background())
		if out.Complete || len(out.Entries) != DefinitionMaxFiles || !definitionHasIssue(out.Issues, "definition-candidate-limit") {
			t.Fatal("candidate bound ignored")
		}
	})
	t.Run("exact-candidates", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		for i := 0; i < DefinitionMaxFiles; i++ {
			definitionFakeFile(dir, fmt.Sprintf("%d.plist", i), nil)
		}
		dir.names = append(dir.names, "ignored-trailing.txt")
		out := d.InspectDefinitions(context.Background())
		if out.Availability != model.OK || !out.Complete || len(out.Entries) != DefinitionMaxFiles || definitionHasIssue(out.Issues, "definition-candidate-limit") {
			t.Fatalf("exact candidate count marked limited: %+v", out)
		}
	})
	t.Run("file", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		definitionFakeFile(dir, "big.plist", make([]byte, DefinitionMaxFileBytes+1))
		out := d.InspectDefinitions(context.Background())
		if out.Complete || len(out.Entries) != 1 || out.Entries[0].Data != nil || !definitionHasIssue(out.Entries[0].Issues, "definition-file-byte-limit") {
			t.Fatal("file bound ignored")
		}
	})
	t.Run("exact-file", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		definitionFakeFile(dir, "exact.plist", make([]byte, DefinitionMaxFileBytes))
		out := d.InspectDefinitions(context.Background())
		if out.Availability != model.OK || !out.Complete || len(out.Entries) != 1 || len(out.Entries[0].Data) != DefinitionMaxFileBytes || len(out.Entries[0].Issues) != 0 {
			t.Fatalf("exact file byte limit rejected: %+v", out)
		}
	})
	t.Run("total", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		for i := 0; i < 40; i++ {
			definitionFakeFile(dir, fmt.Sprintf("%d.plist", i), make([]byte, DefinitionMaxFileBytes-1))
		}
		out := d.InspectDefinitions(context.Background())
		if out.Complete || !definitionHasIssue(out.Issues, "definition-total-byte-limit") || len(out.Entries) != 33 {
			t.Fatal("total byte bound ignored")
		}
		if !definitionHasIssue(out.Entries[32].Issues, "definition-total-byte-limit") || definitionHasIssue(out.Entries[32].Issues, "definition-file-byte-limit") {
			t.Fatalf("remaining total budget reported wrong entry issue: %+v", out.Entries[32].Issues)
		}
		total := 0
		for _, e := range out.Entries {
			total += len(e.Data)
		}
		if total > DefinitionMaxTotalBytes {
			t.Fatal("published bytes exceeded bound")
		}
	})
	t.Run("exact-total", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		count := DefinitionMaxTotalBytes / DefinitionMaxFileBytes
		for i := 0; i < count; i++ {
			definitionFakeFile(dir, fmt.Sprintf("%d.plist", i), make([]byte, DefinitionMaxFileBytes))
		}
		out := d.InspectDefinitions(context.Background())
		if out.Availability != model.OK || !out.Complete || len(out.Entries) != count || definitionHasIssue(out.Issues, "definition-total-byte-limit") {
			t.Fatalf("exact total byte limit rejected: %+v", out)
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		ctx, cancel := context.WithCancel(context.Background())
		f := definitionFakeFile(dir, "candidate.plist", []byte("authored"))
		f.afterRead = cancel
		out := d.InspectDefinitions(ctx)
		if out.Complete || out.Entries[0].Data != nil || !definitionHasIssue(out.Issues, "definition-canceled") {
			t.Fatal("cancellation ignored")
		}
	})
	t.Run("canceled-before-account", func(t *testing.T) {
		d, _, _, _ := definitionFake(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		d.account = func() (definitionAccount, error) {
			t.Fatal("account read after cancellation")
			return definitionAccount{}, nil
		}
		out := d.InspectDefinitions(ctx)
		if out.Availability != model.Unavailable {
			t.Fatal("canceled read succeeded")
		}
	})
	t.Run("deadline-during-file", func(t *testing.T) {
		d, _, _, dir := definitionFake(t)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond) // long enough to reach the file on a busy machine
		defer cancel()
		file := definitionFakeFile(dir, "candidate.plist", []byte("authored"))
		file.afterRead = func() { <-ctx.Done() }
		out := d.InspectDefinitions(ctx)
		if out.Complete || len(out.Entries) != 1 || out.Entries[0].Data != nil || !definitionHasIssue(out.Issues, "definition-canceled") {
			t.Fatal("deadline accepted late file")
		}
	})
}
