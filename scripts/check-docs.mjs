#!/usr/bin/env node
import { readdir, readFile, stat } from "node:fs/promises";
import path from "node:path";

const root = process.cwd();
const mdFiles = [];

async function walk(dir) {
  const entries = await readdir(dir, { withFileTypes: true });
  for (const entry of entries) {
    if (entry.name === ".git" || entry.name === "node_modules" || entry.name === "bin") {
      continue;
    }
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      await walk(full);
    } else if (entry.name.endsWith(".md")) {
      mdFiles.push(full);
    }
  }
}

await walk(root);
mdFiles.sort();

const linkRe = /!?\[[^\]]*\]\(([^)]+)\)/g;
const forbiddenPatterns = [
  { label: "absolute home path", re: /(?:^|[\s`"'(=])\/(?:Users|home)\/[\w.-]+\b/ },
  { label: "private harness lock", re: /harness\.lock/i },
];

let linksChecked = 0;
let errors = 0;

for (const file of mdFiles) {
  const rel = path.relative(root, file);
  const content = await readFile(file, "utf8");

  for (const { label, re } of forbiddenPatterns) {
    if (re.test(content)) {
      console.error(`ERROR ${rel}: contains forbidden ${label}`);
      errors++;
    }
  }

  for (const match of content.matchAll(linkRe)) {
    const rawTarget = match[1].trim().split(/\s+/)[0];
    if (
      !rawTarget ||
      rawTarget.startsWith("http://") ||
      rawTarget.startsWith("https://") ||
      rawTarget.startsWith("mailto:") ||
      rawTarget.startsWith("#")
    ) {
      continue;
    }
    const targetPath = rawTarget.split("#")[0];
    if (!targetPath) continue;
    linksChecked++;
    const resolved = path.resolve(path.dirname(file), targetPath);
    try {
      await stat(resolved);
    } catch {
      console.error(`ERROR ${rel}: broken relative link -> ${rawTarget}`);
      errors++;
    }
  }
}

console.log(`Checked ${mdFiles.length} Markdown file(s), ${linksChecked} relative link(s), ${errors} error(s).`);
if (errors > 0) {
  process.exit(1);
}
