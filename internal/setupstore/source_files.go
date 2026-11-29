//go:build !windows

package setupstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"reflect"
	"strings"
	"time"

	"github.com/jochenrieger/aid/internal/platform"
)

type sourceFile struct {
	Exists bool
	Proof  platform.MetadataFileProof
	Digest string
	Bytes  []byte
}
type markerProof struct {
	Exists   bool
	Identity platform.DirectoryIdentity
	Mode     fs.FileMode
	Size     int64
	Modified int64
}
type heldSource struct {
	dirs     []platform.MetadataDirectory
	lineage  []platform.DirectoryIdentity
	markers  [][2]markerProof
	root     *Root
	relative []string
	reader   platform.DirectoryReader
	ctx      context.Context
	uid      uint32
}

func identityEvidence(i platform.DirectoryIdentity) Evidence {
	return Evidence{Device: i.Device, Inode: i.Inode, Birth: birthText(i.Birth)}
}
func (h *heldSource) close() {
	for i := len(h.dirs) - 1; i >= 0; i-- {
		h.dirs[i].Close()
	}
}
func openSource(ctx context.Context, reader platform.DirectoryReader, root *Root, relative []string, uid uint32) (*heldSource, error) {
	if reader == nil || ctx.Err() != nil {
		return nil, ErrSourceUnavailable
	}
	d, o := reader.OpenRoot(ctx, root.Path)
	if o != platform.Found {
		return nil, ErrSourceUnsafe
	}
	h := &heldSource{root: root, relative: append([]string{}, relative...), reader: reader, ctx: ctx, uid: uid}
	fail := func() (*heldSource, error) { h.close(); return nil, ErrSourceUnsafe }
	take := func(d platform.Directory) bool {
		m, ok := d.(platform.MetadataDirectory)
		if !ok {
			d.Close()
			return false
		}
		i, o := m.Identity()
		if o != platform.Found || i.UID != uid || !i.Local || i.Perm&07022 != 0 || m.MetadataParent() != platform.Found {
			m.Close()
			return false
		}
		if len(h.lineage) == 0 {
			if identityEvidence(i) != root.Evidence {
				m.Close()
				return false
			}
		} else if i.Device != h.lineage[0].Device {
			m.Close()
			return false
		}
		h.dirs = append(h.dirs, m)
		h.lineage = append(h.lineage, i)
		return true
	}
	if !take(d) {
		return fail()
	}
	for _, name := range relative {
		if ctx.Err() != nil {
			return fail()
		}
		child, o := h.dirs[len(h.dirs)-1].OpenChild(name)
		if o != platform.Found {
			return fail()
		}
		if !take(child) {
			return fail()
		}
	}
	for _, d := range h.dirs {
		var pair [2]markerProof
		for j, name := range []string{".git", "PROJECT.yml"} {
			p, err := captureMarker(d, name)
			if err != nil {
				return fail()
			}
			pair[j] = p
		}
		h.markers = append(h.markers, pair)
	}
	return h, nil
}
func captureMarker(d platform.MetadataDirectory, name string) (markerProof, error) {
	info, o := d.EntryInfo(name)
	if o == platform.Gone {
		return markerProof{}, nil
	}
	if o != platform.Found {
		return markerProof{}, ErrSourceUnsafe
	}
	i, ok := info.Sys().(platform.DirectoryIdentity)
	if !ok {
		return markerProof{}, ErrSourceUnsafe
	}
	// Any unsupported entry is still a competing marker; it is never opened.
	return markerProof{Exists: true, Identity: i, Mode: info.Mode(), Size: info.Size(), Modified: info.ModTime().UnixNano()}, nil
}
func (h *heldSource) reprove() error {
	again, err := openSource(h.ctx, h.reader, h.root, h.relative, h.uid)
	if err != nil {
		return ErrPreviewDrift
	}
	defer again.close()
	if !reflect.DeepEqual(h.lineage, again.lineage) || !reflect.DeepEqual(h.markers, again.markers) {
		return ErrPreviewDrift
	}
	return nil
}
func (h *heldSource) ancestorOwner() bool {
	for _, pair := range h.markers[:len(h.markers)-1] {
		if pair[0].Exists || pair[1].Exists {
			return true
		}
	}
	return false
}
func captureSource(d platform.MetadataDirectory, name string) (sourceFile, error) {
	info, o := d.EntryInfo(name)
	if o == platform.Gone {
		return sourceFile{}, nil
	}
	if o != platform.Found || !info.Mode().IsRegular() {
		return sourceFile{}, ErrSourceUnsafe
	}
	// Refuse basic metadata before opening or reading source bytes.
	identity, ok := info.Sys().(platform.DirectoryIdentity)
	if !ok || identity.Perm&07022 != 0 {
		return sourceFile{}, ErrSourceUnsafe
	}
	f, o := d.OpenRegular(name)
	if o != platform.Found {
		return sourceFile{}, ErrSourceUnsafe
	}
	defer f.Close()
	proof, o := d.MetadataFile(f)
	if o != platform.Found || proof.Size < 0 || proof.Size > SourceFileLimit || d.VerifyFile(name, proof.Identity, f) != platform.Found {
		return sourceFile{}, ErrSourceUnsafe
	}
	raw, err := io.ReadAll(io.LimitReader(f, SourceFileLimit+1))
	if err != nil || len(raw) > SourceFileLimit {
		return sourceFile{}, ErrSourceUnsafe
	}
	after, o := d.MetadataFile(f)
	if o != platform.Found || after != proof || d.VerifyFile(name, proof.Identity, f) != platform.Found {
		return sourceFile{}, ErrPreviewDrift
	}
	sum := sha256.Sum256(raw)
	return sourceFile{true, proof, hex.EncodeToString(sum[:]), raw}, nil
}
func sameSource(a, b sourceFile) bool {
	return a.Exists == b.Exists && a.Proof == b.Proof && a.Digest == b.Digest && bytes.Equal(a.Bytes, b.Bytes)
}

// entryProof is metadata only, even for files too large to capture as sources.
// Its lineage is re-opened on apply; no file descriptor survives preview.
type entryProof struct {
	Relative string
	Lineage  []platform.DirectoryIdentity
	File     platform.MetadataFileProof
}

func captureEntry(h *heldSource, relative string) (entryProof, error) {
	parts, ok := RelativePath(relative)
	if !ok {
		return entryProof{}, ErrSourceFields
	}
	d := h.dirs[len(h.dirs)-1]
	owned := []platform.Directory{}
	defer func() {
		for _, p := range owned {
			p.Close()
		}
	}()
	proof := entryProof{Relative: relative}
	for _, name := range parts[:len(parts)-1] {
		next, o := d.OpenChild(name)
		if o != platform.Found {
			return entryProof{}, ErrSourceUnsafe
		}
		owned = append(owned, next)
		m, ok := next.(platform.MetadataDirectory)
		if !ok {
			return entryProof{}, ErrSourceUnsafe
		}
		i, o := m.Identity()
		if o != platform.Found || !i.Local || i.Device != h.lineage[0].Device || i.UID != h.uid || i.Perm&07022 != 0 || m.MetadataParent() != platform.Found {
			return entryProof{}, ErrSourceUnsafe
		}
		proof.Lineage = append(proof.Lineage, i)
		d = m
	}
	name := parts[len(parts)-1]
	info, o := d.EntryInfo(name)
	if o != platform.Found || !info.Mode().IsRegular() {
		return entryProof{}, ErrSourceUnsafe
	}
	f, o := d.OpenRegular(name)
	if o != platform.Found {
		return entryProof{}, ErrSourceUnsafe
	}
	defer f.Close()
	p, o := d.MetadataFile(f)
	if o != platform.Found || d.VerifyFile(name, p.Identity, f) != platform.Found {
		return entryProof{}, ErrSourceUnsafe
	}
	proof.File = p
	return proof, nil
}

// focusEvidence captures only PROJECT marker metadata at exact fleet paths.
// No discovery, symlink following or foreign directory read is permitted.
type focusEvidence struct {
	Relative string
	Lineage  []platform.DirectoryIdentity
	Marker   markerProof
}

func captureFocus(h *heldSource, relative string) (focusEvidence, error) {
	parts, ok := RelativePath(relative)
	if !ok {
		return focusEvidence{}, ErrSourceFields
	}
	d := h.dirs[0]
	owned := []platform.Directory{}
	defer func() {
		for _, p := range owned {
			p.Close()
		}
	}()
	proof := focusEvidence{Relative: relative}
	for _, name := range parts {
		// An absent ancestor proves absence only for this request. Retain the last
		// parent proof; apply repeats this exact traversal to catch later creation.
		next, o := d.OpenChild(name)
		if o == platform.Gone {
			return proof, nil
		}
		if o != platform.Found {
			return focusEvidence{}, ErrSourceUnsafe
		}
		owned = append(owned, next)
		m, ok := next.(platform.MetadataDirectory)
		if !ok {
			return focusEvidence{}, ErrSourceUnsafe
		}
		i, o := m.Identity()
		if o != platform.Found || !i.Local || i.Device != h.lineage[0].Device || i.UID != h.uid || m.MetadataParent() != platform.Found {
			return focusEvidence{}, ErrSourceUnsafe
		}
		proof.Lineage = append(proof.Lineage, i)
		d = m
	}
	m, err := captureMarker(d, "PROJECT.yml")
	if err != nil {
		return focusEvidence{}, err
	}
	proof.Marker = m
	return proof, nil
}

// publishSource owns only its exclusive temporary inode. It never retries a
// publication or removes an entry whose current identity it did not create.
func publishSource(d platform.MetadataDirectory, name string, before sourceFile, next []byte, ops *sourceFileIO, check func() error) SourceResult {
	result := SourceResult{Target: name, Outcome: "failed", Reason: sourceReason("write-failed")}
	id, err := NewID(".aid-source-")
	if err != nil {
		return result
	}
	temp := id + ".tmp"
	f, o := d.CreateExclusive(temp)
	if o != platform.Found {
		return result
	}
	info, o := d.EntryInfo(temp)
	if o != platform.Found {
		f.Close()
		return result
	}
	owned, ok := info.Sys().(platform.DirectoryIdentity)
	if !ok {
		f.Close()
		return result
	}
	defer func() {
		if d.VerifyFile(temp, owned, f) == platform.Found {
			d.Unlink(temp)
		}
		f.Close()
	}()
	// Validate the fresh inode before touching its bytes (including inherited ACLs).
	tmpProof, o := d.MetadataFile(f)
	if o != platform.Found {
		return result
	}
	want := tmpProof
	want.Identity.Perm = 0644
	if before.Exists {
		want = before.Proof
	}
	if d.PrepareMetadata(f, want) != platform.Found {
		result.Reason = sourceReason("mode-failed")
		return result
	}
	write, sync := f.Write, f.Sync
	if ops != nil {
		if ops.write != nil {
			write = func(b []byte) (int, error) { return ops.write(f, b) }
		}
		if ops.sync != nil {
			sync = func() error { return ops.sync(f) }
		}
	}
	if n, err := write(next); err != nil || n != len(next) {
		return result
	}
	if sync() != nil {
		result.Reason = sourceReason("sync-failed")
		return result
	}
	ready, o := d.MetadataFile(f)
	if o != platform.Found || ready.Size != int64(len(next)) || ready.Identity.Perm != want.Identity.Perm || ready.Provenance != want.Provenance {
		result.Reason = sourceReason("preview-drift")
		return result
	}
	if err := check(); err != nil {
		result.Outcome = "refused"
		result.Reason = sourceReason("preview-drift")
		return result
	}
	// The final check/rename interval cannot exclude an uncooperative editor.
	if d.VerifyFile(temp, owned, f) != platform.Found {
		result.Reason = sourceReason("preview-drift")
		return result
	}
	if before.Exists {
		o = d.Replace(temp, name)
	} else {
		o = d.PublishMetadataNoReplace(temp, name)
	}
	if o != platform.Found {
		result.Reason = sourceReason("publish-failed")
		current, err := captureSource(d, name)
		if err != nil || !sameSource(current, before) {
			result.Outcome = "refused"
			result.Reason = sourceReason("preview-drift")
		}
		return result
	}
	result.Visible = true
	if d.Sync() != platform.Found {
		result.Reason = sourceReason("durability-uncertain")
		return result
	}
	published, o := d.MetadataFile(f)
	if o != platform.Found || published != ready || d.VerifyFile(name, owned, f) != platform.Found {
		result.Reason = sourceReason("preview-drift")
		return result
	}
	result.published = &published
	result.Outcome = "applied"
	result.Reason = nil
	return result
}
func sourceReason(s string) *string { return &s }

// sourceTarget is always relative to the registered root, never caller input.
func sourceTarget(relative []string, name string) string {
	if name == "fleet.yml" {
		return name
	}
	return strings.Join(append(append([]string{}, relative...), name), "/")
}

type plannedSource struct {
	name   string
	before sourceFile
	next   []byte
	patch  string
}
type sourcePlan struct {
	expires        time.Time
	root           Root
	relative       []string
	lineage        []platform.DirectoryIdentity
	markers        [][2]markerProof
	authority      SourceAuthority
	applied        AppliedProvider
	project, fleet sourceFile
	entry          *entryProof
	related        []entryProof
	focuses        []focusEvidence
	files          []plannedSource
	bytes          int
}

func (s *Store) sourceAuthority(ctx context.Context, setup Setup, root *Root) (SourceAuthority, error) {
	deps := s.config.Source
	if ctx.Err() != nil || deps == nil || deps.Reader == nil || deps.Authority == nil {
		return SourceAuthority{}, ErrSourceUnavailable
	}
	canonical, proof, refusal := CheckRoot(root.Path, s.config.Platform, s.config.Policy)
	if refusal != "" || canonical != root.Path || proof.Evidence() != root.Evidence {
		return SourceAuthority{}, ErrSourceUnsafe
	}
	a, err := deps.Authority(ctx)
	if err != nil || !a.Confirmed || a.Context == "" || !ValidID(PrefixProducer, a.ProducerID) {
		return SourceAuthority{}, ErrSourceUnavailable
	}
	applied := setup.AppliedProvider
	if applied == nil || applied.ProducerID == nil || *applied.ProducerID != a.ProducerID || applied.Mode != a.Mode || !s.appliedMatches(applied) {
		return SourceAuthority{}, ErrSourceUnavailable
	}
	switch a.Mode {
	case ModeExternal:
	case ModeBundled:
		if !a.WorkerOwned || applied.RootID == nil || *applied.RootID != root.RootID || applied.WorkspaceRoot == nil || *applied.WorkspaceRoot != root.Path || applied.RootEvidence == nil || *applied.RootEvidence != root.Evidence {
			return SourceAuthority{}, ErrSourceUnavailable
		}
	default:
		return SourceAuthority{}, ErrSourceUnavailable
	}
	return a, nil
}

// PreviewSource is held planning only. It neither changes setup revision nor
// calls the collector, refresh, producer lock, API or runtime. No FDs survive.
func (s *Store) previewSource(ctx context.Context, request SourceRequest) (SourcePreview, error) {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	out := SourcePreview{Files: []SourcePreviewFile{}, Refusals: []SourceRefusal{}}
	view := s.View()
	if !view.Writable || view.Setup == nil {
		return out, ErrUnavailable
	}
	if request.Project == nil && request.Fleet == nil {
		return out, ErrSourceFields
	}
	root, err := s.verifiedRoot(view.Setup, request.RootID)
	if err != nil {
		return out, err
	}
	authority, err := s.sourceAuthority(ctx, *view.Setup, root)
	if err != nil {
		return out, err
	}
	now := s.config.Now()
	candidate := s.candidates.lookup(request.CandidateID, request.RootID, now)
	if candidate == nil {
		return out, ErrCandidateUnknown
	}
	// Chooser names remain navigable, including escaped display names. Source
	// handoff paths must not inject control characters into unified diff headers.
	for _, name := range candidate.relative {
		if !ValidText(name, 255) {
			return out, ErrSourceUnpatchable
		}
	}
	h, err := openSource(ctx, s.config.Source.Reader, root, candidate.relative, s.config.Platform.UID())
	if err != nil {
		return out, err
	}
	defer h.close()
	if identityEvidence(h.lineage[len(h.lineage)-1]) != candidate.evidence {
		return out, ErrCandidateUnknown
	}
	project, err := captureSource(h.dirs[len(h.dirs)-1], "PROJECT.yml")
	if err != nil {
		return out, err
	}
	fleet, err := captureSource(h.dirs[0], "fleet.yml")
	if err != nil {
		return out, err
	}
	fleetY, err := parseSource(fleet.Bytes)
	if err != nil {
		return out, err
	}
	if fleet.Exists {
		if err := fleetSemantics(fleetY.object); err != nil {
			return out, err
		}
	}
	rel := strings.Join(candidate.relative, "/")
	_, registered := fleetEntry(fleetY.object, rel)
	if registered == -2 || h.ancestorOwner() && registered < 0 {
		return out, ErrSourceOwner
	}
	plan := &sourcePlan{root: *root, relative: append([]string{}, candidate.relative...), lineage: append([]platform.DirectoryIdentity{}, h.lineage...), markers: append([][2]markerProof{}, h.markers...), authority: authority, applied: *view.Setup.clone().AppliedProvider, project: project, fleet: fleet, expires: now.Add(CandidateLifetime)}
	if request.Project != nil {
		next, patches, err := planProject(project.Bytes, request.Project)
		if err != nil {
			return out, err
		}
		proof, err := captureEntry(h, request.Project.Entry)
		if err != nil {
			return out, err
		}
		plan.entry = &proof
		parsed, err := parseSource(next)
		if err != nil {
			return out, err
		}
		cover := asObject(asObject(parsed.object["catalogue"])["cover"])
		if len(cover) > 0 {
			proof, err := captureEntry(h, stringField(cover, "path"))
			if err != nil {
				return out, err
			}
			plan.related = append(plan.related, proof)
		}
		plan.files = append(plan.files, plannedSource{"PROJECT.yml", project, next, minimalPatch(sourceTarget(candidate.relative, "PROJECT.yml"), project.Bytes, next, patches, project.Exists)})
	}
	fleetAfter := fleetY.object
	if request.Fleet != nil {
		next, patches, err := planFleet(fleet.Bytes, rel, request.Fleet)
		if err != nil {
			return out, err
		}
		parsed, err := parseSource(next)
		if err != nil {
			return out, err
		}
		fleetAfter = parsed.object
		plan.files = append(plan.files, plannedSource{"fleet.yml", fleet, next, minimalPatch("fleet.yml", fleet.Bytes, next, patches, fleet.Exists)})
	}
	for _, v := range asArray(fleetAfter["projects"]) {
		m := asObject(v)
		if m["focus"] == nil {
			continue
		}
		if len(plan.focuses) >= MaxSourceFocusProofs {
			return out, ErrSourceUnpatchable
		}
		path := sourceNorm(stringField(m, "path"))
		proof, err := captureFocus(h, path)
		if err != nil {
			return out, err
		}
		if proof.Marker.Exists || path == rel && request.Project != nil {
			return out, ErrSourceFields
		}
		plan.focuses = append(plan.focuses, proof)
	}
	if err := h.reprove(); err != nil {
		return out, err
	}
	// Recheck all captures after planning; even a read raced with an editor must
	// never issue an apparently current immutable preview.
	if err := s.checkPlan(ctx, view, plan, h); err != nil {
		return out, err
	}
	for _, file := range plan.files {
		digest := (*string)(nil)
		if file.before.Exists {
			digest = sourceReason(file.before.Digest)
		}
		out.Files = append(out.Files, SourcePreviewFile{file.name, sourceTarget(plan.relative, file.name), digest, file.patch})
		plan.bytes += len(file.before.Bytes) + len(file.next) + len(file.patch)
	}
	// Include retained evidence-only captures, not just displayed targets.
	plan.bytes += len(plan.project.Bytes) + len(plan.fleet.Bytes) + plan.proofBytes()
	if s.previews == nil {
		s.previews = map[string]*sourcePlan{}
	}
	total := 0
	for id, p := range s.previews {
		if !now.Before(p.expires) {
			delete(s.previews, id)
		} else {
			total += p.bytes
		}
	}
	if len(s.previews) >= MaxSourcePreviews || total+plan.bytes > MaxSourcePreviewBytes {
		return SourcePreview{}, ErrPreviewCapacity
	}
	id, err := NewID(PrefixPreview)
	if err != nil {
		return out, ErrSourceUnavailable
	}
	s.previews[id] = plan
	out.PreviewID = id
	out.ExpiresAt = plan.expires.UTC().Format(time.RFC3339Nano)
	out.ApplyAllowed = authority.Mode == ModeBundled
	return out, nil
}

func (s *Store) checkPlan(ctx context.Context, view View, p *sourcePlan, h *heldSource) error {
	if !view.Writable || view.Setup == nil || view.Setup.Workspace.Root == nil || *view.Setup.Workspace.Root != p.root || !reflect.DeepEqual(view.Setup.AppliedProvider, &p.applied) {
		return ErrPreviewDrift
	}
	a, err := s.sourceAuthority(ctx, *view.Setup, &p.root)
	if err != nil || a != p.authority {
		return ErrPreviewDrift
	}
	if !reflect.DeepEqual(h.lineage, p.lineage) || !reflect.DeepEqual(h.markers, p.markers) {
		return ErrPreviewDrift
	}
	if err := h.reprove(); err != nil {
		return err
	}
	project, err := captureSource(h.dirs[len(h.dirs)-1], "PROJECT.yml")
	if err != nil {
		return ErrPreviewDrift
	}
	if !sameSource(project, p.project) {
		return ErrPreviewDrift
	}
	fleet, err := captureSource(h.dirs[0], "fleet.yml")
	if err != nil || !sameSource(fleet, p.fleet) {
		return ErrPreviewDrift
	}
	if p.entry != nil {
		entry, err := captureEntry(h, p.entry.Relative)
		if err != nil || !reflect.DeepEqual(entry, *p.entry) {
			return ErrPreviewDrift
		}
	}
	for _, want := range p.related {
		got, err := captureEntry(h, want.Relative)
		if err != nil || !reflect.DeepEqual(got, want) {
			return ErrPreviewDrift
		}
	}
	for _, want := range p.focuses {
		got, err := captureFocus(h, want.Relative)
		if err != nil || !reflect.DeepEqual(got, want) {
			return ErrPreviewDrift
		}
	}
	if err := h.reprove(); err != nil {
		return err
	}
	a, err = s.sourceAuthority(ctx, *view.Setup, &p.root)
	if err != nil || a != p.authority {
		return ErrPreviewDrift
	}
	return nil
}

// reconcileProjectPublication advances only evidence for this exact verified
// publication. Unrelated entry/cover proofs and directory/owner evidence stay
// as previewed, so a successful source write cannot absorb external drift.
func (p *sourcePlan) reconcileProjectPublication(h *heldSource, file plannedSource, published *platform.MetadataFileProof) error {
	if file.name != "PROJECT.yml" || published == nil {
		return ErrPreviewDrift
	}
	d := h.dirs[len(h.dirs)-1]
	current, err := captureSource(d, "PROJECT.yml")
	if err != nil || !bytes.Equal(current.Bytes, file.next) || current.Proof != *published {
		return ErrPreviewDrift
	}
	marker, err := captureMarker(d, "PROJECT.yml")
	identity := published.Identity
	identity.Local = false // EntryInfo locality is proved only on held files.
	wantMarker := markerProof{Exists: true, Identity: identity, Mode: fs.FileMode(identity.Perm), Size: published.Size, Modified: published.Modified.UnixNano()}
	if err != nil || marker != wantMarker {
		return ErrPreviewDrift
	}
	reconcile := func(proof entryProof) (entryProof, error) {
		if proof.Relative != "PROJECT.yml" {
			return proof, nil
		}
		if !file.before.Exists || len(proof.Lineage) != 0 || proof.File != file.before.Proof {
			return proof, ErrPreviewDrift
		}
		proof.File = *published
		return proof, nil
	}
	var entry *entryProof
	if p.entry != nil {
		next, err := reconcile(*p.entry)
		if err != nil {
			return err
		}
		entry = &next
	}
	related := make([]entryProof, len(p.related))
	for i, proof := range p.related {
		next, err := reconcile(proof)
		if err != nil {
			return err
		}
		related[i] = next
	}
	p.project, p.entry, p.related = current, entry, related
	p.markers[len(p.markers)-1][1] = marker
	h.markers[len(h.markers)-1][1] = marker
	return nil
}

// ApplySource consumes one immutable preview before any check/write. Expired,
// unknown and consumed IDs are indistinguishable. All targets are proved before
// the first write; after any visible success failures use per-file outcomes.
func (s *Store) applySource(ctx context.Context, previewID string) (SourceApply, error) {
	s.mutation.Lock()
	defer s.mutation.Unlock()
	out := SourceApply{Results: []SourceResult{}, Refreshed: false}
	p := s.previews[previewID]
	delete(s.previews, previewID)
	if p == nil || !s.config.Now().Before(p.expires) {
		return out, ErrPreviewExpired
	}
	if p.authority.Mode == ModeExternal {
		return out, ErrExternalOwner
	}
	view := s.View()
	if !view.Writable {
		return out, ErrUnavailable
	}
	h, err := openSource(ctx, s.config.Source.Reader, &p.root, p.relative, s.config.Platform.UID())
	if err != nil {
		return out, ErrPreviewDrift
	}
	defer h.close()
	if err := s.checkPlan(ctx, view, p, h); err != nil {
		return out, ErrPreviewDrift
	}
	wrote := false
	stopReason := ""
	for _, file := range p.files {
		if stopReason != "" {
			out.Results = append(out.Results, SourceResult{Target: file.name, Outcome: "refused", Reason: sourceReason(stopReason)})
			continue
		}
		if err := s.checkPlan(ctx, s.View(), p, h); err != nil {
			if !wrote {
				return SourceApply{Results: []SourceResult{}}, ErrPreviewDrift
			}
			out.Results = append(out.Results, SourceResult{Target: file.name, Outcome: "refused", Reason: sourceReason("preview-drift")})
			stopReason = "preview-drift"
			continue
		}
		if bytes.Equal(file.before.Bytes, file.next) {
			out.Results = append(out.Results, SourceResult{Target: file.name, Outcome: "applied", Visible: false})
			continue
		}
		d := h.dirs[0]
		if file.name == "PROJECT.yml" {
			d = h.dirs[len(h.dirs)-1]
		}
		result := publishSource(d, file.name, file.before, file.next, s.config.Source.fileIO, func() error { return s.checkPlan(ctx, s.View(), p, h) })
		if !wrote && !result.Visible && result.Reason != nil && *result.Reason == "preview-drift" {
			return SourceApply{Results: []SourceResult{}}, ErrPreviewDrift
		}
		wrote = wrote || result.Visible
		out.Results = append(out.Results, result)
		if result.Outcome != "applied" {
			stopReason = "earlier-file-failed"
			continue
		}
		if file.name == "PROJECT.yml" {
			if err := p.reconcileProjectPublication(h, file, result.published); err != nil {
				stopReason = "preview-drift"
			}
		}
	}
	return out, nil
}

// Conservative accounting includes retained proof/string storage, in addition
// to exact old/new/patch bytes. No directory/file descriptor is retained.
func (p *sourcePlan) proofBytes() int {
	n := 2048 + len(p.root.Path) + len(p.relative)*256 + len(p.lineage)*128 + len(p.markers)*512
	n += len(p.project.Proof.Provenance) + len(p.fleet.Proof.Provenance)
	for _, f := range p.files {
		n += 512 + len(f.before.Proof.Provenance)
	}
	if p.entry != nil {
		n += 512 + len(p.entry.Relative) + len(p.entry.Lineage)*128 + len(p.entry.File.Provenance)
	}
	for _, f := range p.focuses {
		n += 512 + len(f.Relative) + len(f.Lineage)*128
	}
	for _, f := range p.related {
		n += 512 + len(f.Relative) + len(f.Lineage)*128 + len(f.File.Provenance)
	}
	n += len(p.authority.Context) + len(p.authority.ProducerID)
	return n
}
