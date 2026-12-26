import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { releaseNotes } from "./release-notes.mjs";

const root = new URL("..", import.meta.url);
const changelog = "# Changelog\n\nIntro\n\n## [v1.1.0-rc.2]\n\n- candidate\n\n## [v1.1.0] - 2027-01-01\n\n- `$(final)`\n\n### Detail\n\n- more\n\n## [v1.0.0]\n\n- old\n";
const footer = "Install instructions: https://github.com/owner/aid#quick-start\n\nThe binaries are not Developer ID signed or notarized.\n";
const notes = tag => releaseNotes(changelog, tag, "owner/aid");

test("a tag gets its own section, up to the next version", () => {
  assert.equal(notes("v1.1.0"), `- \`$(final)\`\n\n### Detail\n\n- more\n\n---\n\n${footer}`);
  assert.equal(notes("v1.1.0-rc.2"), `- candidate\n\n---\n\n${footer}`);
  assert.equal(notes("v1.0.0"), `- old\n\n---\n\n${footer}`, "the last section ends with the file");
});

test("a prerelease without a section uses the final version's and says so", () => {
  assert.equal(notes("v1.0.0-rc.1"), `Release candidate for v1.0.0.\n\n- old\n\n---\n\n${footer}`);
  assert.match(notes("v1.1.0-rc.20"), /^Release candidate for v1\.1\.0\.\n\n- `\$\(final\)`/, "rc.2 is not a prefix match");
  assert.match(notes("v1.0.0-beta.1"), /^Prerelease of v1\.0\.0\.\n\n- old/);
});

test("a tag without any section still gets the install link and the signing notice", () => {
  for (const tag of ["v2.0.0", "v2.0.0-rc.1", "v1.0", "v1x0.0"]) assert.equal(notes(tag), footer, tag);
});

test("the command prints notes for the current version from the real changelog", () => {
  const version = /^const CollectorVersion = "(.*)"$/m.exec(readFileSync(new URL("internal/model/model.go", root), "utf8"))[1];
  const run = (...args) => spawnSync(process.execPath, [fileURLToPath(new URL("scripts/release-notes.mjs", root)), ...args], { encoding: "utf8" });
  const result = run(`v${version}-rc.1`, "owner/aid");
  assert.equal(result.status, 0, result.stderr);
  assert.ok(result.stdout.endsWith(`\n\n---\n\n${footer}`), `CHANGELOG.md has no section for v${version}`);
  assert.equal(run("v1.0.0").status, 2);
});

test("the changelog reads well on a release page", () => {
  const text = readFileSync(new URL("CHANGELOG.md", root), "utf8");
  // A release page does not resolve relative links and shows every line break.
  assert.doesNotMatch(text, /\]\((?!https:\/\/)/, "use absolute links");
  assert.doesNotMatch(text, /[^\n]\n(?!\n|- |$)/, "keep each entry on one line");
});
