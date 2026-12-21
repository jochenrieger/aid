import test from "node:test";
import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { mkdtemp, mkdir, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const run = promisify(execFile);
const script = fileURLToPath(new URL("./check-docs.mjs", import.meta.url));
const privatePath = ["", "Users", "someone", "notes"].join("/");

async function scratch(t) {
  const dir = await realpath(await mkdtemp(join(tmpdir(), "aid-check-docs-")));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await writeFile(join(dir, "README.md"), "# Fixture\n\nSee [guide](docs/guide.md).\n");
  await mkdir(join(dir, "docs"));
  await writeFile(join(dir, "docs", "guide.md"), "# Guide\n");
  return dir;
}

async function repository(t) {
  const dir = await scratch(t);
  const git = (...args) => run("git", args, { cwd: dir, env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_SYSTEM: "/dev/null" } });
  await git("init", "-q");
  await git("add", "-A");
  return { dir, git };
}

async function check(dir) {
  try {
    const { stdout, stderr } = await run(process.execPath, [script], { cwd: dir });
    return { code: 0, output: stdout + stderr };
  } catch (error) {
    return { code: error.code, output: `${error.stdout}${error.stderr}` };
  }
}

test("private files that Git ignores or excludes are outside the check", async t => {
  const { dir } = await repository(t);
  await writeFile(join(dir, ".gitignore"), "runtime/\n");
  await mkdir(join(dir, "runtime"));
  await writeFile(join(dir, "runtime", "note.md"), `See ${privatePath}\n`);
  await writeFile(join(dir, ".git", "info", "exclude"), "/AGENTS.md\n");
  await writeFile(join(dir, "AGENTS.md"), `Work in ${privatePath}\n`);

  const result = await check(dir);
  assert.equal(result.code, 0, result.output);
  assert.match(result.output, /Checked 2 Markdown file\(s\), 1 relative link\(s\), 0 error\(s\)/);
});

test("a tracked file and a new unignored file with a private path both fail", async t => {
  const { dir, git } = await repository(t);
  await writeFile(join(dir, "docs", "tracked.md"), `See ${privatePath}\n`);
  await git("add", "docs/tracked.md");
  await writeFile(join(dir, "docs", "new.md"), `See ${privatePath}\n`);

  const result = await check(dir);
  assert.equal(result.code, 1, result.output);
  assert.match(result.output, /ERROR docs\/tracked\.md: contains forbidden absolute home path/);
  assert.match(result.output, /ERROR docs\/new\.md: contains forbidden absolute home path/);
});

test("a tracked file deleted from the working tree is skipped, and a broken link still fails", async t => {
  const { dir } = await repository(t);
  await rm(join(dir, "docs", "guide.md"));

  const result = await check(dir);
  assert.equal(result.code, 1, result.output);
  assert.match(result.output, /Checked 1 Markdown file\(s\)/);
  assert.match(result.output, /ERROR README\.md: broken relative link -> docs\/guide\.md/);
});

test("without Git metadata every Markdown file is checked", async t => {
  const dir = await scratch(t);
  await writeFile(join(dir, "AGENTS.md"), `Work in ${privatePath}\n`);

  const result = await check(dir);
  assert.equal(result.code, 1, result.output);
  assert.match(result.output, /Checked 3 Markdown file\(s\)/);
  assert.match(result.output, /ERROR AGENTS\.md: contains forbidden absolute home path/);
});
