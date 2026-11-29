import { projectGroups } from "./work-projects.js";
// Private presentation rules. Catalogue records and control requests are never changed.
export const emptyOrganization = () => ({ namespaces: [], assignments: [], legacyMigration: "not-applicable" });
export const assignmentFor = (organization, bindingId) => organization?.assignments.find(a => a.bindingId === bindingId) ?? { bindingId, namespaceId: null, displayName: null };
export function assign(organization, bindingId, namespaceId, displayName) {
  const assignments = organization.assignments.filter(a => a.bindingId !== bindingId);
  if (namespaceId !== null || displayName !== null) assignments.push({ bindingId, namespaceId, displayName });
  return { ...organization, assignments };
}
export function rename(organization, id, label) {
  return { ...organization, namespaces: organization.namespaces.map(n => n.id === id ? { ...n, label } : n) };
}
export function reorder(organization, id, delta) {
  const namespaces = [...organization.namespaces], from = namespaces.findIndex(n => n.id === id), to = from + delta;
  if (from >= 0 && to >= 0 && to < namespaces.length) [namespaces[from], namespaces[to]] = [namespaces[to], namespaces[from]];
  return { ...organization, namespaces };
}
export const assignmentCount = (organization, id) => organization.assignments.filter(a => a.namespaceId === id).length;
export function removeNamespace(organization, id, replacement) {
  if (replacement === id || replacement !== null && !organization.namespaces.some(n => n.id === replacement)) throw new Error("Choose a replacement namespace or Unassigned.");
  return { ...organization, namespaces: organization.namespaces.filter(n => n.id !== id), assignments: organization.assignments
    .map(a => a.namespaceId === id ? { ...a, namespaceId: replacement } : a).filter(a => a.namespaceId !== null || a.displayName !== null) };
}
export const LEGACY_PRESETS = Object.freeze([
  { collection: "customers", label: "Clients" }, { collection: "internal", label: "Internal" },
  { collection: "personal", label: "Personal" }, { collection: "friends", label: "Shared" }
]);
export function migrationPreview(directory, setup, organization, selectedCollections, selectedKeys) {
  const rows = directory?.projects ?? [], bindings = setup?.bindings ?? [];
  const eligible = [], skipped = { unregistered: 0, unresolved: 0, "collection-unmapped": 0, "already-assigned": 0 };
  for (const key of selectedKeys) {
    const records = rows.filter(r => r.kind === "project" && r.record_key === key), bs = bindings.filter(b => b.recordKey === key && b.state === "resolved");
    if (records.length !== 1 || bs.length !== 1) { skipped[bindings.some(b => b.recordKey === key) ? "unresolved" : "unregistered"]++; continue; }
    const b = bs[0];
    if (!selectedCollections.includes(records[0].collection)) { skipped["collection-unmapped"]++; continue; }
    if (assignmentFor(organization, b.bindingId).namespaceId !== null) { skipped["already-assigned"]++; continue; }
    eligible.push(b.bindingId);
  }
  return { bindingIds: eligible, skipped };
}
// Both authenticated reads must agree. A saved browser catalogue alone never
// establishes continuity, and old or unresolved choices never attach by key alone.
export function organizationAdapters(readSetup, readOrganization, readPresentation = () => null, readMainState = () => ({ ready: Boolean(readSetup()?.available), bindings: readSetup()?.setup?.bindings ?? [] })) {
  let setupRead, organizationRead, byKey = new Map(), assignments = new Map();
  function refresh() {
    setupRead = organizationRead = undefined;
  }
  function bindings() {
    const s = readSetup(), o = readOrganization();
    if (s === setupRead && o === organizationRead) return;
    setupRead = s; organizationRead = o; byKey = new Map(); assignments = new Map();
    if (!s?.available || !o?.available) return;
    const proof = new Map(o.bindings.map(b => [b.bindingId, b]));
    assignments = new Map(o.organization.assignments.map(a => [a.bindingId, a]));
    for (const b of s.setup.bindings) {
      const other = proof.get(b.bindingId);
      if (b.state !== "resolved" || other?.state !== "resolved" || other.recordKey !== b.recordKey || other.projectId !== b.projectId) continue;
      // Competing resolved registrations never choose one by array order.
      byKey.set(b.recordKey, byKey.has(b.recordKey) ? null : b);
    }
  }
  const binding = item => {
    if (item.kind !== "project" || !readMainState().ready) return null;
    bindings();
    const b = byKey.get(item.record_key);
    return b && (b.projectId === null || b.projectId === item.id) && (typeof item.repository !== "string" || !item.repository.startsWith("/") || item.repository === b.path) ? b : null;
  };
  const choice = item => { const b = binding(item); return b ? assignments.get(b.bindingId) : null; };
  return {
    namespaces: () => readOrganization()?.available ? readOrganization().organization.namespaces : [],
    name: item => choice(item)?.displayName || item.name,
    namespace: item => choice(item)?.namespaceId ?? null,
    checkout: item => binding(item)?.path || item.repository || "",
    projectGroups: records => { const state = readMainState(); return projectGroups(records, readPresentation(), state.bindings, binding, state.ready); },
    binding, refresh
  };
}
