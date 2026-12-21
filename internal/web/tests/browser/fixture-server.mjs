import { spawn } from "node:child_process";
import { mkdtemp, readFile, realpath, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";

function monitor(child) {
  let stderr = "";
  child.stderr.setEncoding("utf8").on("data", chunk => { stderr = (stderr + chunk).slice(-3000); });
  return new Promise(resolve => {
    child.once("error", error => { stderr += String(error); });
    child.once("close", (code, signal) => resolve({ code, signal, stderr }));
  });
}

// Build once and serve only synthetic data on an OS-assigned loopback port.
export async function fixtureServer(t, root) {
  const scratch = await realpath(await mkdtemp(join(tmpdir(), "aid-browser-fixture-")));
  let stop;
  t.after(async () => {
    try { await stop?.(); }
    finally { await rm(scratch, { recursive: true, force: true }); }
  });
  const binary = join(scratch, "dashboard"), state = join(scratch, "state");
  const build = spawn(join(root, "scripts/go.sh"), ["build", "-mod=readonly", "-o", binary, "./cmd/dashboard"], {
    cwd: root, stdio: ["ignore", "ignore", "pipe"], env: { ...process.env, GOPROXY: "off", GOSUMDB: "off" },
  });
  const built = await monitor(build);
  if (built.code !== 0) throw new Error(`Fixture build failed: ${built.stderr}`);

  const server = spawn(binary, ["serve", "--port", "0", "--state-dir", state, "--fixture", "healthy", "--history", "off"], {
    cwd: scratch, stdio: ["ignore", "pipe", "pipe"],
  });
  const stopped = monitor(server);
  stop = async () => {
    const timeout = new AbortController();
    server.kill("SIGINT");
    try {
      const ended = await Promise.race([stopped.then(() => true), delay(5000, false, { signal: timeout.signal })]);
      if (!ended) { server.kill("SIGKILL"); await stopped; }
    } finally {
      timeout.abort();
    }
  };

  const output = createInterface({ input: server.stdout });
  const listening = new Promise(resolve => {
    output.on("line", line => {
      const address = /^AID listening: (http:\/\/127\.0\.0\.1:\d+)$/.exec(line);
      if (address) resolve(address[1]);
    });
  });
  const timeout = new AbortController();
  let base;
  try {
    base = await Promise.race([
      listening,
      stopped.then(({ code, stderr }) => { throw new Error(`Fixture server stopped (${code}): ${stderr}`); }),
      delay(10000, null, { signal: timeout.signal }),
    ]);
    if (!base) throw new Error("Fixture server did not announce its loopback port");
    const response = await fetch(`${base}/healthz`, { signal: AbortSignal.timeout(5000) });
    if (!response.ok) throw new Error(`Fixture health check failed (${response.status})`);
  } finally {
    timeout.abort();
    output.close();
  }

  // Only this instance's synthetic credential is read, and it is never logged.
  const token = (await readFile(join(state, "auth.token"), "utf8")).trim();
  return { base, token, binary };
}
