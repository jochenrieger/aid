import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { SETUP_OPERATIONS, omittedWords, skipReasons, sourceName, storeWords, confirmsOperation, externalReady, resumeWalkthrough, id, optionalText, setupOutcome, validText, validateOperationAnswer, validateOrganization, validateSearchEntry, validateSearchResult, validateSetup, validateSurvey, workspaceRoots } from "../static/setup-model.js";
const ID = prefix => `${prefix}_${"A".repeat(22)}`;
const setup = () => ({ schema: "aid.setup/1", available: true, persistent: true, reason: null, revision: 0, setup: { workspace: { title: null, root: null }, provider: { desired: null, applied: { mode: "external", catalogueDirectory: "/synthetic/catalogue", workspaceRoot: null }, state: "none-staged" }, bindings: [], progress: { lastStep: "workspace" } } });
const organization = () => ({ schema: "aid.work-organization/1", available: true, persistent: true, reason: null, revision: 0, organization: { namespaces: [], assignments: [], legacyMigration: "not-applicable" }, bindings: [] });
test("walkthrough resumes only after the registered folder matches", () => {
  for (const root of [null, { identity: "changed" }]) assert.equal(resumeWalkthrough(root, "summary"), 0);
  const matched = { identity: "matched" };
  assert.equal(resumeWalkthrough(matched, null), 1);
  assert.equal(resumeWalkthrough(matched, "folder"), 0);
  for (const earlier of ["summary", "Workspace", "Artifacts", "outdated"]) assert.equal(resumeWalkthrough(matched, earlier), 1);
});
test("a folder count answers exactly the folder that was asked for", () => {
  const count = { path: "/Users/example/dev", repositories: 3, partial: false };
  assert.equal(validateSurvey(count, count.path), count);
  for (const edit of [{ path: "/Users/example/src" }, { repositories: -1 }, { repositories: 1.5 }, { partial: null }, { extra: 1 }]) assert.throws(() => validateSurvey({ ...count, ...edit }, count.path));
});
test("complete U3 revision-zero and unavailable answers preserve actual running provider", () => {
  assert.deepEqual(validateSetup(setup()), setup()); assert.deepEqual(validateOrganization(organization()), organization());
  for (const [fixture, validate, member] of [[setup, validateSetup, "setup"], [organization, validateOrganization, "organization"]]) {
    const down = { ...fixture(), available: false, reason: "foreign-host", [member]: null };
    assert.deepEqual(validate(down), down);
    for (const edit of [{ extra: 1 }, { revision: -1 }, { persistent: "yes" }, { reason: "invented" }]) assert.throws(() => validate({ ...fixture(), ...edit }));
    assert.throws(() => validate({ ...fixture(), [member]: null }));
    const omitted = fixture(); delete omitted.persistent; assert.throws(() => validate(omitted));
  }
});
test("UTF-8 bounds and Unicode whitespace are checked without normalization or client case folding", () => {
  assert.equal(validText("é".repeat(40), 80), true); assert.equal(validText("é".repeat(41), 80), false);
  for (const name of ["", " x", "x\u0085", "a\u200bb", "bad\uFFFD", "bad\uD800", "a\nb"]) assert.equal(validText(name, 80), false, name);
  assert.equal(optionalText("\u0085name\u0085"), "name"); assert.equal(optionalText("  "), null);
  assert.equal(validText("e\u0301", 80), true); assert.equal(validText("é", 80), true);
  assert.equal(id(ID("ns"), "ns"), true); assert.equal(id(`${ID("ns").slice(0,-1)}B`, "ns"), false);
});
test("staging is not applied configuration and root identity is required", () => {
  const value = setup(); value.revision = 1;
  value.setup.workspace.root = { rootId: ID("rt"), path: "/synthetic/work", identity: "matched" };
  value.setup.provider.desired = { producerId: ID("pr"), mode: "external", catalogueDirectory: "/synthetic/catalogue", rootId: null };
  value.setup.provider.state = "apply-pending";
  assert.equal(externalReady(validateSetup(value)), false);
  value.setup.provider.state = "in-sync"; assert.equal(externalReady(value), true);
  value.setup.workspace.root.identity = "changed"; assert.equal(externalReady(value), false);
});
test("organization bounds, exact nested shapes and dangling IDs are refused", () => {
  const value = organization(); const n = { id: ID("ns"), label: "Work" }, b = { bindingId: ID("bd"), recordKey: "project:a@a", projectId: "a", state: "resolved" };
  value.bindings = [b]; value.organization.namespaces = [n]; value.organization.assignments = [{ bindingId: b.bindingId, namespaceId: n.id, displayName: "My project" }];
  assert.equal(validateOrganization(value), value);
  for (const mutate of [v => v.organization.namespaces.push(n), v => v.organization.assignments[0].namespaceId = `${ID("ns").slice(0,-1)}Q`, v => v.bindings = [], v => v.organization.namespaces[0].unknown = true, v => v.organization.assignments.push(v.organization.assignments[0])]) { const v = structuredClone(value); mutate(v); assert.throws(() => validateOrganization(v)); }
  const large = organization(); large.organization.namespaces = Array.from({length:65}, () => n); assert.throws(() => validateOrganization(large));
  const bindings = setup(); bindings.setup.bindings = Array.from({ length: 2049 }, () => ({})); assert.throws(() => validateSetup(bindings));
});
test("operation extras use exact API shapes and confirm only the requested result", () => {
  const value = organization(); value.revision = 1; value.organization.namespaces = [{id: ID("ns"),label:"Work"}];
  const created = {...value,created:ID("ns")}; assert.equal(validateOperationAnswer("createNamespace",created),created);
  assert.equal(confirmsOperation("createNamespace",{ifRevision:0,label:"Work",afterId:null},created),true);
  assert.equal(confirmsOperation("createNamespace",{ifRevision:0,label:"Other",afterId:null},created),false);
  const migrated = { ...value, organization: { ...value.organization, legacyMigration: "completed" }, created: [{ collection: "customers", namespaceId: ID("ns") }], skipped: [{bindingId:ID("bd"),reason:"unresolved"}] };
  assert.equal(validateOperationAnswer("migrateOrganization",migrated),migrated);
  const wrong = structuredClone(migrated); wrong.created[0] = { collection: "customers", id: ID("ns") }; assert.throws(()=>validateOperationAnswer("migrateOrganization",wrong));
  assert.equal(confirmsOperation("saveOrganization",{ifRevision:0,organization:value.organization},value),true);
  assert.equal(confirmsOperation("saveOrganization",{ifRevision:0,organization:organization().organization},value),false);
  assert.equal(setupOutcome(409,"revision-conflict"),"conflict"); assert.equal(setupOutcome(503,"setup-write-uncertain"),"unknown"); assert.equal(setupOutcome(422,"revision-conflict"),"unknown"); assert.equal(setupOutcome(503,"work-organization-write-failed"),"failed");
});

test("chooser pages preserve bounded partial evidence and opaque candidate records", async () => {
  const { validateListing, validateEntry, validRelativePath } = await import("../static/setup-model.js");
  const entry = { candidateId: ID("cd"), display: "folder\\xFF", markers: ["git"], record: { recordKey: "project:incomplete", projectId: null } };
  const page = { rootId: ID("rt"), parent: null, entries: [entry], omitted: { unreadable: 2, symlink: 1 }, truncated: true, incomplete: true, nextCursor: "opaque-cursor" };
  assert.equal(validateListing(page), page);
  assert.equal(validateEntry({ ...entry, record: null }).record, null);
  for (const edit of [{ entries: Array(201).fill(entry) }, { omitted: { guessed: 1 } }, { omitted: { unreadable: 0 } }, { incomplete: "yes" }, { parent: "folder" }, { nextCursor: "" }]) assert.throws(() => validateListing({ ...page, ...edit }));
  for (const edit of [{ markers: ["git", "git"] }, { markers: ["nested-owner"] }, { record: { recordKey: "a" } }, { path: "/invented" }]) assert.throws(() => validateEntry({ ...entry, ...edit }));
  assert.equal(confirmsOperation("listDirectory", { rootId: ID("rt"), parent: null }, page), true);
  assert.equal(confirmsOperation("listDirectory", { rootId: ID("rt"), parent: ID("cd") }, page), false);
  for (const value of ["", "/folder", "a/../b", "a//b", "./a", "a/", Array(17).fill("a").join("/"), "a\0b", "é".repeat(513)]) assert.equal(validRelativePath(value), false, value);
  for (const value of ["a", "a/b", "folder with spaces/child"]) assert.equal(validRelativePath(value), true);
  assert.equal(setupOutcome(422, "candidate-unknown"), "refused"); assert.equal(setupOutcome(422, "cursor-unknown"), "refused");
});
test("bundled readiness needs current worker proof, while staging none cannot fabricate a binding", async () => {
  const { providerReady, validateRuntime } = await import("../static/setup-model.js");
  const value = setup(); value.setup.workspace.root = { rootId: ID("rt"), path: "/synthetic/work", identity: "matched" };
  value.setup.provider = { desired: { producerId: ID("pr"), mode: "bundled", catalogueDirectory: null, rootId: ID("rt") }, applied: { mode: "bundled", catalogueDirectory: "/synthetic/state/catalogue", workspaceRoot: "/synthetic/work" }, state: "in-sync" };
  const runtime = { schema: "aid.setup-runtime/1", mode: "bundled", producerId: ID("pr"), registrationDigest: "a".repeat(64), catalogueContext: "b".repeat(64), registrationConfirmed: true, workerOwned: true };
  validateSetup(value); validateRuntime(runtime); assert.equal(providerReady(value, runtime), true);
  for (const edit of [{ workerOwned: false }, { registrationConfirmed: false }, { producerId: `${ID("pr").slice(0, -1)}Q` }]) assert.equal(providerReady(value, { ...runtime, ...edit }), false);
  value.setup.provider.state = "apply-pending"; assert.equal(providerReady(value, runtime), false);
  const none = { ...runtime, mode: "none", producerId: null, registrationDigest: null, workerOwned: false };
  assert.equal(validateRuntime(none), none); assert.throws(() => validateRuntime({ ...none, workerOwned: true }));
  assert.throws(() => validateRuntime({ ...runtime, workerOwned: true, registrationConfirmed: false }));
  assert.throws(() => validateRuntime({ ...runtime, catalogueContext: "bad" }));
  assert.equal(confirmsOperation("stageProvider", { ifRevision: 0, mode: "bundled", catalogueDirectory: null }, value), true);
  assert.equal(confirmsOperation("stageProvider", { ifRevision: 0, mode: "none", catalogueDirectory: null }, value), false);
});
test("candidate registration confirmation accounts for each requested opaque proof and incomplete identity", () => {
  const value = setup(), candidate = { rootId: ID("rt"), candidateId: ID("cd"), record: { recordKey: "project:incomplete", projectId: null } };
  value.revision = 1; value.setup.workspace.root = { rootId: ID("rt"), path: "/synthetic/work", identity: "matched" };
  value.setup.bindings.push({ bindingId: ID("bd"), recordKey: "project:incomplete", projectId: null, path: "/synthetic/work/incomplete", state: "resolved", reason: null });
  const registered = { ...value, registered: [ID("bd")], skipped: [] }, body = { ifRevision: 0, rootId: ID("rt"), candidateIds: [ID("cd")] };
  validateOperationAnswer("registerCheckouts", registered);
  assert.equal(confirmsOperation("registerCheckouts", body, registered, [candidate]), true);
  assert.equal(confirmsOperation("registerCheckouts", body, registered, []), false);
  assert.equal(confirmsOperation("registerCheckouts", body, registered, [{ ...candidate, record: null }]), false);
  assert.equal(confirmsOperation("registerCheckouts", body, registered, [{ ...candidate, record: { ...candidate.record, projectId: "invented" } }]), false);
  const absent = { ...value, registered: [], skipped: [{ candidateId: ID("cd"), reason: "record-absent" }] };
  assert.equal(confirmsOperation("registerCheckouts", body, absent, [{ ...candidate, record: null }]), true);
  assert.throws(() => validateOperationAnswer("registerCheckouts", { ...absent, skipped: [{ recordKey: "project:incomplete", reason: "record-absent" }] }));
});

test("external staging keeps server-expanded home shorthand distinct from the running catalogue",()=>{
  const value=setup();value.revision=1;
  value.setup.provider.desired={mode:"external",producerId:ID("pr"),catalogueDirectory:"/synthetic/home/catalogue",rootId:null};value.setup.provider.state="apply-pending";
  const body={ifRevision:0,mode:"external",catalogueDirectory:"~/catalogue"};
  assert.equal(confirmsOperation("stageProvider",body,value),true);
  assert.equal(confirmsOperation("stageProvider",{...body,catalogueDirectory:"~/other"},value),false);
  assert.equal(confirmsOperation("stageProvider",{...body,catalogueDirectory:"/synthetic/catalogue"},value),false);
  assert.equal(externalReady(value),false);
});

test("external readiness requires current explicit proof or the distinct legacy directory proof", async () => {
  const { providerReady, validateRuntime } = await import("../static/setup-model.js");
  const value=setup();value.setup.workspace.root={rootId:ID("rt"),path:"/synthetic/work",identity:"matched"};
  value.setup.provider.desired={producerId:ID("pr"),mode:"external",catalogueDirectory:"/synthetic/catalogue",rootId:null};value.setup.provider.state="in-sync";
  validateSetup(value);
  const explicit={schema:"aid.setup-runtime/1",mode:"external",producerId:ID("pr"),registrationDigest:"a".repeat(64),catalogueContext:"b".repeat(64),registrationConfirmed:true,workerOwned:false};
  assert.equal(providerReady(value,validateRuntime(explicit)),true);
  for(const edit of [{registrationConfirmed:false,catalogueContext:null},{registrationConfirmed:false},{producerId:`${ID("pr").slice(0,-1)}Q`}]){
    assert.equal(providerReady(value,validateRuntime({...explicit,...edit})),false,JSON.stringify(edit));
  }
  for(const unavailable of [undefined,null,{problem:"unread"}])assert.equal(providerReady(value,unavailable),false);
  const legacy={...explicit,producerId:null,registrationDigest:null,registrationConfirmed:false};
  assert.equal(providerReady(value,validateRuntime(legacy)),true,"legacy external retains current directory proof without claiming frozen registration");
  assert.equal(providerReady(value,validateRuntime({...legacy,catalogueContext:null})),false,"legacy proof refusal is not topology readiness");
  assert.equal(providerReady(value,validateRuntime({...legacy,mode:"none",catalogueContext:null})),false);
  value.setup.provider.state="apply-pending";
  for(const proof of [explicit,legacy])assert.equal(providerReady(value,proof),false);
});

test("selectMain confirmation requires resolved main target and no sibling main for the same project", () => {
  const b1 = ID("bd"), b2 = `${ID("bd").slice(0, -1)}Q`, b3 = `${ID("bd").slice(0, -1)}g`;
  const base = () => {
    const value = setup();
    value.revision = 1;
    value.setup.bindings = [
      { bindingId: b1, recordKey: "project:a@one", projectId: "a", path: "/synthetic/a-1", state: "resolved", reason: null, main: true },
      { bindingId: b2, recordKey: "project:a@two", projectId: "a", path: "/synthetic/a-2", state: "resolved", reason: null, main: false },
      { bindingId: b3, recordKey: "project:b@one", projectId: "b", path: "/synthetic/b-1", state: "resolved", reason: null, main: true }
    ];
    return value;
  };
  assert.equal(confirmsOperation("selectMain", { ifRevision: 0, bindingId: b1 }, base()), true);
  const notMain = base(); notMain.setup.bindings[0].main = false;
  assert.equal(confirmsOperation("selectMain", { ifRevision: 0, bindingId: b1 }, notMain), false);
  const unresolved = base(); unresolved.setup.bindings[0].state = "unresolved"; unresolved.setup.bindings[0].reason = "path-missing";
  assert.equal(confirmsOperation("selectMain", { ifRevision: 0, bindingId: b1 }, unresolved), false);
  const siblingMain = base(); siblingMain.setup.bindings[1].main = true;
  assert.equal(confirmsOperation("selectMain", { ifRevision: 0, bindingId: b1 }, siblingMain), false);
  assert.equal(confirmsOperation("selectMain", { ifRevision: 0, bindingId: `${ID("bd").slice(0, -1)}w` }, base()), false);
});

test("every SETUP_OPERATIONS key is handled by confirmsOperation and every setup 422 code maps to refused", () => {
  const rootId = ID("rt"), rootId2 = `${ID("rt").slice(0, -1)}Q`, candId = ID("cd"), bindId = ID("bd"), nsId = ID("ns"), prodId = ID("pr");
  const s = setup(); s.revision = 1;
  s.setup.workspace = {
    title: "Work",
    root: { rootId, path: "/synthetic/work", identity: "matched" },
    roots: [
      { rootId, path: "/synthetic/work", identity: "matched" },
      { rootId: rootId2, path: "/synthetic/more", identity: "matched" }
    ],
    explicitFolders: [{ rootId, relativePath: "notes", path: "/synthetic/work/notes" }]
  };
  s.setup.provider = { desired: { producerId: prodId, mode: "external", catalogueDirectory: "/synthetic/catalogue", rootId: null }, applied: { mode: "external", catalogueDirectory: "/synthetic/catalogue", workspaceRoot: null }, state: "in-sync" };
  s.setup.bindings = [{ bindingId: bindId, recordKey: "project:a@one", projectId: "a", path: "/synthetic/work/a", state: "resolved", reason: null, main: true }];
  const sRemovedRoot = structuredClone(s);
  sRemovedRoot.setup.workspace.roots = [{ rootId, path: "/synthetic/work", identity: "matched" }];
  const sRemovedFolder = structuredClone(s);
  sRemovedFolder.setup.workspace.explicitFolders = [];
  const o = organization(); o.revision = 1;
  o.bindings = [{ bindingId: bindId, recordKey: "project:a@one", projectId: "a", state: "resolved" }];
  o.organization = { namespaces: [{ id: nsId, label: "Work" }], assignments: [], legacyMigration: "completed" };
  const candidate = { rootId, candidateId: candId, record: { recordKey: "project:a@one", projectId: "a" } };
  const searchEntry = { rootId, relativePath: "notes", display: "notes", markers: [], explicit: true, registered: false, record: null };
  const cases = {
    validateRoot: [{ path: "/synthetic/work" }, { canonicalPath: "/synthetic/work", verdict: "ok" }],
    registerRoot: [{ ifRevision: 0, path: "/synthetic/work", confirmCanonicalPath: "/synthetic/work", replaceRootId: null }, s],
    addRoot: [{ ifRevision: 0, path: "/synthetic/more", confirmCanonicalPath: "/synthetic/more" }, s],
    removeRoot: [{ ifRevision: 0, rootId: rootId2 }, sRemovedRoot],
    saveWorkspace: [{ ifRevision: 0, title: "Work" }, s],
    stageExternal: [{ ifRevision: 0, mode: "external", catalogueDirectory: "/synthetic/catalogue" }, s],
    stageProvider: [{ ifRevision: 0, mode: "external", catalogueDirectory: "/synthetic/catalogue" }, s],
    listDirectory: [{ rootId, parent: null, cursor: null }, { rootId, parent: null, entries: [], omitted: {}, truncated: false, incomplete: false, nextCursor: null }],
    resolveDirectory: [{ rootId, relativePath: "a" }, { candidateId: candId, display: "a", markers: [], record: null }],
    searchDirectory: [{ rootId, query: "not" }, { rootId, query: "not", entries: [searchEntry], truncated: false }],
    addExplicitFolder: [{ ifRevision: 0, rootId, relativePath: "notes" }, s],
    removeExplicitFolder: [{ ifRevision: 0, rootId, relativePath: "notes" }, sRemovedFolder],
    registerCheckouts: [{ ifRevision: 0, rootId, candidateIds: [candId] }, { ...s, registered: [bindId], skipped: [] }, [candidate]],
    registerAllCheckouts: [{ ifRevision: 0 }, { ...s, registered: [bindId], skipped: [] }],
    registerRecords: [{ ifRevision: 0, rootId, recordKeys: ["project:a@one"] }, { ...s, registered: [bindId], skipped: [] }],
    selectMain: [{ ifRevision: 0, bindingId: bindId }, s],
    saveOrganization: [{ ifRevision: 0, organization: o.organization }, o],
    createNamespace: [{ ifRevision: 0, label: "Work", afterId: null }, { ...o, created: nsId }],
    migrateOrganization: [{ ifRevision: 0, namespaces: [{ collection: "customers", label: "Work" }], bindingIds: [bindId] }, { ...o, created: [{ collection: "customers", namespaceId: nsId }], skipped: [] }]
  };
  assert.deepEqual(Object.keys(cases).sort(), Object.keys(SETUP_OPERATIONS).sort(), "every SETUP_OPERATIONS key must have a confirmation case");
  for (const [op, [body, answer, cands]] of Object.entries(cases)) {
    validateOperationAnswer(op, answer);
    assert.equal(confirmsOperation(op, body, answer, cands), true, `confirmsOperation(${op}) must confirm valid response`);
  }
  assert.equal(workspaceRoots(s.setup.workspace).length, 2);
  assert.equal(workspaceRoots({ title: null, root: s.setup.workspace.root }).length, 1);
  assert.equal(workspaceRoots({ title: null, root: null }).length, 0);
  assert.equal(validateSearchEntry(searchEntry), searchEntry);
  assert.throws(() => validateSearchEntry({ ...searchEntry, relativePath: "../escape" }));
  assert.throws(() => validateSearchResult({ rootId, query: "not", entries: Array(101).fill(searchEntry), truncated: true }));
  assert.equal(confirmsOperation("addRoot", { ifRevision: 0, path: "/synthetic/other", confirmCanonicalPath: "/synthetic/other" }, s), false);
  assert.equal(confirmsOperation("removeRoot", { ifRevision: 0, rootId }, sRemovedRoot), false);
  assert.equal(confirmsOperation("addExplicitFolder", { ifRevision: 0, rootId, relativePath: "missing" }, s), false);
  assert.equal(confirmsOperation("removeExplicitFolder", { ifRevision: 0, rootId, relativePath: "notes" }, s), false);
  const readGo = rel => readFileSync(new URL(rel, import.meta.url), "utf8");
  const setupModelGo = readGo("../../setupstore/model.go");
  const workorgDecodeGo = readGo("../../workorg/decode.go");
  const setupApiGo = readGo("../../api/setup.go");
  const workorgApiGo = readGo("../../api/workorg.go");
  const parseErrors = (src, prefix) => new Map([...src.matchAll(/\b(Err[A-Z]\w+)\s*=\s*(?:errors\.New|newError)\("([^"]+)"\)/g)].map(m => [`${prefix}.${m[1]}`, m[2]]));
  const setupStoreErrs = parseErrors(setupModelGo, "setupstore");
  const workorgErrs = parseErrors(workorgDecodeGo, "workorg");
  const allErrs = new Map([...setupStoreErrs, ...workorgErrs]);
  const extractList = (src, name) => {
    const m = src.match(new RegExp(`var\\s+${name}\\s*=\\s*\\[\\]string\\{([\\s\\S]*?)\\}`));
    assert.ok(m, `${name} found in Go API source`);
    return [...m[1].matchAll(/\b((?:setupstore|workorg)\.Err[A-Z]\w+)\.Error\(\)/g)].map(r => r[1]);
  };
  const statusMatch = setupApiGo.match(/func setupStatus\(err error\) int \{([\s\S]*?)\n\}/);
  assert.ok(statusMatch, "setupStatus found in internal/api/setup.go");
  const non422 = new Set([...statusMatch[1].matchAll(/errors\.Is\(err,\s*((?:setupstore|workorg)\.Err[A-Z]\w+)\)/g)].map(r => r[1]));
  const serverSyms = [...new Set([...extractList(setupApiGo, "setupErrorCodes"), ...extractList(workorgApiGo, "workOrganizationErrorCodes")])];
  const server422 = serverSyms.filter(sym => !non422.has(sym));
  assert.ok(server422.length >= 25, `expected at least 25 server 422 codes, found ${server422.length}`);
  for (const sym of server422) {
    const code = allErrs.get(sym);
    assert.ok(code, `error string defined for ${sym}`);
    assert.equal(setupOutcome(422, code), "refused", `setup/workorg 422 ${sym} (${code}) must map to refused`);
  }
});

test("workspace suggestions are optional, unique and bounded", () => {
  const value = setup();
  assert.equal(validateSetup(value), value);
  for (const roots of [[], ["/dev"], Array.from({ length: 6 }, (_, i) => "/" + i)]) {
    value.setup.workspace.suggestedRoots = roots;
    assert.equal(validateSetup(value), value);
  }
  for (const roots of [null, "folder", [""], [1], ["/dev", "/dev"], Array.from({ length: 7 }, (_, i) => "/" + i)]) {
    value.setup.workspace.suggestedRoots = roots;
    assert.throws(() => validateSetup(value));
  }
});

test("codes of skipped and omitted folders are counted in plain words, and an unknown code keeps its name", () => {
  assert.equal(skipReasons([]), "");
  assert.equal(skipReasons([{ reason: "record-absent" }, { reason: "already-bound" }, { reason: "record-absent" }, { reason: "a-later-code" }]), "Skipped: 2 not in the project list, 1 already added, 1 a-later-code.");
  assert.equal(omittedWords({ symlink: 2 }), "2 symbolic links");
  assert.deepEqual([sourceName("bundled"), sourceName(undefined), storeWords("oversize"), storeWords("constructor")], ["found by AID", "unknown", "it is larger than AID reads", "constructor"]);
});
