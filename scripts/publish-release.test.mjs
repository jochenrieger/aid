import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, mkdir, writeFile, readFile, readdir, rm, copyFile, chmod, realpath } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { spawnSync } from "node:child_process";

const scripts = fileURLToPath(new URL(".", import.meta.url));
// No host Git configuration, hooks or identity reaches these repositories.
const env = { PATH: process.env.PATH, HOME: "/nonexistent", TMPDIR: tmpdir(), GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" };

function git(cwd, ...args) {
  const result = spawnSync("git", args, { cwd, env, encoding: "utf8" });
  assert.equal(result.status, 0, `git ${args.join(" ")}: ${result.stderr}`);
  return result.stdout.trim();
}

async function repository(root, name, files) {
  const origin = join(root, `${name}.git`), checkout = join(root, name);
  git(root, "init", "--quiet", "--bare", "-b", "main", origin);
  git(root, "init", "--quiet", "-b", "main", checkout);
  git(checkout, "config", "user.name", `Synthetic ${name}`);
  git(checkout, "config", "user.email", `${name}@example.invalid`);
  git(checkout, "remote", "add", "origin", origin);
  for (const [file, content] of Object.entries(files)) {
    await mkdir(join(checkout, file, ".."), { recursive: true });
    await writeFile(join(checkout, file), content);
  }
  return { origin, checkout };
}

function commitAndPush(checkout, message) {
  git(checkout, "add", "--all", "--force");
  git(checkout, "commit", "--quiet", "-m", message);
  git(checkout, "push", "--quiet", "origin", "main");
}

async function fixture(t) {
  const root = await realpath(await mkdtemp(join(tmpdir(), "aid-publish-test-")));
  t.after(() => rm(root, { recursive: true, force: true }));
  const dev = await repository(root, "dev", {
    "README.md": "# New\n", "added file.txt": "added\n", ".gitignore": "*.local\n", "tracked.local": "tracked although ignored\n",
    "internal/model/model.go": 'package model\n\nconst CollectorVersion = "1.2.3"\n'
  });
  await mkdir(join(dev.checkout, "scripts"));
  for (const name of ["publish-release.sh", "check-docs.mjs"]) await copyFile(join(scripts, name), join(dev.checkout, "scripts", name));
  await chmod(join(dev.checkout, "scripts/publish-release.sh"), 0o755);
  commitAndPush(dev.checkout, "development");
  const pub = await repository(root, "public", { "README.md": "# Old\n", "removed.txt": "removed\n", ".gitignore": "*.local\n" });
  commitAndPush(pub.checkout, "first release");
  const run = (...args) => {
    const result = spawnSync(join(dev.checkout, "scripts/publish-release.sh"), args, { cwd: root, env, encoding: "utf8" });
    return { code: result.status, out: result.stdout, err: result.stderr };
  };
  const release = (...extra) => run("--target", pub.checkout, "--version", "v1.2.3-rc.1", "--summary", "Synthetic summary", ...extra);
  const pushOnly = () => run("--target", pub.checkout, "--version", "v1.2.3-rc.1", "--push");
  const state = async () => ({
    local: git(pub.checkout, "for-each-ref"), remote: git(pub.origin, "for-each-ref"), status: git(pub.checkout, "status", "--porcelain", "--ignored"),
    files: (await readdir(pub.checkout)).sort(), readme: await readFile(join(pub.checkout, "README.md"), "utf8")
  });
  return { root, dev, pub, run, release, pushOnly, state };
}

test("the default is a dry run that reports the release and changes nothing", async t => {
  const f = await fixture(t);
  const before = await f.state();
  const result = f.release();
  assert.equal(result.code, 0, result.err);
  assert.match(result.out, /Release v1\.2\.3-rc\.1: Synthetic summary/);
  for (const name of ["README.md", "added file.txt", "removed.txt", "tracked.local"]) assert.ok(result.out.includes(`\n  ${name}\n`), name);
  assert.match(result.out, /Dry run\. Nothing was changed/);
  assert.deepEqual(await f.state(), before);
});

test("apply commits and tags the exact source tree locally, and push alone publishes it", async t => {
  const f = await fixture(t);
  const before = await f.state(), first = git(f.pub.checkout, "rev-parse", "HEAD");
  assert.match(f.pushOnly().err, /run --apply first/);
  const applied = f.release("--apply");
  assert.equal(applied.code, 0, applied.err);
  assert.equal(git(f.pub.checkout, "rev-parse", "HEAD^{tree}"), git(f.dev.checkout, "rev-parse", "HEAD^{tree}"));
  assert.equal(git(f.pub.checkout, "rev-parse", "HEAD^"), first);
  assert.equal(git(f.pub.checkout, "log", "-1", "--format=%an|%ae|%cn|%ce|%B"), "Synthetic dev|dev@example.invalid|Synthetic dev|dev@example.invalid|Release v1.2.3-rc.1: Synthetic summary");
  assert.equal(git(f.pub.checkout, "cat-file", "-t", "v1.2.3-rc.1"), "tag");
  assert.equal(git(f.pub.checkout, "status", "--porcelain"), "");
  assert.equal((await f.state()).remote, before.remote, "apply must not push");
  const pushed = f.pushOnly();
  assert.equal(pushed.code, 0, pushed.err);
  assert.equal(git(f.pub.origin, "rev-parse", "main"), git(f.pub.checkout, "rev-parse", "HEAD"));
  assert.equal(git(f.pub.origin, "rev-parse", "v1.2.3-rc.1^{commit}"), git(f.pub.checkout, "rev-parse", "HEAD"));
  assert.match(f.release().err, /already exists on the target origin/);
  // The final release may carry the same files as its last candidate.
  const final = f.run("--target", f.pub.checkout, "--version", "v1.2.3", "--summary", "Final", "--apply", "--push");
  assert.equal(final.code, 0, final.err);
  assert.equal(git(f.pub.origin, "rev-list", "--count", "v1.2.3"), "3");
});

test("push alone refuses a target that moved on or whose origin diverged", async t => {
  const f = await fixture(t);
  assert.equal(f.release("--apply").code, 0);
  const other = join(f.root, "other");
  git(f.root, "clone", "--quiet", f.pub.origin, other);
  git(other, "config", "user.name", "Synthetic other");
  git(other, "config", "user.email", "other@example.invalid");
  await writeFile(join(other, "other.txt"), "other\n");
  commitAndPush(other, "concurrent");
  const remote = git(f.pub.origin, "for-each-ref");
  assert.match(f.pushOnly().err, /not exactly one release commit ahead/);
  git(f.pub.checkout, "commit", "--quiet", "--allow-empty", "-m", "later");
  assert.match(f.pushOnly().err, /not the target's current commit/);
  assert.equal(git(f.pub.origin, "for-each-ref"), remote);
});

test("unsafe source, target or version is refused before anything is written", async t => {
  const cases = {
    "untracked source file": [f => writeFile(join(f.dev.checkout, "stray.txt"), "stray"), /source checkout has uncommitted or untracked files/],
    "source branch": [f => git(f.dev.checkout, "switch", "--quiet", "-c", "topic"), /source checkout is on topic, not main/],
    "detached source": [f => git(f.dev.checkout, "switch", "--quiet", "--detach"), /source checkout is not on main/],
    "unpushed source": [f => git(f.dev.checkout, "commit", "--quiet", "--allow-empty", "-m", "unpushed"), /source main does not match origin\/main/],
    "dirty target": [f => writeFile(join(f.pub.checkout, "removed.txt"), "edited"), /target has uncommitted or untracked files/],
    "target branch": [f => git(f.pub.checkout, "switch", "--quiet", "-c", "topic"), /target is on topic, not main/],
    "unpushed target": [f => git(f.pub.checkout, "commit", "--quiet", "--allow-empty", "-m", "unpushed"), /target main does not match its origin\/main/],
    "local tag": [f => git(f.pub.checkout, "tag", "v1.2.3-rc.1"), /already exists in the target/],
    "same origin": [f => git(f.pub.checkout, "remote", "set-url", "origin", f.dev.origin), /same origin/],
    "unreadable origin": [f => git(f.pub.checkout, "remote", "set-url", "origin", join(f.root, "missing.git")), /cannot read origin/],
    "broken docs": [async f => { await writeFile(join(f.dev.checkout, "README.md"), "[x](missing.md)\n"); commitAndPush(f.dev.checkout, "broken"); }, /documentation check failed/]
  };
  for (const [name, [arrange, message]] of Object.entries(cases)) await t.test(name, async t => {
    const f = await fixture(t);
    await arrange(f);
    const before = await f.state();
    const result = f.release("--apply", "--push");
    assert.equal(result.code, 1, result.out);
    assert.match(result.err, message);
    assert.deepEqual(await f.state(), before);
  });
});

test("arguments are validated and the target must be a separate checkout", async t => {
  const f = await fixture(t);
  const target = ["--target", f.pub.checkout], summary = ["--summary", "s"];
  for (const args of [[], target, [...target, ...summary], [...target, "--version", "v1.2.3"], [...target, "--version", "v1.2.3", "--apply", "--push"],
    ...["1.2.3", "v1.2", "v1.2.3-", "-f", "v1.2.3\nv1.2.3"].map(version => [...target, ...summary, "--version", version]),
    [...target, ...summary, "--version", "v1.2.3", "--force"], ["--target"]]) assert.equal(f.run(...args).code, 2, args.join(" "));
  assert.match(f.run(...target, ...summary, "--version", "v2.0.0").err, /does not match the application version 1\.2\.3/);
  for (const [directory, message] of [[f.dev.checkout, /outside the source checkout/], [join(f.dev.checkout, "scripts"), /outside the source checkout/],
    [f.root, /must not contain the source checkout/], [join(f.root, "absent"), /not a directory/], [join(f.pub.checkout, ".git"), /not a Git checkout/]]) {
    const result = f.run("--target", directory, ...summary, "--version", "v1.2.3", "--apply");
    assert.equal(result.code, 1, directory);
    assert.match(result.err, message);
  }
});

test("an origin that could send the release elsewhere is refused", async t => {
  const f = await fixture(t);
  const before = await f.state();
  // The same repository under another spelling of its address.
  const twin = join(f.root, "twin");
  git(f.root, "clone", "--quiet", `${f.dev.origin}/`, twin);
  const sameOrigin = f.run("--target", twin, "--version", "v1.2.3", "--summary", "Twin", "--apply", "--push");
  assert.match(sameOrigin.err, /same origin/);
  // A clone of the source's origin under an address that does not compare equal.
  const alias = join(f.root, "alias.git"), aliased = join(f.root, "aliased");
  git(f.root, "clone", "--quiet", "--bare", f.dev.origin, alias);
  git(f.root, "clone", "--quiet", alias, aliased);
  assert.match(f.run("--target", aliased, "--version", "v1.2.3", "--summary", "Alias", "--apply", "--push").err, /not a separate public repository/);
  assert.equal(git(alias, "for-each-ref"), git(f.dev.origin, "for-each-ref"));
  // A push address that differs from the one the checks read.
  git(f.pub.checkout, "config", "remote.origin.pushurl", f.dev.origin);
  assert.match(f.release("--apply", "--push").err, /pushes to a different address/);
  git(f.pub.checkout, "config", "--unset", "remote.origin.pushurl");
  // More than one push address.
  git(f.pub.checkout, "remote", "set-url", "--add", "--push", "origin", f.pub.origin);
  git(f.pub.checkout, "remote", "set-url", "--add", "--push", "origin", f.dev.origin);
  assert.match(f.release("--apply", "--push").err, /more than one address/);
  git(f.pub.checkout, "config", "--unset-all", "remote.origin.pushurl");
  assert.deepEqual(await f.state(), before);
  assert.equal(git(f.dev.origin, "rev-parse", "main"), git(f.dev.checkout, "rev-parse", "HEAD"));
});

test("a target path that looks like an option, or the root, is treated as a path", async t => {
  const f = await fixture(t);
  await mkdir(join(f.root, "-P"));
  const dashed = f.run("--target", "-P", "--version", "v1.2.3", "--summary", "Dash", "--apply");
  assert.match(dashed.err, /target is not a Git checkout/);
  await mkdir(join(f.root, "-"));
  assert.match(f.run("--target", "-", "--version", "v1.2.3", "--summary", "Dash", "--apply").err, /target is not a Git checkout/);
  assert.match(f.run("--target", "/", "--version", "v1.2.3", "--summary", "Root", "--apply").err, /must not be the file system root/);
});

test("only the release reaches the target and its origin", async t => {
  const f = await fixture(t);
  // Ignored, untracked files stay in the source; ignored files in the target go.
  await writeFile(join(f.dev.checkout, "private.local"), "private\n");
  await writeFile(join(f.pub.checkout, "stale.local"), "stale\n");
  // A user setting that would add other local tags to a push.
  git(f.pub.checkout, "config", "push.followTags", "true");
  git(f.pub.checkout, "-c", "user.name=Synthetic", "-c", "user.email=s@example.invalid", "tag", "-a", "v0.0.1-stray", "-m", "stray");
  const result = f.release("--apply", "--push");
  assert.equal(result.code, 0, result.err);
  const files = (await readdir(f.pub.checkout)).sort();
  assert.ok(!files.includes("private.local") && !files.includes("stale.local"), files.join(" "));
  assert.equal(git(f.pub.checkout, "ls-files", "private.local"), "");
  assert.equal(git(f.pub.origin, "tag", "--list"), "v1.2.3-rc.1");
});

test("push alone refuses a merge commit, and an empty identity stops before any change", async t => {
  const f = await fixture(t);
  git(f.dev.checkout, "config", "user.name", "   ");
  const before = await f.state();
  assert.match(f.release("--apply").err, /empty user\.name/);
  assert.deepEqual(await f.state(), before);
  git(f.dev.checkout, "config", "user.name", "Synthetic dev");
  assert.equal(f.release("--apply").code, 0);
  const id = ["-c", "user.name=Synthetic", "-c", "user.email=s@example.invalid"];
  const tree = git(f.pub.checkout, "rev-parse", "HEAD^{tree}"), first = git(f.pub.checkout, "rev-parse", "HEAD^");
  const side = git(f.pub.checkout, ...id, "commit-tree", tree, "-m", "unrelated history");
  const merge = git(f.pub.checkout, ...id, "commit-tree", tree, "-p", first, "-p", side, "-m", "merge");
  git(f.pub.checkout, "reset", "--quiet", "--hard", merge);
  git(f.pub.checkout, ...id, "tag", "--force", "-a", "v1.2.3-rc.1", "-m", "moved");
  const remote = git(f.pub.origin, "for-each-ref");
  assert.match(f.pushOnly().err, /not exactly one release commit ahead/);
  assert.equal(git(f.pub.origin, "for-each-ref"), remote);
});

test("a target behind its origin is refused", async t => {
  const f = await fixture(t);
  const other = join(f.root, "other");
  git(f.root, "clone", "--quiet", f.pub.origin, other);
  git(other, "config", "user.name", "Synthetic other");
  git(other, "config", "user.email", "other@example.invalid");
  await writeFile(join(other, "other.txt"), "other\n");
  commitAndPush(other, "concurrent");
  const before = await f.state();
  assert.match(f.release("--apply").err, /does not match its origin\/main/);
  assert.deepEqual(await f.state(), before);
});
