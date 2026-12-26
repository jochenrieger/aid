#!/usr/bin/env node
// Prints the GitHub Release notes for a tag from CHANGELOG.md.
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";

// The text below "## [version]", or an empty string without such a section.
function section(changelog, version) {
  const lines = changelog.split(/\r?\n/);
  const start = lines.findIndex(line => line.startsWith(`## [${version}]`));
  if (start < 0) return "";
  const end = lines.findIndex((line, index) => index > start && line.startsWith("## "));
  return lines.slice(start + 1, end < 0 ? undefined : end).join("\n").trim();
}

export function releaseNotes(changelog, tag, repository) {
  let body = section(changelog, tag);
  const base = tag.split("-")[0];
  if (!body && base !== tag) {
    body = section(changelog, base);
    if (body) body = `${tag.startsWith(`${base}-rc.`) ? "Release candidate for" : "Prerelease of"} ${base}.\n\n${body}`;
  }
  const footer = `Install instructions: https://github.com/${repository}#quick-start\n\nThe binaries are not Developer ID signed or notarized.\n`;
  return body ? `${body}\n\n---\n\n${footer}` : footer;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [tag, repository, ...extra] = process.argv.slice(2);
  if (!tag || !repository || extra.length > 0) {
    console.error("usage: scripts/release-notes.mjs TAG OWNER/REPOSITORY");
    process.exit(2);
  }
  process.stdout.write(releaseNotes(readFileSync(new URL("../CHANGELOG.md", import.meta.url), "utf8"), tag, repository));
}
