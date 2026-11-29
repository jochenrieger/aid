package api

import (
	"errors"
	"testing"

	"github.com/jochenrieger/aid/internal/setupstore"
)

// A binding commits before the organization write that names it. When that
// second write fails, the checkout stays registered and Unassigned, and a
// retry with the reloaded revision succeeds.
func TestBindingCommitsBeforeItsAssignment(t *testing.T) {
	s := newSetupHarness(t)
	bindings, _ := s.register(t)
	created := s.ok(t, workOrganizationCreatePath, map[string]any{"ifRevision": 0, "label": "Work", "afterId": nil})
	namespace := created["created"].(string)
	save := map[string]any{"ifRevision": 1, "organization": map[string]any{
		"namespaces":  []any{map[string]any{"id": namespace, "label": "Work"}},
		"assignments": []any{map[string]any{"bindingId": bindings[0], "namespaceId": namespace, "displayName": nil}}, "legacyMigration": "available"}}
	s.org.fail = errors.New("before the rename")
	if code, body := s.post(t, workOrganizationSavePath, save); code != 503 || body["error"] != "work-organization-write-failed" {
		t.Fatal(code, body)
	}
	_, read := setupDo(s.handler, "GET", workOrganizationPath, "", nil)
	if len(read["organization"].(map[string]any)["assignments"].([]any)) != 0 || len(read["bindings"].([]any)) != 2 {
		t.Fatal("a failed assignment lost the registered binding or assigned it")
	}
	s.org.fail = nil
	if saved := s.ok(t, workOrganizationSavePath, save); revisionOf(saved) != 2 {
		t.Fatal(saved)
	}
}

// The migration is offered only for an applied external provider with legacy
// collections, reports skipped bindings and runs once.
func TestOrganizationMigrationOverTheAPI(t *testing.T) {
	s := newSetupHarness(t)
	bindings, revision := s.register(t)
	s.ok(t, setupRetirePath, map[string]any{"ifRevision": revision, "bindingId": bindings[1]})
	body := s.ok(t, workOrganizationMigratePath, map[string]any{"ifRevision": 0, "namespaces": []any{
		map[string]any{"collection": "customers", "label": "CAG Customer"}, map[string]any{"collection": "personal", "label": "JR Personal"}}, "bindingIds": bindings})
	skipped := body["skipped"].([]any)
	if body["organization"].(map[string]any)["legacyMigration"] != "completed" || len(skipped) != 1 || skipped[0].(map[string]any)["reason"] != "unresolved" {
		t.Fatal("the migration did not skip the retired binding", body)
	}
	if code, body := s.post(t, workOrganizationMigratePath, map[string]any{"ifRevision": 1, "namespaces": []any{}, "bindingIds": []string{}}); code != 422 || body["error"] != "migration-unavailable" {
		t.Fatal(code, body)
	}
	// Without an applied catalogue there is nothing to migrate.
	n := newSetupHarness(t)
	n.handler.config.Setup.Store = setupstore.OpenMemory(setupstore.Config{HostID: "synthetic-host", Running: setupstore.Running{Mode: setupstore.ModeNone}})
	_, read := setupDo(n.handler, "GET", workOrganizationPath, "", nil)
	if read["organization"].(map[string]any)["legacyMigration"] != "not-applicable" {
		t.Fatal(read)
	}
	if code, body := n.post(t, workOrganizationMigratePath, map[string]any{"ifRevision": 0, "namespaces": []any{}, "bindingIds": []string{}}); code != 422 || body["error"] != "migration-unavailable" {
		t.Fatal(code, body)
	}
}
