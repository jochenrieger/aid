//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/jochenrieger/aid/internal/adapters"
	"github.com/jochenrieger/aid/internal/platform"
)

// A nested DDEV declaration (plan 027) starts the DDEV project in one child
// directory of a catalogue project: exactly "cd <child> && ddev --skip-hooks
// start". The text is declarative syntax only. It is never passed to a
// shell: the pinned manager runs with the fixed --skip-hooks start and stop
// in the proven child. The catalogue project keeps its row, record key and
// surface; the child is the runtime root. The child must be a real
// directory directly below the catalogue root on the same file system, the
// root of its own Git repository (a .git directory, not a file), without a
// PROJECT.yml of its own and no catalogue root of another project. Every
// other declaration that names DDEV at a root DDEV does not manage stays a
// row without Start and never reaches the command manager.

var nestedDDEVUp = regexp.MustCompile(`^cd ([A-Za-z0-9][A-Za-z0-9_-]{0,63}) && ddev --skip-hooks start$`)

// parseNestedDDEVUp returns the child of an exact nested declaration, after
// the outer white space is trimmed as for every DDEV form.
func parseNestedDDEVUp(up string) (child string, ok bool) {
	match := nestedDDEVUp.FindStringSubmatch(strings.TrimSpace(up))
	if match == nil {
		return "", false
	}
	return match[1], true
}

// ddevIntent reports a declaration that names DDEV in any spelling. Such a
// text is the typed manager's or nothing; it is never a shell command.
func ddevIntent(up string) bool {
	return strings.Contains(strings.ToLower(up), "ddev")
}

// Fixed notes of nested declarations.
const (
	noteNestedUnproven = "The nested DDEV directory could not be proven"
	noteNestedOwner    = "The nested directory belongs to another project"
)

// nestedDDEV is a proven nested placement: the catalogue root, the child's
// name and the identities of the catalogue root, the child and its .git
// directory. proof binds them; it says nothing about a branch or commit.
type nestedDDEV struct {
	wrapper, child string
	ids            [3]fileIdentity
	proof          string
}

func (n *nestedDDEV) root() string { return n.wrapper + "/" + n.child }

func nestedProof(n *nestedDDEV) string {
	if n == nil {
		return ""
	}
	return n.proof
}

// recordNestedProof is the nested proof a record was resolved with, "" for
// a direct root.
func recordNestedProof(record Installed) string {
	if record.source == nil || record.source.ddev == nil {
		return ""
	}
	return nestedProof(record.source.ddev.nested)
}

// proveNested proves the child below the catalogue root. roots are the
// current catalogue roots, every valid row's root also where two rows claim
// it. A refusal returns its reason and fixed note; nothing is searched.
func (c *catalogueSource) proveNested(wrapper, child string, roots []string) (*nestedDDEV, string, string) {
	target := wrapper + "/" + child
	if !cleanAbsolute(wrapper) || wrapper == "/" || !cleanAbsolute(target) || c.own(target) {
		return nil, ReasonAdmissionIncomplete, noteNestedUnproven
	}
	for _, root := range roots {
		if root != wrapper && within(target, root) {
			return nil, ReasonAdmissionIncomplete, noteNestedOwner
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	ids, owner := walkNested(ctx, c.directories, wrapper, child)
	switch {
	case owner:
		return nil, ReasonAdmissionIncomplete, noteNestedOwner
	case ids == nil:
		return nil, ReasonAdmissionIncomplete, noteNestedUnproven
	}
	digest := sha256.New()
	fmt.Fprintf(digest, "%s\x00%s", wrapper, child)
	for _, id := range ids {
		fmt.Fprintf(digest, "\x00%d\x00%d", id.Device, id.Inode)
	}
	return &nestedDDEV{wrapper: wrapper, child: child, ids: [3]fileIdentity{ids[0], ids[1], ids[2]}, proof: hex.EncodeToString(digest.Sum(nil))}, "", ""
}

// walkNested opens the catalogue root without following a link, reads the
// child without following it, opens it relative to the root and requires
// the opened directory to be the entry just read, on the root's device. In
// the child it reads .git, which must be a directory on that device, and
// requires PROJECT.yml to be absent and .ddev to be a directory. Nothing is
// listed and no file is read. It returns the root, child and .git
// identities, or owner when the child declares a project of its own.
func walkNested(ctx context.Context, reader platform.DirectoryReader, wrapper, child string) (ids []fileIdentity, owner bool) {
	if reader == nil {
		return nil, false
	}
	top, outcome := reader.OpenRoot(ctx, wrapper)
	if outcome != platform.Found || top == nil {
		if top != nil {
			top.Close()
		}
		return nil, false
	}
	defer top.Close()
	stat, outcome := top.Stat()
	wrapperID, ok := directoryIdentity(stat, outcome)
	if !ok || ctx.Err() != nil {
		return nil, false
	}
	entry, outcome := top.Lstat(child)
	childID, ok := directoryIdentity(entry, outcome)
	if !ok || childID.Device != wrapperID.Device || ctx.Err() != nil {
		return nil, false
	}
	opened, outcome := top.OpenChild(child)
	if outcome != platform.Found || opened == nil {
		if opened != nil {
			opened.Close()
		}
		return nil, false
	}
	defer opened.Close()
	if again, ok := directoryIdentity(opened.Stat()); !ok || again != childID || ctx.Err() != nil {
		return nil, false
	}
	switch _, outcome := opened.Lstat(manifestName); outcome {
	case platform.Gone:
	case platform.Found:
		return nil, true
	default:
		return nil, false
	}
	git, ok := directoryIdentity(opened.Lstat(".git"))
	if !ok || git.Device != wrapperID.Device {
		return nil, false
	}
	if _, ok := directoryIdentity(opened.Lstat(".ddev")); !ok || ctx.Err() != nil {
		return nil, false
	}
	return []fileIdentity{wrapperID, childID, git}, false
}

// nestedRecords builds the records of the surfaces in the exact nested form
// and returns the other surfaces. The catalogue root's identity, card and
// manifest stay those of the catalogue project; the facts, the observation
// and the manager's working directory are the child's. The caller holds
// c.mu.
func (c *catalogueSource) nestedRecords(project catalogueProject, manifest declaredManifest, manager func() (ddevManager, bool), nestedFacts func(string, fileIdentity) adapters.DDEVSourceFacts) ([]Installed, []declaredSurface) {
	out, rest := []Installed{}, []declaredSurface{}
	for _, surface := range manifest.surfaces {
		child, ok := parseNestedDDEVUp(surface.up)
		if !ok || !commandText(surface.up) {
			rest = append(rest, surface)
			continue
		}
		placement := ddevPlacement{root: project.root, nestedForm: true}
		facts := adapters.DDEVSourceFacts{}
		nested, reason, note := c.proveNested(project.root, child, c.roots)
		switch {
		case note != "":
			placement.refused, placement.refusedNote = reason, note
		case nestedFacts == nil:
			placement.refused, placement.refusedNote = ReasonAdmissionIncomplete, noteNestedUnproven
		default:
			placement.root, placement.nested = nested.root(), nested
			facts = nestedFacts(placement.root, nested.ids[1])
		}
		out = append(out, c.ddevRecord(project, manifest, surface, placement, facts, manager))
	}
	return out, rest
}

// reservedRecords keeps every other declaration that names DDEV at a root
// DDEV does not manage as a row without Start or Stop target.
func (c *catalogueSource) reservedRecords(project catalogueProject, manifest declaredManifest, manager func() (ddevManager, bool)) []Installed {
	out := []Installed{}
	for _, surface := range manifest.surfaces {
		if surface.up == "" || !commandText(surface.up) || !ddevIntent(surface.up) {
			continue
		}
		placement := ddevPlacement{root: project.root, refused: ReasonSourceUnavailable, refusedNote: noteFormUnsupported}
		out = append(out, c.ddevRecord(project, manifest, surface, placement, adapters.DDEVSourceFacts{}, manager))
	}
	return out
}

// nestedCurrent proves an accepted nested placement again against the
// current catalogue: the same directory identities, and still no other
// catalogue root at or below the child. It is an immediate check, not an
// atomic guarantee against later changes.
func (c *catalogueSource) nestedCurrent(n *nestedDDEV) bool {
	if n == nil {
		return false
	}
	expected := ""
	if c.context != nil {
		var proved bool
		if expected, proved = c.SourceContext(); !proved {
			return false
		}
	}
	c.mu.Lock()
	status, directory := c.view()
	if status != "ok" {
		c.mu.Unlock()
		return false
	}
	c.load(directory)
	failed, roots := c.failure != nil, append([]string{}, c.roots...)
	c.mu.Unlock()
	if failed {
		return false
	}
	again, _, note := c.proveNested(n.wrapper, n.child, roots)
	return note == "" && again.proof == n.proof && (c.context == nil || c.sameSourceContext(expected))
}

func (c *catalogueSource) sameSourceContext(expected string) bool {
	value, proved := c.SourceContext()
	return proved && value == expected
}

// nestedSource is the source that can prove a nested placement again.
type nestedSource interface {
	nestedCurrent(n *nestedDDEV) bool
}

// placementCurrent says whether a record's runtime root may be acted on
// now: a direct root always, a nested one only while its accepted
// placement is proven again. A nested declaration that was never proven is
// never acted on.
func (s *Supervisor) placementCurrent(record Installed) bool {
	if record.source == nil || record.source.ddev == nil || !record.source.ddev.nestedForm {
		return true
	}
	source, ok := s.config.Source.(nestedSource)
	return ok && record.source.ddev.nested != nil && record.Root == record.source.ddev.nested.root() && source.nestedCurrent(record.source.ddev.nested)
}
