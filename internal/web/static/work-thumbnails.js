// AID's own project thumbnails: the answer of /api/v1/work/covers,
// its place over the catalogue's covers, every fixed sentence about them, and
// the panel in the details sheet. A picture is taken by AID's service of a
// local server it proved to be the project's; the page names that server and
// never an address. A chosen image is redrawn here, so no file as such, and
// nothing it may carry besides its pixels, leaves the page.
import { THUMBNAIL_LIMIT, THUMBNAIL_NAME } from "./work-model.js";

export const COVERS_PATH = "/api/v1/work/covers";
export const COVERS_SCHEMA = "aid.work-covers/v1";
export const COVERS_LIMIT = 4 * 1024 * 1024;
const PROJECT_LIMIT = 1024;

export class CoversDataError extends Error {
  constructor(code) { super(code); this.code = code; }
}
const object = value => Boolean(value) && typeof value === "object" && !Array.isArray(value);
const exactly = (value, names) => object(value) && Object.keys(value).length === names.length && names.every(name => Object.hasOwn(value, name));
const text = value => typeof value === "string" && value !== "";
const stamp = value => text(value) && Number.isFinite(Date.parse(value));

// The words for why the last capture failed.
const FAILURES = {
  "browser-missing": "no supported browser was found on this Mac",
  "browser-failed": "the browser did not start or stopped early",
  "address-not-local": "the address is not on this Mac",
  "page-failed": "the page did not load",
  "page-error-status": "the page answered with an error",
  "page-left-project": "the page led to another address",
  "page-needs-sign-in": "the page asks for a sign-in",
  "page-blank": "the page stayed blank",
  "image-too-large": "the picture was too large",
  "capture-timeout": "the page took too long",
  "covers-write-failed": "the picture could not be saved"
};
const SOURCES = { taken: "Taken from the local server", chosen: "Your image" };
const REASONS = ["disabled", "unsafe-file", "unreadable", "oversize", "malformed", "foreign-host", "newer-version", "durability-uncertain"];

// Anything that is not exactly the contract is refused as a whole.
export function validateCovers(value) {
  if (!object(value) || value.schema !== COVERS_SCHEMA) throw new CoversDataError("schema");
  const refuse = () => { throw new CoversDataError("invalid"); };
  if (!exactly(value, ["schema", "available", "writable", "reason", "automatic", "browser", "busy", "projects"])
    || ["available", "writable", "automatic", "browser"].some(name => typeof value[name] !== "boolean")
    || !(value.reason === null || REASONS.includes(value.reason)) || !(value.busy === null || text(value.busy))
    || !Array.isArray(value.projects) || value.projects.length > PROJECT_LIMIT) refuse();
  const ids = new Set();
  for (const row of value.projects) {
    if (!exactly(row, ["id", "file", "source", "takenAt", "never", "failure", "failedAt"]) || !text(row.id) || ids.has(row.id) || typeof row.never !== "boolean") refuse();
    ids.add(row.id);
    if (row.file === null ? row.source !== null || row.takenAt !== null : !THUMBNAIL_NAME.test(row.file) || !Object.hasOwn(SOURCES, row.source) || !stamp(row.takenAt) || row.never) refuse();
    if (row.failure === null ? row.failedAt !== null : !Object.hasOwn(FAILURES, row.failure) || !stamp(row.failedAt)) refuse();
  }
  return value;
}

// Whether the state says what is switched off. An instance without thumbnails switches nothing off.
const known = view => Boolean(view) && (view.available || view.reason === "disabled");

// The catalogue with AID's own pictures over its covers: one kept for a
// project shows first, and a project switched off shows its title. While it is
// not known which projects are switched off, every project shows its title.
export function withCovers(directory, view) {
  if (!directory) return directory;
  if (!known(view)) return { ...directory, projects: directory.projects.map(entry => entry.kind === "project" && entry.cover ? { ...entry, cover: null } : entry) };
  if (!view.projects.length) return directory;
  const kept = new Map(view.projects.map(row => [row.id, row]));
  return {
    ...directory, projects: directory.projects.map(entry => {
      const row = entry.kind === "project" ? kept.get(entry.id) : undefined;
      if (row?.never) return { ...entry, cover: null };
      return row?.file ? { ...entry, cover: { file: row.file, captured_at: row.takenAt, source: SOURCES[row.source] } } : entry;
    })
  };
}

const REFUSALS = {
  "server-not-running": "The local server is not running or not ready.",
  "capture-busy": "Another thumbnail is being taken. Try again in a moment.",
  "cover-switched-off": "Thumbnails are switched off for this project.",
  "cover-invalid": "This image could not be used.",
  "project-unknown": "The catalogue changed. Reload and try again.",
  "address-not-local": "The address of this server is not on this Mac.",
  "cover-limit": "AID keeps no more thumbnails. Remove one first.",
  "covers-unavailable": "AID cannot keep thumbnails now.",
  "covers-write-failed": "The thumbnail could not be saved. Nothing was changed.",
  "covers-write-uncertain": "AID did not confirm that the change is saved."
};
export const refusalWords = code => Object.hasOwn(REFUSALS, code) ? REFUSALS[code] : "AID did not confirm the change.";

function clock(value, now) {
  const date = new Date(value);
  return date.toDateString() === now.toDateString() ? date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })
    : date.toLocaleDateString(undefined, { dateStyle: "medium" });
}
// What the panel of one project shows. servers are the project's running
// local servers that can be opened; cover is what its card shows now.
export function presentThumbnail(view, id, { servers = [], cover = null, now = new Date() } = {}) {
  if (!view?.available) return null;
  const row = view.projects.find(each => each.id === id) ?? null, taking = view.busy === id;
  const words = taking ? "Taking a picture of the local server…"
    : row?.never ? "Switched off. The title is shown instead."
      : row?.file ? `${SOURCES[row.source]}, ${clock(row.takenAt, now)}.`
        : cover ? "From the catalogue." : "None yet. The title is shown instead.";
  const failure = row?.failure && !taking ? `The last try (${clock(row.failedAt, now)}) did not work: ${FAILURES[row.failure]}.` : "";
  const writable = view.writable && !taking, allowed = writable && !row?.never;
  const take = !view.browser ? "Install Chrome, Edge, Brave or Chromium to take pictures."
    : !servers.length ? "Start the local server to take a picture."
      : view.busy !== null ? "A picture is being taken." : "";
  return {
    words, failure, taking, never: Boolean(row?.never), writable,
    take: { shown: !row?.never, enabled: allowed && take === "", reason: allowed ? take : "", server: servers[0]?.id ?? null, label: row?.file ? "Take again" : "Take a picture" },
    choose: allowed, remove: allowed && Boolean(row?.file)
  };
}

// --- A chosen image ---
const WIDTH = 1280, HEIGHT = 800;
// The part of an image a 16:10 thumbnail shows: a wide one from its middle, a
// tall one from its top. It is never enlarged.
export function coverCrop(width, height) {
  const w = Math.min(width, height * WIDTH / HEIGHT), h = Math.min(height, width * HEIGHT / WIDTH), scale = Math.min(1, WIDTH / w);
  return { x: (width - w) / 2, y: 0, w, h, width: Math.max(1, Math.round(w * scale)), height: Math.max(1, Math.round(h * scale)) };
}
// Resolves to the image as base64 JPEG within the thumbnail limit, or null.
async function redraw(file) {
  let bitmap = null;
  try {
    bitmap = await createImageBitmap(file);
    const at = coverCrop(bitmap.width, bitmap.height), canvas = document.createElement("canvas");
    canvas.width = at.width; canvas.height = at.height;
    const context = canvas.getContext("2d");
    context.fillStyle = "#fff"; context.fillRect(0, 0, at.width, at.height);
    context.imageSmoothingQuality = "high";
    context.drawImage(bitmap, at.x, at.y, at.w, at.h, 0, 0, at.width, at.height);
    for (const quality of [0.86, 0.7, 0.5]) {
      const blob = await new Promise(resolve => canvas.toBlob(resolve, "image/jpeg", quality));
      if (!blob || blob.size > THUMBNAIL_LIMIT) continue;
      const bytes = new Uint8Array(await blob.arrayBuffer());
      let binary = "";
      for (let i = 0; i < bytes.length; i += 0x8000) binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
      return btoa(binary);
    }
    return null;
  } catch { return null; }
  finally { bitmap?.close(); }
}

// --- The host's part ---
const make = (tag, cls, value) => { const node = document.createElement(tag); if (cls) node.className = cls; if (value != null) node.textContent = value; return node; };
const say = (node, value) => { if (node.textContent !== value) node.textContent = value; node.hidden = value === ""; };
const BUSY_POLL = 1000, RETRY = 5000, AUTOMATIC_POLL = 20000;

// Reads and changes the thumbnails and draws the open details sheet's panel
// and the automatic switch. sending is the change on its way: its controls keep their focus and
// what was chosen, and a further press waits for the answer. host: { client, covers, setTimer, clearTimer, shown, servers(id),
// coverOf(id), changed(), announce(words) }. changed() is called when other
// pictures are to be shown.
export function createThumbnails(host) {
  let view = null, generation = 0, turn = 0, timer = null, sending = null, note = { id: null, words: "" };
  let panel = null;
  const automatic = make("label", "work-automatic"), box = make("input"), automaticWords = make("span", null, "Take missing project thumbnails from running local servers");
  box.type = "checkbox"; automatic.hidden = true; automatic.append(box, automaticWords);
  box.addEventListener("change", () => { void change({ action: "automatic", on: box.checked }); });

  const shownFiles = value => JSON.stringify([known(value), (value?.projects ?? []).filter(row => row.file || row.never).map(row => [row.id, row.file, row.takenAt])]);
  const open = () => panel?.node.isConnected ? panel : null;
  function patchAll() {
    automatic.hidden = !view?.available;
    box.checked = sending?.action === "automatic" ? sending.on : Boolean(view?.automatic); box.disabled = !view?.writable;
    automatic.title = view && !view.browser ? "Install Chrome, Edge, Brave or Chromium to take pictures." : "AID opens a project's own running server in a hidden browser that reaches this Mac only.";
    if (open()) patch(); else drop();
  }
  function drop() { panel?.held?.release(); panel = null; }
  function accept(next) {
    const before = view;
    view = next;
    // A capture of an open details sheet that ended is said once.
    if (before?.busy && next.busy !== before.busy) {
      const row = next.projects.find(each => each.id === before.busy);
      if (open()?.id === before.busy) host.announce(row?.failure ? "The thumbnail could not be taken." : "Thumbnail taken.");
    }
    if (shownFiles(before) !== shownFiles(next)) {
      // The sheet is built anew for the new picture. A control of this panel that held the focus holds it again.
      const roles = ["take", "choose", "remove", "never"], active = document.activeElement;
      const from = open(), role = roles.find(each => from?.[each] === active);
      host.changed();
      patchAll();
      const to = role ? open() : null;
      if (to?.id === from?.id && to && document.activeElement !== to[role]) [to[role], ...roles.map(each => to[each])].find(control => !control.hidden && !control.disabled)?.focus();
    } else patchAll();
    schedule();
  }
  function schedule() {
    if (timer !== null) host.clearTimer(timer);
    timer = null;
    const delay = view === null ? RETRY : view.busy ? BUSY_POLL : view.automatic ? AUTOMATIC_POLL : 0;
    if (delay && host.shown()) timer = host.setTimer(() => { timer = null; void read(); }, delay);
  }
  async function read() {
    if (!host.shown() || sending) return;
    const asked = generation, mine = ++turn;
    const next = await host.client.readCovers();
    if (asked !== generation || mine !== turn || next === null) return;
    // What was held stays when a read fails; the next poll or visit asks again.
    if (next.problem) { schedule(); return; }
    accept(next);
  }
  // project is the one a refusal is said for; the API needs it with some changes only.
  async function change(body, project = null) {
    if (sending || !host.shown()) { patchAll(); return; }
    const asked = generation;
    turn++; sending = body; note = { id: null, words: "" };
    patchAll();
    const result = await host.client.changeCovers(body);
    if (asked !== generation) return;
    sending = null;
    if (result.view) { accept(result.view); return; }
    if (result.outcome !== "cancelled") {
      const words = refusalWords(result.code);
      note = { id: project, words };
      host.announce(words);
    }
    patchAll();
    void read();
  }
  async function choose(id, file) {
    const asked = generation, image = await redraw(file);
    if (asked !== generation) return;
    if (image === null) { note = { id, words: "This file could not be read as an image. Use PNG, JPEG or WebP." }; patchAll(); return; }
    await change({ action: "choose", project: id, image }, id);
  }
  function patch() {
    const now = presentThumbnail(view, panel.id, { servers: host.servers(panel.id), cover: host.coverOf(panel.id) });
    panel.node.hidden = now === null;
    if (!now) return;
    say(panel.words, now.words); say(panel.failure, now.failure);
    say(panel.note, note.id === panel.id ? note.words : now.take.shown && !now.taking ? now.take.reason : "");
    panel.server = now.take.server;
    if (panel.take.textContent !== now.take.label) panel.take.textContent = now.take.label;
    panel.take.hidden = !now.take.shown;
    // aria-disabled keeps the focus on the button while its picture is taken.
    panel.take.setAttribute("aria-disabled", String(!now.take.enabled || sending !== null));
    panel.choose.hidden = now.never; panel.choose.disabled = !now.choose;
    panel.remove.hidden = !now.remove;
    panel.never.checked = sending?.action === "never" && sending.project === panel.id ? sending.on : now.never; panel.never.disabled = !now.writable;
    void picture();
  }
  // The picture itself, as the card shows it.
  async function picture() {
    const mine = panel, cover = host.coverOf(panel.id), key = cover ? `${cover.file}\n${cover.captured_at ?? ""}` : "";
    if (mine.shown === key) return;
    mine.shown = key;
    const held = cover ? await host.covers.acquire(cover.file, cover.captured_at ?? "") : null;
    if (mine !== panel || mine.shown !== key) { held?.release(); return; }
    mine.held?.release();
    mine.held = held;
    mine.image.hidden = !held;
    if (held) mine.image.src = held.url; else { mine.image.removeAttribute("src"); if (cover) mine.shown = null; }
  }
  return {
    automatic,
    get view() { return view; },
    read, patch: patchAll,
    // The panel of a project for a details sheet that is being built.
    panel(id, name) {
      const node = make("section", "work-thumbnail"), image = make("img"), body = make("div", "work-thumbnail-body"), actions = make("div", "work-thumbnail-actions");
      image.alt = ""; image.width = 640; image.height = 400; image.hidden = true;
      const words = make("p"), failure = make("p"), said = make("p");
      const button = (label, press) => { const each = make("button", "dir-mini", label); each.type = "button"; each.addEventListener("click", press); return each; };
      const never = make("input"), neverLabel = make("label", "work-thumbnail-never"), file = make("input");
      never.type = "checkbox"; neverLabel.append(never, make("span", null, "Never show a thumbnail"));
      file.type = "file"; file.accept = "image/png,image/jpeg,image/webp"; file.hidden = true; file.setAttribute("aria-label", `Thumbnail image for ${name}`);
      drop();
      const mine = panel = { id, node, image, words, failure, note: said, never, server: null, held: null, shown: "" };
      mine.take = button("Take a picture", () => {
        if (mine.take.getAttribute("aria-disabled") !== "true" && mine.server) void change({ action: "capture", server: mine.server }, id);
      });
      mine.choose = button("Choose an image…", () => file.click());
      mine.remove = button("Remove", () => { void change({ action: "remove", project: id }, id); });
      never.addEventListener("change", () => { void change({ action: "never", project: id, on: never.checked }, id); });
      file.addEventListener("change", () => { const chosen = file.files?.[0]; file.value = ""; if (chosen) void choose(id, chosen); });
      actions.append(mine.take, mine.choose, mine.remove);
      body.append(words, failure, actions, said, neverLabel, file);
      const line = make("div", "work-thumbnail-line");
      line.append(image, body);
      node.append(make("h3", null, "Thumbnail"), line);
      patch();
      return node;
    },
    // The visit ended: nothing asked before counts and nothing polls.
    stop() {
      generation++; sending = null; note = { id: null, words: "" };
      if (timer !== null) host.clearTimer(timer);
      timer = null;
    },
    // The records left the page.
    reset() {
      this.stop();
      view = null;
      drop();
      automatic.hidden = true;
    }
  };
}
