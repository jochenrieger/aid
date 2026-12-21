import test from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { SOURCE_ICONS, SOURCE_NAMES } from "../static/model.js";

const staticDir = new URL("../static/", import.meta.url);

test("every source has an icon of its own", () => {
  assert.deepEqual(Object.keys(SOURCE_ICONS).sort(), Object.keys(SOURCE_NAMES).sort());
});

test("every #i-* icon symbol referenced in JS or HTML exists in index.html", () => {
  const indexHtml = readFileSync(new URL("index.html", staticDir), "utf8");
  const defined = new Set([...indexHtml.matchAll(/<symbol\s+id="(i-[^"]+)"/g)].map(m => m[1]));
  assert.ok(defined.size > 0, "index.html defines inline icon symbols");

  const referenced = new Set();
  for (const m of indexHtml.matchAll(/href="#(i-[a-z0-9-]+)"/g)) referenced.add(m[1]);

  for (const name of readdirSync(staticDir).filter(f => f.endsWith(".js"))) {
    const src = readFileSync(new URL(name, staticDir), "utf8");
    for (const m of src.matchAll(/#(i-[a-z0-9-]+)/g)) referenced.add(m[1]);
    if (src.includes("#i-") || src.includes('./dom-helpers.js')) {
      for (const m of src.matchAll(/\bicon\(\s*["']([a-z0-9-]+)["']/g)) referenced.add(`i-${m[1]}`);
    }
    for (const m of src.matchAll(/\bSOURCE_ICONS\s*=\s*\{([^}]+)\}/g)) {
      for (const v of m[1].matchAll(/:\s*["']([a-z0-9-]+)["']/g)) referenced.add(`i-${v[1]}`);
    }
    for (const m of src.matchAll(/\bRECORD_ICONS\s*=\s*\{([^}]+)\}/g)) {
      for (const v of m[1].matchAll(/:\s*["']([a-z0-9-]+)["']/g)) referenced.add(`i-${v[1]}`);
    }
  }

  const missing = [...referenced].filter(id => !defined.has(id)).sort();
  assert.deepEqual(missing, [], `all referenced icon symbols must exist in index.html (missing: ${missing.join(", ")})`);
});

test("no stylesheet places pseudo-elements inside :is(...) selectors", () => {
  for (const name of readdirSync(staticDir).filter(f => f.endsWith(".css"))) {
    const css = readFileSync(new URL(name, staticDir), "utf8");
    const matches = [...css.matchAll(/:is\([^)]*::[^)]*\)/g)];
    assert.deepEqual(matches.map(m => m[0]), [], `${name} must not place pseudo-elements inside :is(...)`);
  }
});
