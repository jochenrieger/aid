package artifactscan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReviewLifecycleLatchedStaleAndRetainedMissing(t *testing.T) {
	f := newFixture(t)
	p := f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	if code, _, err := f.run("assess", id, "--purpose", "Synthetic output", "--value", "Unknown", "--recreation", "unique-or-unknown", "--basis", "Explicit judgment", "--evidence-kind", "user-judgment", "--source", "synthetic fixture"); code != 0 {
		t.Fatal(code, err)
	}
	if code, out, err := f.run("decide", id, "--choice", "cleanup-candidate", "--reason", "Explicit review"); code != 0 || !strings.Contains(out, `"cleanup_authorized": false`) {
		t.Fatal(code, out, err)
	}
	unchanged := onlyBundle(t, f.scan())
	if unchanged["review_state"] != "decided" || obj(unchanged["assessment"])["purpose"] != "Synthetic output" {
		t.Fatal(encoded(t, unchanged))
	}
	stat, _ := os.Stat(p)
	stamp := stat.ModTime()
	if e := os.Chtimes(p, stamp, stamp.Add(1000000000)); e != nil {
		t.Fatal(e)
	}
	changed := onlyBundle(t, f.scan())
	if changed["review_state"] != "changed" || !flag(obj(changed["assessment"])["stale"]) {
		t.Fatal(encoded(t, changed))
	}
	os.Chtimes(p, stamp, stamp)
	restored := onlyBundle(t, f.scan())
	if restored["metadata_digest"] != b["metadata_digest"] || restored["review_state"] != "changed" {
		t.Fatal(encoded(t, restored))
	}
	if code, _, err := f.run("decide", id, "--choice", "defer", "--reason", "Needs fresh review"); code != 0 {
		t.Fatal(code, err)
	}
	fresh := onlyBundle(t, f.scan())
	if fresh["assessment"] != nil || obj(fresh["decision"])["choice"] != "defer" {
		t.Fatal(encoded(t, fresh))
	}
	os.Remove(p)
	os.Remove(filepath.Dir(p))
	f.scan()
	code, out, err := f.run("show", id, "--json")
	if code != 0 {
		t.Fatal(code, err)
	}
	retained := obj(decode(t, out))
	if retained["bundle"] != nil || !flag(obj(retained["retained_record"])["stale"]) || obj(retained["retained_record"])["path"] != b["path"] {
		t.Fatal(out)
	}
	if !exists(filepath.Join(f.state, "decisions.previous.json")) {
		t.Fatal("missing backup")
	}
}
func TestStateUnknownFieldsAndExactOldMetadataSurvive(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	inventory, e := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if e != nil {
		t.Fatal(e)
	}
	unknown := decode(t, `{"\ud800":"\udcff","big":18446744073709551616,"more":[null,1e2]}`)
	inventory["unknown"] = unknown
	bundle := obj(arr(inventory["bundles"])[0])
	bundle["unknown"] = unknown
	member := obj(arr(bundle["members"])[0])
	member["ino"] = decode(t, `18446744073709551615`)
	member["mtime_ns"] = decode(t, `-9223372036854775809`)
	member["unknown"] = unknown
	decisions := object{"schema": decisionSchema, "unknown": unknown, "records": object{id: object{"digest": b["metadata_digest"], "unknown": unknown, "decision": object{"choice": "keep", "reason": "test", "date": "old date", "digest": b["metadata_digest"], "unknown": unknown}}}}
	f.write(filepath.Join(f.state, "inventory.json"), encoded(t, inventory))
	f.write(filepath.Join(f.state, "decisions.json"), encoded(t, decisions))
	if code, _, err := f.run("report"); code != 0 {
		t.Fatal(code, err)
	}
	for _, name := range []string{"inventory.json", "decisions.json", "decisions.previous.json"} {
		v, e := readJSON(context.Background(), filepath.Join(f.state, name), "")
		if e != nil {
			t.Fatal(e)
		}
		if encoded(t, v["unknown"]) != encoded(t, unknown) {
			t.Fatal(name, encoded(t, v))
		}
	}
	saved, e := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if e != nil {
		t.Fatal(e)
	}
	if got := encoded(t, obj(arr(obj(arr(saved["bundles"])[0])["members"])[0])); !strings.Contains(got, "18446744073709551615") || !strings.Contains(got, "-9223372036854775809") {
		t.Fatal(got)
	}
}
func TestProtectedIncompleteAssessmentAndDecisions(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	f.file("task/sub/b.sql")
	f.configure([]any{object{"path": f.root, "mode": "bundles", "max_depth": num(0)}}, nil)
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	for _, choice := range []string{"keep", "defer", "preserve", "cleanup-candidate"} {
		code, _, err := f.run("decide", id, "--choice", choice, "--reason", "Test")
		if (code == 0) != (choice == "keep" || choice == "defer") {
			t.Fatal(choice, code, err)
		}
	}
	if code, _, err := f.run("assess", id, "--purpose", "Test", "--value", "Unknown", "--recreation", "unique-or-unknown", "--basis", "Test", "--evidence-kind", "user-judgment", "--source", "Fixture"); code != 1 || !strings.Contains(err, "incomplete") {
		t.Fatal(code, err)
	}
	if code, _, err := f.run("assess", id, "--purpose", "Test"); code != 1 || !strings.Contains(err, "nonempty") {
		t.Fatal("assessment validation must precede completeness", code, err)
	}
	f.configure([]any{object{"path": f.root, "mode": "protected"}}, nil)
	b = onlyBundle(t, f.scan())
	id = text(b["id"])
	if code, _, err := f.run("assess", id, "--purpose", "Test", "--value", "Unknown", "--recreation", "unique-or-unknown", "--basis", "Test", "--evidence-kind", "user-judgment", "--source", "Fixture"); code != 0 {
		t.Fatal(code, err)
	}
	if code, _, err := f.run("decide", id, "--choice", "preserve", "--reason", "Test"); code != 1 || !strings.Contains(err, "keep/defer") {
		t.Fatal(code, err)
	}
}
func TestMalformedWholeStateAndLockValidationOrder(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	f.scan()
	inventoryFile := filepath.Join(f.state, "inventory.json")
	original, _ := os.ReadFile(inventoryFile)
	decisionsFile := filepath.Join(f.state, "decisions.json")
	f.write(decisionsFile, "{bad")
	unlock, e := lockState(filepath.Join(f.state, ".lock"))
	if e != nil {
		t.Fatal(e)
	}
	code, _, err := f.run("scan")
	unlock()
	if code != 1 || !strings.Contains(err, "writer") {
		t.Fatal(code, err)
	}
	if code, _, err = f.run("scan"); code != 1 || !strings.Contains(err, "decisions.json") {
		t.Fatal(code, err)
	}
	after, _ := os.ReadFile(inventoryFile)
	if !bytes.Equal(original, after) {
		t.Fatal("corrupt decisions caused inventory overwrite")
	}
	f.write(decisionsFile, `{"schema":"agent-artifacts.decisions/v1","records":{}}`)
	for _, bad := range []string{`{"schema":"agent-artifacts.inventory/v1","bundles":[]}`, strings.Replace(string(original), `"mtime_ns":`, `"mtime_ns": true, "bad":`, 1)} {
		f.write(inventoryFile, bad)
		if code, _, err = f.run("scan"); code != 1 {
			t.Fatal("malformed inventory overwritten", err)
		}
		data, _ := os.ReadFile(inventoryFile)
		if string(data) != bad {
			t.Fatal("bad state changed")
		}
	}
}
func TestStateOutputAndLockSymlinks(t *testing.T) {
	for _, name := range []string{"inventory.json", "decisions.json", "decisions.previous.json", "report.html", ".lock"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.file("task/a.sql")
			os.Mkdir(f.state, 0700)
			target := filepath.Join(f.base, "valuable")
			f.write(target, "retained")
			if e := os.Symlink(target, filepath.Join(f.state, name)); e != nil {
				t.Fatal(e)
			}
			if code, _, err := f.run("scan"); code != 1 {
				t.Fatal(code, err)
			}
			data, _ := os.ReadFile(target)
			if string(data) != "retained" {
				t.Fatal("target overwritten")
			}
		})
	}
}
func TestAtomicWriteFaultsAndCancellation(t *testing.T) {
	for _, step := range []string{"before-open", "write", "sync", "rename", "sync-directory", "after-rename"} {
		t.Run(step, func(t *testing.T) {
			f := newFixture(t)
			p := filepath.Join(f.base, "out.json")
			f.write(p, "previous")
			e := atomicWrite(context.Background(), p, []byte(strings.Repeat("new", 30000)), func(s, p string) error {
				if s == step {
					return errors.New("synthetic write fault")
				}
				return nil
			})
			if e == nil {
				t.Fatal("fault ignored")
			}
			b, _ := os.ReadFile(p)
			if step == "after-rename" || step == "sync-directory" {
				if !strings.Contains(e.Error(), "was replaced") || string(b) == "previous" {
					t.Fatal(string(b), e)
				}
			} else if string(b) != "previous" {
				t.Fatal("last valid file lost")
			}
			matches, _ := filepath.Glob(filepath.Join(f.base, ".out.json-*"))
			if len(matches) > 0 {
				t.Fatal("temporary leaked", matches)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := newFixture(t)
	p := filepath.Join(f.base, "output")
	f.write(p, "old")
	e := atomicWrite(ctx, p, []byte("new"), func(s, p string) error {
		if s == "rename" {
			cancel()
		}
		return nil
	})
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "old" {
		t.Fatal("cancel before rename replaced state")
	}
}
func TestPublicationOrderBackupAndPartialFailure(t *testing.T) {
	for _, failAt := range []string{"decisions.previous.json", "decisions.json", "inventory.json", "report.html"} {
		t.Run(failAt, func(t *testing.T) {
			f := newFixture(t)
			f.file("task/a.sql")
			f.scan()
			oldDecisions, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
			seen := []string{}
			f.o.publish = func(ctx context.Context, p string, b []byte) error {
				name := filepath.Base(p)
				seen = append(seen, name)
				if name == failAt {
					return fmt.Errorf("synthetic publication failure")
				}
				return atomicWrite(ctx, p, b, nil)
			}
			code, _, err := f.run("report")
			if code != 1 || !strings.Contains(err, "publication stopped after [") {
				t.Fatal(code, err)
			}
			if seen[len(seen)-1] != failAt {
				t.Fatal(seen)
			}
			want := []string{"decisions.previous.json", "decisions.json", "inventory.json", "report.html"}
			for i, name := range seen {
				if name != want[i] {
					t.Fatal(seen)
				}
			}
			if failAt != "decisions.previous.json" {
				previous, _ := os.ReadFile(filepath.Join(f.state, "decisions.previous.json"))
				if !bytes.Equal(previous, oldDecisions) {
					t.Fatal("previous decisions changed")
				}
			}
		})
	}
}
func TestReportEscapingAndMemberSample(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 25; i++ {
		f.file(fmt.Sprintf("task/%02d.sql", i))
	}
	b := onlyBundle(t, f.scan())
	inventory, e := readInventory(context.Background(), filepath.Join(f.state, "inventory.json"))
	if e != nil {
		t.Fatal(e)
	}
	b = obj(arr(inventory["bundles"])[0])
	b["unknown"] = "</script>&\u2028\u2029"
	template := "<script>" + placeholder + "</script>"
	rendered, e := renderReport(context.Background(), inventory, template)
	if e != nil {
		t.Fatal(e)
	}
	for _, escaped := range []string{`\u003c/script\u003e\u0026`, `\u2028`, `\u2029`} {
		if !strings.Contains(string(rendered), escaped) {
			t.Fatal(string(rendered))
		}
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(string(rendered), "<script>"), "</script>")
	sample := onlyBundle(t, obj(decode(t, payload)))
	if len(arr(sample["members"])) != 20 || intValue(sample["members_total"]) != 25 || len(arr(b["members"])) != 25 {
		t.Fatal(sample)
	}
	invalid := "no placeholder"
	f.o.template = &invalid
	before, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	if code, _, err := f.run("scan"); code != 1 || !strings.Contains(err, "template") {
		t.Fatal(code, err)
	}
	after, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("template validation after durable write")
	}
}

func TestDuplicateProtectedIDsRefuseBeforePublication(t *testing.T) {
	f := newFixture(t)
	f.file("task/baselines/a.sql")
	f.scan()
	before, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	f.configure([]any{object{"path": filepath.Join(f.root, "task"), "mode": "bundles"}, object{"path": filepath.Join(f.root, "task/baselines"), "mode": "protected"}}, nil)
	if code, _, err := f.run("scan"); code != 1 || !strings.Contains(err, "Malformed inventory bundle") {
		t.Fatal(code, err)
	}
	after, _ := os.ReadFile(filepath.Join(f.state, "inventory.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("published duplicate protected IDs")
	}
}

func TestNewAssessmentAgainstStaleClearsOldDecision(t *testing.T) {
	f := newFixture(t)
	p := f.file("task/a.sql")
	id := text(onlyBundle(t, f.scan())["id"])
	if code, _, err := f.run("decide", id, "--choice", "keep", "--reason", "Prior decision"); code != 0 {
		t.Fatal(code, err)
	}
	f.write(p, "changed metadata")
	f.scan()
	if code, _, err := f.run("assess", id, "--purpose", "Test", "--value", "Unknown", "--recreation", "unique-or-unknown", "--basis", "New judgment", "--evidence-kind", "user-judgment", "--source", "Fixture"); code != 0 {
		t.Fatal(code, err)
	}
	b := onlyBundle(t, f.scan())
	if b["decision"] != nil || b["assessment"] == nil || b["review_state"] != "new" {
		t.Fatal(encoded(t, b))
	}
}
func TestMalformedReviewDigestAgreement(t *testing.T) {
	for _, field := range []string{"assessment", "decision"} {
		t.Run(field, func(t *testing.T) {
			f := newFixture(t)
			os.Mkdir(f.state, 0700)
			record := object{"digest": "a"}
			if field == "assessment" {
				record[field] = object{"purpose": "Test", "value": "Unknown", "recreation": "unique-or-unknown", "basis": "Test", "evidence_kind": "user-judgment", "source": "Fixture", "date": "date", "digest": "b"}
			} else {
				record[field] = object{"choice": "keep", "reason": "Test", "date": "date", "digest": "b"}
			}
			f.write(filepath.Join(f.state, "decisions.json"), encoded(t, object{"schema": decisionSchema, "records": object{"aa-test": record}}))
			if code, _, err := f.run("scan"); code != 1 || !strings.Contains(err, "digests disagree") {
				t.Fatal(code, err)
			}
			if exists(filepath.Join(f.state, "inventory.json")) {
				t.Fatal("published over malformed reviews")
			}
		})
	}
}

func TestReadJSONRejectsOversizedOrWritableInputs(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.base, "state.json")
	f.write(path, "{}")
	if err := os.Truncate(path, jsonFileLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(t.Context(), path, ""); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatal("oversized input was not refused at the read boundary", err)
	}
	f.write(path, "{}")
	if err := os.Chmod(path, 0620); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(t.Context(), path, ""); err == nil {
		t.Fatal("group-writable JSON was accepted")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readJSON(t.Context(), path, ""); err != nil {
		t.Fatal("owned readable config was refused", err)
	}
}

func TestJSONNestingLimit(t *testing.T) {
	nested := func(n int) []byte { return []byte(strings.Repeat("[", n) + "0" + strings.Repeat("]", n)) }
	if _, err := decodeJSON(t.Context(), nested(64)); err != nil {
		t.Fatal("legal nesting was refused", err)
	}
	if _, err := decodeJSON(t.Context(), nested(65)); err == nil || !strings.Contains(err.Error(), "nesting limit") {
		t.Fatal("oversized nesting was accepted", err)
	}
}

func TestReadV1InventoryBackwardsCompatibilityAndSignalsValidation(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(f.state, 0700); err != nil {
		t.Fatal(err)
	}
	v1 := `{"schema":"agent-artifacts.inventory/v1","state_dir":"/synthetic/state","scan":{"started_at":"2026-10-15T12:00:00+00:00","completed_at":"2026-10-15T12:00:01+00:00","duration_seconds":1,"complete":true,"roots":[],"warnings":[]},"totals":{"files":1,"bytes":12,"bundles":1,"protected_bundles":0},"bundles":[{"id":"aa-1111111111111111","path":"/synthetic/proj/artifacts/run-1","project":"/synthetic/proj","kind":"directory","files":1,"bytes":12,"newest_mtime":"2026-10-15T12:00:00+00:00","types":{"png":1},"git":{"tracked":0,"ignored":1,"untracked":0,"not_repo":0,"unknown":0},"protected":false,"protection_reasons":[],"complete":true,"metadata_digest":"digest-v1","members":[{"path":"/synthetic/proj/artifacts/run-1/a.png","relative_path":"a.png","type":"png","dev":9007199254740993,"ino":42,"size":12,"mtime_ns":1720000000000000001}],"assessment":null,"decision":null,"review_state":"new"}]}`
	invPath := filepath.Join(f.state, "inventory.json")
	f.write(invPath, v1)
	loaded, err := readInventory(t.Context(), invPath)
	if err != nil {
		t.Fatalf("failed to read v1 inventory: %v", err)
	}
	if text(loaded["schema"]) != inventorySchemaV1 {
		t.Fatalf("unexpected schema: %q", text(loaded["schema"]))
	}
	if code, out, errOut := f.run("decide", "aa-1111111111111111", "--choice", "keep", "--reason", "Retain legacy v1 bundle"); code != 0 {
		t.Fatalf("decide on v1 inventory failed: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := f.run("show", "aa-1111111111111111", "--json"); code != 0 || !strings.Contains(out, "9007199254740993") {
		t.Fatalf("show on v1 inventory failed: %d %s %s", code, out, errOut)
	}
	// Unsupported schema v3 and malformed signals must be refused.
	f.write(invPath, strings.Replace(v1, "agent-artifacts.inventory/v1", "agent-artifacts.inventory/v3", 1))
	if _, err := readInventory(t.Context(), invPath); err == nil {
		t.Fatal("accepted unsupported inventory v3")
	}
	badSig := strings.Replace(v1, `"review_state":"new"`, `"review_state":"new","signals":{"category":"bogus","git_summary":"all-ignored","age_days":0,"suggested_lifespan":"ephemeral","suggestion_reasons":[]}`, 1)
	f.write(invPath, badSig)
	if _, err := readInventory(t.Context(), invPath); err == nil {
		t.Fatal("accepted malformed signals category")
	}
}

func TestV1CleanupCandidateLosslessUpgradeToV2Ephemeral(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	origDigest := text(b["metadata_digest"])
	const origDate = "2026-10-01T08:30:00+00:00"
	const origReason = "Legacy cleanup review note"

	v1Decisions := object{
		"schema":  decisionSchemaV1,
		"unknown": "keep-me",
		"records": object{
			id: object{
				"digest": origDigest,
				"path":   b["path"],
				"stale":  false,
				"decision": object{
					"choice": "cleanup-candidate",
					"reason": origReason,
					"date":   origDate,
					"digest": origDigest,
				},
			},
		},
	}
	f.write(filepath.Join(f.state, "decisions.json"), encoded(t, v1Decisions))

	// Re-scanning upgrades decisions.json to v2 and backs up exact v1 into decisions.previous.json.
	after := onlyBundle(t, f.scan())
	if text(after["review_state"]) != "decided" || text(after["lifecycle_state"]) != "purge_ready" {
		t.Fatalf("unexpected reconciled state after v1 upgrade: %s", encoded(t, after))
	}
	dec := obj(after["decision"])
	if text(dec["choice"]) != "ephemeral" || text(dec["date"]) != origDate || text(dec["reason"]) != origReason || text(dec["digest"]) != origDigest {
		t.Fatalf("v1 cleanup-candidate did not migrate losslessly: %s", encoded(t, dec))
	}
	savedNew, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if text(savedNew["schema"]) != decisionSchema || text(savedNew["unknown"]) != "keep-me" {
		t.Fatalf("decisions.json did not upgrade cleanly to v2: %s", encoded(t, savedNew))
	}
	savedPrev, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.previous.json"))
	if err != nil {
		t.Fatal(err)
	}
	if text(savedPrev["schema"]) != decisionSchemaV1 || text(obj(obj(obj(savedPrev["records"])[id])["decision"])["choice"]) != "cleanup-candidate" {
		t.Fatalf("decisions.previous.json did not retain pre-upgrade v1 backup: %s", encoded(t, savedPrev))
	}
}

func TestProtectionAlwaysBeatsStaleOrMigratedSavedDecisions(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	t.Run("migrated_v1_cleanup_candidate_now_protected", func(t *testing.T) {
		f := newFixture(t)
		f.file("task/a.sql")
		b := onlyBundle(t, f.scan())
		id := text(b["id"])
		digest := text(b["metadata_digest"])
		// Save v1 cleanup-candidate decision.
		v1 := object{
			"schema": decisionSchemaV1,
			"records": object{
				id: object{
					"digest": digest,
					"stale":  false,
					"decision": object{
						"choice": "cleanup-candidate",
						"reason": "Old cleanup mark",
						"date":   timestamp(now.Add(-24 * time.Hour)),
						"digest": digest,
					},
				},
			},
		}
		f.write(filepath.Join(f.state, "decisions.json"), encoded(t, v1))
		// Mark root protected, then rescan.
		f.configure([]any{object{"path": filepath.Join(f.root, "task"), "mode": "protected"}}, nil)
		// Construct an inventory directly with the same bundle ID now marked protected to test reconcile directly.
		inv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
		if err != nil {
			t.Fatal(err)
		}
		bundle := obj(arr(inv["bundles"])[0])
		bundle["protected"] = true
		bundle["protection_reasons"] = []any{"owner-managed application storage"}
		decs, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := reconcile(t.Context(), inv, decs, now); err != nil {
			t.Fatal(err)
		}
		if text(bundle["lifecycle_state"]) != "protected" || text(bundle["stale_reason"]) != "bundle-protected" {
			t.Fatalf("protected bundle must never be purge_ready: %s", encoded(t, bundle))
		}
		if !flag(obj(bundle["decision"])["stale"]) || text(obj(bundle["decision"])["stale_reason"]) != "bundle-protected" {
			t.Fatalf("expected stale decision marked bundle-protected: %s", encoded(t, bundle["decision"]))
		}
	})

	t.Run("tracked_bundle_never_purge_ready_even_if_protected_false", func(t *testing.T) {
		inv := object{
			"schema": inventorySchema,
			"scan":   object{"complete": true},
			"totals": object{"files": num(1), "bytes": num(10), "bundles": num(1), "protected_bundles": num(0)},
			"bundles": []any{
				object{
					"id":                 "aa-tracked000000001",
					"path":               "/synthetic/repo/scripts",
					"kind":               "directory",
					"files":              num(1),
					"bytes":              num(10),
					"types":              object{"py": num(1)},
					"git":                object{"tracked": num(1), "ignored": num(0), "untracked": num(0), "not_repo": num(0), "unknown": num(0)},
					"protected":          false,
					"protection_reasons": []any{},
					"complete":           true,
					"metadata_digest":    "digest-1",
					"members":            []any{},
					"review_state":       "new",
				},
			},
		}
		decs := object{
			"schema": decisionSchema,
			"records": object{
				"aa-tracked000000001": object{
					"digest": "digest-1",
					"stale":  false,
					"decision": object{
						"choice": "ephemeral",
						"reason": "Prior ephemeral mark",
						"date":   timestamp(now.Add(-time.Hour)),
						"digest": "digest-1",
					},
				},
			},
		}
		if err := reconcile(t.Context(), inv, decs, now); err != nil {
			t.Fatal(err)
		}
		b := obj(arr(inv["bundles"])[0])
		if text(b["lifecycle_state"]) == "purge_ready" || text(b["lifecycle_state"]) != "needs_review" {
			t.Fatalf("tracked bundle became purge_ready: %s", encoded(t, b))
		}
		if text(b["stale_reason"]) != "bundle-protected" || !flag(obj(b["decision"])["stale"]) {
			t.Fatalf("tracked bundle decision not marked stale bundle-protected: %s", encoded(t, b))
		}
	})

	t.Run("incomplete_and_git_uncertain_expired_task_never_purge_ready", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			complete bool
			unknown  int
		}{
			{"incomplete", false, 0},
			{"git_uncertain", true, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inv := object{
					"schema": inventorySchema,
					"scan":   object{"complete": tc.complete},
					"totals": object{"files": num(1), "bytes": num(10), "bundles": num(1), "protected_bundles": num(0)},
					"bundles": []any{
						object{
							"id":                 "aa-inc0000000000001",
							"path":               "/synthetic/repo/_temp",
							"kind":               "directory",
							"files":              num(1),
							"bytes":              num(10),
							"types":              object{"png": num(1)},
							"git":                object{"tracked": num(0), "ignored": num(0), "untracked": num(1), "not_repo": num(0), "unknown": num(tc.unknown)},
							"protected":          false,
							"protection_reasons": []any{},
							"complete":           tc.complete,
							"metadata_digest":    "digest-inc",
							"members":            []any{},
							"review_state":       "new",
						},
					},
				}
				decs := object{
					"schema": decisionSchema,
					"records": object{
						"aa-inc0000000000001": object{
							"digest": "digest-inc",
							"stale":  false,
							"decision": object{
								"choice":     "task",
								"reason":     "Expired task",
								"date":       timestamp(now.Add(-48 * time.Hour)),
								"digest":     "digest-inc",
								"expires_at": timestamp(now.Add(-time.Hour)),
							},
						},
					},
				}
				if err := reconcile(t.Context(), inv, decs, now); err != nil {
					t.Fatal(err)
				}
				b := obj(arr(inv["bundles"])[0])
				if text(b["lifecycle_state"]) != "needs_review" || text(b["stale_reason"]) != "scan-incomplete" {
					t.Fatalf("%s bundle emitted wrong lifecycle or stale reason: %s", tc.name, encoded(t, b))
				}
			})
		}
	})
}

func TestGranularStaleReasons(t *testing.T) {
	f := newFixture(t)
	aPath := f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	if code, _, err := f.run("decide", id, "--choice", "keep", "--reason", "Keep initially"); code != 0 {
		t.Fatal(code, err)
	}

	// 1. members-added
	bPath := f.file("task/b.sql")
	added := onlyBundle(t, f.scan())
	if text(added["stale_reason"]) != "members-added" || text(obj(added["decision"])["stale_reason"]) != "members-added" {
		t.Fatalf("expected members-added, got %s", encoded(t, added))
	}

	// Re-decide with 2 members, then remove one -> members-removed.
	if code, _, err := f.run("decide", id, "--choice", "keep", "--reason", "Keep 2 files"); code != 0 {
		t.Fatal(code, err)
	}
	if err := os.Remove(bPath); err != nil {
		t.Fatal(err)
	}
	removed := onlyBundle(t, f.scan())
	if text(removed["stale_reason"]) != "members-removed" {
		t.Fatalf("expected members-removed, got %s", encoded(t, removed))
	}

	// Re-decide with 1 member, then modify it -> member-modified.
	if code, _, err := f.run("decide", id, "--choice", "keep", "--reason", "Keep 1 file"); code != 0 {
		t.Fatal(code, err)
	}
	f.write(aPath, "modified content with different size")
	modified := onlyBundle(t, f.scan())
	if text(modified["stale_reason"]) != "member-modified" {
		t.Fatalf("expected member-modified, got %s", encoded(t, modified))
	}

	// Remove bundle completely -> bundle-absent on retained record.
	if err := os.Remove(aPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(aPath)); err != nil {
		t.Fatal(err)
	}
	f.scan()
	decs, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if text(obj(obj(decs["records"])[id])["stale_reason"]) != "bundle-absent" {
		t.Fatalf("expected bundle-absent, got %s", encoded(t, obj(decs["records"])[id]))
	}
}

func TestLifespanExpiryAndRevisitTransitions(t *testing.T) {
	f := newFixture(t)
	clock := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }
	f.file("task-a/a.png")
	f.file("task-b/b.png")
	inv := f.scan()
	bundles := arr(inv["bundles"])
	if len(bundles) != 2 {
		t.Fatalf("expected 2 bundles, got %d", len(bundles))
	}
	idTask := text(obj(bundles[0])["id"])
	idDefer := text(obj(bundles[1])["id"])

	if code, _, err := f.run("decide", idTask, "--choice", "task", "--ttl", "7d", "--reason", "Active PR"); code != 0 {
		t.Fatal(code, err)
	}
	if code, _, err := f.run("decide", idDefer, "--choice", "defer", "--revisit", "3d", "--reason", "Check later"); code != 0 {
		t.Fatal(code, err)
	}

	checkLifecycle := func(id, want string) {
		t.Helper()
		code, out, errOut := f.run("show", id, "--json")
		if code != 0 {
			t.Fatalf("show %s failed: %d %s", id, code, errOut)
		}
		got := text(obj(decode(t, out))["lifecycle_state"])
		if got != want {
			t.Fatalf("bundle %s at %s: lifecycle_state=%q want %q", id, clock.Format(time.RFC3339), got, want)
		}
	}

	// Day 0: active_task and deferred.
	checkLifecycle(idTask, "active_task")
	checkLifecycle(idDefer, "deferred")

	// Day +3: defer revisit_at reached -> needs_review; task still > 48h -> active_task.
	clock = clock.Add(3 * 24 * time.Hour)
	checkLifecycle(idDefer, "needs_review")
	checkLifecycle(idTask, "active_task")

	// Day +5 (48h left): task -> expiring_soon.
	clock = clock.Add(2 * 24 * time.Hour)
	checkLifecycle(idTask, "expiring_soon")

	// Day +7 (expired): task -> purge_ready.
	clock = clock.Add(2 * 24 * time.Hour)
	checkLifecycle(idTask, "purge_ready")
}

func TestApplyDecisionsAtomicityLockAndSafety(t *testing.T) {
	f := newFixture(t)
	clock := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }
	f.file("a/one.png")
	f.file("b/two.png")
	f.file("c/baselines/three.png")
	inv := f.scan()

	var idA, digA, idB, digB, idProt, digProt string
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		p := text(b["path"])
		switch {
		case strings.HasSuffix(p, "/a"):
			idA, digA = text(b["id"]), text(b["metadata_digest"])
		case strings.HasSuffix(p, "/b"):
			idB, digB = text(b["id"]), text(b["metadata_digest"])
		case strings.HasSuffix(p, "/c"):
			idProt, digProt = text(b["id"]), text(b["metadata_digest"])
		}
	}
	if idA == "" || idB == "" || idProt == "" {
		t.Fatalf("missing test bundles: %s", encoded(t, inv["bundles"]))
	}

	// Batch with one bad digest writes ZERO changes.
	beforeDec, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: idA, Digest: digA, Choice: "ephemeral"},
			{ID: idB, Digest: "wrong-digest", Choice: "keep"},
		},
	}, f.o)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch, got %v", err)
	}
	afterDec, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(beforeDec, afterDec) {
		t.Fatal("failed batch partially mutated decisions.json")
	}

	// Protected bundle refuses ephemeral/task/preserve with ErrDecisionNotAllowed and zero partial writes.
	ttl := 7
	for _, badChoice := range []string{"ephemeral", "task", "preserve"} {
		item := DecisionInput{ID: idProt, Digest: digProt, Choice: badChoice}
		if badChoice == "task" {
			item.TTLDays = &ttl
		}
		err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
			ConfigPath: f.config,
			StateDir:   f.state,
			Now:        f.o.now,
			Decisions:  []DecisionInput{{ID: idA, Digest: digA, Choice: "ephemeral"}, item},
		}, f.o)
		if !errors.Is(err, ErrDecisionNotAllowed) {
			t.Fatalf("choice %s on protected bundle: got %v want ErrDecisionNotAllowed", badChoice, err)
		}
	}
	afterProt, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(beforeDec, afterProt) {
		t.Fatal("protected refusal partially mutated decisions.json")
	}

	// Unknown bundle ID returns ErrBundleNotFound.
	if err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions:  []DecisionInput{{ID: "aa-0000000000000000", Digest: digA, Choice: "keep"}},
	}, f.o); !errors.Is(err, ErrBundleNotFound) {
		t.Fatalf("expected ErrBundleNotFound, got %v", err)
	}

	// Lock contention returns ErrStateLocked.
	unlock, err := lockState(filepath.Join(f.state, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	lockErr := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions:  []DecisionInput{{ID: idA, Digest: digA, Choice: "ephemeral"}},
	}, f.o)
	unlock()
	if !errors.Is(lockErr, ErrStateLocked) {
		t.Fatalf("expected ErrStateLocked, got %v", lockErr)
	}

	// Valid atomic batch succeeds, uses default reason when blank, writes backup + v2 decisions + inventory + report.
	revisit := 10
	if err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Now:        f.o.now,
		Decisions: []DecisionInput{
			{ID: idA, Digest: digA, Choice: "ephemeral"},
			{ID: idB, Digest: digB, Choice: "task", TTLDays: &ttl, Reason: "PR verification"},
			{ID: idProt, Digest: digProt, Choice: "defer", RevisitDays: &revisit},
		},
	}, f.o); err != nil {
		t.Fatalf("valid ApplyDecisions failed: %v", err)
	}
	updatedInv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(updatedInv["bundles"]) {
		b := obj(bv)
		switch text(b["id"]) {
		case idA:
			if text(b["lifecycle_state"]) != "purge_ready" || text(obj(b["decision"])["reason"]) == "" {
				t.Fatalf("unexpected bundle A after ApplyDecisions: %s", encoded(t, b))
			}
		case idB:
			if text(b["lifecycle_state"]) != "active_task" || text(obj(b["decision"])["expires_at"]) == "" {
				t.Fatalf("unexpected bundle B after ApplyDecisions: %s", encoded(t, b))
			}
		case idProt:
			if text(b["lifecycle_state"]) != "protected" || text(obj(b["decision"])["revisit_at"]) == "" {
				t.Fatalf("unexpected protected bundle after ApplyDecisions: %s", encoded(t, b))
			}
		}
	}
	if !exists(filepath.Join(f.state, "decisions.previous.json")) {
		t.Fatal("ApplyDecisions did not write decisions.previous.json backup")
	}
}

func TestIncompleteScopedScanSuspendsPurgeReadyAndPreservesDecision(t *testing.T) {
	f := newFixture(t)
	devRoot := filepath.Join(f.base, "dev")
	repo := filepath.Join(devRoot, "project-p")
	makeGitRepo(t, repo)
	f.write(filepath.Join(repo, "_temp", "a.png"), "aaa")
	f.write(filepath.Join(repo, "outputs", "b.log"), "bbb")

	clock := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }
	trackedOutputs := false
	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "ls-files":
			if len(args) > 1 && args[1] == "--cached" {
				if trackedOutputs {
					return gitResult{output: []byte("outputs/b.log\x00"), code: 0}, nil
				}
				return gitResult{output: nil, code: 0}, nil
			}
			return gitResult{output: []byte("_temp/a.png\x00outputs/b.log\x00"), code: 0}, nil
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}
	f.configure([]any{object{"path": devRoot, "mode": "discover", "max_depth": num(6)}}, nil)
	full := f.scan()
	var outputsID string
	for _, bv := range arr(full["bundles"]) {
		b := obj(bv)
		if strings.HasSuffix(text(b["path"]), "/outputs") {
			outputsID = text(b["id"])
		}
	}
	if outputsID == "" {
		t.Fatalf("missing outputs bundle: %s", encoded(t, full["bundles"]))
	}
	if code, _, errOut := f.run("decide", outputsID, "--choice", "ephemeral", "--reason", "Safe to purge"); code != 0 {
		t.Fatalf("decide ephemeral failed: %d %s", code, errOut)
	}
	// Run an incomplete scoped scan (max_files=1) so outputs is not re-observed.
	f.configure([]any{object{"path": devRoot, "mode": "discover", "max_depth": num(6)}}, object{"max_files": num(1), "max_seconds": num(30)})
	if code, _, errOut := f.run("scan", "--project", repo); code != 0 {
		t.Fatalf("incomplete scoped scan failed: %d %s", code, errOut)
	}
	partialInv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var unobserved object
	for _, bv := range arr(partialInv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == outputsID {
			unobserved = b
		}
	}
	if unobserved == nil {
		t.Fatal("incomplete scoped scan dropped unobserved bundle")
	}
	if flag(unobserved["complete"]) {
		t.Fatalf("unobserved bundle kept complete=true: %s", encoded(t, unobserved))
	}
	if text(unobserved["lifecycle_state"]) != "needs_review" || text(unobserved["stale_reason"]) != "scan-incomplete" {
		t.Fatalf("unobserved ephemeral bundle was not suspended from purge_ready: %s", encoded(t, unobserved))
	}
	// Saved decision in decisions.json must remain preserved (not permanently latched stale).
	decs, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if flag(obj(obj(decs["records"])[outputsID])["stale"]) {
		t.Fatalf("saved decision was permanently latched stale on incomplete scoped scan: %s", encoded(t, obj(decs["records"])[outputsID]))
	}
	// When a complete scan re-observes the bundle unchanged, purge_ready is restored.
	f.configure([]any{object{"path": devRoot, "mode": "discover", "max_depth": num(6)}}, object{"max_files": num(1000), "max_seconds": num(30)})
	if code, _, errOut := f.run("scan", "--project", repo); code != 0 {
		t.Fatalf("complete scoped scan failed: %d %s", code, errOut)
	}
	restoredInv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(restoredInv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == outputsID && text(b["lifecycle_state"]) != "purge_ready" {
			t.Fatalf("complete scoped scan did not restore purge_ready: %s", encoded(t, b))
		}
	}
	// If it becomes tracked before a complete scan, it becomes bundle-protected and stays needs_review.
	trackedOutputs = true
	if code, _, errOut := f.run("scan", "--project", repo); code != 0 {
		t.Fatalf("tracked scoped scan failed: %d %s", code, errOut)
	}
	trackedInv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(trackedInv["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == outputsID && (text(b["lifecycle_state"]) != "protected" || text(b["stale_reason"]) != "bundle-protected" || !flag(obj(b["decision"])["stale"])) {
			t.Fatalf("tracked bundle was not invalidated: %s", encoded(t, b))
		}
	}
}

func TestAnchoredStateReadStaysBoundToLockedDescriptorAndCapturesExactBackup(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])

	// 1. Verify dirAnchor.readFileChecked stays pinned to original inode after directory rename swap.
	origState := filepath.Join(f.base, "anchored-state")
	if err := os.MkdirAll(origState, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(origState, "decisions.json"), `{"schema":"agent-artifacts.decisions/v2","records":{},"marker":"original"}`)
	anchor, err := openAnchoredDir(origState)
	if err != nil {
		t.Fatal(err)
	}
	defer anchor.Close()
	movedState := filepath.Join(f.base, "moved-state")
	if err := os.Rename(origState, movedState); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(origState, 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(origState, "decisions.json"), `{"schema":"agent-artifacts.decisions/v2","records":{},"marker":"swapped-decoy"}`)
	gotRaw, _, err := anchor.readFileChecked(t.Context(), "decisions.json", uint32(os.Getuid()), jsonFileLimit, true)
	if err != nil {
		t.Fatalf("readFileChecked failed after rename swap: %v", err)
	}
	if !bytes.Contains(gotRaw, []byte(`"original"`)) || bytes.Contains(gotRaw, []byte(`"swapped-decoy"`)) {
		t.Fatalf("readFileChecked escaped locked descriptor: %s", string(gotRaw))
	}

	// 2. Verify decisions.previous.json captures the exact pre-write bytes read under lock (without rereading by pathname).
	customV2 := "{\n  \"schema\": \"agent-artifacts.decisions/v2\",\n  \"custom_generation\": \"gen-1\",\n  \"records\": {}\n}\n"
	f.write(filepath.Join(f.state, "decisions.json"), customV2)
	if err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Decisions:  []DecisionInput{{ID: id, Digest: digest, Choice: "keep", Reason: "Gen 2"}},
	}, f.o); err != nil {
		t.Fatalf("ApplyDecisions failed: %v", err)
	}
	prevRaw, err := os.ReadFile(filepath.Join(f.state, "decisions.previous.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(prevRaw) != customV2 {
		t.Fatalf("decisions.previous.json did not capture exact pre-write bytes:\ngot:  %q\nwant: %q", string(prevRaw), customV2)
	}
}

func TestApplyDecisionsPublicationErrorDistinguishesPreAndPostCommit(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])

	// Pre-commit failure (decisions.json fails before rename): DecisionsCommitted=false, disk untouched.
	beforeDec, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	preOpts := f.o
	preOpts.fault = func(step, name string) error {
		if name == "decisions.json" && step == "rename" {
			return errors.New("synthetic pre-rename fault")
		}
		return nil
	}
	err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config, StateDir: f.state,
		Decisions: []DecisionInput{{ID: id, Digest: digest, Choice: "keep", Reason: "Pre fail"}},
	}, preOpts)
	if err == nil || errors.Is(err, ErrPartialPublication) || !errors.Is(err, ErrStateUnavailable) {
		t.Fatalf("pre-commit failure returned wrong error: %v", err)
	}
	afterPre, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(beforeDec, afterPre) {
		t.Fatal("pre-commit failure mutated decisions.json")
	}

	// Post-commit failure (inventory.json fails after decisions.json committed): ErrPartialPublication + PublicationError.DecisionsCommitted=true.
	postOpts := f.o
	postOpts.fault = func(step, name string) error {
		if name == "inventory.json" && step == "rename" {
			return errors.New("synthetic post-commit inventory fault")
		}
		return nil
	}
	err = ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config, StateDir: f.state,
		Decisions: []DecisionInput{{ID: id, Digest: digest, Choice: "keep", Reason: "Post fail"}},
	}, postOpts)
	var pubErr *PublicationError
	if !errors.Is(err, ErrPartialPublication) || !errors.As(err, &pubErr) || !pubErr.DecisionsCommitted || pubErr.Failed != "inventory.json" {
		t.Fatalf("post-commit failure returned wrong error: %v", err)
	}
}

func TestAssessmentStringBoundsAndPublishSizeLimitBeforeWrite(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])

	oversized := strings.Repeat("x", maxStateStringBytes+1)
	beforeDec, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))

	// Single CLI assess rejects >64 KiB purpose.
	if code, _, errOut := f.run("assess", id, "--purpose", oversized, "--value", "ok", "--recreation", "unique-or-unknown", "--basis", "ok", "--evidence-kind", "user-judgment", "--source", "test"); code != 1 || !strings.Contains(errOut, "exceeds") {
		t.Fatalf("single assess accepted >64 KiB string: code=%d err=%s", code, errOut)
	}
	// Batch CLI assess rejects >64 KiB basis.
	f.o.Stdin = strings.NewReader(encoded(t, object{
		"schema": assessmentBatchSchema,
		"assessments": []any{
			object{"id": id, "digest": digest, "purpose": "ok", "value": "ok", "recreation": "unique-or-unknown", "basis": oversized, "evidence_kind": "user-judgment", "source": "test"},
		},
	}))
	code, _, errOut := f.run("assess", "--stdin")
	f.o.Stdin = nil
	if code != 1 || !strings.Contains(errOut, "exceeds") {
		t.Fatalf("batch assess accepted >64 KiB string: code=%d err=%s", code, errOut)
	}
	afterAssess, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(beforeDec, afterAssess) {
		t.Fatal("rejected oversized assessment mutated decisions.json")
	}

	// Oversized publication refuses before writing ANY file.
	origLimit := publishSizeLimit
	publishSizeLimit = 128
	defer func() { publishSizeLimit = origLimit }()
	writes := 0
	pubOpts := f.o
	pubOpts.publish = func(ctx context.Context, p string, b []byte) error {
		writes++
		return atomicWrite(ctx, p, b, nil)
	}
	err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config, StateDir: f.state,
		Decisions: []DecisionInput{{ID: id, Digest: digest, Choice: "keep", Reason: "Fits alone but state exceeds limit"}},
	}, pubOpts)
	if err == nil || !strings.Contains(err.Error(), "size limit") || writes != 0 {
		t.Fatalf("oversized publication did not fail before writing: err=%v writes=%d", err, writes)
	}
}

func TestKeepAndDeferOnIncompleteBundleAndPartialFullScanNotAbsent(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	// 1. Keep and defer on an incomplete bundle remain non-stale and survive a subsequent complete scan.
	f := newFixture(t)
	f.o.now = func() time.Time { return now }
	f.file("task/a.sql")
	f.file("task/sub/b.sql")
	f.configure([]any{object{"path": f.root, "mode": "bundles", "max_depth": num(0)}}, nil)
	inc := onlyBundle(t, f.scan())
	id := text(inc["id"])
	if flag(inc["complete"]) {
		t.Fatalf("expected incomplete bundle: %s", encoded(t, inc))
	}
	// ephemeral must still be refused on incomplete bundle.
	if code, _, _ := f.run("decide", id, "--choice", "ephemeral", "--reason", "Refuse"); code != 1 {
		t.Fatalf("ephemeral allowed on incomplete bundle: %d", code)
	}
	// keep succeeds and stays non-stale with lifecycle_state=kept.
	if code, _, errOut := f.run("decide", id, "--choice", "keep", "--reason", "Keep partial"); code != 0 {
		t.Fatalf("keep on incomplete bundle failed: %d %s", code, errOut)
	}
	invAfterKeep, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	bk := onlyBundle(t, invAfterKeep)
	if text(bk["review_state"]) != "decided" || text(bk["lifecycle_state"]) != "kept" || flag(obj(bk["decision"])["stale"]) {
		t.Fatalf("keep on incomplete bundle became stale: %s", encoded(t, bk))
	}
	// defer succeeds and stays non-stale with lifecycle_state=deferred.
	if code, _, errOut := f.run("decide", id, "--choice", "defer", "--revisit", "7d", "--reason", "Defer partial"); code != 0 {
		t.Fatalf("defer on incomplete bundle failed: %d %s", code, errOut)
	}
	invAfterDefer, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	bd := onlyBundle(t, invAfterDefer)
	if text(bd["review_state"]) != "decided" || text(bd["lifecycle_state"]) != "deferred" || flag(obj(bd["decision"])["stale"]) {
		t.Fatalf("defer on incomplete bundle became stale: %s", encoded(t, bd))
	}
	// If a subsequent complete scan observes the same digest, defer stays valid and non-stale.
	invCompleteSameDigest := clone(invAfterDefer)
	obj(invCompleteSameDigest["scan"])["complete"] = true
	obj(arr(invCompleteSameDigest["bundles"])[0])["complete"] = true
	decsNow, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reconcile(t.Context(), invCompleteSameDigest, decsNow, now); err != nil {
		t.Fatal(err)
	}
	bdComplete := onlyBundle(t, invCompleteSameDigest)
	if text(bdComplete["review_state"]) != "decided" || text(bdComplete["lifecycle_state"]) != "deferred" || flag(obj(bdComplete["decision"])["stale"]) {
		t.Fatalf("defer on incomplete bundle broke on subsequent complete scan: %s", encoded(t, bdComplete))
	}

	// 2. Partial full scan does NOT label unobserved saved records as bundle-absent.
	partialFullInv := object{
		"schema":  inventorySchema,
		"scan":    object{"complete": false},
		"totals":  object{"files": num(0), "bytes": num(0), "bundles": num(0), "protected_bundles": num(0)},
		"bundles": []any{},
	}
	savedDecs := object{
		"schema": decisionSchema,
		"records": object{
			"aa-unobserved000001": object{
				"digest": "dig-1",
				"stale":  false,
				"decision": object{
					"choice": "keep",
					"reason": "Saved keep",
					"date":   timestamp(now),
					"digest": "dig-1",
				},
			},
		},
	}
	if err := reconcile(t.Context(), partialFullInv, savedDecs, now); err != nil {
		t.Fatal(err)
	}
	rec := obj(obj(savedDecs["records"])["aa-unobserved000001"])
	if text(rec["stale_reason"]) == "bundle-absent" || flag(rec["stale"]) {
		t.Fatalf("partial full scan mislabeled unobserved record as bundle-absent: %s", encoded(t, rec))
	}
}

func TestV1MigrationWithCollidingExtensionKeysIsLossless(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])

	// v1 file with legacy extension keys that collide with v2 reserved names (non-v2 shapes).
	v1Raw := encoded(t, object{
		"schema": decisionSchemaV1,
		"records": object{
			id: object{
				"digest":       digest,
				"stale":        false,
				"stale_reason": num(99),
				"member_count": "not-an-int",
				"assessment": object{
					"purpose":            "Legacy assessment",
					"value":              "Low",
					"recreation":         "unique-or-unknown",
					"basis":              "Note",
					"evidence_kind":      "user-judgment",
					"source":             "v1",
					"date":               "2026-10-01T00:00:00+00:00",
					"digest":             digest,
					"suggested_lifespan": num(42),
				},
				"decision": object{
					"choice":     "cleanup-candidate",
					"reason":     "Legacy note",
					"date":       "2026-10-01T00:00:00+00:00",
					"digest":     digest,
					"branch":     "legacy-note",
					"expires_at": num(12345),
				},
			},
		},
	})
	f.write(filepath.Join(f.state, "decisions.json"), v1Raw)

	// Scan reads v1 cleanly, writes exact v1 backup to decisions.previous.json, and emits valid v2.
	after := onlyBundle(t, f.scan())
	if text(after["lifecycle_state"]) != "purge_ready" || text(obj(after["decision"])["choice"]) != "ephemeral" {
		t.Fatalf("unexpected reconciled v2 bundle: %s", encoded(t, after))
	}
	prevRaw, err := os.ReadFile(filepath.Join(f.state, "decisions.previous.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(prevRaw) != v1Raw {
		t.Fatalf("decisions.previous.json did not preserve exact v1 bytes")
	}
	// Reloading migrated v2 must succeed under strict v2 validation and retain relocated v1 keys losslessly.
	v2, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatalf("migrated v2 failed strict v2 validation: %v", err)
	}
	rec := obj(obj(v2["records"])[id])
	decLegacy := obj(obj(rec["decision"])["v1_legacy_fields"])
	if text(decLegacy["branch"]) != "legacy-note" || intValue(decLegacy["expires_at"]) != 12345 {
		t.Fatalf("colliding v1 decision keys lost during migration: %s", encoded(t, rec))
	}
	assessLegacy := obj(obj(rec["assessment"])["v1_legacy_fields"])
	if intValue(assessLegacy["suggested_lifespan"]) != 42 {
		t.Fatalf("colliding v1 assessment key lost during migration: %s", encoded(t, rec))
	}
}

func TestPartialObservationDoesNotPermanentlyStaleSavedDecisions(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.o.now = func() time.Time { return now }
	f.file("keep-bundle/a.sql")
	f.file("ephemeral-bundle/b.sql")
	inv := f.scan()
	var keepBundle, ephBundle object
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if strings.HasSuffix(text(b["path"]), "/keep-bundle") {
			keepBundle = b
		} else if strings.HasSuffix(text(b["path"]), "/ephemeral-bundle") {
			ephBundle = b
		}
	}
	if keepBundle == nil || ephBundle == nil {
		t.Fatalf("expected both bundles, got %s", encoded(t, inv["bundles"]))
	}
	keepID, keepD1 := text(keepBundle["id"]), text(keepBundle["metadata_digest"])
	ephID, ephD1 := text(ephBundle["id"]), text(ephBundle["metadata_digest"])

	if code, _, errOut := f.run("decide", keepID, "--choice", "keep", "--reason", "Keep bundle"); code != 0 {
		t.Fatalf("decide keep failed: %d %s", code, errOut)
	}
	if code, _, errOut := f.run("decide", ephID, "--choice", "ephemeral", "--reason", "Ephemeral bundle"); code != 0 {
		t.Fatalf("decide ephemeral failed: %d %s", code, errOut)
	}

	decs, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an incomplete observation (complete: false) with truncated digests D2 != D1.
	partialInv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	obj(partialInv["scan"])["complete"] = false
	for _, bv := range arr(partialInv["bundles"]) {
		b := obj(bv)
		b["complete"] = false
		b["metadata_digest"] = "truncated-" + text(b["id"])
	}
	if err := reconcile(t.Context(), partialInv, decs, now); err != nil {
		t.Fatal(err)
	}

	// Persisted records in decisions.json must NOT be permanently staled or have digests altered.
	recs := obj(decs["records"])
	for _, tc := range []struct {
		id     string
		digest string
	}{{keepID, keepD1}, {ephID, ephD1}} {
		r := obj(recs[tc.id])
		if flag(r["stale"]) || text(r["digest"]) != tc.digest {
			t.Fatalf("incomplete observation permanently staled persisted record %s: %s", tc.id, encoded(t, r))
		}
	}
	// Projected inventory bundles must suspend both purge_ready and digest-mismatched keep to needs_review.
	for _, bv := range arr(partialInv["bundles"]) {
		b := obj(bv)
		if text(b["lifecycle_state"]) != "needs_review" || text(b["stale_reason"]) != "scan-incomplete" || !flag(obj(b["decision"])["stale"]) {
			t.Fatalf("incomplete observation did not conservatively suspend bundle projection: %s", encoded(t, b))
		}
	}

	// Subsequent complete scan restores D1: both keep and ephemeral must recover cleanly.
	completeInv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reconcile(t.Context(), completeInv, decs, now); err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(completeInv["bundles"]) {
		b := obj(bv)
		id := text(b["id"])
		wantLife := "kept"
		if id == ephID {
			wantLife = "purge_ready"
		}
		if text(b["review_state"]) != "decided" || text(b["lifecycle_state"]) != wantLife || flag(obj(b["decision"])["stale"]) {
			t.Fatalf("saved decision %s did not recover after complete scan restored digest: %s", id, encoded(t, b))
		}
	}
}

func TestCompleteScopedScanMarksConfirmedAbsentEvenWhenInventoryGloballyIncomplete(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.o.now = func() time.Time { return now }

	repoA := filepath.Join(f.root, "repo-a")
	repoB := filepath.Join(f.root, "repo-b")
	makeGitRepo(t, repoA)
	makeGitRepo(t, repoB)

	aFile := filepath.Join(repoA, "artifacts", "ephemeral.png")
	bFile := filepath.Join(repoB, "artifacts", "keep.png")
	f.write(aFile, "png-payload-a")
	f.write(bFile, "png-payload-b")
	origInfo, err := os.Stat(aFile)
	if err != nil {
		t.Fatal(err)
	}
	origModTime := origInfo.ModTime()

	// Add a shallow depth-limited root so the full scan is globally incomplete
	// due to an unrelated location outside repo-a.
	incompleteRoot := filepath.Join(f.root, "incomplete-root")
	f.write(filepath.Join(incompleteRoot, "deep", "nested", "x.log"), "x")
	f.configure([]any{
		object{"path": f.root, "mode": "discover", "max_depth": num(6)},
		object{"path": incompleteRoot, "mode": "bundles", "max_depth": num(0)},
	}, nil)

	f.o.git = func(ctx context.Context, r string, args []string, input []byte) (gitResult, error) {
		switch args[0] {
		case "rev-parse":
			if len(args) > 1 && args[1] == "--show-toplevel" {
				return gitResult{output: []byte(r + "\n"), code: 0}, nil
			}
			return gitResult{output: []byte(r + "/.git\n"), code: 0}, nil
		case "ls-files":
			if len(args) > 1 && args[1] == "--others" {
				if r == repoA {
					if _, err := os.Stat(aFile); err == nil {
						return gitResult{output: []byte("artifacts/ephemeral.png\x00"), code: 0}, nil
					}
					return gitResult{output: nil, code: 0}, nil
				}
				if r == repoB {
					return gitResult{output: []byte("artifacts/keep.png\x00"), code: 0}, nil
				}
			}
			return gitResult{output: nil, code: 0}, nil
		case "check-ignore":
			return gitResult{output: nil, code: 1}, nil
		}
		return gitResult{}, nil
	}

	fullInv := f.scan()
	if flag(obj(fullInv["scan"])["complete"]) {
		t.Fatalf("expected globally incomplete full scan from unrelated root, got complete=true")
	}
	var aID, bID string
	for _, bv := range arr(fullInv["bundles"]) {
		b := obj(bv)
		if text(b["project"]) == repoA {
			aID = text(b["id"])
		}
		if text(b["project"]) == repoB {
			bID = text(b["id"])
		}
	}
	if aID == "" || bID == "" {
		t.Fatalf("missing expected repo bundles: %s", encoded(t, fullInv["bundles"]))
	}
	if code, _, errOut := f.run("decide", aID, "--choice", "ephemeral", "--reason", "Clean up A"); code != 0 {
		t.Fatalf("decide ephemeral on repoA failed: %d %s", code, errOut)
	}
	if code, _, errOut := f.run("decide", bID, "--choice", "keep", "--reason", "Keep B"); code != 0 {
		t.Fatalf("decide keep on repoB failed: %d %s", code, errOut)
	}

	// Delete the ephemeral bundle in repoA, then run a COMPLETE scoped scan of repoA.
	if err := os.RemoveAll(filepath.Join(repoA, "artifacts")); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := f.run("scan", "--project", repoA); code != 0 {
		t.Fatalf("scoped scan of repoA failed: %d %s", code, errOut)
	}

	invAfterDelete, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	if flag(obj(invAfterDelete["scan"])["complete"]) {
		t.Fatalf("expected merged inventory to remain globally incomplete")
	}
	decsAfterDelete, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	recA := obj(obj(decsAfterDelete["records"])[aID])
	if !flag(recA["stale"]) || text(recA["stale_reason"]) != "bundle-absent" {
		t.Fatalf("complete scoped scan failed to mark deleted repoA record as bundle-absent: %s", encoded(t, recA))
	}
	recB := obj(obj(decsAfterDelete["records"])[bID])
	if flag(recB["stale"]) {
		t.Fatalf("unrelated repoB record was wrongly staled: %s", encoded(t, recB))
	}

	// Recreate the bundle in repoA with identical bytes and mtime, then rescan repoA.
	// It must remain stale / needs_review and NEVER reenter purge_ready.
	f.write(aFile, "png-payload-a")
	if err := os.Chtimes(aFile, origModTime, origModTime); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := f.run("scan", "--project", repoA); code != 0 {
		t.Fatalf("second scoped scan of repoA failed: %d %s", code, errOut)
	}
	invAfterRecreate, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recreatedA object
	for _, bv := range arr(invAfterRecreate["bundles"]) {
		b := obj(bv)
		if text(b["id"]) == aID {
			recreatedA = b
		}
	}
	if recreatedA == nil {
		t.Fatalf("recreated repoA bundle missing from inventory")
	}
	if text(recreatedA["lifecycle_state"]) != "needs_review" || text(recreatedA["review_state"]) != "changed" || !flag(obj(recreatedA["decision"])["stale"]) {
		t.Fatalf("recreated bundle reentered active/purge_ready instead of staying stale: %s", encoded(t, recreatedA))
	}
}

func TestV1MigrationRelocatesValidExtensionsPreservesLegacyKeyAndRejectsOversizedV2(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

	// 1 & 2: Valid RFC3339 revisit_at in v1 MUST be relocated (not activated),
	// and pre-existing v1_legacy_fields string MUST be preserved verbatim.
	f := newFixture(t)
	f.o.now = func() time.Time { return now }
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])

	v1Raw := encoded(t, object{
		"schema": decisionSchemaV1,
		"records": object{
			id: object{
				"digest": digest,
				"stale":  false,
				"decision": object{
					"choice":           "defer",
					"reason":           "Legacy defer",
					"date":             "2026-10-01T00:00:00Z",
					"digest":           digest,
					"revisit_at":       "2020-01-01T00:00:00Z",
					"v1_legacy_fields": "keep-me",
				},
			},
		},
	})
	f.write(filepath.Join(f.state, "decisions.json"), v1Raw)

	after := onlyBundle(t, f.scan())
	// Because v1 revisit_at was relocated instead of activated, defer remains deferred (NOT expired to needs_review).
	if text(after["lifecycle_state"]) != "deferred" {
		t.Fatalf("v1 revisit_at was wrongly activated during migration: %s", encoded(t, after))
	}
	v2, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	if err != nil {
		t.Fatalf("migrated v2 failed strict v2 validation: %v", err)
	}
	dec := obj(obj(obj(v2["records"])[id])["decision"])
	if _, active := dec["revisit_at"]; active {
		t.Fatalf("v1 revisit_at remained active in migrated v2 decision: %s", encoded(t, dec))
	}
	if text(dec["v1_legacy_fields"]) != "keep-me" {
		t.Fatalf("pre-existing v1_legacy_fields was overwritten: %s", encoded(t, dec))
	}
	relocated := obj(dec["v1_legacy_fields_2"])
	if text(relocated["revisit_at"]) != "2020-01-01T00:00:00Z" {
		t.Fatalf("relocated v1 revisit_at not preserved in v1_legacy_fields_2: %s", encoded(t, dec))
	}

	// 3: v1 assessment exceeding 64 KiB must be refused BEFORE writing any v2 file.
	f2 := newFixture(t)
	f2.o.now = func() time.Time { return now }
	f2.file("task/a.sql")
	b2 := onlyBundle(t, f2.scan())
	id2 := text(b2["id"])
	digest2 := text(b2["metadata_digest"])
	oversizedV1 := encoded(t, object{
		"schema": decisionSchemaV1,
		"records": object{
			id2: object{
				"digest": digest2,
				"stale":  false,
				"assessment": object{
					"purpose":       strings.Repeat("p", maxStateStringBytes+1),
					"value":         "Low",
					"recreation":    "unique-or-unknown",
					"basis":         "Legacy note",
					"evidence_kind": "user-judgment",
					"source":        "v1",
					"date":          "2026-10-01T00:00:00Z",
					"digest":        digest2,
				},
			},
		},
	})
	f2.write(filepath.Join(f2.state, "decisions.json"), oversizedV1)
	_ = os.Remove(filepath.Join(f2.state, "decisions.previous.json"))

	if code, _, errOut := f2.run("scan"); code != 1 || !strings.Contains(errOut, "exceeds") {
		t.Fatalf("v1 assessment >64 KiB was not refused before writing v2: code=%d err=%s", code, errOut)
	}
	stillOnDisk, err := os.ReadFile(filepath.Join(f2.state, "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stillOnDisk) != oversizedV1 {
		t.Fatalf("refused v1 migration mutated decisions.json on disk")
	}
	if _, err := os.Lstat(filepath.Join(f2.state, "decisions.previous.json")); !os.IsNotExist(err) {
		t.Fatalf("refused v1 migration wrote decisions.previous.json before failing: %v", err)
	}
}

func TestSuggestedTTLBoundsAndOversizedReportReplaced(t *testing.T) {
	f := newFixture(t)
	f.file("task/a.sql")
	b := onlyBundle(t, f.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])

	// 1. >64-byte zero-padded suggested_ttl must be rejected.
	zeroPaddedTTL := strings.Repeat("0", maxDurationSpecBytes) + "1d"
	if _, err := parseDurationSpec(zeroPaddedTTL); err == nil {
		t.Fatalf("parseDurationSpec accepted >%d-byte zero-padded duration", maxDurationSpecBytes)
	}
	if _, err := validateAssessment(object{
		"purpose":       "Test",
		"value":         "Low",
		"recreation":    "unique-or-unknown",
		"basis":         "Note",
		"evidence_kind": "user-judgment",
		"source":        "test",
		"suggested_ttl": zeroPaddedTTL,
	}, false); err == nil {
		t.Fatalf("validateAssessment accepted >%d-byte zero-padded suggested_ttl", maxDurationSpecBytes)
	}
	f.o.Stdin = strings.NewReader(encoded(t, object{
		"schema": assessmentBatchSchema,
		"assessments": []any{
			object{
				"id":            id,
				"digest":        digest,
				"purpose":       "Test",
				"value":         "Low",
				"recreation":    "unique-or-unknown",
				"basis":         "Note",
				"evidence_kind": "user-judgment",
				"source":        "test",
				"suggested_ttl": zeroPaddedTTL,
			},
		},
	}))
	code, _, errOut := f.run("assess", "--stdin")
	f.o.Stdin = nil
	if code != 1 || !strings.Contains(errOut, "suggested_ttl") {
		t.Fatalf("batch assess accepted oversized suggested_ttl: code=%d err=%s", code, errOut)
	}

	// 2. An oversized report.html is replaced by a short note and never blocks the results.
	origLimit := publishSizeLimit
	publishSizeLimit = 16 << 10
	defer func() { publishSizeLimit = origLimit }()
	bigTemplate := strings.Repeat("<!--pad-->", 2000) + placeholder
	pubOpts := f.o
	pubOpts.template = &bigTemplate
	if err := ApplyDecisions(t.Context(), ApplyDecisionsRequest{
		ConfigPath: f.config,
		StateDir:   f.state,
		Decisions:  []DecisionInput{{ID: id, Digest: digest, Choice: "keep", Reason: "Keep"}},
	}, pubOpts); err != nil {
		t.Fatal(err)
	}
	report, err := os.ReadFile(filepath.Join(f.state, "report.html"))
	if err != nil || string(report) != oversizedReport {
		t.Fatalf("oversized report.html was not replaced: %v (%d bytes)", err, len(report))
	}
	saved, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	if err != nil || text(onlyBundle(t, saved)["lifecycle_state"]) != "kept" {
		t.Fatalf("decision not saved: %v", err)
	}
}

func TestV3ReviewFixesNestedScopeOversizedReasonAndIncompleteRecordImmutability(t *testing.T) {
	// 1. Complete parent-project scoped scan must NOT mark a nested repository's
	//    omitted decision bundle-absent.
	f := newFixture(t)
	parentRepo := filepath.Join(f.root, "parent")
	nestedRepo := filepath.Join(parentRepo, "subrepo")
	if err := os.MkdirAll(filepath.Join(parentRepo, ".git", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(nestedRepo, ".git", "objects"), 0700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(parentRepo, ".git", "HEAD"), "ref: refs/heads/main\n")
	f.write(filepath.Join(nestedRepo, ".git", "HEAD"), "ref: refs/heads/main\n")

	nestedBundlePath := filepath.Join(nestedRepo, "artifacts", "nested-shot")
	parentBundlePath := filepath.Join(parentRepo, "artifacts", "parent-shot")
	inv := object{
		"schema":  inventorySchema,
		"scan":    object{"complete": true},
		"bundles": []any{},
	}
	// Also place a symlinked directory inside parentRepo pointing to an external
	// directory WITHOUT .git so we prove belongsToNestedRepo fails closed on the
	// symlink component itself (an unanchored os.Lstat would follow the symlink,
	// see no .git, and falsely mark aa-symlink-escape bundle-absent).
	externalDir := filepath.Join(f.root, "external-plain-dir")
	if err := os.MkdirAll(externalDir, 0700); err != nil {
		t.Fatal(err)
	}
	symLinkDir := filepath.Join(parentRepo, "linked-sub")
	if err := os.Symlink(externalDir, symLinkDir); err != nil {
		t.Fatal(err)
	}
	symBundlePath := filepath.Join(symLinkDir, "artifacts", "sym-shot")
	parentAnchor, err := openAnchoredDir(parentRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer parentAnchor.Close()

	caseDifferRepo := filepath.Join(filepath.Dir(parentRepo), strings.ToUpper(filepath.Base(parentRepo)))
	caseDifferPath := filepath.Join(caseDifferRepo, "artifacts", "case-shot")

	decisions := object{
		"schema": decisionSchema,
		"records": object{
			"aa-nested": object{
				"path":   fsDecode(nestedBundlePath),
				"digest": strings.Repeat("a", 64),
				"stale":  false,
				"decision": object{
					"choice": "keep",
					"reason": "Nested repo decision",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("a", 64),
				},
			},
			"aa-case-differ": object{
				"path":    fsDecode(caseDifferPath),
				"project": fsDecode(caseDifferRepo),
				"digest":  strings.Repeat("f", 64),
				"stale":   false,
				"decision": object{
					"choice": "keep",
					"reason": "Case-differing sibling repo decision",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("f", 64),
				},
			},
			"aa-trailing-slash-project": object{
				"path":    fsDecode(parentBundlePath),
				"project": fsDecode(parentRepo + string(filepath.Separator)),
				"digest":  strings.Repeat("9", 64),
				"stale":   false,
				"decision": object{
					"choice": "keep",
					"reason": "Different stored project spelling",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("9", 64),
				},
			},
			"aa-symlink-escape": object{
				"path":   fsDecode(symBundlePath),
				"digest": strings.Repeat("d", 64),
				"stale":  false,
				"decision": object{
					"choice": "keep",
					"reason": "Symlinked dir decision",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("d", 64),
				},
			},
			"aa-parent": object{
				"path":   fsDecode(parentBundlePath),
				"digest": strings.Repeat("b", 64),
				"stale":  false,
				"decision": object{
					"choice": "ephemeral",
					"reason": "Parent repo decision",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("b", 64),
				},
			},
		},
	}
	if err := reconcileWithScope(t.Context(), inv, decisions, time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC), parentRepo, parentAnchor, nil); err != nil {
		t.Fatal(err)
	}
	nestedRec := obj(obj(decisions["records"])["aa-nested"])
	caseRec := obj(obj(decisions["records"])["aa-case-differ"])
	slashRec := obj(obj(decisions["records"])["aa-trailing-slash-project"])
	symRec := obj(obj(decisions["records"])["aa-symlink-escape"])
	parentRec := obj(obj(decisions["records"])["aa-parent"])
	if flag(nestedRec["stale"]) {
		t.Fatalf("complete parent scoped scan (with inherited scan.complete=true) falsely marked nested repo decision stale: %s", encoded(t, nestedRec))
	}
	if flag(caseRec["stale"]) {
		t.Fatalf("complete parent scoped scan folded case and falsely marked case-differing sibling repo decision stale: %s", encoded(t, caseRec))
	}
	if flag(slashRec["stale"]) {
		t.Fatalf("complete parent scoped scan trimmed trailing separator on stored project and marked decision stale: %s", encoded(t, slashRec))
	}
	if flag(symRec["stale"]) {
		t.Fatalf("complete parent scoped scan followed symlink or falsely marked symlink-path decision stale: %s", encoded(t, symRec))
	}
	if !flag(parentRec["stale"]) || text(parentRec["stale_reason"]) != "bundle-absent" {
		t.Fatalf("complete parent scoped scan did not mark parent repo decision bundle-absent: %s", encoded(t, parentRec))
	}
	// A subsequent non-scan reconciliation (such as ApplyDecisions or report)
	// against the saved scan.complete=true inventory must NOT mark the omitted
	// nested or symlink records bundle-absent either.
	if err := reconcileExisting(t.Context(), inv, decisions, time.Date(2026, 11, 22, 12, 5, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if flag(nestedRec["stale"]) || flag(symRec["stale"]) {
		t.Fatalf("follow-up non-scan reconcileExisting falsely marked omitted records bundle-absent: nested=%s sym=%s", encoded(t, nestedRec), encoded(t, symRec))
	}

	// 2. Incomplete observation must NOT mutate a persisted record (including
	//    filling a missing path field or rewriting v2 cleanup-candidate alias).
	incompleteInv := object{
		"schema": inventorySchema,
		"scan":   object{"complete": false},
		"bundles": []any{
			object{
				"id":              "aa-incomplete",
				"path":            fsDecode(parentBundlePath),
				"project":         fsDecode(parentRepo),
				"kind":            "directory",
				"files":           num(1),
				"bytes":           num(10),
				"metadata_digest": strings.Repeat("c", 64),
				"complete":        false,
				"protected":       false,
				"git":             object{"tracked": num(0), "ignored": num(1), "untracked": num(0), "not_repo": num(0), "unknown": num(0)},
			},
		},
	}
	noPathDecisions := object{
		"schema": decisionSchema,
		"records": object{
			"aa-incomplete": object{
				"digest": strings.Repeat("c", 64),
				"stale":  false,
				"decision": object{
					"choice": "cleanup-candidate",
					"reason": "Legacy alias without path",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("c", 64),
				},
			},
		},
	}
	if err := reconcile(t.Context(), incompleteInv, noPathDecisions, time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	incRec := obj(obj(noPathDecisions["records"])["aa-incomplete"])
	if _, hasPath := incRec["path"]; hasPath {
		t.Fatalf("incomplete observation mutated persisted record by filling path: %s", encoded(t, incRec))
	}
	if gotChoice := text(obj(incRec["decision"])["choice"]); gotChoice != "cleanup-candidate" {
		t.Fatalf("incomplete observation mutated persisted v2 cleanup-candidate choice to %q", gotChoice)
	}
	if gotStale := text(obj(arr(incompleteInv["bundles"])[0])["stale_reason"]); gotStale != "scan-incomplete" {
		t.Fatalf("incomplete cleanup-candidate bundle stale_reason=%q want scan-incomplete", gotStale)
	}

	// 3. Valid v1 decision with reason > 64 KiB must be rejected before writing v2,
	//    while valid v1 decision with a non-UTF-8 fsDecode path migrates and publishes cleanly.
	f2 := newFixture(t)
	f2.file("task/a.sql")
	b := onlyBundle(t, f2.scan())
	id := text(b["id"])
	digest := text(b["metadata_digest"])
	nonUTF8Path := fsDecode(filepath.Join(f2.root, "legacy-\xff-dir", "shot.png"))
	nonUTF8V1 := encoded(t, object{
		"schema": decisionSchemaV1,
		"records": object{
			"aa-legacy-nonutf8": object{
				"path":   nonUTF8Path,
				"digest": strings.Repeat("e", 64),
				"stale":  false,
				"decision": object{
					"choice": "keep",
					"reason": "Non-UTF-8 legacy path",
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": strings.Repeat("e", 64),
				},
			},
		},
	})
	f2.write(filepath.Join(f2.state, "decisions.json"), nonUTF8V1)
	if code, _, errOut := f2.run("scan"); code != 0 {
		t.Fatalf("v1 decision with non-UTF-8 fsDecode path blocked v2 publication: code=%d err=%s", code, errOut)
	}
	hugeReason := strings.Repeat("r", maxStateStringBytes+1)
	oversizedReasonV1 := encoded(t, object{
		"schema": decisionSchemaV1,
		"records": object{
			id: object{
				"path":   b["path"],
				"digest": digest,
				"stale":  false,
				"decision": object{
					"choice": "keep",
					"reason": hugeReason,
					"date":   "2026-11-22T10:00:00+00:00",
					"digest": digest,
				},
			},
		},
	})
	f2.write(filepath.Join(f2.state, "decisions.json"), oversizedReasonV1)
	code, _, errOut := f2.run("scan")
	if code == 0 || !strings.Contains(errOut, "decision.reason") {
		t.Fatalf("v1 decision with >64 KiB reason was not refused before v2 publication: code=%d err=%s", code, errOut)
	}
}

func TestApplyDecisionsUndoRestoresPriorDecision(t *testing.T) {
	f := newFixture(t)
	clock := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	f.o.now = func() time.Time { return clock }
	f.file("a/one.png")
	inv := f.scan()
	var id, dig string
	for _, bv := range arr(inv["bundles"]) {
		b := obj(bv)
		if strings.HasSuffix(text(b["path"]), "/a") {
			id, dig = text(b["id"]), text(b["metadata_digest"])
		}
	}
	if id == "" {
		t.Fatalf("missing test bundle: %s", encoded(t, inv["bundles"]))
	}
	apply := func(items ...DecisionInput) error {
		return ApplyDecisions(t.Context(), ApplyDecisionsRequest{ConfigPath: f.config, StateDir: f.state, Now: f.o.now, Decisions: items}, f.o)
	}
	record := func() object {
		decs, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
		if err != nil {
			t.Fatal(err)
		}
		return obj(obj(decs["records"])[id])
	}
	bundleState := func() (string, any) {
		inv, err := readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, bv := range arr(inv["bundles"]) {
			if b := obj(bv); text(b["id"]) == id {
				return text(b["lifecycle_state"]), b["decision"]
			}
		}
		t.Fatal("bundle missing from inventory")
		return "", nil
	}

	// Undo without a matching saved decision is refused and writes nothing.
	before, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "undo", UndoOf: "2026-01-01T00:00:00+00:00"}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatalf("undo with no decision: got %v want ErrUndoUnavailable", err)
	}
	after, _ := os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("refused undo mutated decisions.json")
	}

	// First decision, then a second one; undo of the second restores the first.
	ttl := 7
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "task", TTLDays: &ttl, Reason: "PR check"}); err != nil {
		t.Fatal(err)
	}
	first := clone(obj(record()["decision"]))
	clock = clock.Add(time.Minute)
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "keep"}); err != nil {
		t.Fatal(err)
	}
	second := obj(record()["decision"])
	if state, _ := bundleState(); state != "kept" {
		t.Fatalf("after keep: lifecycle %q", state)
	}
	if text(first["write_id"]) == "" || text(first["write_id"]) == text(second["write_id"]) {
		t.Fatalf("decision writes need distinct write ids: %s %s", encoded(t, first), encoded(t, second))
	}
	// A stale undo (the first decision's write) is refused.
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "undo", UndoOf: text(first["write_id"])}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatalf("stale undo: got %v want ErrUndoUnavailable", err)
	}
	// A wrong digest is refused before undo is considered.
	if err := apply(DecisionInput{ID: id, Digest: "wrong", Choice: "undo", UndoOf: text(second["write_id"])}); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("undo wrong digest: got %v", err)
	}
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "undo", UndoOf: text(second["write_id"])}); err != nil {
		t.Fatal(err)
	}
	rec := record()
	if encoded(t, rec["decision"]) != encoded(t, first) {
		t.Fatalf("undo restored %s want %s", encoded(t, rec["decision"]), encoded(t, first))
	}
	if _, has := rec[undoKey]; has {
		t.Fatal("undo entry must be consumed")
	}
	if state, _ := bundleState(); state != "active_task" {
		t.Fatalf("after undo: lifecycle %q want active_task", state)
	}
	// A second undo of the same decision is refused (one level only).
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "undo", UndoOf: text(second["write_id"])}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatalf("repeated undo: got %v want ErrUndoUnavailable", err)
	}

	// Undo of a first-ever decision returns the bundle to review with no decision.
	f.file("b/two.png")
	inv = f.scan()
	var idB, digB string
	for _, bv := range arr(inv["bundles"]) {
		if b := obj(bv); strings.HasSuffix(text(b["path"]), "/b") {
			idB, digB = text(b["id"]), text(b["metadata_digest"])
		}
	}
	clock = clock.Add(time.Minute)
	if err := apply(DecisionInput{ID: idB, Digest: digB, Choice: "keep"}); err != nil {
		t.Fatal(err)
	}
	decs, _ := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	dateB := text(obj(obj(obj(decs["records"])[idB])["decision"])["write_id"])
	if err := apply(DecisionInput{ID: idB, Digest: digB, Choice: "undo", UndoOf: dateB}); err != nil {
		t.Fatal(err)
	}
	inv, _ = readInventory(t.Context(), filepath.Join(f.state, "inventory.json"))
	for _, bv := range arr(inv["bundles"]) {
		if b := obj(bv); text(b["id"]) == idB {
			if b["decision"] != nil || text(b["lifecycle_state"]) != "needs_review" || text(b["review_state"]) != "new" {
				t.Fatalf("undo of first decision left %s", encoded(t, b))
			}
		}
	}

	// Malformed undo inputs are invalid.
	for _, bad := range []DecisionInput{
		{ID: idB, Digest: digB, Choice: "undo"},
		{ID: idB, Digest: digB, Choice: "undo", UndoOf: "x", Reason: "no"},
		{ID: idB, Digest: digB, Choice: "keep", UndoOf: "x"},
	} {
		if err := apply(bad); !errors.Is(err, ErrInvalidDecision) {
			t.Fatalf("%+v: got %v want ErrInvalidDecision", bad, err)
		}
	}

	// A malformed or foreign undo entry never blocks reading state and never undoes.
	clock = clock.Add(time.Minute)
	if err := apply(DecisionInput{ID: idB, Digest: digB, Choice: "keep"}); err != nil {
		t.Fatal(err)
	}
	decs, _ = readDecisions(t.Context(), filepath.Join(f.state, "decisions.json"))
	recB := obj(obj(decs["records"])[idB])
	wid := text(obj(recB["decision"])["write_id"])
	recB[undoKey] = object{"write_id": wid}
	f.write(filepath.Join(f.state, "decisions.json"), encoded(t, decs))
	if _, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json")); err != nil {
		t.Fatalf("undo entry without decision blocked reading: %v", err)
	}
	if err := apply(DecisionInput{ID: idB, Digest: digB, Choice: "undo", UndoOf: wid}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatalf("undo entry without decision: got %v want ErrUndoUnavailable", err)
	}
	recB[undoKey] = "legacy extension"
	f.write(filepath.Join(f.state, "decisions.json"), encoded(t, decs))
	if _, err := readDecisions(t.Context(), filepath.Join(f.state, "decisions.json")); err != nil {
		t.Fatalf("foreign undo value blocked reading: %v", err)
	}

	// A restored decision must still be allowed: an Ephemeral predecessor on a
	// bundle that is now protected is refused and nothing changes.
	clock = clock.Add(time.Minute)
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "ephemeral"}); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute)
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "keep"}); err != nil {
		t.Fatal(err)
	}
	keepWrite := text(obj(record()["decision"])["write_id"])
	invPath := filepath.Join(f.state, "inventory.json")
	invNow, err := readInventory(t.Context(), invPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, bv := range arr(invNow["bundles"]) {
		if b := obj(bv); text(b["id"]) == id {
			b["git"] = object{"tracked": num(1), "ignored": num(0), "untracked": num(0), "not_repo": num(0), "unknown": num(0)}
		}
	}
	f.write(invPath, encoded(t, invNow))
	before, _ = os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if err := apply(DecisionInput{ID: id, Digest: dig, Choice: "undo", UndoOf: keepWrite}); !errors.Is(err, ErrDecisionNotAllowed) {
		t.Fatalf("undo to a no longer allowed decision: got %v want ErrDecisionNotAllowed", err)
	}
	after, _ = os.ReadFile(filepath.Join(f.state, "decisions.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("refused undo mutated decisions.json")
	}
}
