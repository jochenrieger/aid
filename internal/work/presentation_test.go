//go:build darwin || linux

package work

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func presentationFixture() (object, object) {
	folders := []any{object{"path": "/synthetic/main", "available": true, "branch": "release"}, object{"path": "/synthetic/copy", "available": true, "branch": "main"}}
	cache := object{}
	for _, p := range []string{"/synthetic/main", "/synthetic/copy"} {
		cache[p] = object{"available": true, "identity": object{"git": true, "canonical_path": "/synthetic/main", "common_dir": "/synthetic/main/.git", "errors": []any{}}}
	}
	record := object{"id": "project:site", "record_key": "project:site@main", "kind": "project", "provenance": object{"project_path": "/synthetic/main"}, "observed": object{"git": true, "checkouts": folders}}
	snapshot := object{"schema": "cag-catalogue/1", "generation": "synthetic-generation", "records": []any{record}, "_cache": cache}
	directory := object{"schema": DirectorySchema, "generation": "synthetic-generation", "generated_at": syntheticNow.Format("2006-01-02T15:04:05Z07:00"), "metadata_at": syntheticNow.Format("2006-01-02T15:04:05Z07:00"), "projects": []any{object{"id": "project:site", "record_key": "project:site@main", "name": "Site", "kind": "project", "repository": "/synthetic/main"}}}
	return snapshot, directory
}
func jsonBytes(v any) []byte { b, _ := json.Marshal(v); return b }
func TestPresentationSavedEvidence(t *testing.T) {
	for _, bundled := range []bool{false, true} {
		t.Run(map[bool]string{false: "external", true: "bundled"}[bundled], func(t *testing.T) {
			c := newCatalogue(t)
			snapshot, dir := presentationFixture()
			c.projection(jsonBytes(dir))
			name := "snapshot.json"
			data := jsonBytes(snapshot)
			if bundled {
				name = "native-state.json"
				data = jsonBytes(object{"schema": "aid.catalogue-state/1", "snapshot": snapshot})
			}
			c.write(filepath.Join(c.dir, name), data, 0600)
			service := c.service()
			// The synthetic seam selects the envelope type without starting a worker.
			if bundled {
				service.config.Provider = func() Provider { return Provider{Mode: "bundled", RefreshAvailable: true} }
			}
			got := service.View()
			if got.Status != "ok" || got.Presentation == nil || got.SourceContext == nil || got.Presentation.SourceContext != *got.SourceContext || *got.Presentation.Projects[0].MainPath != "/synthetic/main" || len(got.Presentation.Projects[0].Folders) != 2 {
				t.Fatalf("missing bounded presentation: %#v", got.Presentation)
			}
			if string(got.Directory) != string(jsonBytes(dir)) {
				t.Fatal("raw projection changed")
			}
			// Optional file changes are rechecked even with an unchanged projection.
			c.chmod(filepath.Join(c.dir, name), 0644)
			if next := service.View(); next.Status != "ok" || next.Presentation != nil || next.SourceContext == nil {
				t.Fatal("optional unsafe file damaged directory or retained evidence")
			}
		})
	}
}
func TestPresentationRejectsMismatchedAndInvalidEvidence(t *testing.T) {
	for _, test := range []string{"generation", "id", "key", "path", "duplicate", "bounds", "git-errors", "common-dir", "disagreement", "missing-main"} {
		t.Run(test, func(t *testing.T) {
			snap, dir := presentationFixture()
			r := snap["records"].([]any)[0].(object)
			cache := snap["_cache"].(object)
			switch test {
			case "generation":
				snap["generation"] = "another"
			case "id":
				r["id"] = "another"
			case "key":
				r["record_key"] = "another"
			case "path":
				r["provenance"].(object)["project_path"] = "/synthetic/another"
			case "duplicate":
				snap["records"] = []any{r, r}
			case "bounds":
				r["observed"].(object)["checkouts"] = make([]any, folderLimit+1)
			case "git-errors":
				cache["/synthetic/copy"].(object)["identity"].(object)["errors"] = []string{"unavailable"}
			case "common-dir":
				cache["/synthetic/copy"].(object)["identity"].(object)["common_dir"] = "/synthetic/other/.git"
			case "disagreement":
				cache["/synthetic/copy"].(object)["identity"].(object)["canonical_path"] = "/synthetic/other"
			case "missing-main":
				delete(cache, "/synthetic/main")
				r["observed"].(object)["checkouts"] = []any{object{"path": "/synthetic/copy", "available": true, "branch": "main"}}
				r["provenance"].(object)["project_path"] = "/synthetic/copy"
				dir["projects"].([]any)[0].(object)["repository"] = "/synthetic/copy"
			}
			got := projectPresentation(jsonBytes(snap), jsonBytes(dir), strings.Repeat("a", 64))
			switch test {
			case "git-errors", "common-dir", "disagreement":
				if got == nil || got.Projects[0].MainPath != nil {
					t.Fatal("inconsistent Git evidence selected a root")
				}
			case "id", "key", "path":
				if got == nil || len(got.Projects) != 0 {
					t.Fatal("mismatched record was not omitted")
				}
			case "missing-main":
				if got == nil || *got.Projects[0].MainPath != "/synthetic/main" {
					t.Fatal("missing original lost its identity")
				}
			default:
				if got != nil {
					t.Fatal("mismatched optional evidence accepted")
				}
			}
		})
	}
}
func TestPresentationUnsafeFilesStayOptional(t *testing.T) {
	for _, kind := range []string{"missing", "symlink", "oversize", "invalid", "trailing", "envelope"} {
		t.Run(kind, func(t *testing.T) {
			c := newCatalogue(t)
			snap, dir := presentationFixture()
			c.projection(jsonBytes(dir))
			name := filepath.Join(c.dir, "snapshot.json")
			switch kind {
			case "symlink":
				target := filepath.Join(c.base, "outside")
				c.write(target, jsonBytes(snap), 0600)
				if os.Symlink(target, name) != nil {
					t.Fatal("symlink")
				}
			case "oversize":
				f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if f.Truncate(SnapshotLimit+1) != nil {
					t.Fatal("truncate")
				}
				f.Close()
			case "invalid":
				c.write(name, []byte("{"), 0600)
			case "trailing":
				c.write(name, append(jsonBytes(snap), []byte(" {}")...), 0600)
			case "envelope":
				c.write(name, jsonBytes(object{"schema": "aid.catalogue-state/1", "snapshot": snap}), 0600)
			}
			got := c.service().View()
			if got.Status != "ok" || got.Presentation != nil {
				t.Fatal("unsafe optional evidence affected directory")
			}
		})
	}
}
func TestPresentationRootDriftWithdrawsProof(t *testing.T) {
	c := newCatalogue(t)
	snap, dir := presentationFixture()
	c.projection(jsonBytes(dir))
	c.write(filepath.Join(c.dir, "snapshot.json"), jsonBytes(snap), 0600)
	service := c.service()
	c.hook = func(stage string) {
		if stage == "presentation-read" {
			c.chmod(c.dir, 0777)
		}
	}
	got := service.View()
	if got.Presentation != nil || got.SourceContext != nil || got.Status != "ok" {
		t.Fatal("drift retained presentation authority or dropped saved directory")
	}
}

func TestPresentationNonGitNeedsExplicitSavedIdentity(t *testing.T) {
	snap, dir := presentationFixture()
	r := snap["records"].([]any)[0].(object)
	r["observed"].(object)["git"] = false
	r["observed"].(object)["checkouts"] = []any{object{"path": "/synthetic/main", "available": true, "branch": nil}}
	ident := object{"git": false, "canonical_path": "/synthetic/main", "common_dir": nil}
	snap["_cache"].(object)["/synthetic/main"].(object)["identity"] = ident
	result := projectPresentation(jsonBytes(snap), jsonBytes(dir), strings.Repeat("a", 64))
	if result == nil || result.Projects[0].MainPath == nil || *result.Projects[0].MainPath != "/synthetic/main" {
		t.Fatal("explicit non-Git original missing")
	}
	delete(ident, "git")
	result = projectPresentation(jsonBytes(snap), jsonBytes(dir), strings.Repeat("a", 64))
	if result == nil || result.Projects[0].MainPath != nil {
		t.Fatal("absent Git field inferred non-Git original")
	}
}
func TestPresentationTotalPayloadBound(t *testing.T) {
	snap, dir := presentationFixture()
	cache := object{}
	folders := []any{}
	for i := 0; i < folderLimit; i++ {
		p := "/synthetic/" + strings.Repeat("x", 900) + string(rune('A'+i/100)) + string(rune('A'+i%100))
		if i == 0 {
			p = "/synthetic/main"
		}
		folders = append(folders, object{"path": p, "available": true, "branch": nil})
		cache[p] = object{"available": true, "identity": object{"git": true, "canonical_path": "/synthetic/main", "common_dir": "/synthetic/main/.git"}}
	}
	snap["_cache"] = cache
	snap["records"].([]any)[0].(object)["observed"].(object)["checkouts"] = folders
	if projectPresentation(jsonBytes(snap), jsonBytes(dir), strings.Repeat("a", 64)) != nil {
		t.Fatal("oversized total presentation accepted")
	}
}

func TestPresentationPartialRecordsKeepOtherEvidence(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		snap, dir := presentationFixture()
		entry := object{"id": "project:other", "record_key": "project:other", "kind": "project"}
		row := object{"id": "project:other", "record_key": "project:other", "kind": "project"}
		if malformed {
			entry["repository"] = "/synthetic/other"
			row["provenance"] = object{"project_path": "/synthetic/other"}
			row["observed"] = object{"checkouts": []any{object{"path": "relative", "available": true}}}
		}
		snap["records"] = append(snap["records"].([]any), row)
		dir["projects"] = append(dir["projects"].([]any), entry)
		got := projectPresentation(jsonBytes(snap), jsonBytes(dir), strings.Repeat("a", 64))
		if got == nil || len(got.Projects) != 1 || got.Projects[0].MainPath == nil || *got.Projects[0].MainPath != "/synthetic/main" {
			t.Fatal("defective row discarded unrelated evidence")
		}
	}
}

func TestPresentationAndSetupRecordsCacheInvalidation(t *testing.T) {
	c := newCatalogue(t)
	snap, proj := presentationFixture()
	c.projection(jsonBytes(proj))
	c.write(filepath.Join(c.dir, "snapshot.json"), jsonBytes(snap), 0o600)

	service := c.service()
	defer service.Close()

	first := service.View()
	if first.Status != "ok" || first.Presentation == nil || len(first.Presentation.Projects) != 1 {
		t.Fatalf("unexpected initial view: status=%s pres=%+v", first.Status, first.Presentation)
	}
	if first.Presentation.Projects[0].MainPath == nil || *first.Presentation.Projects[0].MainPath != "/synthetic/main" {
		t.Fatalf("unexpected initial presentation main path: %+v", first.Presentation.Projects[0])
	}
	// Mutating the returned Presentation must not corrupt the service cache.
	*first.Presentation.Projects[0].MainPath = "/mutated"

	second := service.View()
	if second.Presentation == nil || second.Presentation.Projects[0].MainPath == nil || *second.Presentation.Projects[0].MainPath != "/synthetic/main" {
		t.Fatalf("cached presentation was mutated or lost: %+v", second.Presentation)
	}

	records1 := service.SetupRecords()
	records2 := service.SetupRecords()
	if !records1.Available || len(records1.Rows) != 1 || records1.Rows[0].Key != "project:site@main" || records1.Version != records2.Version {
		t.Fatalf("unexpected setup records: %+v vs %+v", records1, records2)
	}
	// Mutating returned rows must not corrupt cached rows.
	records1.Rows[0].Key = "mutated"
	if got := service.SetupRecords(); len(got.Rows) != 1 || got.Rows[0].Key != "project:site@main" {
		t.Fatalf("cached setup records were mutated: %+v", got)
	}

	// Replacing snapshot.json invalidates the presentation cache while keeping directory records intact.
	snap["records"].([]any)[0].(object)["observed"].(object)["checkouts"] = []any{
		object{"path": "/synthetic/main", "available": true, "branch": "main"},
		object{"path": "/synthetic/wt-two", "available": true, "branch": "feature-two"},
	}
	snap["_cache"].(object)["/synthetic/wt-two"] = object{
		"available": true,
		"identity":  object{"git": true, "canonical_path": "/synthetic/wt-two", "common_dir": "/synthetic/main/.git"},
	}
	c.write(filepath.Join(c.dir, "snapshot.json"), jsonBytes(snap), 0o600)
	third := service.View()
	if third.Presentation == nil || len(third.Presentation.Projects) != 1 || len(third.Presentation.Projects[0].Folders) != 2 || third.Presentation.Projects[0].Folders[1].Path != "/synthetic/wt-two" {
		t.Fatalf("presentation cache did not invalidate on snapshot replacement: %+v", third.Presentation)
	}

	// Replacing directory.json invalidates both SetupRecords and Presentation caches.
	proj["projects"] = append(proj["projects"].([]any), object{"id": "project:two", "record_key": "project:two@main", "name": "Two", "kind": "project", "repository": "/synthetic/two"})
	c.projection(jsonBytes(proj))
	records3 := service.SetupRecords()
	if !records3.Available || len(records3.Rows) != 2 || records3.Version == records2.Version {
		t.Fatalf("setup records did not invalidate on directory replacement: %+v", records3)
	}
	fourth := service.View()
	if fourth.Status != "ok" || fourth.Presentation == nil || fourth.SourceContext == nil {
		t.Fatalf("view after directory replacement failed: %+v", fourth)
	}

	// Changing the cached sourceContext key forces recomputation against the current proof.
	service.mu.Lock()
	service.pres.sourceContext = strings.Repeat("0", 64)
	service.mu.Unlock()
	fifth := service.View()
	if fifth.Presentation == nil || fifth.SourceContext == nil || fifth.Presentation.SourceContext != *fifth.SourceContext {
		t.Fatalf("presentation cache did not invalidate on sourceContext mismatch: %+v", fifth.Presentation)
	}

	// Directory inode drift (registration loss) invalidates both SetupRecords and Presentation caches.
	moved := c.dir + ".old"
	if err := os.Rename(c.dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if lostRecs := service.SetupRecords(); lostRecs.Available || len(lostRecs.Rows) != 0 {
		t.Fatalf("setup records remained available after directory drift: %+v", lostRecs)
	}
	if lostView := service.View(); lostView.Presentation != nil || lostView.SourceContext != nil {
		t.Fatalf("presentation or sourceContext remained available after directory drift: %+v", lostView)
	}
}

func TestPresentationCacheInvalidatesOnSameInodeMtimeSizeAndRemoval(t *testing.T) {
	c := newCatalogue(t)
	snap, proj := presentationFixture()
	c.projection(jsonBytes(proj))
	snapPath := filepath.Join(c.dir, "snapshot.json")
	c.write(snapPath, jsonBytes(snap), 0o600)

	service := c.service()
	defer service.Close()

	first := service.View()
	if first.Status != "ok" || first.Presentation == nil || *first.Presentation.Projects[0].Folders[0].Branch != "release" {
		t.Fatalf("unexpected initial view: %+v", first.Presentation)
	}
	beforeInfo, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Same-inode, same-size in-place rewrite with updated mtime invalidates the cache.
	snap["records"].([]any)[0].(object)["observed"].(object)["checkouts"].([]any)[0].(object)["branch"] = "develop"
	sameSizeBytes := jsonBytes(snap)
	if int64(len(sameSizeBytes)) != beforeInfo.Size() {
		t.Fatalf("expected identical byte length for same-size test: got %d vs %d", len(sameSizeBytes), beforeInfo.Size())
	}
	f, err := os.OpenFile(snapPath, os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(sameSizeBytes, 0); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	bumped := beforeInfo.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(snapPath, bumped, bumped); err != nil {
		t.Fatal(err)
	}
	afterMtimeInfo, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterMtimeInfo) || afterMtimeInfo.Size() != beforeInfo.Size() || afterMtimeInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("same-inode mtime precondition violated: same=%v size=%d/%d mtime=%v/%v", os.SameFile(beforeInfo, afterMtimeInfo), afterMtimeInfo.Size(), beforeInfo.Size(), afterMtimeInfo.ModTime(), beforeInfo.ModTime())
	}
	second := service.View()
	if second.Presentation == nil || *second.Presentation.Projects[0].Folders[0].Branch != "develop" {
		t.Fatalf("presentation cache did not invalidate on same-inode mtime change: %+v", second.Presentation)
	}

	// 2. Same-inode size change with preserved mtime invalidates the cache.
	snap["records"].([]any)[0].(object)["observed"].(object)["checkouts"].([]any)[0].(object)["branch"] = "release-candidate-longer"
	diffSizeBytes := jsonBytes(snap)
	f, err = os.OpenFile(snapPath, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(diffSizeBytes); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(snapPath, bumped, bumped); err != nil {
		t.Fatal(err)
	}
	afterSizeInfo, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(afterMtimeInfo, afterSizeInfo) || afterSizeInfo.Size() == afterMtimeInfo.Size() || !afterSizeInfo.ModTime().Equal(bumped) {
		t.Fatalf("same-inode size precondition violated: same=%v size=%d/%d mtime=%v/%v", os.SameFile(afterMtimeInfo, afterSizeInfo), afterSizeInfo.Size(), afterMtimeInfo.Size(), afterSizeInfo.ModTime(), bumped)
	}
	third := service.View()
	if third.Presentation == nil || *third.Presentation.Projects[0].Folders[0].Branch != "release-candidate-longer" {
		t.Fatalf("presentation cache did not invalidate on same-inode size change: %+v", third.Presentation)
	}

	// 3. Removing snapshot.json drops the cached presentation while leaving directory status ok.
	if err := os.Remove(snapPath); err != nil {
		t.Fatal(err)
	}
	fourth := service.View()
	if fourth.Status != "ok" || fourth.Presentation != nil {
		t.Fatalf("presentation cache did not clear after snapshot removal: status=%s pres=%+v", fourth.Status, fourth.Presentation)
	}
}
