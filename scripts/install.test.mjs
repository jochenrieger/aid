// Only synthetic homes and bundles. Updates run a shell stub. CI covers the
// real installation and update on a disposable hosted Mac.
import test, { before, after } from "node:test";
import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { chmod, mkdir, mkdtemp, readFile, readdir, realpath, rm, stat, symlink, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const installer = fileURLToPath(new URL("./install.sh", import.meta.url));
const packer = fileURLToPath(new URL("./pack-release.sh", import.meta.url));
const options = { skip: process.platform !== "darwin" && "the installer supports macOS only" };
const tag = "v9.8.7-rc.1";
let root, releases, home, server, base, latest, requests = 0;
const redirects = new Map();

const run = (file, args, env = {}, input) => new Promise((resolve) => {
  const child = execFile(file, args, { env: { PATH: "/usr/bin:/bin:/usr/sbin:/sbin", HOME: home, ...env } },
    (error, stdout, stderr) => resolve({ code: error ? error.code : 0, stdout, stderr }));
  if (input !== undefined) child.stdin.end(input);
});
const install = (args, env) => run("/bin/sh", [installer, "--allow-test-source", ...args], { AID_RELEASES_BASE_URL: base, ...env });
const sha256 = (data) => createHash("sha256").update(data).digest("hex");

async function accountWith(...agents) {
  const account = await mkdtemp(join(root, "test account "));
  const dir = join(account, "Library", "LaunchAgents");
  await mkdir(dir, { recursive: true });
  for (const name of agents) await writeFile(join(dir, `local.aid.${name}.plist`), "");
  return account;
}

const stub = `#!/bin/sh
if IFS= read -r line; then echo "unexpected stdin: $line" >&2; exit 99; fi
printf '%s\\n' "$0" "$@" "$PATH" "\${LC_ALL-unset}" > "$HOME/invocation"
if [ "$STUB_EXIT" != 0 ]; then echo "active control session" >&2; fi
exit "$STUB_EXIT"
`;

before(async () => {
  if (options.skip) return;
  root = await realpath(await mkdtemp(join(tmpdir(), "aid-install-test-")));
  home = join(root, "home");
  releases = join(root, "releases");
  const output = join(releases, "download", tag);
  await mkdir(home);
  await mkdir(output, { recursive: true });
  let list = "";
  for (const arch of ["arm64", "amd64"]) {
    const bundle = join(root, `bundle-${arch}`);
    await mkdir(join(bundle, "bin"), { recursive: true });
    for (const name of ["aid", "dashboard", "aid-control", "agent-artifacts"]) {
      await writeFile(join(bundle, "bin", name), name === "aid" ? stub : `synthetic ${arch} ${name}\n`);
      await chmod(join(bundle, "bin", name), 0o755);
    }
    await writeFile(join(bundle, "manifest.json"), JSON.stringify({ version: "9.8.7", platform: { arch } }));
    for (const name of ["LICENSE", "THIRD_PARTY_LICENSES"]) await writeFile(join(bundle, name), `synthetic ${name}\n`);
    const packed = await run("/bin/sh", [packer, bundle, tag, output]);
    assert.equal(packed.code, 0, packed.stderr);
    const name = `aid-9.8.7-rc.1-darwin-${arch}.tar.gz`;
    assert.equal(packed.stdout, `${join(output, name)}\n`);
    list += `${sha256(await readFile(join(output, name)))}  ${name}\n`;
  }
  await writeFile(join(output, "SHA256SUMS"), list);
  server = createServer(async (request, response) => {
    requests++;
    if (redirects.has(request.url)) {
      response.writeHead(302, { location: redirects.get(request.url) }).end();
      return;
    }
    if (request.url === "/releases/latest") {
      response.writeHead(302, { location: latest }).end();
      return;
    }
    try {
      response.end(await readFile(join(root, request.url)));
    } catch {
      response.writeHead(request.url === "/releases" || request.url.startsWith("/releases/tag/") ? 200 : 404).end();
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  base = `http://127.0.0.1:${server.address().port}/releases`;
  latest = `/releases/tag/${tag}`;
});

after(async () => {
  server?.close();
  if (root) await rm(root, { recursive: true, force: true });
});

test("a dry run names its steps and changes nothing", options, async () => {
  const before = await readdir(root);
  const result = await install(["--dry-run", "--port", "43140", "--workspace", "/synthetic/my projects", "--yes", "--no-open"]);
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, /^Dry run: nothing is downloaded or changed\.$/m);
  assert.match(result.stdout, /Release: {2}v9\.8\.7-rc\.1 for darwin\/(arm64|amd64)/);
  assert.match(result.stdout, /--port 43140 --workspace \/synthetic\/my projects --yes --no-open$/m);
  assert.deepEqual(await readdir(home), []);
  assert.deepEqual(await readdir(root), before);
});

test("the piped script runs the same dry run", options, async () => {
  const script = await readFile(installer);
  const env = { AID_RELEASES_BASE_URL: base, AID_VERSION: tag };
  const piped = await run("/bin/sh", ["-s", "--", "--allow-test-source", "--dry-run", "--yes"], env, script);
  assert.equal(piped.code, 0, piped.stderr);
  assert.match(piped.stdout, /Then run: aid setup --bundle <unpacked directory> --yes$/m);
  // A download cut off before the final line must not act.
  const cut = await run("/bin/sh", ["-s", "--", "--allow-test-source", "--download-only", join(root, "cut")], env, script.subarray(0, script.lastIndexOf("main \"$@\"")));
  assert.equal(cut.stdout, "");
  await assert.rejects(stat(join(root, "cut")));
});

test("download-only verifies and unpacks a private bundle", options, async () => {
  for (const [name, env] of [["loopback", {}], ["file", { AID_RELEASES_BASE_URL: `file://${releases}`, AID_VERSION: tag }]]) {
    const target = join(root, `unpacked ${name}`);
    const result = await install(["--download-only", target], env);
    assert.equal(result.code, 0, result.stderr);
    assert.match(result.stdout, /Checksum verified: [0-9a-f]{64}/);
    assert.deepEqual((await readdir(target)).sort(), ["LICENSE", "THIRD_PARTY_LICENSES", "bin", "manifest.json"]);
    assert.deepEqual((await readdir(join(target, "bin"))).sort(), ["agent-artifacts", "aid", "aid-control", "dashboard"]);
    for (const [entry, mode] of [["", 0o700], ["bin", 0o700], ["bin/aid", 0o700], ["manifest.json", 0o600]]) {
      const info = await stat(join(target, entry));
      assert.equal(info.mode & 0o7777, mode, entry);
      assert.equal(info.uid, process.getuid());
    }
    assert.equal((await readdir(root)).some((entry) => entry.startsWith(".aid-install")), false);
    const again = await install(["--download-only", target], env);
    assert.equal(again.code, 1);
    assert.match(again.stderr, /already exists; nothing was overwritten/);
  }
  assert.deepEqual(await readdir(home), []);
});

test("a curl configuration file in the home folder does not change the download", options, async () => {
  // "include" would write the response headers into the files and break the checksum.
  await writeFile(join(home, ".curlrc"), "include\ninsecure\n");
  try {
    const result = await install(["--download-only", join(root, "unpacked curlrc")]);
    assert.equal(result.code, 0, result.stderr);
    assert.match(result.stdout, /Checksum verified: [0-9a-f]{64}/);
  } finally {
    await rm(join(home, ".curlrc"));
  }
});

test("download-only drops ACL entries inherited from the parent", options, async () => {
  const parent = join(root, "shared");
  await mkdir(parent);
  const acl = await run("/bin/chmod", ["+a", "everyone allow add_file,write,append,file_inherit,directory_inherit", parent]);
  assert.equal(acl.code, 0, acl.stderr);
  const target = join(parent, "bundle");
  const result = await install(["--download-only", target]);
  assert.equal(result.code, 0, result.stderr);
  const listing = await run("/bin/ls", ["-leR", target]);
  assert.doesNotMatch(listing.stdout, /everyone/);
});

test("a wrong, missing or ambiguous checksum is refused", options, async () => {
  const file = join(releases, "download", tag, "SHA256SUMS");
  const original = await readFile(file, "utf8");
  const target = join(root, "refused");
  try {
    for (const [content, message] of [
      [original.replace(/^[0-9a-f]{64}/gm, "0".repeat(64)), /checksum mismatch/],
      ["", /no single valid entry/],
      [original + original, /no single valid entry/],
      [original.replace(/$/gm, " extra"), /no single valid entry/],
      [original.replace(/^[0-9a-f]{64}/gm, (sum) => sum.toUpperCase().replace(/^./, "A")), /no single valid entry/],
      [original.replace(/^[0-9a-f]{64}/gm, "abc"), /invalid entry/],
    ]) {
      await writeFile(file, content);
      const result = await install(["--download-only", target]);
      assert.equal(result.code, 1);
      assert.match(result.stderr, message);
      assert.match(result.stderr, /^Next: /m);
      await assert.rejects(stat(target));
      assert.equal((await readdir(root)).some((entry) => entry.startsWith(".aid-install")), false);
    }
  } finally {
    await writeFile(file, original);
  }
});

test("a release without a stable version asks for one", options, async () => {
  latest = "/releases";
  try {
    const result = await install(["--dry-run", "--yes"]);
    assert.equal(result.code, 1);
    assert.match(result.stderr, /no stable AID release is published yet/);
    for (const name of ["", "v", "v-foo", "v1..2", "v1.2.3-", "v1.2.3%C3%A1", "latest"]) {
      latest = `/releases/tag/${name}`;
      const odd = await install(["--dry-run", "--yes"]);
      assert.equal(odd.code, 1, name);
      assert.match(odd.stderr, /the latest release has an unexpected name/);
    }
  } finally {
    latest = `/releases/tag/${tag}`;
  }
  const missing = await install(["--version", "v0.0.1", "--download-only", join(root, "missing")]);
  assert.equal(missing.code, 1);
  assert.match(missing.stderr, /checksums of v0\.0\.1 could not be downloaded/);
});

test("an existing installation is left alone", options, async () => {
  const env = { HOME: await accountWith("dashboard", "control") };
  const before = requests;
  const result = await install(["--yes", "--no-open"], env);
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, /already installed for this account/);
  assert.match(result.stdout, /install\.sh \| sh -s -- --update$/m);
  assert.equal(requests, before);
  assert.deepEqual(await readdir(join(env.HOME, "Library")), ["LaunchAgents"]);

  const target = join(root, "update");
  const download = await install(["--download-only", target], env);
  assert.equal(download.code, 0, download.stderr);
  assert.ok(download.stdout.includes(`"${target}/bin/aid" service update --bundle "${target}"`), download.stdout);
  assert.doesNotMatch(download.stdout, /setup --bundle/);
});

test("update requires both LaunchAgents before looking up a release", options, async () => {
  const before = requests;
  const broken = await accountWith("dashboard");
  await symlink(join(broken, "missing.plist"), join(broken, "Library", "LaunchAgents", "local.aid.control.plist"));
  for (const HOME of [home, await accountWith("dashboard"), await accountWith("control"), broken]) {
    const result = await install(["--update"], { HOME });
    assert.equal(result.code, 1, result.stderr);
    assert.match(result.stderr, /not fully installed/);
    assert.match(result.stderr, /^Next: .*without --update/m);
  }
  assert.equal(requests, before);
});

test("update rejects setup options and download-only", options, async () => {
  for (const args of [["--download-only", join(root, "unused")], ["--port=43140"], ["--workspace", home], ["--yes"], ["--no-open"]]) {
    const result = await install(["--update", ...args]);
    assert.equal(result.code, 2, args.join(" "));
    assert.match(result.stderr, /--update cannot be combined/);
  }
});

test("a pinned update dry run prints the plan without requests or changes", options, async () => {
  const HOME = await accountWith("dashboard", "control");
  const before = requests;
  const result = await install(["--update", "--dry-run", "--version", tag], { HOME });
  assert.equal(result.code, 0, result.stderr);
  assert.ok(result.stdout.includes(`Release:  ${tag} for darwin/`));
  assert.ok(result.stdout.includes(`Download: ${base}/download/${tag}/aid-9.8.7-rc.1-darwin-`));
  assert.ok(result.stdout.includes(`Verify:   SHA-256 against ${base}/download/${tag}/SHA256SUMS`));
  assert.ok(result.stdout.includes(`a private temporary directory in ${HOME}/Library/Caches`));
  assert.match(result.stdout, /^Then run: aid service update --bundle <unpacked directory>$/m);
  assert.doesNotMatch(result.stdout, /setup|--yes/);
  assert.equal(requests, before);
  assert.deepEqual(await readdir(join(HOME, "Library")), ["LaunchAgents"]);
});

test("piped update runs the verified bundle and cleans up on success and refusal", options, async () => {
  const HOME = await accountWith("dashboard", "control");
  const PATH = `${HOME}/bin:/usr/bin:/bin`;
  const caches = join(HOME, "Library", "Caches");
  const script = await readFile(installer, "utf8");
  for (const code of [0, 37]) {
    const env = { HOME, PATH, AID_RELEASES_BASE_URL: base, STUB_EXIT: String(code) };
    if (code) env.LC_ALL = "en_US.UTF-8";
    const result = await run("/bin/sh", ["-s", "--", "--allow-test-source", "--update"], env, script + "# stdin belongs to sh\n");
    assert.equal(result.code, code, result.stderr);
    assert.match(result.stdout, /Checksum verified: [0-9a-f]{64}/);
    const invocation = (await readFile(join(HOME, "invocation"), "utf8")).trimEnd().split("\n");
    const bundle = invocation[4];
    assert.ok(bundle.startsWith(join(caches, ".aid-install.")), bundle);
    assert.deepEqual(invocation, [`${bundle}/bin/aid`, "service", "update", "--bundle", bundle, PATH, env.LC_ALL ?? "unset"]);
    assert.deepEqual(await readdir(caches), []);
    if (code) {
      assert.match(result.stderr, /active control session/);
      assert.match(result.stderr, /aid service update did not finish.*downloaded bundle was removed/);
      assert.match(result.stderr, /^Next: if the last message says "already at" and "nothing was activated", AID is already up to date\./m);
    }
  }
});

test("without a terminal or --yes it stops before any request", options, async () => {
  const before = requests;
  const result = await new Promise((resolve) => {
    // detached starts a new session, which has no controlling terminal.
    const child = spawn("/bin/sh", [installer, "--allow-test-source"], {
      detached: true, stdio: ["ignore", "ignore", "pipe"],
      env: { PATH: "/usr/bin:/bin:/usr/sbin:/sbin", HOME: home, AID_RELEASES_BASE_URL: base },
    });
    let stderr = "";
    child.stderr.on("data", (data) => { stderr += data; });
    child.on("close", (code) => resolve({ code, stderr }));
  });
  assert.equal(result.code, 1);
  assert.match(result.stderr, /there is no terminal to ask in/);
  assert.equal(requests, before);
  assert.deepEqual(await readdir(home), []);
});

test("other release sources are announced, and test sources need a flag", options, async () => {
  const before = requests;
  for (const source of [base, `file://${releases}`]) {
    const result = await run("/bin/sh", [installer, "--version", tag, "--download-only", join(root, "silent")], { AID_RELEASES_BASE_URL: source });
    assert.equal(result.code, 1);
    assert.match(result.stderr, /is not an HTTPS address/);
    assert.match(result.stderr, /--allow-test-source/);
  }
  assert.equal(requests, before);
  const mirror = await run("/bin/sh", [installer, "--version", tag, "--dry-run", "--yes"], { AID_RELEASES_BASE_URL: "https://mirror.example/aid" });
  assert.equal(mirror.code, 0, mirror.stderr);
  assert.match(mirror.stderr, /^WARNING: .*come from https:\/\/mirror\.example\/aid, not from https:\/\/github\.com\//);
  const official = await run("/bin/sh", [installer, "--version", tag, "--dry-run", "--yes"]);
  assert.equal(official.stderr, "");
  assert.match(official.stdout, /Download: https:\/\/github\.com\/jochenrieger\/aid\/releases\/download\//);
});

test("a loopback source cannot redirect a download", options, async () => {
  let contacted = 0;
  const other = createServer((request, response) => { contacted++; response.end("elsewhere"); });
  await new Promise((resolve) => other.listen(0, "127.0.0.1", resolve));
  try {
    const arch = process.arch === "arm64" ? "arm64" : "amd64";
    for (const name of ["SHA256SUMS", `aid-9.8.7-rc.1-darwin-${arch}.tar.gz`]) {
      const path = `/releases/download/${tag}/${name}`;
      redirects.set(path, `http://127.0.0.1:${other.address().port}/${name}`);
      const result = await install(["--download-only", join(root, "redirected")]);
      redirects.delete(path);
      assert.equal(result.code, 1);
      assert.match(result.stderr, /could not be downloaded/);
    }
    assert.equal(contacted, 0);
  } finally {
    redirects.clear();
    other.close();
  }
});

test("malformed archives are refused and cleaned up", options, async () => {
  const badTag = "v9.8.8";
  const output = join(releases, "download", badTag);
  await mkdir(output);
  for (const scenario of ["symlink", "no manifest", "not executable", "read-only"]) {
    let sums = "";
    for (const arch of ["arm64", "amd64"]) {
      const name = `aid-9.8.8-darwin-${arch}`;
      const stage = join(root, `bad ${scenario} ${arch}`);
      await mkdir(join(stage, name, "bin"), { recursive: true });
      await writeFile(join(stage, name, "bin", "aid"), "synthetic\n");
      await chmod(join(stage, name, "bin", "aid"), scenario === "not executable" ? 0o644 : 0o755);
      if (scenario !== "no manifest" && scenario !== "read-only") await writeFile(join(stage, name, "manifest.json"), "{}");
      if (scenario === "symlink") await symlink("/etc/hosts", join(stage, name, "bin", "dashboard"));
      if (scenario === "read-only") await chmod(join(stage, name, "bin"), 0o555);
      const packed = await run("/usr/bin/tar", ["-czf", join(output, `${name}.tar.gz`), "-C", stage, name]);
      assert.equal(packed.code, 0, packed.stderr);
      await chmod(join(stage, name, "bin"), 0o755);
      sums += `${sha256(await readFile(join(output, `${name}.tar.gz`)))}  ${name}.tar.gz\n`;
    }
    await writeFile(join(output, "SHA256SUMS"), sums);
    const target = join(root, "malformed");
    const result = await install(["--version", badTag, "--download-only", target]);
    assert.equal(result.code, 1, scenario);
    assert.match(result.stderr, /does not contain an AID bundle/);
    await assert.rejects(stat(target));
    assert.equal((await readdir(root)).some((entry) => entry.startsWith(".aid-install")), false, scenario);
  }
});

test("unsafe sources and invalid options are refused", options, async () => {
  for (const source of ["http://example.com/releases", "http://127.0.0.1:x@example.com/releases", "http://127.0.0.1:80.evil.com/releases",
    "http://127.0.0.1:/releases", "http://127.0.0.1/releases", "http://127.0.0.1:0/releases", "http://127.0.0.1:65536/releases", "http://127.0.0.1:80?x", "http://127.0.0.1:80/a#b", "https://user@example.com/releases",
    "https://example.com/a?b", "https://example.com/a b", "https://", "https://ex\u00e1mple.com", "ftp://example.com", "file://relative"]) {
    const result = await install(["--dry-run", "--yes"], { AID_RELEASES_BASE_URL: source });
    assert.equal(result.code, 1, source);
    assert.match(result.stderr, /AID_RELEASES_BASE_URL/);
  }
  for (const args of [["--port"], ["--port", "0"], ["--port=65536"], ["--port", "x"], ["--version", "1.2.3"], ["--version", "v1/../2"],
    ["--version", "v1.2"], ["--version", "v1.2.3-"], ["--version", "v1.2.3\nv1.2.3"],
    ["--workspace="], ["--unknown"], ["--download-only", join(root, "x"), "--yes"], ["--download-only", join(root, "x"), "--port", "3145"]]) {
    const result = await install(args);
    assert.equal(result.code, 2, args.join(" "));
    assert.match(result.stderr, /^Next: /m);
  }
  const before = requests;
  for (const directory of ["", "relative", "-foo", join(root, "absent")]) {
    const result = await install(["--yes"], { HOME: directory });
    assert.equal(result.code, 1, directory);
    assert.match(result.stderr, /home directory/);
  }
  assert.equal(requests, before);
});

test("validation means ASCII in a UTF-8 locale", options, async () => {
  const env = { LC_ALL: "en_US.UTF-8", LANG: "en_US.UTF-8" };
  for (const version of ["v1.2.3\u00e1", "v1.2.3-\u00e9", "v1.2.\u0663"]) {
    const result = await install(["--dry-run", "--yes", "--version", version], env);
    assert.equal(result.code, 2, version);
    const packed = await run("/bin/sh", [packer, join(root, "bundle-arm64"), version, root], env);
    assert.equal(packed.code, 2, version);
  }
  const file = join(releases, "download", tag, "SHA256SUMS");
  const original = await readFile(file, "utf8");
  try {
    for (const first of ["A", "E", "\u00e1"]) {
      await writeFile(file, original.replace(/^[0-9a-f]/gm, first));
      const result = await install(["--download-only", join(root, "locale")], env);
      assert.equal(result.code, 1);
      assert.match(result.stderr, /no single valid entry/, first);
    }
  } finally {
    await writeFile(file, original);
  }
});

// The script resets PATH, so these replace a tool name in a copy of it.
test("unsupported systems and root are refused", options, async () => {
  const script = await readFile(installer, "utf8");
  for (const [from, to, message] of [
    ["$(sw_vers -productVersion)", "14.7.1", /needs macOS 15 or later; this Mac has 14\.7\.1/],
    ["$(id -u)", "0", /do not run this as root/],
    ["$(uname -s)", "Linux", /AID runs on macOS only/],
    ['"$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then\n    arch=arm64\n  else\n    case "$(uname -m)"', '0 = 1 ]; then\n    arch=arm64\n  else\n    case riscv64', /this processor \(.*\) is not supported/],
  ]) {
    assert.ok(script.includes(from));
    const result = await run("/bin/sh", ["-s", "--", "--allow-test-source", "--dry-run", "--yes"], { AID_RELEASES_BASE_URL: base }, script.replace(from, () => to));
    assert.equal(result.code, 1);
    assert.match(result.stderr, message);
  }
});

test("the packer refuses wrong tags, architectures and existing names", options, async () => {
  const bundle = join(root, "bundle-arm64");
  const pack = (directory, version) => run("/bin/sh", [packer, directory, version, root]);
  const different = await pack(bundle, "v9.8.6");
  assert.equal(different.code, 1);
  assert.match(different.stderr, /does not match the built version 9\.8\.7/);
  for (const version of ["v9.8.7-", "9.8.7", "v9.8.7/..", "v9.8.7-rc..1", ""]) assert.equal((await pack(bundle, version)).code, 2, version);

  const foreign = join(root, "bundle-foreign");
  await mkdir(foreign);
  await writeFile(join(foreign, "manifest.json"), JSON.stringify({ version: "9.8.7", platform: { arch: "../x" } }));
  const arch = await pack(foreign, "v9.8.7");
  assert.equal(arch.code, 1);
  assert.match(arch.stderr, /unsupported architecture/);

  await symlink(join(root, "nowhere"), join(root, "aid-9.8.7-darwin-arm64.tar.gz"));
  const dangling = await pack(bundle, "v9.8.7");
  assert.equal(dangling.code, 1);
  assert.match(dangling.stderr, /refusing to overwrite/);
  await assert.rejects(stat(join(root, "nowhere")));
});
