import test from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtemp, mkdir, realpath, rename, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { HIDDEN_DEPENDENCIES, MODULE, changedFiles, foldPackages, goGraph, hasBuildConstraint, render, select } from "./select-checks.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));

// Dependencies are transitive, as `go list` reports them.
const pkg = (dir, deps = [], { embed = [], testEmbed = [] } = {}) => ({
  importPath: `${MODULE}/${dir}`, dir, embed: new Set(embed), testEmbed: new Set(testEmbed), deps: new Set(deps.map(dep => `${MODULE}/${dep}`)),
});
const packages = [
  pkg("internal/model"),
  pkg("internal/names", ["internal/model"]),
  pkg("internal/platform", ["internal/model"]),
  pkg("internal/collect", ["internal/model"], { embed: ["help.md"], testEmbed: ["case.json"] }),
  pkg("internal/artifactscan", ["internal/model"], { embed: ["report.html"] }),
  pkg("internal/production", ["internal/model"]),
  pkg("internal/web", [], { embed: ["dev-reload.js", "static/work.css", "static/services-view.js"] }),
  pkg("internal/api", ["internal/web", "internal/model", "internal/collect"]),
  pkg("internal/verify", ["internal/web", "internal/api", "internal/model", "internal/collect"]),
  pkg("cmd/dashboard", ["internal/web", "internal/api", "internal/model", "internal/collect"]),
  pkg("cmd/aid", ["internal/model", "internal/production"]),
];
const graph = () => packages;
const noGraph = () => { throw new Error("the graph must not be loaded for this change"); };
const plan = (paths, options = {}) => select({
  files: paths.map(entry => typeof entry === "string" ? { path: entry } : entry),
  graph, exists: file => ["scripts/dev.test.mjs", "scripts/check-docs.test.mjs", "scripts/select-checks.test.mjs"].includes(file), ...options,
});
const ids = result => result.steps.map(step => step.id);
const args = (result, id) => result.steps.find(step => step.id === id)?.args ?? null;

test("a docs-only change runs the docs checks and nothing else", () => {
  const result = plan(["README.md", "docs/guides/work.md", "docs/images/work.png", "LICENSE"], { graph: noGraph });
  assert.deepEqual(ids(result), ["whitespace", "docs", "readme-table"]);
  assert.equal(result.docsOnly, true);
  assert.equal(result.heavy, false);
  assert.equal(result.full, null);
  assert.deepEqual(ids(plan(["docs/CI.md"], { graph: noGraph })), ["whitespace", "docs"]);
  assert.equal(plan(["internal/names/README.md", "tools/agent-artifacts/README.md"]).docsOnly, true, "prose next to code that nothing embeds");
  assert.equal(plan(["docs/CI.md", "internal/web/static/work.css"]).docsOnly, false);
  const ignore = plan([".gitignore"], { graph: noGraph });
  assert.ok(ids(ignore).includes("docs"), "the docs checker follows the ignore rules");
  assert.equal(ignore.docsOnly, false, "but an ignore rule is not documentation");
});

test("a stylesheet runs the embedding package and the quick layout area, and stays light", () => {
  const result = plan(["internal/web/static/work.css"]);
  assert.deepEqual(ids(result), ["whitespace", "web-unit", "go-vet", "go-race", "browser"]);
  assert.deepEqual(args(result, "go-race"), ["./internal/web"]);
  assert.deepEqual(args(result, "browser"), ["layout"]);
  assert.equal(result.heavy, false, "the layout area takes seconds and does not queue");
  assert.match(result.notes.join("\n"), /look at the changed page.*--browser/);

  const asked = plan(["internal/web/static/work.css"], { browser: true });
  assert.deepEqual(args(asked, "browser"), [], "the whole suite");
  assert.equal(asked.heavy, true);
  assert.deepEqual(args(plan(["internal/api/api.go"], { browser: true }), "browser"), [], "--browser is honoured for any change");
  assert.equal(args(plan(["internal/api/api.go"]), "browser"), null);
});

test("a script or markup change follows the package's dependents", () => {
  const result = plan(["internal/web/static/services-view.js"]);
  assert.deepEqual(ids(result), ["whitespace", "js-syntax", "web-unit", "go-vet", "go-race", "go-race-fresh", "browser"]);
  assert.equal(ids(plan(["internal/web/static/index.html"])).includes("js-syntax"), false, "the syntax check reads scripts only");
  assert.deepEqual(args(result, "go-race"), ["./cmd/dashboard", "./internal/api", "./internal/verify", "./internal/web"]);
  assert.equal(plan(["internal/web/static/readme.md"]).docsOnly, false, "anything else embedded with the client is code too");
});

test("an edited browser test runs its own area; a native driver is named instead", () => {
  const area = plan(["internal/web/tests/browser/artifacts-triage.mjs", "internal/web/tests/browser/work-shell.mjs"], { graph: noGraph });
  assert.deepEqual(args(area, "browser"), ["triage", "work"]);
  assert.equal(area.heavy, true);
  const quick = plan(["internal/web/tests/browser/layout-smoke.mjs"], { graph: noGraph });
  assert.deepEqual(args(quick, "browser"), ["layout"]);
  assert.equal(quick.heavy, false);
  for (const shared of ["internal/web/tests/browser/fixture-server.mjs", "scripts/test-work-browser.mjs"]) {
    assert.deepEqual(args(plan([shared], { graph: noGraph }), "browser"), [], `${shared} runs the whole suite`);
  }

  const native = plan(["internal/web/tests/browser/artifacts-native.mjs"], { graph: noGraph });
  assert.equal(ids(native).includes("browser"), false);
  assert.match(native.notes.join("\n"), /AID_TEST_ARTIFACT_BROWSER=1/);
});

test("a test file selects its own package; production code selects its dependents too", () => {
  assert.deepEqual(args(plan(["internal/model/model_test.go"]), "go-race"), ["./internal/model"]);

  const leaf = plan(["internal/production/host.go"]);
  assert.deepEqual(args(leaf, "go-race"), ["./cmd/aid", "./internal/production"]);
  assert.deepEqual(ids(leaf).filter(id => id === "go-nocgo-darwin"), ["go-nocgo-darwin"]);
  assert.equal(args(leaf, "cross-build"), null);
  assert.equal(leaf.heavy, false);

  const broad = plan(["internal/model/model.go"]);
  assert.equal(args(broad, "go-vet").length, 10);
  assert.equal(broad.heavy, true, "more than six packages competes with other checkouts");
  assert.deepEqual(args(broad, "go-nocgo"), ["./internal/artifactscan", "./internal/platform"]);
});

test("a test that builds another command runs uncached when that command changes", () => {
  assert.deepEqual(HIDDEN_DEPENDENCIES, [{ dependent: "cmd/aid", on: "cmd/dashboard" }]);
  const command = plan(["cmd/dashboard/main.go"]);
  assert.deepEqual(args(command, "go-race"), ["./cmd/dashboard"]);
  assert.deepEqual(args(command, "go-race-fresh"), ["./cmd/aid"]);
  assert.deepEqual(args(command, "go-vet"), ["./cmd/aid", "./cmd/dashboard"]);
  assert.deepEqual(args(plan(["internal/collect/store.go"]), "go-race-fresh"), ["./cmd/aid"], "what the command links counts too");
  assert.equal(args(plan(["internal/production/host.go"]), "go-race-fresh"), null, "an imported change needs no uncached run");
  assert.equal(args(plan(["cmd/dashboard/main_test.go"]), "go-race-fresh"), null, "a test file changes no binary");
});

test("build constraints and commands add the cross-builds", () => {
  assert.ok(args(plan([{ path: "internal/platform/inspect_windows.go", constrained: true }]), "cross-build"));
  assert.ok(args(plan(["cmd/aid/main.go"]), "cross-build"));
  assert.ok(args(plan([{ path: "internal/collect/old.go", deleted: true }]), "cross-build"));
  assert.equal(args(plan([{ path: "internal/platform/inspect_windows_test.go", constrained: true }]), "cross-build"), null);

  assert.equal(hasBuildConstraint("internal/platform/inspect_windows.go"), true);
  assert.equal(hasBuildConstraint("internal/platform/files_linux_amd64_test.go"), true);
  assert.equal(hasBuildConstraint("internal/platform/inspect.go", "//go:build darwin && cgo\n\npackage platform\n"), true);
  assert.equal(hasBuildConstraint("internal/platform/inspect.go", "package platform\n// not a //go:build line\n"), false);
  assert.equal(hasBuildConstraint("internal/model/windows.go"), false);
});

test("embedded files count as production code, test data as tests", () => {
  assert.deepEqual(args(plan(["internal/artifactscan/report.html"]), "go-race"), ["./internal/artifactscan"]);
  assert.deepEqual(args(plan(["internal/web/dev-reload.js"]), "go-race"), ["./cmd/dashboard", "./internal/api", "./internal/verify", "./internal/web"]);
  const prose = plan(["internal/collect/help.md"]);
  assert.equal(prose.docsOnly, false, "an embedded Markdown file is code");
  assert.deepEqual(args(prose, "go-race"), ["./cmd/dashboard", "./internal/api", "./internal/collect", "./internal/verify"]);
  assert.deepEqual(args(plan(["internal/collect/case.json"]), "go-race"), ["./internal/collect"]);
  assert.deepEqual(args(plan(["internal/names/testdata/name-vectors.json"]), "go-race"), ["./internal/names"]);
  assert.deepEqual(args(plan([{ path: "internal/names/gone.json", deleted: true }]), "go-race"), ["./internal/names"], "a deleted file may have been embedded");
});

test("inputs read across the language boundary select their readers", () => {
  assert.deepEqual(args(plan(["internal/web/tests/history-vectors/gap.json"], { graph: noGraph }), "go-race"), ["./internal/collect"]);
  assert.deepEqual(args(plan(["api/openapi.yaml"], { graph: noGraph }), "go-race"), ["./internal/api"]);
  assert.deepEqual(args(plan(["internal/web/tests/live-shaped.json"], { graph: noGraph }), "go-race"), ["./internal/web"]);
  assert.deepEqual(ids(plan(["internal/web/tests/model.test.mjs"], { graph: noGraph })), ["whitespace", "web-unit"]);
  for (const file of ["internal/names/testdata/name-vectors.json", "internal/collect/store.go", "api/openapi.yaml"]) {
    assert.ok(ids(plan([file])).includes("web-unit"), `${file} runs the web unit tests`);
  }
});

test("scripts run their own test; scripts without one and gate files select everything", () => {
  const dev = plan(["scripts/dev.sh", "scripts/dev.mjs"], { graph: noGraph });
  assert.deepEqual(args(dev, "script-test"), ["scripts/dev.test.mjs"]);
  assert.equal(dev.full, null);
  assert.deepEqual(ids(plan(["scripts/check-docs.mjs"], { graph: noGraph })), ["whitespace", "docs", "js-syntax", "web-unit", "script-test"]);
  assert.deepEqual(args(plan(["scripts/select-checks.test.mjs"], { graph: noGraph }), "script-test"), ["scripts/select-checks.test.mjs"]);

  for (const file of ["go.mod", "go.sum", "Makefile", "package.json", "scripts/verify.sh", "scripts/go.sh", "scripts/select-checks.mjs", "scripts/with-lock.sh", "scripts/production.sh", ".gitattributes"]) {
    const result = plan([file]);
    assert.ok(result.full, `${file} selects everything`);
    assert.equal(result.heavy, true);
  }
});

test("a workflow change is light and says where it is verified", () => {
  const result = plan([".github/workflows/ci.yml"], { graph: noGraph });
  assert.deepEqual(ids(result), ["whitespace", "web-unit"]);
  assert.equal(result.full, null);
  assert.match(result.notes.join("\n"), /workflows run only in CI/);
});

test("anything unresolved fails safe to everything", () => {
  assert.match(plan(["internal/removed/thing.go"]).full, /belongs to no Go package/);
  assert.match(plan(["internal/web/tests/helper.go"]).full, /belongs to no Go package/, "a Go file is never treated as a fixture");
  assert.match(plan(["docs/tool.go"]).full, /belongs to no Go package/, "a Go file is never treated as documentation");
  assert.match(plan(["notes/unknown.txt"]).full, /matches no selection rule/);
  assert.match(plan(["internal/collect/notes.txt"]).full, /matches no selection rule/);
  assert.match(plan(["docs/data.bin"]).full, /matches no selection rule/);
  assert.match(plan(["docs/with space.md"]).full, /characters the gate does not accept/, "the shell splits the plan on spaces");
  assert.match(plan(["internal/collect/store.go"], { graph: () => { throw new Error("go list failed"); } }).full, /package graph is unavailable/);
  assert.equal(plan(["docs/CI.md", "go.mod"]).docsOnly, false);
});

test("nothing changed selects nothing", () => {
  const result = plan([], { graph: noGraph });
  assert.equal(result.empty, true);
  assert.deepEqual(result.steps, []);
});

test("test variants fold into their package and carry test-only dependencies", () => {
  const name = suffix => `${MODULE}/${suffix}`;
  const folded = foldPackages([
    { importPath: name("internal/api"), dir: "internal/api", embed: [], testEmbed: ["fixture.json"], deps: [name("internal/model"), "net/http"] },
    { importPath: `${name("internal/api")} [${name("internal/api.test")}]`, dir: "internal/api", deps: [name("internal/model")] },
    { importPath: `${name("internal/api_test")} [${name("internal/api.test")}]`, dir: "internal/api", deps: [`${name("internal/api")} [${name("internal/api.test")}]`, name("internal/web")] },
    { importPath: name("internal/api.test"), dir: "internal/api", deps: [name("internal/platform/platformtest")] },
    { importPath: name("internal/platform/platformtest"), dir: "internal/platform/platformtest", deps: [] },
  ]);
  assert.deepEqual(folded.map(item => item.importPath), [name("internal/api"), name("internal/platform/platformtest")]);
  assert.deepEqual([...folded[0].deps].sort(), [name("internal/model"), name("internal/platform/platformtest"), name("internal/web")]);
  assert.deepEqual([...folded[0].testEmbed], ["fixture.json"]);
});

test("the plan prints one line per decision", () => {
  assert.equal(render(plan(["internal/web/static/work.css"]), "working tree against HEAD, 1 file(s)"), [
    "scope working tree against HEAD, 1 file(s)",
    "class light",
    "step whitespace",
    "step web-unit",
    "step go-vet ./internal/web",
    "step go-race ./internal/web",
    "step browser layout",
    "note look at the changed page in a fixture; add --browser to run the whole browser suite",
    "",
  ].join("\n"));
  assert.equal(render(plan(["go.mod"]), "x"), "scope x\nclass heavy\nfull go.mod changes the build or the gate itself\n");
  assert.match(render(plan(["docs/CI.md"]), "x"), /\ndocs-only\n/);
});

async function repository(t) {
  const dir = await realpath(await mkdtemp(join(tmpdir(), "aid-select-")));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const git = (...argv) => execFileSync("git", argv, {
    cwd: dir, encoding: "utf8",
    env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_SYSTEM: "/dev/null", GIT_AUTHOR_NAME: "t", GIT_AUTHOR_EMAIL: "t@example.invalid", GIT_COMMITTER_NAME: "t", GIT_COMMITTER_EMAIL: "t@example.invalid" },
  });
  const put = async (file, text) => { await mkdir(dirname(join(dir, file)), { recursive: true }); await writeFile(join(dir, file), text); };
  git("init", "-q", "-b", "main");
  await put(".gitignore", "ignored/\n");
  await put("Makefile", "all:\n");
  await put("docs/guide.md", "# Guide\n");
  await put("internal/web/static/work.css", "a{}\n");
  await put("internal/collect/store.go", "package collect\n");
  git("add", "-A"); git("commit", "-q", "-m", "base");
  return { dir, git, put };
}

test("each commit is selected on what it adds, not on the whole branch", async t => {
  const { dir, git, put } = await repository(t);
  await put("Makefile", "all: build\n");
  assert.ok(select({ files: changedFiles(dir), graph }).full, "the gate change selects everything");
  git("commit", "-q", "-am", "gate");

  await put("internal/web/static/work.css", "a{color:red}\n");
  const second = select({ files: changedFiles(dir), graph });
  assert.equal(second.full, null, "the next commit does not inherit it");
  assert.deepEqual(args(second, "go-race"), ["./internal/web"]);
  git("commit", "-q", "-am", "style");

  await put("docs/guide.md", "# Guide\n\nMore.\n");
  const third = select({ files: changedFiles(dir), graph: noGraph });
  assert.equal(third.docsOnly, true);
  assert.deepEqual(ids(third), ["whitespace", "docs"]);
});

test("renames, deletions, staged, untracked and ignored files are read from the working tree", async t => {
  const { dir, git, put } = await repository(t);
  await rename(join(dir, "docs/guide.md"), join(dir, "docs/manual.md"));
  await rm(join(dir, "internal/collect/store.go"));
  await put("internal/web/static/new.css", "b{}\n");
  await put("ignored/scratch.go", "package scratch\n");
  await put("internal/web/static/work.css", "a{color:red}\n");
  git("add", "internal/web/static/work.css");
  await put("internal/web/static/work.css", "a{color:blue}\n");

  const files = changedFiles(dir);
  assert.deepEqual(files.map(file => file.path), ["docs/guide.md", "docs/manual.md", "internal/collect/store.go", "internal/web/static/new.css", "internal/web/static/work.css"]);
  assert.deepEqual(files.filter(file => file.deleted).map(file => file.path), ["docs/guide.md", "internal/collect/store.go"]);
  assert.ok(args(select({ files, graph }), "cross-build"), "a deleted Go file is cross-built");
});

test("the real package graph links the embedded assets to their dependents", t => {
  // Skip only where there is no toolchain at all; a parsing fault must fail.
  try { execFileSync(join(root, "scripts/go.sh"), ["version"], { stdio: "ignore" }); }
  catch { t.skip("Go is not available"); return; }
  const real = goGraph(root);
  for (const { dependent, on } of HIDDEN_DEPENDENCIES) {
    assert.ok(real.some(item => item.dir === dependent) && real.some(item => item.dir === on), `${dependent} and ${on} exist`);
  }
  assert.equal(execFileSync(process.execPath, [join(root, "scripts/select-checks.mjs"), "--uncached"], { encoding: "utf8" }), "./cmd/aid\n");
  const web = real.find(item => item.dir === "internal/web");
  assert.ok(web.embed.has("static/dashboard.css"));
  const dependents = real.filter(item => item.deps.has(web.importPath)).map(item => item.dir);
  assert.ok(dependents.includes("internal/api"), "internal/api reaches internal/web through its tests");
  assert.ok(dependents.includes("cmd/dashboard"));
  assert.ok(real.every(item => !/[\[\]]|\.test$|_test$/.test(item.importPath)), "no synthetic test package survives folding");
});
