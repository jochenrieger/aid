import test from "node:test";
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { chmod, copyFile, mkdtemp, mkdir, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { setTimeout as delay } from "node:timers/promises";

const scripts = fileURLToPath(new URL(".", import.meta.url));
const withLock = join(scripts, "with-lock.sh");

// Collects a child's output and resolves when it exits.
function start(command, args, options = {}) {
  const child = spawn(command, args, { stdio: ["ignore", "pipe", "pipe"], ...options });
  let stdout = "", stderr = "";
  child.stdout.setEncoding("utf8").on("data", chunk => { stdout += chunk; });
  child.stderr.setEncoding("utf8").on("data", chunk => { stderr += chunk; });
  const done = new Promise(resolve => child.once("close", (code, signal) => resolve({ code, signal, stdout, stderr })));
  const seen = async pattern => {
    for (let waited = 0; waited < 10000; waited += 25) {
      if (pattern.test(stdout + stderr)) return true;
      await delay(25);
    }
    throw new Error(`timed out waiting for ${pattern}; saw: ${stdout + stderr}`);
  };
  return { child, done, seen };
}

// A shell loop that holds until the test creates the release file. It also
// ends when the test's directory is removed or after 30 seconds, so a failed
// test cannot leave a holder behind.
const untilReleased = release => `n=0; while [ ! -e "${release}" ] && [ -d "${dirname(release)}" ] && [ "$n" -lt 600 ]; do sleep 0.05; n=$((n + 1)); done`;

async function scratch(t, prefix) {
  const dir = await realpath(await mkdtemp(join(tmpdir(), prefix)));
  t.after(() => rm(dir, { recursive: true, force: true }));
  return dir;
}

test("a second run waits for the lock holder, names it, then runs", async t => {
  const dir = await scratch(t, "aid-lock-"), lock = join(dir, "nested", "verify.lock"), release = join(dir, "release"), began = join(dir, "began");
  const first = start(withLock, [lock, "sh", "-c", `echo holding; ${untilReleased(release)}; echo released`]);
  await first.seen(/holding/);
  const second = start(withLock, [lock, "sh", "-c", `: > "${began}"; echo second ran`]);
  await second.seen(/Another heavy verification holds the lock \(pid \d+ in .* since \d\d:\d\d:\d\d\)\. Waiting/);
  await delay(300);
  assert.equal(existsSync(began), false, "the waiter's command has not started while the lock is held");
  await writeFile(release, "");
  const [a, b] = await Promise.all([first.done, second.done]);
  assert.equal(a.code, 0);
  assert.match(a.stdout, /released/);
  assert.equal(b.code, 0);
  assert.match(b.stdout, /second ran/);
});

test("the command's exit status passes through, and a free lock does not wait", async t => {
  const dir = await scratch(t, "aid-lock-"), lock = join(dir, "verify.lock");
  // 75 is also what the lock tools return for a busy lock.
  for (const code of [0, 1, 75]) {
    const count = join(dir, `count-${code}`);
    const run = await start(withLock, [lock, "sh", "-c", `echo ran >> "${count}"; exit ${code}`]).done;
    assert.equal(run.code, code);
    assert.equal(run.stderr, "");
    assert.equal(readFileSync(count, "utf8"), "ran\n", `exit ${code} runs the command exactly once`);
  }
  assert.equal((await start(withLock, [lock]).done).code, 2, "a missing command is a usage error");
});

test("a killed holder frees the lock without any cleanup", async t => {
  const dir = await scratch(t, "aid-lock-"), lock = join(dir, "verify.lock");
  const holder = start(withLock, [lock, "sh", "-c", "echo holding; sleep 30"], { detached: true });
  await holder.seen(/holding/);
  process.kill(-holder.child.pid, "SIGKILL");
  await holder.done;
  const next = await start(withLock, [lock, "sh", "-c", "echo acquired"]).done;
  assert.equal(next.code, 0);
  assert.match(next.stdout, /acquired/);
  assert.equal(next.stderr, "");
});

// A scratch repository with the real gate scripts. Its Go wrapper does what
// the test tells it through files under .git, which never dirty the tree.
async function repository(t) {
  const dir = await scratch(t, "aid-verify-");
  const put = async (file, text) => { await mkdir(dirname(join(dir, file)), { recursive: true }); await writeFile(join(dir, file), text); };
  const git = (...args) => execFileSync("git", args, {
    cwd: dir, encoding: "utf8",
    env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_SYSTEM: "/dev/null", GIT_AUTHOR_NAME: "t", GIT_AUTHOR_EMAIL: "t@example.invalid", GIT_COMMITTER_NAME: "t", GIT_COMMITTER_EMAIL: "t@example.invalid" },
  });
  await mkdir(join(dir, "scripts"));
  for (const name of ["verify.sh", "with-lock.sh", "select-checks.mjs", "check-docs.mjs"]) {
    await copyFile(join(scripts, name), join(dir, "scripts", name));
  }
  await put("scripts/go.sh", [
    "#!/bin/sh",
    "# Fixture: fails unless .git/go-passes exists; can dirty the tree on request.",
    "[ ! -f .git/go-dirties ] || : > drift.txt",
    "[ -f .git/go-passes ] && exit 0",
    "echo 'go is not part of this fixture' >&2",
    "exit 9",
    "",
  ].join("\n"));
  await chmod(join(dir, "scripts/go.sh"), 0o755);
  await put("scripts/sample.test.mjs", "import test from 'node:test';\ntest('sample', () => {});\n");
  await put("internal/web/tests/sample.test.mjs", "import test from 'node:test';\ntest('sample', () => {});\n");
  await put("internal/web/static/app.js", "export const ready = true;\n");
  await put("package.json", JSON.stringify({ private: true, scripts: { "test:browser": "true" } }) + "\n");
  await put("Makefile", "build:\n");
  await put("README.md", "# Fixture\n\nSee the [guide](docs/guide.md).\n");
  await put("docs/guide.md", "# Guide\n");
  await put("internal/web/static/work.css", "a{}\n");
  git("init", "-q", "-b", "main");
  git("add", "-A");
  git("commit", "-q", "-m", "base");
  git("checkout", "-q", "-b", "work");
  const env = { ...process.env, AID_VERIFY_LOCK: join(dir, ".git", "test.lock"), AID_VERIFY_LOCKED: "" };
  const verify = args => start(join(dir, "scripts/verify.sh"), args, { cwd: dir, env });
  return { dir, git, put, verify };
}

test("a docs change runs only the docs checks and reports its gate line", async t => {
  const { put, verify } = await repository(t);
  await put("docs/guide.md", "# Guide\n\nMore.\n");
  const run = await verify(["--changed"]).done;
  assert.equal(run.code, 0, run.stderr);
  assert.match(run.stdout, /Changed: working tree against HEAD, 1 file\(s\)/);
  assert.match(run.stdout, /\+ node scripts\/check-docs\.mjs/);
  assert.doesNotMatch(run.stdout, /go\.sh|node --test|The merge owner still runs/);
  assert.match(run.stdout, /Gate: changed \| revision [0-9a-f]{12} with uncommitted changes \| ran: whitespace docs \| result: pass/);
});

test("a failing step stops the gate and names itself", async t => {
  const { put, verify } = await repository(t);
  await put("docs/guide.md", "# Guide\n\nSee [missing](nowhere.md).\n");
  const run = await verify(["--changed"]).done;
  assert.equal(run.code, 1);
  assert.match(run.stderr, /broken relative link -> nowhere\.md/);
  assert.match(run.stderr, /Gate: changed \| .* \| result: FAIL in docs \(exit 1\)/);
});

test("the dry run prints the selected commands without running them", async t => {
  const { put, verify } = await repository(t);
  await put("internal/web/static/work.css", "a{color:red}\n");
  const style = await verify(["--changed", "--dry-run"]).done;
  assert.equal(style.code, 0, style.stderr);
  assert.match(style.stdout, /\+ scripts\/go\.sh vet -p 4 \.\/internal\/web\n/);
  assert.match(style.stdout, /\+ scripts\/go\.sh test -race -p 4 \.\/internal\/web\n/);
  assert.match(style.stdout, /\+ node --test internal\/web\/tests\/\*\.test\.mjs\n/);
  assert.match(style.stdout, /Note: look at the changed page in a fixture/);
  assert.match(style.stdout, /Running Playwright browser suite, areas: layout\n\+ npm run test:browser -- layout\n/);
  assert.doesNotMatch(style.stdout, /\.\/\.\.\./);
  assert.match((await verify(["--changed", "--browser", "--dry-run"]).done).stdout, /\+ npm run test:browser\n/);

  await put("Makefile", "build:\n\t@true\n");
  const gate = await verify(["--changed", "--dry-run"]).done;
  assert.match(gate.stdout, /Selecting everything: Makefile changes the build or the gate itself/);
  assert.match(gate.stdout, /\+ scripts\/go\.sh test -race \.\/\.\.\.\n/);
  assert.match(gate.stdout, /\+ scripts\/go\.sh test -race -count=1 \.\/cmd\/aid\n/, "the test that builds the dashboard runs uncached");
  assert.match(gate.stdout, /\+ env GOOS=windows GOARCH=amd64 scripts\/go\.sh build \.\/cmd\/\.\.\.\n/);
  assert.doesNotMatch(gate.stdout, /scripts\/go\.sh test \.\/\.\.\.\n/, "there is no second, plain pass");
});

test("a clean tree has nothing to verify, and an unknown option is refused", async t => {
  const { verify } = await repository(t);
  const none = await verify(["--changed"]).done;
  assert.equal(none.code, 0);
  assert.match(none.stdout, /Nothing to verify/);
  assert.equal((await verify(["--everything"]).done).code, 2);
});

test("the merge gate runs everything on a clean commit, also for a docs change", async t => {
  const { dir, git, put, verify } = await repository(t);
  await put("docs/guide.md", "# Guide\n\nMore.\n");
  git("commit", "-q", "-am", "docs");
  await writeFile(join(dir, ".git/go-passes"), "");
  const run = await verify(["--merge"]).done;
  assert.equal(run.code, 0, run.stderr);
  assert.match(run.stdout, /\+ scripts\/go\.sh test -race \.\/\.\.\.\n/);
  assert.match(run.stdout, /\+ npm run test:browser\n/);
  assert.match(run.stdout, /\+ git diff --check [0-9a-f]{40}\n/, "whitespace is checked across the pull request");
  assert.match(run.stdout, /\+ make build\n/);
  assert.match(run.stdout, /Gate: merge \| revision [0-9a-f]{12} \| ran: go-race .* build \| result: pass/);
});

test("the merge gate refuses uncommitted changes", async t => {
  const { git, put, verify } = await repository(t);
  await put("internal/web/static/work.css", "a{color:red}\n");
  const tracked = await verify(["--merge"]).done;
  assert.equal(tracked.code, 2);
  assert.match(tracked.stderr, /verifies a committed revision/);
  assert.doesNotMatch(tracked.stdout, /go\.sh/);

  git("checkout", "-q", "--", ".");
  await put("untracked.md", "# New\n");
  assert.equal((await verify(["--merge"]).done).code, 2, "an untracked file is a change too");
  assert.match((await verify(["--merge", "--dry-run"]).done).stdout, /a real run refuses them/);
});

test("a checkout that changes under the merge gate fails it", async t => {
  const { dir, git, put, verify } = await repository(t);
  await put("internal/web/static/work.css", "a{color:red}\n");
  git("commit", "-q", "-am", "style");
  await writeFile(join(dir, ".git/go-passes"), "");
  await writeFile(join(dir, ".git/go-dirties"), "");
  const run = await verify(["--merge"]).done;
  assert.equal(run.code, 1);
  assert.match(run.stderr, /describes no single revision/);
  assert.match(run.stderr, /result: FAIL in unchanged checkout/);
});

test("a heavy run queues behind the lock while a light one starts at once", async t => {
  const { dir, put, verify } = await repository(t);
  const lock = join(dir, ".git", "test.lock"), release = join(dir, ".git", "release");
  // The holder keeps the lock until told to let go, however slow the machine is.
  const holder = start(withLock, [lock, "sh", "-c", `echo holding; ${untilReleased(release)}`]);
  await holder.seen(/holding/);

  await put("docs/guide.md", "# Guide\n\nMore.\n");
  const light = await verify(["--changed"]).done;
  assert.equal(light.code, 0, light.stderr);
  assert.doesNotMatch(light.stderr, /Waiting/);

  await put("Makefile", "build:\n\t@true\n");
  const heavy = verify(["--changed"]);
  await heavy.seen(/Another heavy verification holds the lock/);
  await delay(200);
  assert.doesNotMatch((await Promise.race([heavy.done, delay(0, { stderr: "" })])).stderr, /go-race/, "nothing ran while the lock was held");
  await writeFile(release, "");
  const done = await heavy.done;
  assert.equal(done.code, 9, "after the wait it ran and failed in the fixture's Go step");
  assert.match(done.stderr, /result: FAIL in go-race/);
  assert.equal((await holder.done).code, 0);
});
