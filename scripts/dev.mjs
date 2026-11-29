// Local foreground development supervisor. No npm packages or installation.
import { createHash, randomBytes } from "node:crypto";
import { spawn } from "node:child_process";
import { lstatSync, readdirSync, readFileSync, realpathSync, rmSync } from "node:fs";
import { mkdtemp, realpath } from "node:fs/promises";
import { createServer } from "node:net";
import { homedir, tmpdir } from "node:os";
import { isAbsolute, join, normalize, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { setTimeout as delay } from "node:timers/promises";

// The production instance's port and the user configuration directory of Go's
// os.UserConfigDir, which holds the production state as ai-dashboard.
export const PRODUCTION_PORT = "3140";
export function configDirectory({ env = process.env, platform = process.platform } = {}) {
  const home = env.HOME || homedir();
  if (platform === "darwin") return join(home, "Library", "Application Support");
  return env.XDG_CONFIG_HOME && isAbsolute(env.XDG_CONFIG_HOME) ? env.XDG_CONFIG_HOME : join(home, ".config");
}

// A path as the file system resolves it, or lexically where it does not exist.
function canonical(path) {
  try { return realpathSync(path); } catch { return resolve(path); }
}

// The development instance has its own port, state directory and token, with
// history off; each default is forwarded explicitly so the dashboard never
// falls back to the production state. host is for the tests.
export function options(args, host = {}) {
  const config = configDirectory(host);
  const { values } = parseArgs({ args, options: {
    port: { type: "string", default: "3141" },
    "state-dir": { type: "string", default: join(config, "ai-dashboard-dev") }, "token-file": { type: "string" },
    fixture: { type: "string" }, "tailscale-path": { type: "string" }, history: { type: "string", default: "off" },
    "work-catalogue": { type: "string" },
    help: { type: "boolean" },
  } });
  if (!/^[0-9]+$/.test(values.port) || +values.port < 1 || +values.port > 65535) throw new Error("dev port must be 1 to 65535; use a stable port");
  if (+values.port === +PRODUCTION_PORT) throw new Error(`port ${PRODUCTION_PORT} belongs to the production instance; the development watcher uses 3141`);
  if (values["state-dir"] === "" || canonical(values["state-dir"]) === canonical(join(config, "ai-dashboard"))) throw new Error("the production state directory belongs to the production instance; choose another --state-dir or use the default ai-dashboard-dev");
  if (values.fixture !== undefined && !["healthy", "initializing", "empty", "partial", "stale", "unavailable", "hostile", "coverage"].includes(values.fixture)) throw new Error("unknown fixture preset");
  if (!["on", "off"].includes(values.history)) throw new Error("history must be on or off");
  const catalogue = values["work-catalogue"];
  if (catalogue !== undefined && (!isAbsolute(catalogue) || normalize(catalogue) !== catalogue || catalogue.endsWith("/"))) throw new Error("work-catalogue must be a clean absolute directory path");
  return values;
}

// Hash only build inputs. Logs, binaries, private state, docs, tests and Git
// metadata never trigger a rebuild. Atomic saves, additions and deletions do.
// The reads are synchronous on purpose: runners stopped watching for good
// inside an asynchronous read whose result never reached the event loop.
export async function fingerprint(root) {
  const hash = createHash("sha256");
  function visit(name) {
    const filename = join(root, name);
    let info;
    try { info = lstatSync(filename); } catch (error) { if (error.code === "ENOENT") return; throw error; }
    if (info.isSymbolicLink()) throw new Error(`symlink in development build inputs: ${name}`);
    if (info.isDirectory()) {
      for (const entry of readdirSync(filename).sort()) visit(join(name, entry));
    } else if (info.isFile() && (!name.endsWith("_test.go")) &&
        (name.endsWith(".go") || name.startsWith("internal/web/static/") || name === "internal/web/dev-reload.js" ||
         name === "internal/artifactscan/report.html" || name.startsWith("vendor/") || ["go.mod", "go.sum", "scripts/go.sh"].includes(name))) {
      const data = readFileSync(filename);
      hash.update(name).update("\0").update(String(data.length)).update("\0").update(data);
    }
  }
  try {
    for (const name of ["cmd/dashboard", "cmd/agent-artifacts", "internal", "vendor", "go.mod", "go.sum", "scripts/go.sh"]) visit(name);
  } catch (error) {
    if (error.code === "ENOENT") return null; // Retry an editor's atomic save.
    throw error;
  }
  return hash.digest("hex");
}

async function checkPort(port) {
  const probe = createServer();
  await new Promise((resolve, reject) => {
    probe.once("error", () => reject(new Error(`127.0.0.1:${port} is unavailable. Stop that instance or choose --port; no process was stopped.`)));
    probe.listen({ host: "127.0.0.1", port, exclusive: true }, resolve);
  });
  await new Promise(resolve => probe.close(resolve));
}

function launch(command, args, cwd) {
  // A process group confines cleanup to this runner's own compiler/server.
  const child = spawn(command, args, { cwd, stdio: "inherit", detached: true });
  const running = { child, ended: false, done: null };
  running.done = new Promise(resolve => {
    child.once("error", error => { running.ended = true; resolve({ error }); });
    child.once("exit", (code, signal) => { running.ended = true; resolve({ code, signal }); });
  });
  return running;
}

function stop(running) {
  if (!running) return Promise.resolve();
  if (running.stopping) return running.stopping;
  if (running.ended) return Promise.resolve();
  // Signal callbacks and final cleanup can converge on the same child. Share
  // one shutdown so the Go CLI gets time to drain after its first signal.
  running.stopping = (async () => {
    const signal = name => { try { process.kill(-running.child.pid, name); } catch (error) { if (error.code !== "ESRCH") throw error; } };
    signal("SIGTERM");
    let timer;
    await Promise.race([running.done, new Promise(resolve => { timer = setTimeout(resolve, 4000); })]);
    clearTimeout(timer);
    if (!running.ended) { signal("SIGKILL"); await running.done; }
  })();
  return running.stopping;
}

async function ready(url, revision, running, stopped) {
  const deadline = Date.now() + 10000;
  while (!stopped() && !running.ended && Date.now() < deadline) {
    try {
      const response = await fetch(`${url}/__dev/revision.json`, { signal: AbortSignal.timeout(700), redirect: "error" });
      if (response.ok && (await response.text()) === `{"revision":"${revision}"}`) return true;
    } catch { /* Wait for this exact child, not merely an occupied port. */ }
    await delay(100);
  }
  return false;
}

// Every accepted option except help reaches the dashboard unchanged, the defaults of
// --port, --state-dir and --history included.
export function forwardedArguments(values) {
  return Object.entries(values).filter(([name]) => name !== "help").flatMap(([name, value]) => [`--${name}`, value]);
}
// hash and stallAfter exist for the tests: a stand-in that never answers and a short limit.
export async function main(args, { hash = fingerprint, stallAfter = 30000 } = {}) {
  const values = options(args);
  if (values.help) {
    console.log("Usage: ./scripts/dev.sh [--port PORT] [--fixture STATE] [--state-dir DIR] [--token-file FILE] [--tailscale-path PATH] [--history on|off] [--work-catalogue DIR]\nWatches Go and embedded frontend sources; rebuilds, restarts and reloads at http://127.0.0.1:3141 by default, with its own state directory ai-dashboard-dev and token and history off. Port 3140 and the production state directory are refused. Control-C stops owned processes.\nUse Remember token in this tab to sign in again after reload. Session-only filters, the session change history and unfinished name edits reset; saved friendly names return after login.\nChanges to scripts/dev.mjs or dev.sh require restarting this command.");
    return;
  }
  if (process.platform === "win32") throw new Error("the development runner supports macOS and Linux; normal fixture builds remain portable");
  const root = resolve(fileURLToPath(new URL("..", import.meta.url)));
  await checkPort(+values.port);
  const scratch = await mkdtemp(join(await realpath(tmpdir()), "aid-dev-"));
  let stopping = false;
  let builder;
  let server;
  let serverGeneration;
  let serial = 0;
  let lastAttempt;
  let interrupt;
  const interrupted = new Promise(resolve => { interrupt = resolve; });
  const shutdown = () => { stopping = true; interrupt(); void stop(builder); void stop(server); };
  // Only the loop notices edits. When it stops advancing the page stays on an
  // old build without a sign, so say once since when and in which step. Builds
  // and server changes have their own limits and are not judged here. Two late
  // looks in a row are needed: after a pause this timer can run before the loop's.
  let beat = Date.now(), step = "starting", polling = false, late = 0, stalled = false;
  const advance = (name, poll = true) => {
    beat = Date.now(); step = name; polling = poll; late = 0;
    if (stalled) { stalled = false; console.log("AID dev: watching again."); }
  };
  const watchdog = setInterval(() => {
    if (stalled || !polling || Date.now() - beat < stallAfter || ++late < 2) return;
    stalled = true;
    console.error(`AID dev: no check of the build inputs since ${new Date(beat).toISOString()} (step: ${step}). The running build may be old; restart the runner.`);
  }, Math.min(stallAfter, 5000));
  process.on("SIGINT", shutdown);
  process.on("SIGTERM", shutdown);
  const forwarded = forwardedArguments(values);
  console.log(`AID dev: watching build inputs at http://127.0.0.1:${+values.port}. Control-C stops the runner.`);
  console.log("Full reloads reset session-only state. Build errors keep the last running build; diagnostics appear here.");
  const watch = async () => {
    while (!stopping) {
      if (server?.ended) throw new Error("dashboard exited unexpectedly; see its diagnostic above");
      advance("reading the build inputs");
      const current = await hash(root);
      advance("waiting for an edit");
      if (current === null) { await delay(250); continue; }
      if (current === lastAttempt) { await delay(500); continue; }
      await delay(250); // Coalesce a burst of saves before compiling.
      if (stopping) break;
      advance("reading the build inputs");
      if (await hash(root) !== current) continue;
      if (stopping) break;
      advance("building", false);
      lastAttempt = current;
      const generation = await mkdtemp(join(scratch, `generation-${++serial}-`));
      const binary = join(generation, "dashboard");
      console.log("AID dev: building dashboard and agent-artifacts...");
      let complete = true;
      for (const name of ["dashboard", "agent-artifacts"]) {
        if (stopping) { complete = false; break; }
        builder = launch(join(root, "scripts/go.sh"), ["build", "-mod=readonly", "-o", join(generation, name), `./cmd/${name}`], root);
        const result = await builder.done;
        builder = null;
        if (result.code !== 0) { complete = false; break; }
      }
      if (stopping) break;
      if (!complete) {
        console.error("AID dev: build failed; waiting for an edit. The previous server, if any, is still running.");
        rmSync(generation, { recursive: true, force: true });
        continue;
      }
      // Activate only a complete pair whose inputs still match this generation.
      advance("reading the build inputs");
      if (await hash(root) !== current) { lastAttempt = undefined; rmSync(generation, { recursive: true, force: true }); continue; }
      advance("replacing the server", false);
      await stop(server);
      if (serverGeneration) rmSync(serverGeneration, { recursive: true, force: true });
      serverGeneration = undefined;
      if (stopping) break;
      const revision = randomBytes(16).toString("hex");
      serverGeneration = generation;
      server = launch(binary, ["serve", ...forwarded, "--dev-reload", revision], root);
      if (!await ready(`http://127.0.0.1:${+values.port}`, revision, server, () => stopping)) {
        if (!stopping) throw new Error("new dashboard did not become ready; see its diagnostic above");
        break;
      }
      console.log("AID dev: ready. Browser reload enabled.");
      // Keep both siblings until this dashboard has joined shutdown. A later
      // explicit scan must execute this generation's collector, not a new one.
    }
  };
  try {
    // An interrupt ends the runner even when the loop no longer advances; the
    // loop's own checks keep it from starting anything once stopping is set.
    const watching = watch();
    watching.catch(() => {});
    await Promise.race([watching, interrupted]);
  } finally {
    stopping = true;
    clearInterval(watchdog);
    await stop(builder);
    await stop(server);
    rmSync(scratch, { recursive: true, force: true });
    process.off("SIGINT", shutdown);
    process.off("SIGTERM", shutdown);
    console.log("AID dev: stopped; owned processes and temporary builds cleaned up.");
  }
}

// After cleanup nothing is left to wait for, so a request the runtime lost must not keep the process.
export const run = (args, seams) => main(args, seams)
  .catch(error => { console.error(`AID dev: ${error.message}`); process.exitCode = 1; })
  .finally(() => setTimeout(() => process.exit(), 1000).unref());

if (process.argv[1] && await realpath(process.argv[1]) === fileURLToPath(import.meta.url)) {
  run(process.argv.slice(2));
}
