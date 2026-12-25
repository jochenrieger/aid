#!/usr/bin/env node
// Maps changed paths to the checks that can detect a defect in them.
// docs/TESTING.md is the contract; scripts/verify.sh runs the plan printed here.
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";

export const MODULE = "github.com/jochenrieger/aid";

// A broad Go selection or a browser run beyond the layout area competes with
// other checkouts on the same machine, so it takes the shared lock in verify.sh.
const HEAVY_PACKAGE_COUNT = 6;
const PORTABLE = ["internal/platform", "internal/artifactscan", "internal/catalogue"];
const DARWIN_NOCGO = ["internal/production"];
const FULL_PATHS = new Set([
  "go.mod", "go.sum", "Makefile", "package.json", "package-lock.json",
  "scripts/go.sh", "scripts/verify.sh", "scripts/with-lock.sh", "scripts/select-checks.mjs",
]);
// Tests that build and run another package's binary. The import graph cannot
// see that, and neither can Go's test cache, so these run uncached.
export const HIDDEN_DEPENDENCIES = [{ dependent: "cmd/aid", on: "cmd/dashboard" }];

const TARGETS = "aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows"
  + "|386|amd64|arm|arm64|loong64|mips|mips64|mips64le|mipsle|ppc64|ppc64le|riscv64|s390x|wasm";
const TARGET_FILE = new RegExp(`_(${TARGETS})(_test)?\\.go$`);
// The plan is a line protocol read by a shell, which splits it on spaces. A
// path outside this set selects everything instead of being printed.
const SAFE_PATH = /^[A-Za-z0-9._][A-Za-z0-9._/+@=,-]*$/;
const IMAGE = /\.(png|jpe?g|gif|svg|webp|ico)$/;

const under = (file, dir) => file === dir || file.startsWith(`${dir}/`);
const printable = text => String(text).replace(/[^\x20-\x7e]/g, "?");

export function hasBuildConstraint(file, source = "") {
  return TARGET_FILE.test(file) || /^\/\/go:build /m.test(source);
}

// The browser suite runs by area. The layout area takes seconds, so a change
// to the client runs it without being asked.
const QUICK_AREA = "layout";
const AREA_OF_TEST = {
  "directory-renderer.mjs": "renderer",
  "layout-smoke.mjs": QUICK_AREA,
  "work-shell.mjs": "work",
  "work-thumbnails.mjs": "thumbnails",
  "shell-services-artifacts.mjs": "shell",
  "session-restart.mjs": "session",
  "artifacts-triage.mjs": "triage",
};

const NATIVE_DRIVERS = {
  "setup-onboarding-native.mjs": "TestSetupBundledOnboardingBrowser in ./internal/api (AID_TEST_SETUP_ONBOARDING=1 and a prepared bundle)",
  "artifacts-native.mjs": "TestArtifactsNativeBrowser in ./internal/api (AID_TEST_ARTIFACT_BROWSER=1 and AID_TEST_ARTIFACT_BINARY)",
};

// Folds `go list -test` rows into real packages. A package's dependencies
// include those of its internal and external tests, so a helper imported only
// by a test still selects that test.
export function foldPackages(rows) {
  const strip = name => name.replace(/ \[.*\]$/, "");
  const packages = new Map();
  for (const row of rows) {
    // Rows are "p", "p [p.test]", "p_test [p.test]" and the test binary "p.test".
    const bare = strip(row.importPath).replace(/\.test$/, "");
    const importPath = bare !== row.importPath && bare.endsWith("_test") ? bare.slice(0, -"_test".length) : bare;
    if (!importPath.startsWith(MODULE)) continue;
    let entry = packages.get(importPath);
    if (!entry) packages.set(importPath, entry = { importPath, dir: row.dir, embed: new Set(), testEmbed: new Set(), deps: new Set() });
    for (const file of row.embed ?? []) entry.embed.add(file);
    for (const file of row.testEmbed ?? []) entry.testEmbed.add(file);
    for (const dep of row.deps ?? []) {
      const name = strip(dep);
      if (name.startsWith(MODULE) && name !== importPath) entry.deps.add(name);
    }
  }
  return [...packages.values()];
}

// The packages whose tests reach `on` only by building it, with what they reach.
function hidden(packages) {
  const byDir = new Map(packages.map(item => [item.dir, item]));
  return HIDDEN_DEPENDENCIES.flatMap(({ dependent, on }) => {
    const from = byDir.get(dependent), to = byDir.get(on);
    return from && to ? [{ importPath: from.importPath, reaches: new Set([to.importPath, ...to.deps]) }] : [];
  });
}

// files: [{ path, deleted, constrained }] with repository-relative POSIX paths.
// graph: () => folded packages with repository-relative dirs; called only when
//        a Go rule matched. It may throw.
// exists: path => boolean, for the working tree.
export function select({ files, graph, exists = () => true, browser = false }) {
  const steps = new Map(), notes = [], full = [];
  const add = (id, ...args) => {
    if (!steps.has(id)) steps.set(id, new Set());
    for (const arg of args) steps.get(id).add(arg);
  };
  const owned = new Set(), production = new Set();
  const areas = new Set();
  let packages = null, cross = false, staticChange = false, wholeSuite = false, documents = 0;
  const load = () => {
    if (packages) return packages;
    try { packages = graph(); }
    catch (error) { packages = []; full.push(`the Go package graph is unavailable (${printable(String(error.message ?? error).split("\n")[0])})`); }
    return packages;
  };
  const exact = dir => load().find(item => item.dir === dir) ?? null;
  const nearest = file => {
    let best = null;
    for (const item of load()) if (under(file, item.dir) && (!best || item.dir.length > best.dir.length)) best = item;
    return best;
  };
  const document = file => {
    documents++;
    add("docs");
    if (file === "README.md") add("readme-table");
  };

  if (files.length === 0) return { docsOnly: false, empty: true, full: null, heavy: false, steps: [], notes: [] };

  for (const { path: file, deleted = false, constrained = false } of files) {
    const name = path.posix.basename(file);
    if (!SAFE_PATH.test(file)) { full.push("a changed path has characters the gate does not accept"); continue; }
    if (FULL_PATHS.has(file)) { full.push(`${file} changes the build or the gate itself`); continue; }

    // Go sources come first: a Go file is code wherever it lies.
    if (name.endsWith(".go")) {
      const item = exact(path.posix.dirname(file));
      if (!item) { full.push(`${file} belongs to no Go package on this platform`); continue; }
      if (name.endsWith("_test.go")) { owned.add(item.importPath); continue; }
      production.add(item.importPath);
      if (constrained || deleted || file.startsWith("cmd/")) cross = true;
      continue;
    }
    if (file.startsWith(".github/")) {
      notes.push(`${file}: workflows run only in CI; check the pull request's jobs, and dispatch ci.yml when the macOS job changed`);
      continue;
    }
    if (file.startsWith("scripts/")) {
      const stem = name.replace(/(\.test)?\.(mjs|sh)$/, "");
      if (name === "test-work-browser.mjs") { wholeSuite = true; add("js-syntax"); continue; }
      if (!deleted && stem !== name && exists(`scripts/${stem}.test.mjs`)) {
        add("script-test", `scripts/${stem}.test.mjs`);
        if (name.endsWith(".mjs")) add("js-syntax");
        if (stem === "check-docs") add("docs");
        continue;
      }
      full.push(`${file} has no test of its own`);
      continue;
    }
    if (file.startsWith("internal/web/tests/browser/")) {
      if (NATIVE_DRIVERS[name]) notes.push(`${file}: the browser suite does not run this driver; run ${NATIVE_DRIVERS[name]}, see docs/TESTING.md`);
      else if (AREA_OF_TEST[name]) areas.add(AREA_OF_TEST[name]);
      else wholeSuite = true;
      continue;
    }
    if (file.startsWith("internal/web/tests/history-vectors/") && name.endsWith(".json")) { owned.add(`${MODULE}/internal/collect`); continue; }
    if (path.posix.dirname(file) === "internal/web/tests" && /\.(mjs|json)$/.test(name)) {
      // The web unit tests run for every code change. Go tests in the package
      // read the shaped JSON fixtures.
      if (name.endsWith(".json")) owned.add(`${MODULE}/internal/web`);
      continue;
    }
    if (file.startsWith("internal/web/static/")) {
      staticChange = true;
      // A stylesheet or image cannot change what a Go test outside the
      // embedding package observes. Everything else embedded here can.
      if (name.endsWith(".css") || IMAGE.test(name)) owned.add(`${MODULE}/internal/web`);
      else { production.add(`${MODULE}/internal/web`); if (name.endsWith(".js")) add("js-syntax"); }
      continue;
    }
    if (file.startsWith("api/") && /\.(ya?ml|json)$/.test(name)) { owned.add(`${MODULE}/internal/api`); continue; }

    // The docs checker follows Git's ignore rules, so they can change its result.
    if (file === ".gitignore") { add("docs"); continue; }
    // Prose and other tracked files outside the code are documentation.
    if (file === "LICENSE" || (file.startsWith("docs/") && (name.endsWith(".md") || IMAGE.test(name))) || (!file.includes("/") && name.endsWith(".md"))) {
      document(file);
      continue;
    }
    // Anything else belongs to the nearest package: a file it embeds is
    // code, test data is its tests', prose next to code is documentation.
    const item = nearest(file);
    if (item) {
      const relative = file.slice(item.dir.length + 1);
      if (item.embed.has(relative)) { production.add(item.importPath); continue; }
      if (item.testEmbed.has(relative) || file.includes("/testdata/")) { owned.add(item.importPath); continue; }
      // A deleted file can no longer be looked up; it may have been embedded.
      if (deleted) { production.add(item.importPath); continue; }
    }
    if (name.endsWith(".md")) { document(file); continue; }
    full.push(`${file} matches no selection rule`);
  }

  const docsOnly = documents === files.length;
  if (!docsOnly) add("web-unit");
  add("whitespace");

  const tested = new Set([...owned, ...production]), fresh = new Set();
  if (production.size > 0) {
    for (const item of load()) {
      if ([...production].some(changed => item.deps.has(changed))) tested.add(item.importPath);
    }
    for (const item of hidden(load())) {
      if ([...production].some(changed => item.reaches.has(changed))) { fresh.add(item.importPath); tested.delete(item.importPath); }
    }
  }
  const relative = names => [...names].sort().map(name => `./${name.slice(MODULE.length + 1)}`);
  if (tested.size + fresh.size > 0) {
    const all = relative([...tested, ...fresh]);
    add("go-vet", ...all);
    if (tested.size > 0) add("go-race", ...relative(tested));
    if (fresh.size > 0) add("go-race-fresh", ...relative(fresh));
    const portable = all.filter(dir => PORTABLE.some(root => under(dir.slice(2), root)));
    if (portable.length > 0) add("go-nocgo", ...portable);
    if (all.some(dir => DARWIN_NOCGO.includes(dir.slice(2)))) add("go-nocgo-darwin");
  }
  if (cross) add("cross-build");

  if (staticChange) areas.add(QUICK_AREA);
  if (browser) wholeSuite = true;
  if (wholeSuite) add("browser");
  else if (areas.size > 0) add("browser", ...[...areas].sort());
  if (staticChange && !browser) notes.push("look at the changed page in a fixture; add --browser to run the whole browser suite");
  const slowBrowser = wholeSuite || [...areas].some(area => area !== QUICK_AREA);

  const order = ["whitespace", "docs", "readme-table", "js-syntax", "web-unit", "script-test", "go-vet", "go-race", "go-race-fresh", "go-nocgo", "go-nocgo-darwin", "cross-build", "browser"];
  const plan = order.filter(id => steps.has(id)).map(id => ({ id, args: [...steps.get(id)] }));
  const reason = full.length > 0 ? [...new Set(full)].join("; ") : null;
  return {
    docsOnly: docsOnly && !reason,
    empty: false,
    full: reason,
    heavy: Boolean(reason) || tested.size + fresh.size > HEAVY_PACKAGE_COUNT || slowBrowser,
    steps: plan,
    notes,
  };
}

// One decision per line, in printable ASCII.
export function render(plan, scope) {
  const lines = [`scope ${scope}`, `class ${plan.heavy ? "heavy" : "light"}`];
  if (plan.empty) lines.push("empty");
  if (plan.docsOnly) lines.push("docs-only");
  if (plan.full) lines.push(`full ${plan.full}`);
  else for (const step of plan.steps) lines.push(["step", step.id, ...step.args].join(" "));
  for (const note of plan.notes) lines.push(`note ${note}`);
  return `${lines.map(printable).join("\n")}\n`;
}

function git(root, ...args) {
  const result = spawnSync("git", args, { cwd: root, encoding: "utf8", maxBuffer: 64 * 1024 * 1024 });
  if (result.status !== 0) throw new Error(`git ${args[0]} failed: ${result.stderr.trim()}`);
  return result.stdout;
}

export function changedFiles(root) {
  const names = new Set([
    ...git(root, "diff", "--name-only", "--no-renames", "-z", "HEAD", "--").split("\0"),
    ...git(root, "ls-files", "--others", "--exclude-standard", "-z").split("\0"),
  ]);
  names.delete("");
  return [...names].sort().map(file => {
    const absolute = path.join(root, file);
    const deleted = !existsSync(absolute);
    const constrained = file.endsWith(".go") && hasBuildConstraint(file, deleted ? "" : readFileSync(absolute, "utf8").slice(0, 4096));
    return { path: file, deleted, constrained };
  });
}

// `go list -e` still lists a package that does not compile, so a broken file
// fails in its own test step instead of selecting everything.
export function goGraph(root) {
  const format = "{{.ImportPath}}\t{{.Dir}}\t{{join .EmbedFiles \",\"}}\t{{join .TestEmbedFiles \",\"}},{{join .XTestEmbedFiles \",\"}}\t{{join .Deps \",\"}}";
  const result = spawnSync(path.join(root, "scripts/go.sh"), ["list", "-e", "-test", "-f", format, "./..."], { cwd: root, encoding: "utf8", maxBuffer: 64 * 1024 * 1024 });
  if (result.status !== 0) throw new Error(result.stderr.trim() || "go list failed");
  const list = text => text.split(",").filter(Boolean);
  const rows = result.stdout.split("\n").filter(Boolean).map(line => {
    const [importPath, dir, embed, testEmbed, deps] = line.split("\t");
    return { importPath, dir: path.relative(root, dir).split(path.sep).join("/"), embed: list(embed), testEmbed: list(testEmbed), deps: list(deps) };
  });
  return foldPackages(rows);
}

function main(argv) {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
  if (argv.length === 1 && argv[0] === "--uncached") {
    process.stdout.write(`${HIDDEN_DEPENDENCIES.map(({ dependent }) => `./${dependent}`).join(" ")}\n`);
    return 0;
  }
  const browser = argv.length === 1 && argv[0] === "--browser";
  if (argv.length > 0 && !browser) { console.error(`unknown option: ${printable(argv[0])}`); return 2; }
  const scope = "working tree against HEAD";
  let files;
  try { files = changedFiles(root); }
  catch (error) {
    process.stdout.write(render({ heavy: true, full: `the changed files could not be determined (${printable(error.message.split("\n")[0])})`, steps: [], notes: [] }, scope));
    return 0;
  }
  const plan = select({ files, graph: () => goGraph(root), exists: file => existsSync(path.join(root, file)), browser });
  process.stdout.write(render(plan, `${scope}, ${files.length} file(s)`));
  return 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) process.exit(main(process.argv.slice(2)));
