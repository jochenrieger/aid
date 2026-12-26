package api

import (
	"errors"
	"testing"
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
		"assignments": []any{map[string]any{"bindingId": bindings[0], "namespaceId": namespace, "displayName": nil}}, "legacyMigration": "not-applicable"}}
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
