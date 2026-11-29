package artifacts

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCompactProjectsProvenanceBranchStatusAndHarnessRollups(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	inv := object{
		"schema":    InventorySchema,
		"state_dir": "/synthetic/state",
		"scan": object{
			"started_at":       "2026-11-22T11:59:00Z",
			"completed_at":     "2026-11-22T12:00:00Z",
			"duration_seconds": 0.2,
			"complete":         true,
			"roots":            []any{},
			"warnings":         []any{},
		},
		"totals": object{
			"files":             1,
			"bytes":             128,
			"bundles":           1,
			"protected_bundles": 0,
		},
		"bundles": []any{
			object{
				"id":                 "aa-0000000000000099",
				"path":               "/synthetic/dev/app/.agent-tmp/task/feat-done",
				"project":            "/synthetic/dev/app",
				"kind":               "directory",
				"files":              1,
				"bytes":              128,
				"newest_mtime":       "2026-11-20T12:00:00Z",
				"types":              object{"png": 1},
				"git":                object{"tracked": 0, "ignored": 1, "untracked": 0, "not_repo": 0, "unknown": 0},
				"protected":          false,
				"protection_reasons": []any{},
				"complete":           true,
				"metadata_digest":    "dig-99",
				"members": []any{
					object{"path": "/synthetic/dev/app/.agent-tmp/task/feat-done/shot.png", "relative_path": "shot.png", "type": "png", "dev": 1, "ino": 2, "size": 128, "mtime_ns": 1795000000000000000},
				},
				"provenance": object{
					"source":            "manifest",
					"declared_lifespan": "task",
					"purpose":           "PR review screenshots",
					"branch":            "feat/done",
					"head_oid":          "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
					"ttl_hours":         168,
				},
				"branch_status":        "merged-or-gone",
				"branch_status_reason": "Linked branch feat/done merged or deleted",
				"assessment":           nil,
				"decision": object{
					"choice": "task",
					"reason": "PR check",
					"date":   "2026-11-20T12:00:00Z",
					"digest": "dig-99",
					"branch": object{"repo": "/synthetic/dev/app", "branch_name": "feat/done", "head_oid": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				},
				"review_state":    "decided",
				"lifecycle_state": "active_task",
			},
		},
		"harness_rollups": []any{
			object{
				"id":        "hr-0000000000000010",
				"harness":   "t3",
				"bucket":    "worktrees",
				"path":      "/synthetic/home/.t3/worktrees",
				"protected": true,
				"files":     10,
				"bytes":     2048,
				"age_buckets": object{
					"under_7d":  object{"files": 5, "bytes": 1024},
					"days_7_30": object{"files": 5, "bytes": 1024},
					"over_30d":  object{"files": 0, "bytes": 0},
				},
				"top_dirs": []any{
					object{"name": "demo/wt-1", "path": "/synthetic/home/.t3/worktrees/demo/wt-1", "files": 10, "bytes": 2048, "worktree_status": "orphaned"},
				},
				"worktrees": object{"registered": 0, "orphaned": 1, "unknown": 0, "orphaned_bytes": 2048},
				"complete":  true,
				"warnings":  []any{},
			},
		},
	}

	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, _, _, _, err := compactAtWithIndex(raw, now)
	if err != nil {
		t.Fatalf("compactAtWithIndex failed: %v", err)
	}
	b := parsed["bundles"].([]any)[0].(map[string]any)
	if b["lifecycle_state"] != "purge_ready" {
		t.Fatalf("expected merged-or-gone task bundle to compute lifecycle_state=purge_ready, got %v", b["lifecycle_state"])
	}
	if b["branch_status"] != "merged-or-gone" || b["branch_status_reason"] != "Linked branch feat/done merged or deleted" {
		t.Fatalf("branch status not projected: %#v", b)
	}
	prov := b["provenance"].(map[string]any)
	if prov["source"] != "manifest" || prov["purpose"] != "PR review screenshots" || prov["head_oid"] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("provenance not projected: %#v", prov)
	}
	rollups := parsed["harness_rollups"].([]any)
	if len(rollups) != 1 {
		t.Fatalf("expected 1 projected harness rollup, got %d", len(rollups))
	}

	// Harness rollup with >100 warnings MUST be rejected to match OpenAPI maxItems: 100.
	manyWarnings := make([]any, 101)
	for i := range manyWarnings {
		manyWarnings[i] = "warning"
	}
	inv["harness_rollups"].([]any)[0].(object)["warnings"] = manyWarnings
	tooManyWarnRaw, _ := json.Marshal(inv)
	if _, _, _, _, _, err := compactAtWithIndex(tooManyWarnRaw, now); err == nil {
		t.Fatal("expected rejection of harness rollup exceeding 100 warnings")
	}
	inv["harness_rollups"].([]any)[0].(object)["warnings"] = []any{}

	// Harness rollup with protected=false MUST be rejected!
	inv["harness_rollups"].([]any)[0].(object)["protected"] = false
	badRaw, _ := json.Marshal(inv)
	if _, _, _, _, _, err := compactAtWithIndex(badRaw, now); err == nil {
		t.Fatal("expected rejection of non-protected harness rollup")
	}
}
