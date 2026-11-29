// Shared DOM primitives used across the Services, Evidence, Saved names,
// History and Command palette view modules. No application state or transport.
import { HIDE_BY_DEFAULT } from "./names-view.js";

export function create(tag, value = "", className = "") {
  const element = document.createElement(tag);
  if (value) element.textContent = value;
  if (className) element.className = className;
  return element;
}

export function text(element, value) {
  // Do not replace unchanged literal nodes: their text may be selected.
  if (element.textContent !== value) element.textContent = value;
}

export function literal(value) {
  return { text: value, literal: true };
}

// A detail value that states a status carries the tone of its mark.
export function toned(value, tone) {
  return { ...(typeof value === "string" ? { text: value, literal: false } : value), tone };
}

// A line of text that states a status takes its mark and colour from the stylesheet; no tone clears both.
// The text is untouched, so a selection and a copy stay clean.
export function toneMark(element, tone) {
  if (tone) { if (element.dataset.mark !== tone) element.dataset.mark = tone; }
  else if (element.dataset.mark !== undefined) delete element.dataset.mark;
}

export function mark() {
  const element = create("span", "", "mark");
  element.setAttribute("aria-hidden", "true");
  return element;
}

export function icon(name, className = "icon") {
  // Icons come from the inline sprite in index.html; they never carry meaning alone.
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", className);
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("focusable", "false");
  const use = document.createElementNS(svg.namespaceURI, "use");
  use.setAttribute("href", `#i-${name}`);
  svg.append(use);
  return svg;
}

export function button(label, action, className = "evidence-button") {
  const node = create("button", label, className);
  node.type = "button";
  node.addEventListener("click", action);
  return node;
}

export function ordered(parent, elements) {
  elements.forEach((element, index) => {
    const at = parent.children[index];
    if (at !== element) parent.insertBefore(element, at || null);
  });
}

export function makeDetails() {
  return { element: create("dl", "", "details-list"), fields: new Map() };
}

export function updateDetails(details, fields) {
  const currentKeys = new Set(fields.map(([label]) => label));
  for (const [label, field] of details.fields) {
    if (!currentKeys.has(label)) { field.element.remove(); details.fields.delete(label); }
  }
  const elements = fields.map(([label, value]) => {
    const descriptor = typeof value === "string" ? { text: value, literal: false } : value;
    let field = details.fields.get(label);
    if (!field) {
      const element = create("div");
      const term = create("dt", label);
      const definition = create("dd");
      element.append(term, definition);
      field = { element, definition, value: null, isLiteral: null };
      details.fields.set(label, field);
    }
    if (field.isLiteral !== descriptor.literal) {
      field.value = create(descriptor.literal ? "bdi" : "span", "", descriptor.literal ? "literal" : "");
      field.definition.replaceChildren(field.value);
      field.isLiteral = descriptor.literal;
    }
    text(field.value, descriptor.text);
    toneMark(field.definition, descriptor.tone ?? null);
    return field.element;
  });
  ordered(details.element, elements);
}

export function setHidden(node, value) {
  const next = Boolean(value);
  if (node.hidden !== next) node.hidden = next;
}

// A button that may be pressed. A paused one stays focusable, so focus is never lost to a poll or to an edit in flight.
export function setEnabled(node, on) {
  if (node.getAttribute("aria-disabled") !== String(!on)) node.setAttribute("aria-disabled", String(!on));
}

export const enabled = node => node.getAttribute("aria-disabled") !== "true";

export function visible(node) {
  if (!node?.isConnected || node.closest("[hidden]") || node.getClientRects().length === 0) return false;
  for (let parent = node.parentElement; parent; parent = parent.parentElement) {
    if (parent.tagName === "DETAILS" && !parent.open) {
      const summary = [...parent.children].find(child => child.tagName === "SUMMARY");
      if (!summary?.contains(node)) return false;
    }
  }
  return true;
}

export function outsideDialogRect(dialog, event) {
  const rect = dialog.getBoundingClientRect();
  return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
}

// Tab stays inside a drawer: the last control hands on to the first and back.
export function trapTab(dialog) {
  dialog.addEventListener("keydown", event => {
    if (event.key !== "Tab") return;
    const controls = [...dialog.querySelectorAll("button, a[href], input, select, textarea, [tabindex]")]
      .filter(node => !node.disabled && node.tabIndex >= 0 && visible(node));
    const first = controls[0];
    const last = controls.at(-1);
    if (first && ((event.shiftKey && document.activeElement === first) || (!event.shiftKey && document.activeElement === last))) {
      event.preventDefault();
      (event.shiftKey ? last : first).focus();
    }
  });
}

// What an editor's or a panel's fields hold, as settleNameForm compares it. A form without a note field or a checkbox holds neither.
export const draftOf = fields => ({ name: fields.input.value, note: fields.noteInput?.value ?? "", hidden: fields.hiddenInput?.checked ?? false });
export const cleanDraft = fields => fields.input.value.trim() === fields.form.base.name && (fields.noteInput?.value.trim() ?? "") === fields.form.base.note
  && (fields.hiddenInput?.checked ?? false) === fields.form.base.hidden;

// A field that already shows its text is left alone, so its caret stays where it is.
export function showBase(fields) {
  if (fields.input.value !== fields.form.base.name) fields.input.value = fields.form.base.name;
  if (fields.noteInput && fields.noteInput.value !== fields.form.base.note) fields.noteInput.value = fields.form.base.note;
  if (fields.hiddenInput && fields.hiddenInput.checked !== fields.form.base.hidden) fields.hiddenInput.checked = fields.form.base.hidden;
}

// The checkbox "Hide by default" of a program's settings, with its label. holder is the editor or the panel it belongs
// to: while that one's edit is in flight the box keeps focus and takes no change, as the text fields take no text.
export function makeHiddenField(id, holder) {
  const label = create("label", "", "settings-hidden");
  const input = create("input");
  input.id = id;
  input.type = "checkbox";
  input.addEventListener("click", event => { if (holder.pending) event.preventDefault(); });
  label.htmlFor = id;
  label.append(input, create("span", HIDE_BY_DEFAULT));
  return { label, input };
}

// A one-line text field with its label, as every name form has them.
// Length is validated in UTF-8 bytes after trimming, never silently truncated in UTF-16 code units.
export function makeField(id, labelText) {
  const label = create("label", labelText);
  const input = create("input", "", "field-input");
  input.id = id;
  input.type = "text";
  input.autocomplete = "off";
  input.spellcheck = false;
  label.htmlFor = id;
  return { label, input };
}
