import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, mkdir, writeFile, readFile, rm, copyFile, symlink, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createServer } from "node:net";
import { spawn } from "node:child_process";
import { setTimeout as delay } from "node:timers/promises";
import { options, fingerprint, forwardedArguments } from "./dev.mjs";

const host = { env: { HOME: "/synthetic/home" }, platform: "darwin" };
const development = "/synthetic/home/Library/Application Support/ai-dashboard-dev";
const production = "/synthetic/home/Library/Application Support/ai-dashboard";

test("development arguments require a stable local port and reject extra commands", () => {
  for (const args of [["--port", "0"], ["--port", "65536"], ["--port", "abc"], ["--bind", "0.0.0.0"], ["--fixture", "bad"], ["serve"], ["--history", "maybe"]]) assert.throws(() => options(args, host));
  const forwarded = forwardedArguments(options(["--history", "on", "--help"], host));
  assert.deepEqual(forwarded.slice(forwarded.indexOf("--history"), forwarded.indexOf("--history") + 2), ["--history", "on"]);
  assert.equal(forwarded.includes("--help"), false);
  assert.equal(options([], host)["work-catalogue"], undefined);
  assert.equal(forwardedArguments(options([], host)).includes("--work-catalogue"), false);
  assert.deepEqual(forwardedArguments(options(["--port", "7399", "--work-catalogue", "/synthetic/catalogue"], host)),
    ["--port", "7399", "--work-catalogue", "/synthetic/catalogue", "--state-dir", development, "--history", "off"]);
  for (const directory of ["", "relative/catalogue", "/synthetic/catalogue/", "/synthetic/../catalogue", "/"]) assert.throws(() => options(["--work-catalogue", directory], host), /work-catalogue/);
});

test("the development instance never takes the production port or state", () => {
  // Defaults: 3141, the development state directory and history off, each forwarded explicitly.
  assert.deepEqual(forwardedArguments(options([], host)), ["--port", "3141", "--state-dir", development, "--history", "off"]);
  assert.equal(options([], { env: { HOME: "/synthetic/home", XDG_CONFIG_HOME: "/synthetic/xdg" }, platform: "linux" })["state-dir"], "/synthetic/xdg/ai-dashboard-dev");
  assert.equal(options([], { env: { HOME: "/synthetic/home" }, platform: "linux" })["state-dir"], "/synthetic/home/.config/ai-dashboard-dev");
  assert.throws(() => options(["--port", "3140"], host), /production instance/);
  for (const directory of [production, `${production}/`, `${development}/../ai-dashboard`, ""]) {
    assert.throws(() => options(["--state-dir", directory], host), /production state directory/, directory);
  }
  assert.equal(options(["--state-dir", "/synthetic/other"], host)["state-dir"], "/synthetic/other");
  assert.equal(options(["--history", "on"], host).history, "on");
});

test("fingerprints detect content, additions and deletions, ignore tests/logs and reject symlinks", async t => {
  const root = await mkdtemp(join(tmpdir(), "aid-watch-test-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  await mkdir(join(root, "internal"));
  await writeFile(join(root, "internal/source.go"), "one");
  const first = await fingerprint(root);
  await writeFile(join(root, "internal/source_test.go"), "ignored");
  await writeFile(join(root, "runtime.log"), "ignored");
  assert.equal(await fingerprint(root), first);
  await writeFile(join(root, "internal/source.go"), "two");
  assert.notEqual(await fingerprint(root), first);
  await rm(join(root, "internal/source.go"));
  assert.notEqual(await fingerprint(root), first);
  await mkdir(join(root, "cmd/agent-artifacts"), { recursive: true });
  const beforeCLI = await fingerprint(root);
  await writeFile(join(root, "cmd/agent-artifacts/main.go"), "collector command");
  assert.notEqual(await fingerprint(root), beforeCLI, "collector command did not trigger rebuild");
  await mkdir(join(root, "internal/artifactscan"));
  const beforeReport = await fingerprint(root);
  await writeFile(join(root, "internal/artifactscan/report.html"), "embedded report");
  assert.notEqual(await fingerprint(root), beforeReport, "embedded collector report did not trigger rebuild");
  await symlink("/tmp", join(root, "internal/link"));
  await assert.rejects(fingerprint(root), /symlink/);
});

async function waitFor(predicate, message) {
  const until = Date.now() + 15000;
  while (Date.now() < until) { if (await predicate()) return; await delay(60); }
  throw new Error(typeof message === "function" ? message() : message);
}

async function exists(filename) {
  try { await stat(filename); return true; } catch (error) { if (error.code === "ENOENT") return false; throw error; }
}
async function events(root, filename) {
  return (await readFile(join(root, filename), "utf8")).trim().split("\n").map(line => JSON.parse(line));
}

// A copy of the runner with authored compiler/server doubles and a free port.
async function project(t) {
  const root = await mkdtemp(join(tmpdir(), "aid-dev-test-"));
  t.after(() => rm(root, { recursive: true, force: true }));
  await mkdir(join(root, "scripts")); await mkdir(join(root, "internal"));
  await copyFile(new URL("./dev.mjs", import.meta.url), join(root, "scripts/dev.mjs"));
  await writeFile(join(root, "internal/source.go"), "good");
  // Authored compiler/server doubles. No host collector, private state or real
  // engine is used. The production Go handler has separate boundary tests.
  await writeFile(join(root, "scripts/go.sh"), '#!/bin/sh\nexec node ./build.mjs "$@"\n', { mode: 0o755 });
  const serverSource = String.raw`const http = require('node:http');
const fs = require('node:fs'), path = require('node:path');
const arg = name => process.argv[process.argv.indexOf(name)+1];
const revision = arg('--dev-reload');
const directory = path.dirname(__filename);
const collector = path.join(directory, 'agent-artifacts');
const version = VERSION;
if (fs.readFileSync(collector, 'utf8') !== version) throw new Error('incomplete or mismatched native pair');
fs.appendFileSync('pair-events', JSON.stringify({directory, version, revision}) + '\n');
const server = http.createServer((req,res) => res.end(JSON.stringify({revision})));
server.listen(+arg('--port'), '127.0.0.1');
process.on('SIGTERM', () => {
  fs.appendFileSync('shutdown-signals', JSON.stringify({pid:process.pid, directory, retained:fs.existsSync(collector)}) + '\n');
  setTimeout(() => server.close(() => process.exit(0)), 900);
});
`;
  await writeFile(join(root, "build.mjs"), String.raw`import { readFileSync, writeFileSync, appendFileSync } from 'node:fs';
const version = readFileSync('internal/source.go','utf8');
const target = process.argv[process.argv.indexOf('-o') + 1];
const source = process.argv.at(-1);
if (!process.argv.includes('-mod=readonly')) process.exit(2);
appendFileSync('build-events', JSON.stringify({version,target,source}) + '\n');
if (version === 'bad' || (version === 'collector-bad' && source === './cmd/agent-artifacts')) process.exit(1);
if (source === './cmd/agent-artifacts') {
  writeFileSync(target, version, {mode:0o755});
  if (version === 'race') writeFileSync('internal/source.go', 'recovered-race');
  if (version === 'collector-stall') {
    writeFileSync('collector-started', '');
    setInterval(() => {}, 1000);
  }
} else {
  writeFileSync(target, '#!/usr/bin/env node\n' + ${JSON.stringify(serverSource)}.replace('VERSION', JSON.stringify(version)), {mode:0o755});
}
`);
  const probe = createServer();
  await new Promise(resolve => probe.listen(0, "127.0.0.1", resolve));
  const port = probe.address().port;
  await new Promise(resolve => probe.close(resolve));
  const url = `http://127.0.0.1:${port}/__dev/revision.json`;
  const nonce = async () => { try { return (await (await fetch(url, { signal: AbortSignal.timeout(300) })).json()).revision; } catch { return null; } };
  return { root, port, nonce };
}

function start(t, root, script, port) {
  const running = { log: "" };
  // A synthetic HOME keeps the runner's default state directory inside the test's own directory.
  running.child = spawn(process.execPath, [join(root, script), "--port", String(port), "--fixture", "healthy"], { cwd: root, stdio: ["ignore", "pipe", "pipe"], env: { ...process.env, HOME: root } });
  running.child.stdout.on("data", data => { running.log += data; }); running.child.stderr.on("data", data => { running.log += data; });
  running.ended = new Promise(resolve => running.child.once("exit", (code, signal) => resolve({ code, signal })));
  // A runner that ignores the gentle signal must not hold the test run.
  t.after(async () => {
    if (running.child.exitCode === null) running.child.kill("SIGTERM");
    if (await Promise.race([running.ended, delay(6000, "late", { ref: false })]) === "late") { running.child.kill("SIGKILL"); await running.ended; }
  });
  return running;
}

test("supervisor retains last build on compile failure, replaces it on recovery, and cleans up", { timeout: 30000 }, async t => {
  const { root, port, nonce } = await project(t);
  const running = start(t, root, "scripts/dev.mjs", port), { child, ended } = running;
  await waitFor(() => running.log.includes("ready. Browser"), () => "initial server not ready: " + running.log);
  const first = await nonce(); assert.match(first, /^[a-f0-9]{32}$/);
  await writeFile(join(root, "internal/source.go"), "bad");
  await waitFor(() => running.log.includes("build failed"), "compile failure missing");
  assert.equal(await nonce(), first, "failed build stopped previous server");
  await writeFile(join(root, "internal/source.go"), "fixed");
  await waitFor(async () => { const next = await nonce(); return next && next !== first; }, "recovery did not replace server");
  child.kill("SIGINT");
  assert.equal((await ended).code, 0);
  assert.equal(await nonce(), null, "server survived supervisor shutdown");
  assert.match(running.log, /temporary builds cleaned up/);
  const signals = await events(root, "shutdown-signals");
  assert.equal(signals.length, 2, "each replaced/stopped child must receive exactly one graceful signal");
  assert.equal(new Set(signals.map(event => event.pid)).size, 2);
  assert.ok(signals.every(event => event.retained), "collector removed before associated dashboard shutdown");
  for (const { directory } of await events(root, "pair-events")) assert.equal(await exists(directory), false, "owned generation survived shutdown");
  // Occupied port must fail without building or terminating its owner.
  const occupied = createServer();
  await new Promise(resolve => occupied.listen(port, "127.0.0.1", resolve));
  t.after(() => new Promise(resolve => occupied.close(resolve)));
  const conflict = spawn(process.execPath, [join(root, "scripts/dev.mjs"), "--port", String(port)], { stdio: ["ignore", "pipe", "pipe"], env: { ...process.env, HOME: root } });
  let diagnostic = ""; conflict.stderr.on("data", data => { diagnostic += data; });
  assert.equal(await new Promise(resolve => conflict.once("exit", resolve)), 1);
  assert.match(diagnostic, /no process was stopped/);
  assert.equal(occupied.listening, true);
});

test("a runner whose loop stops advancing says so and still ends on an interrupt", { timeout: 30000 }, async t => {
  const { root, port, nonce } = await project(t);
  // The stand-in answers like the real fingerprint until the file appears, then never; its timer holds the
  // process the way an unanswered request would. The limit stays above the loop's own half-second wait and does
  // not apply while the server is built and replaced.
  await writeFile(join(root, "scripts/stalling.mjs"), `import { existsSync } from 'node:fs';
import { run, fingerprint } from './dev.mjs';
run(process.argv.slice(2), { stallAfter: 1200, hash: root => existsSync('stall') ? new Promise(() => { setInterval(() => {}, 1000); }) : fingerprint(root) });
`);
  const running = start(t, root, "scripts/stalling.mjs", port);
  await waitFor(() => running.log.includes("ready. Browser"), () => "initial server not ready: " + running.log);
  assert.doesNotMatch(running.log, /no check of the build inputs/);
  await writeFile(join(root, "stall"), "");
  await waitFor(() => /no check of the build inputs since \S+Z \(step: reading the build inputs\)/.test(running.log), () => "stall not reported: " + running.log);
  await delay(2600);
  assert.equal(running.log.match(/no check of the build inputs/g).length, 1, "a stall is reported once");
  assert.match(await nonce(), /^[a-f0-9]{32}$/, "the last build keeps running during a stall");
  running.child.kill("SIGINT");
  assert.deepEqual(await running.ended, { code: 0, signal: null });
  assert.equal(await nonce(), null, "server survived supervisor shutdown");
  assert.match(running.log, /temporary builds cleaned up/);
});

test("collector failure and racing pair builds preserve the complete running generation", { timeout: 30000 }, async t => {
  const { root, port, nonce } = await project(t);
  const running = start(t, root, "scripts/dev.mjs", port);
  await waitFor(() => running.log.includes("ready. Browser"), () => running.log);
  const first = await nonce();
  const firstPair = (await events(root, "pair-events"))[0];
  assert.equal(await readFile(join(firstPair.directory, "agent-artifacts"), "utf8"), "good");
  await writeFile(join(root, "internal/source.go"), "collector-bad");
  await waitFor(() => running.log.includes("build failed"), () => running.log);
  assert.equal(await nonce(), first, "second binary failure stopped the previous pair");
  assert.equal(await readFile(join(firstPair.directory, "agent-artifacts"), "utf8"), "good");
  const failure = (await events(root, "build-events")).find(event => event.version === "collector-bad" && event.source === "./cmd/agent-artifacts");
  await waitFor(async () => !await exists(failure.target), "failed generation was retained");
  await writeFile(join(root, "internal/source.go"), "race");
  await waitFor(async () => { const next = await nonce(); return next && next !== first; }, () => running.log);
  const pairs = await events(root, "pair-events");
  assert.deepEqual(pairs.map(event => event.version), ["good", "recovered-race"], "a racing or incomplete pair was activated");
  assert.equal(await exists(firstPair.directory), false, "stopped generation retained after replacement");
  assert.equal(await readFile(join(pairs[1].directory, "agent-artifacts"), "utf8"), "recovered-race");
  const builds = await events(root, "build-events");
  for (const event of builds.filter(event => event.version === "race")) assert.equal(await exists(event.target), false, "discarded racing build survived");
  for (const pair of pairs) {
    const targets = builds.filter(event => event.target.startsWith(`${pair.directory}/`));
    assert.deepEqual(targets.map(event => event.source), ["./cmd/dashboard", "./cmd/agent-artifacts"]);
  }
  running.child.kill("SIGINT");
  assert.equal((await running.ended).code, 0);
  for (const { directory } of pairs) assert.equal(await exists(directory), false);
  assert.ok((await events(root, "shutdown-signals")).every(event => event.retained));
});

test("shutdown during collector build joins the compiler and removes only owned generations", { timeout: 30000 }, async t => {
  const { root, port, nonce } = await project(t);
  const running = start(t, root, "scripts/dev.mjs", port);
  await waitFor(() => running.log.includes("ready. Browser"), () => running.log);
  const first = await nonce();
  const firstPair = (await events(root, "pair-events"))[0];
  const unrelated = join(root, "unrelated-generation");
  await mkdir(unrelated);
  await writeFile(join(unrelated, "agent-artifacts"), "untouched");
  await writeFile(join(root, "internal/source.go"), "collector-stall");
  await waitFor(() => exists(join(root, "collector-started")), () => running.log);
  assert.equal(await nonce(), first);
  assert.equal(await readFile(join(firstPair.directory, "agent-artifacts"), "utf8"), "good");
  running.child.kill("SIGINT");
  assert.equal((await running.ended).code, 0);
  assert.equal(await nonce(), null);
  for (const { target } of await events(root, "build-events")) assert.equal(await exists(target), false);
  assert.equal(await readFile(join(unrelated, "agent-artifacts"), "utf8"), "untouched");
  assert.ok((await events(root, "shutdown-signals")).every(event => event.retained));
});
