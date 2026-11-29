package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
)

func fixtureInventory(preset string) json.RawMessage {
	data, _, _ := fixtureInventoryAndIndex(preset)
	return data
}

func fixtureInventoryAndIndex(preset string) (json.RawMessage, map[string][]indexedMember, map[string]bundleMemberMeta) {
	const date = "2026-10-07T09:00:00Z"
	bundles := []any{}
	index := map[string][]indexedMember{}
	meta := map[string]bundleMemberMeta{}
	for i, name := range []string{"screenshot-round", "sql-investigation", "owner-managed-session", "release-" + strings.Repeat("long-name-", 24)} {
		path := "/synthetic/projects/demo/artifacts/" + name
		id := fmt.Sprintf("aa-%016x", i+1)
		bundleProtected := i == 2
		bundleKind := "directory"
		if bundleProtected {
			bundleKind = "protected"
		}
		fileType := "png"
		if i == 1 {
			fileType = "sql"
		}
		members := []any{}
		indexed := make([]indexedMember, 0, 26)
		for j := range 26 {
			rel := fmt.Sprintf("image-%02d.png", j)
			if i == 1 {
				rel = fmt.Sprintf("query-%02d.sql", j)
			}
			if j < 20 {
				members = append(members, object{"relative_path": rel, "type": fileType, "size": 1024})
			}
			indexed = append(indexed, indexedMember{
				bundlePath:      path,
				bundleKind:      bundleKind,
				path:            path + "/" + rel,
				relativePath:    rel,
				fileType:        fileType,
				dev:             1,
				ino:             uint64(i*100 + j + 1),
				size:            1024,
				mtimeNS:         1791363600000000000,
				bundleProtected: bundleProtected,
			})
		}
		signals := object{"category": "screenshots", "git_summary": "all-ignored", "age_days": 0, "suggested_lifespan": "ephemeral", "suggestion_reasons": []string{"26 ignored PNG files", "inside artifacts"}}
		digest := strings.Repeat(fmt.Sprint(i+1), 64)
		b := object{"id": id, "path": path, "project": "/synthetic/projects/demo", "kind": bundleKind, "files": 26, "bytes": 26624, "newest_mtime": date, "types": object{fileType: 26}, "git": object{"tracked": 0, "ignored": 26, "untracked": 0, "not_repo": 0, "unknown": 0}, "protected": false, "protection_reasons": []string{}, "complete": true, "metadata_digest": digest, "members": members, "members_total": 26, "signals": signals, "assessment": nil, "decision": nil, "review_state": "new", "lifecycle_state": "needs_review"}
		if i == 1 {
			b["complete"], b["review_state"], b["lifecycle_state"], b["stale_reason"] = false, "changed", "needs_review", "scan-incomplete"
			b["signals"] = object{"category": "scripts", "git_summary": "all-ignored", "age_days": 0, "suggested_lifespan": "review", "suggestion_reasons": []string{"26 ignored SQL files", "incomplete scan coverage"}}
			b["assessment"] = object{"purpose": "SQL scratch queries from a prior investigation.", "value": "May preserve investigation context; review against project sources.", "recreation": "unique-or-unknown", "basis": "No complete recreation recipe has been recorded.", "evidence_kind": "assistant-report", "source": "Synthetic review fixture", "date": date, "digest": strings.Repeat("a", 64), "stale": true, "stale_reason": "scan-incomplete"}
			b["decision"] = object{"choice": "defer", "reason": "Review this partial inventory again.", "date": date, "digest": strings.Repeat("a", 64), "stale": true, "stale_reason": "scan-incomplete"}
		}
		if i == 2 {
			b["kind"], b["protected"], b["review_state"], b["lifecycle_state"] = "protected", true, "protected", "protected"
			b["protection_reasons"] = []string{"owner-managed application storage"}
			b["signals"] = object{"category": "screenshots", "git_summary": "all-ignored", "age_days": 0, "suggested_lifespan": "protected", "suggestion_reasons": []string{"26 ignored PNG files", "protected bundle"}}
		}
		if i == 3 {
			b["review_state"], b["lifecycle_state"] = "decided", "kept"
			b["decision"] = object{"choice": "keep", "reason": "Retain the synthetic release evidence.", "date": date, "digest": b["metadata_digest"]}
		}
		bundles = append(bundles, b)
		index[id] = indexed
		meta[id] = bundleMemberMeta{path: path, kind: bundleKind, metadataDigest: digest}
	}
	if preset == "empty" || preset == "initializing" {
		bundles = []any{}
		index = map[string][]indexedMember{}
		meta = map[string]bundleMemberMeta{}
	}
	harnessRollups := []any{}
	if preset != "empty" && preset != "initializing" {
		harnessRollups = []any{
			object{
				"id":        "hr-0000000000000001",
				"harness":   "t3",
				"bucket":    "worktrees",
				"path":      "/synthetic/home/.t3/worktrees",
				"protected": true,
				"files":     48,
				"bytes":     78643200,
				"age_buckets": object{
					"under_7d":  object{"files": 20, "bytes": 26214400},
					"days_7_30": object{"files": 18, "bytes": 31457280},
					"over_30d":  object{"files": 10, "bytes": 20971520},
				},
				"top_dirs": []any{
					object{
						"name":            "demo/t3-orphaned-wt",
						"path":            "/synthetic/home/.t3/worktrees/demo/t3-orphaned-wt",
						"files":           28,
						"bytes":           52428800,
						"worktree_status": "orphaned",
					},
					object{
						"name":            "demo/t3-active-wt",
						"path":            "/synthetic/home/.t3/worktrees/demo/t3-active-wt",
						"files":           20,
						"bytes":           26214400,
						"worktree_status": "registered",
					},
				},
				"worktrees": object{
					"registered":     1,
					"orphaned":       1,
					"unknown":        0,
					"orphaned_bytes": 52428800,
				},
				"complete": true,
				"warnings": []string{},
			},
			object{
				"id":        "hr-0000000000000002",
				"harness":   "system-temp",
				"bucket":    "shared-tmp",
				"path":      "/private/tmp",
				"protected": true,
				"files":     12,
				"bytes":     4194304,
				"age_buckets": object{
					"under_7d":  object{"files": 4, "bytes": 1048576},
					"days_7_30": object{"files": 8, "bytes": 3145728},
					"over_30d":  object{"files": 0, "bytes": 0},
				},
				"top_dirs": []any{
					object{
						"name":  "playwright-*",
						"path":  "/private/tmp",
						"files": 12,
						"bytes": 4194304,
					},
				},
				"complete": true,
				"warnings": []string{},
			},
		}
	}
	inventory := object{"schema": InventorySchema, "state_dir": "/synthetic/private/agent-artifacts", "scan": object{"started_at": date, "completed_at": date, "duration_seconds": 0.4, "complete": len(bundles) == 0, "roots": []any{object{"path": "/synthetic/projects/demo", "mode": "discover", "max_depth": 8, "status": "incomplete", "files": len(bundles) * 26, "errors": []string{"Depth limit at /synthetic/projects/demo/archive"}, "excluded_count": 3}}, "warnings": []string{"Synthetic partial scan. Totals describe observed files only."}}, "totals": object{"files": len(bundles) * 26, "bytes": len(bundles) * 26624, "bundles": len(bundles), "protected_bundles": min(len(bundles), 1)}, "bundles": bundles, "harness_rollups": harnessRollups}
	data, _ := json.Marshal(inventory)
	return data, index, meta
}

func fixturePreviewPNG(bundleID string, memberIndex int, mode PreviewMode) []byte {
	w, h := 16, 16
	if mode == PreviewModeImage {
		w, h = 32, 32
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	accent := uint8((memberIndex*29 + len(bundleID)*17) % 200)
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{
				R: 32 + accent,
				G: 96 + uint8((x*4)%120),
				B: 160 + uint8((y*3)%80),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func fixturePreviewText(member indexedMember) *PreviewText {
	lines := []string{
		"-- Synthetic fixture preview for " + member.relativePath,
		"SELECT id, status FROM synthetic_items ORDER BY id LIMIT 10;",
	}
	total := int64(len(strings.Join(lines, "\n")) + 1)
	return &PreviewText{
		Schema:     PreviewTextSchema,
		Lines:      lines,
		Truncated:  false,
		TotalBytes: total,
		LineCount:  len(lines),
	}
}
