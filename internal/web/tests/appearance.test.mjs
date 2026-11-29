import test from "node:test";
import assert from "node:assert/strict";
import { APPEARANCE_KEY, mountAppearance } from "../static/appearance.js";

function element() {
  return {
    attributes: new Map(), events: new Map(), value: "", textContent: "", hidden: true,
    setAttribute(name, value) { this.attributes.set(name, value); },
    removeAttribute(name) { this.attributes.delete(name); },
    addEventListener(name, callback) { this.events.set(name, callback); },
    removeEventListener(name, callback) { if (this.events.get(name) === callback) this.events.delete(name); }
  };
}
function harness(saved, overrides = {}) {
  const values = new Map(saved === undefined ? [] : [[APPEARANCE_KEY, saved]]);
  values.set("unrelated", "preserved");
  const writes = [];
  const store = {
    getItem(key) { return values.get(key) ?? null; },
    setItem(key, value) { writes.push(["set", key, value]); values.set(key, value); },
    removeItem(key) { writes.push(["remove", key]); values.delete(key); },
    ...overrides
  };
  const ui = Object.fromEntries(["root", "control", "notice", "lightMeta", "darkMeta"].map(key => [key, element()]));
  const cleanup = mountAppearance({ ...ui, storage: () => store });
  return { ...ui, values, writes, cleanup, choose(value) { ui.control.value = value; ui.control.events.get("change")(); } };
}

test("system appearance follows media queries without creating a preference", () => {
  const h = harness();
  assert.equal(h.control.value, "system");
  assert.equal(h.root.attributes.has("data-theme"), false);
  assert.equal(h.lightMeta.attributes.get("media"), "(prefers-color-scheme: light)");
  assert.equal(h.darkMeta.attributes.get("media"), "(prefers-color-scheme: dark)");
  assert.deepEqual(h.writes, []);
});
test("explicit choices restore and persist only their bounded public preference", () => {
  const h = harness("dark");
  assert.equal(h.root.attributes.get("data-theme"), "dark");
  assert.equal(h.darkMeta.attributes.has("media"), false);
  assert.equal(h.lightMeta.attributes.get("media"), "not all");
  h.choose("light");
  assert.equal(h.root.attributes.get("data-theme"), "light");
  assert.equal(h.lightMeta.attributes.has("media"), false);
  assert.equal(h.darkMeta.attributes.get("media"), "not all");
  assert.deepEqual(h.writes, [["set", APPEARANCE_KEY, "light"]]);
  h.choose("system");
  assert.equal(h.root.attributes.has("data-theme"), false);
  assert.equal(h.values.has(APPEARANCE_KEY), false);
  assert.equal(h.values.get("unrelated"), "preserved");
  assert.equal(h.darkMeta.attributes.get("media"), "(prefers-color-scheme: dark)");
});
test("invalid saved or supplied choices never become attributes or persisted values", () => {
  const h = harness("<img src=x onerror=alert(1)>");
  assert.equal(h.control.value, "system");
  assert.deepEqual(h.writes, []);
  h.choose("unexpected");
  assert.equal(h.control.value, "system");
  assert.equal(h.root.attributes.has("data-theme"), false);
  assert.deepEqual(h.writes, [["remove", APPEARANCE_KEY]]);
});
test("blocked reads and writes keep appearance controls usable with honest feedback", () => {
  const fail = () => { throw new Error("blocked"); };
  const h = harness(undefined, { getItem: fail, setItem: fail, removeItem: fail });
  assert.equal(h.control.value, "system");
  assert.equal(h.notice.hidden, false);
  h.choose("dark");
  assert.equal(h.root.attributes.get("data-theme"), "dark");
  assert.match(h.notice.textContent, /could not be saved/);
  h.choose("system");
  assert.equal(h.root.attributes.has("data-theme"), false);
  assert.match(h.notice.textContent, /could not be saved/);
  h.cleanup();
  assert.equal(h.control.events.size, 0);
});
test("a denied storage accessor also falls back without blocking page setup", () => {
  const ui = Object.fromEntries(["root", "control", "notice", "lightMeta", "darkMeta"].map(key => [key, element()]));
  mountAppearance({ ...ui, storage: () => { throw new Error("denied"); } });
  ui.control.value = "light";
  ui.control.events.get("change")();
  assert.equal(ui.root.attributes.get("data-theme"), "light");
  assert.equal(ui.notice.hidden, false);
});
