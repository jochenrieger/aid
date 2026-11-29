package platform

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/model"
)

const (
	DefinitionMaxEntries    = 4096
	DefinitionMaxFiles      = 2048
	DefinitionMaxFileBytes  = 256 << 10
	DefinitionMaxTotalBytes = 8 << 20
	DefinitionTimeout       = 4 * time.Second
)

// DefinitionInspector is separate from the native process Inspector. Its raw
// bytes and relative names are transient private inputs, never transport data.
type DefinitionInspector interface {
	InspectDefinitions(context.Context) DefinitionInspection
}

// DefinitionScope is verified account/directory identity for opaque IDs and
// namespace invalidation. Nothing in this raw inspection is JSON transport.
type DefinitionScope struct {
	UID                             int64  `json:"-"`
	Home                            string `json:"-"`
	HomeDevice, HomeInode           uint64 `json:"-"`
	DirectoryDevice, DirectoryInode uint64 `json:"-"`
}

type RawDefinitionEntry struct {
	RelativeName string   `json:"-"`
	Data         []byte   `json:"-"`
	Present      *bool    `json:"-"`
	Issues       []string `json:"-"`
}

type DefinitionInspection struct {
	Availability model.Availability   `json:"-"`
	Complete     bool                 `json:"-"`
	Scope        *DefinitionScope     `json:"-"`
	Entries      []RawDefinitionEntry `json:"-"`
	Issues       []string             `json:"-"`
}

type definitionAccount struct {
	uid, euid int64
	home      string
}
type definitionMetadata struct {
	device, inode      uint64
	uid                int64
	size               int64
	modified, changed  time.Time
	regular, directory bool
}

// Each handle names an opened object. Child operations are relative to that
// descriptor and never follow a link. Metadata includes content-change times.
type definitionHandle interface {
	Close() error
	Info() (definitionMetadata, error)
	Local() bool
	Names(int) ([]string, error)
	ChildInfo(string) (definitionMetadata, error)
	OpenChild(string, bool) (definitionHandle, error)
	Read([]byte) (int, error)
}

type definitionInspector struct {
	account  func() (definitionAccount, error)
	openHome func(string) (definitionHandle, error)
}

var errDefinitionScope = errors.New("definition scope refused")

func (d *definitionInspector) InspectDefinitions(parent context.Context) DefinitionInspection {
	ctx, cancel := context.WithTimeout(parent, DefinitionTimeout)
	defer cancel()
	out := DefinitionInspection{Availability: model.Unavailable, Entries: []RawDefinitionEntry{}, Issues: []string{}}
	fail := func(state model.Availability, code string) DefinitionInspection {
		out.Availability = state
		out.Complete = false
		out.Entries = []RawDefinitionEntry{}
		out.Issues = append(out.Issues, code)
		return out
	}
	if ctx.Err() != nil {
		return fail(model.Unavailable, "definition-canceled")
	}
	if d.account == nil || d.openHome == nil {
		return fail(model.Unavailable, "definition-inspector-missing")
	}
	account, err := d.account()
	if err != nil {
		return fail(model.Unavailable, "definition-account-unavailable")
	}
	if account.uid <= 0 || account.euid != account.uid || !validDefinitionHome(account.home) {
		return fail(model.OutOfScope, "definition-account-out-of-scope")
	}
	if ctx.Err() != nil {
		return fail(model.Unavailable, "definition-canceled")
	}
	home, err := d.openHome(account.home)
	if err != nil {
		if errors.Is(err, errDefinitionScope) {
			return fail(model.OutOfScope, "definition-home-out-of-scope")
		}
		return fail(model.Unavailable, "definition-home-unavailable")
	}
	defer home.Close()
	hi, err := home.Info()
	if err != nil {
		return fail(model.Unavailable, "definition-home-unavailable")
	}
	if !hi.directory || hi.uid != account.uid || !home.Local() {
		return fail(model.OutOfScope, "definition-home-out-of-scope")
	}
	out.Scope = &DefinitionScope{UID: account.uid, Home: account.home, HomeDevice: hi.device, HomeInode: hi.inode}
	homeSame := func() bool {
		current, err := d.openHome(account.home)
		if err != nil {
			return false
		}
		defer current.Close()
		info, err := current.Info()
		return err == nil && info.directory && info.uid == account.uid && info.device == hi.device && info.inode == hi.inode && current.Local()
	}
	if ctx.Err() != nil {
		return fail(model.Unavailable, "definition-canceled")
	}
	library, err := openDefinitionDirectory(home, "Library")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, err := home.ChildInfo("Library"); !errors.Is(err, fs.ErrNotExist) {
				return fail(model.Unavailable, "definition-directory-changed")
			}
			if !homeSame() {
				return fail(model.OutOfScope, "definition-home-changed")
			}
			if ctx.Err() != nil {
				return fail(model.Unavailable, "definition-canceled")
			}
			out.Availability = model.OK
			out.Complete = true
			return out
		}
		if errors.Is(err, errDefinitionScope) {
			return fail(model.OutOfScope, "definition-directory-out-of-scope")
		}
		return fail(model.Unavailable, "definition-directory-unavailable")
	}
	defer library.Close()
	if ctx.Err() != nil {
		return fail(model.Unavailable, "definition-canceled")
	}
	directory, err := openDefinitionDirectory(library, "LaunchAgents")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if _, err := library.ChildInfo("LaunchAgents"); !errors.Is(err, fs.ErrNotExist) {
				return fail(model.Unavailable, "definition-directory-changed")
			}
			if !homeSame() || !definitionChildSame(home, "Library", library) {
				return fail(model.OutOfScope, "definition-directory-changed")
			}
			if ctx.Err() != nil {
				return fail(model.Unavailable, "definition-canceled")
			}
			out.Availability = model.OK
			out.Complete = true
			return out
		}
		if errors.Is(err, errDefinitionScope) {
			return fail(model.OutOfScope, "definition-directory-out-of-scope")
		}
		return fail(model.Unavailable, "definition-directory-unavailable")
	}
	defer directory.Close()
	di, err := directory.Info()
	if err != nil {
		return fail(model.Unavailable, "definition-directory-unavailable")
	}
	out.Scope.DirectoryDevice = di.device
	out.Scope.DirectoryInode = di.inode
	out.Availability = model.OK
	out.Complete = true
	note := func(code string) {
		out.Availability = model.Partial
		out.Complete = false
		for _, existing := range out.Issues {
			if existing == code {
				return
			}
		}
		out.Issues = append(out.Issues, code)
	}
	entries, candidates, total := 0, 0, 0
	limitHit := false
	for {
		if ctx.Err() != nil {
			note("definition-canceled")
			break
		}
		batchSize := min(64, DefinitionMaxEntries+1-entries)
		names, readErr := directory.Names(batchSize)
		for _, name := range names {
			if ctx.Err() != nil {
				note("definition-canceled")
				break
			}
			if entries >= DefinitionMaxEntries {
				note("definition-entry-limit")
				limitHit = true
				break
			}
			entries++
			if !strings.HasSuffix(name, ".plist") {
				continue
			}
			if !validDefinitionName(name) {
				note("definition-entry-invalid")
				continue
			}
			if candidates >= DefinitionMaxFiles {
				note("definition-candidate-limit")
				limitHit = true
				break
			}
			candidates++
			entry, used := readDefinitionEntry(ctx, directory, name, DefinitionMaxTotalBytes-total)
			total += used
			out.Entries = append(out.Entries, entry)
			if len(entry.Issues) > 0 {
				note("definition-entry-partial")
			}
			if total > DefinitionMaxTotalBytes || definitionEntryHasIssue(entry.Issues, "definition-total-byte-limit") {
				note("definition-total-byte-limit")
				limitHit = true
				break
			}
		}
		if ctx.Err() != nil {
			note("definition-canceled")
		}
		if ctx.Err() != nil || limitHit {
			break
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fail(model.Unavailable, "definition-directory-read-failed")
		}
		if len(names) == 0 {
			note("definition-directory-read-failed")
			break
		}
	}
	// The anchored directory may have been replaced in its parent during the
	// scan. Do not publish evidence for a now-out-of-scope object.
	if ctx.Err() != nil {
		note("definition-canceled")
		return out
	}
	if !homeSame() || !definitionChildSame(home, "Library", library) || !definitionChildSame(library, "LaunchAgents", directory) {
		out.Entries = []RawDefinitionEntry{}
		return fail(model.OutOfScope, "definition-directory-changed")
	}
	if ctx.Err() != nil {
		note("definition-canceled")
	}
	return out
}

func validDefinitionHome(home string) bool {
	return strings.HasPrefix(home, "/") && home != "/" && !strings.ContainsRune(home, 0) && !strings.Contains(home, "/../") && !strings.HasSuffix(home, "/..")
}
func validDefinitionName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func openDefinitionDirectory(parent definitionHandle, name string) (definitionHandle, error) {
	before, err := parent.ChildInfo(name)
	if err != nil {
		return nil, err
	}
	if !before.directory {
		return nil, errDefinitionScope
	}
	child, err := parent.OpenChild(name, true)
	if err != nil {
		return nil, err
	}
	after, err := child.Info()
	if err != nil || !after.directory || before.device != after.device || before.inode != after.inode || !child.Local() {
		child.Close()
		return nil, errDefinitionScope
	}
	return child, nil
}

func definitionChildSame(parent definitionHandle, name string, child definitionHandle) bool {
	a, err := parent.ChildInfo(name)
	if err != nil {
		return false
	}
	b, err := child.Info()
	return err == nil && a.directory && a.device == b.device && a.inode == b.inode
}

func definitionEntryHasIssue(issues []string, code string) bool {
	for _, issue := range issues {
		if issue == code {
			return true
		}
	}
	return false
}

func readDefinitionEntry(ctx context.Context, directory definitionHandle, name string, remaining int) (RawDefinitionEntry, int) {
	out := RawDefinitionEntry{RelativeName: name, Issues: []string{}}
	fail := func(code string, used int) (RawDefinitionEntry, int) {
		out.Data = nil
		out.Present = nil
		out.Issues = append(out.Issues, code)
		return out, used
	}
	if ctx.Err() != nil {
		return fail("definition-canceled", 0)
	}
	before, err := directory.ChildInfo(name)
	if err != nil {
		return fail("definition-file-unavailable", 0)
	}
	if !before.regular {
		return fail("definition-file-not-regular", 0)
	}
	if ctx.Err() != nil {
		return fail("definition-canceled", 0)
	}
	file, err := directory.OpenChild(name, false)
	if err != nil {
		return fail("definition-file-unavailable", 0)
	}
	defer file.Close()
	opened, err := file.Info()
	if err != nil || !opened.regular || opened != before || !file.Local() {
		return fail("definition-file-changed", 0)
	}
	limit := DefinitionMaxFileBytes
	limitCode := "definition-file-byte-limit"
	if remaining < limit {
		limit = remaining
		limitCode = "definition-total-byte-limit"
	}
	if limit <= 0 {
		return fail("definition-total-byte-limit", 0)
	}
	data := make([]byte, 0, min(limit, 16384))
	buffer := make([]byte, 16384)
	for {
		if ctx.Err() != nil {
			return fail("definition-canceled", len(data))
		}
		want := limit + 1 - len(data)
		n, readErr := file.Read(buffer[:min(len(buffer), want)])
		data = append(data, buffer[:n]...)
		if len(data) > limit {
			return fail(limitCode, len(data))
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil || n == 0 {
			return fail("definition-file-unavailable", len(data))
		}
	}
	if ctx.Err() != nil {
		return fail("definition-canceled", len(data))
	}
	after, err := file.Info()
	if err != nil || after != before {
		return fail("definition-file-changed", len(data))
	}
	current, err := directory.ChildInfo(name)
	if err != nil || current != before {
		return fail("definition-file-changed", len(data))
	}
	if int64(len(data)) != before.size {
		return fail("definition-file-changed", len(data))
	}
	if ctx.Err() != nil {
		return fail("definition-canceled", len(data))
	}
	out.Data = data
	out.Present = model.Pointer(true)
	return out, len(data)
}
