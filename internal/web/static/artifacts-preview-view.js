// Bounded read-only previews for Artifacts: authenticated thumbnail contact sheet,
// modal image lightbox with keyboard navigation, inline UTF-8 script/log snippets,
// progressive member disclosure, and strict object-URL revocation.
import { bytes } from './artifacts-model.js';
import { outsideDialogRect, trapTab } from './dom-helpers.js';

const el = (tag, value, cls) => {
  const n = document.createElement(tag);
  if (value != null) n.textContent = String(value);
  if (cls) n.className = cls;
  return n;
};

const RASTER_EXTS = new Set(['png', 'jpg', 'jpeg', 'gif']);
const TEXT_EXTS = new Set([
  'sh', 'bash', 'zsh', 'py', 'js', 'mjs', 'cjs', 'ts', 'mts',
  'go', 'sql', 'log', 'txt', 'md', 'json', 'jsonl', 'yaml', 'yml',
  'toml', 'css', 'html'
]);
const SENSITIVE_EXACT = new Set([
  '.ssh', '.aws', '.gnupg', '.config', '.keychain',
  'settings.json', 'auth.json', '.netrc', '.npmrc', '.pypirc'
]);
const SENSITIVE_PREFIXES = ['.env', 'credentials', 'id_rsa', 'id_ed25519'];
const SENSITIVE_SUFFIXES = ['.pem', '.key', '.p12', '.pfx', '.kdbx', '.cookies'];

export const MAX_CONTACT_SHEET_THUMBS = 12;
export const INITIAL_MEMBER_ROWS = 12;
export const MAX_EXPANDED_MEMBER_ROWS = 200;

function memberExtension(member) {
  const rawType = typeof member?.type === 'string' ? member.type.replace(/^\./, '').toLowerCase() : '';
  if (rawType && rawType !== 'file') return rawType;
  const rel = String(member?.relative_path || member?.path || '');
  const base = rel.split('/').at(-1) || '';
  const dot = base.lastIndexOf('.');
  return dot > 0 ? base.slice(dot + 1).toLowerCase() : '';
}

export function isSensitiveMemberPath(member) {
  const rel = String(member?.relative_path || member?.path || '');
  for (const seg of rel.split('/')) {
    if (!seg) continue;
    const lower = seg.toLowerCase();
    if (SENSITIVE_EXACT.has(lower)) return true;
    if (SENSITIVE_PREFIXES.some(prefix => lower.startsWith(prefix))) return true;
    if (SENSITIVE_SUFFIXES.some(suffix => lower.endsWith(suffix))) return true;
    if (lower.includes('token') || lower.includes('secret')) return true;
  }
  return false;
}

export function isRasterImageMember(member) {
  if (!member || isSensitiveMemberPath(member)) return false;
  return RASTER_EXTS.has(memberExtension(member));
}

export function isTextPreviewMember(member) {
  if (!member || isSensitiveMemberPath(member)) return false;
  return TEXT_EXTS.has(memberExtension(member));
}

export function previewErrorLabel(errorCode, status) {
  if (errorCode === 'preview-changed' || status === 409) return 'File changed since last scan. Rescan to preview.';
  if (errorCode === 'preview-too-large' || status === 413) return 'Preview skipped: file exceeds preview size limit.';
  if (errorCode === 'preview-binary' || errorCode === 'preview-unsupported' || status === 415) return 'Preview not shown for this file type.';
  if (errorCode === 'preview-not-found' || status === 404) return 'Preview unavailable for this member.';
  if (errorCode === 'timeout') return 'Preview timed out.';
  return 'Preview unavailable.';
}

// Owns all active blob object URLs and in-flight preview AbortControllers for
// the Artifacts area. Every bundle switch, lightbox close, area leave, inventory
// reload, and logout revokes all minted URLs cleanly.
export function createPreviewSession({
  client,
  createURL = blob => URL.createObjectURL(blob),
  revokeURL = url => URL.revokeObjectURL(url)
} = {}) {
  const activeUrls = new Set();
  const controllers = new Set();
  let epoch = 0;
  let lightboxUrl = null;
  let lightboxController = null;

  function mint(blob) {
    const url = createURL(blob);
    activeUrls.add(url);
    return url;
  }

  function revoke(url) {
    if (!url || !activeUrls.has(url)) return;
    activeUrls.delete(url);
    try { revokeURL(url); } catch { /* Already revoked or environment ended. */ }
  }

  function closeLightbox() {
    if (lightboxController) {
      controllers.delete(lightboxController);
      lightboxController.abort();
      lightboxController = null;
    }
    if (lightboxUrl) {
      revoke(lightboxUrl);
      lightboxUrl = null;
    }
  }

  function revokeAll() {
    epoch++;
    closeLightbox();
    for (const ctrl of [...controllers]) {
      controllers.delete(ctrl);
      ctrl.abort();
    }
    for (const url of [...activeUrls]) {
      revoke(url);
    }
  }

  async function loadThumb(bundleId, memberIndex) {
    const startEpoch = epoch;
    const ctrl = new AbortController();
    controllers.add(ctrl);
    try {
      const res = await client.fetchArtifactPreview(bundleId, memberIndex, 'thumb', { signal: ctrl.signal });
      if (startEpoch !== epoch || ctrl.signal.aborted) {
        return { ok: false, url: null, status: 0, errorCode: 'cancelled' };
      }
      if (!res?.ok || !res.blob) {
        return { ok: false, url: null, status: res?.status ?? 0, errorCode: res?.errorCode ?? 'preview-not-found' };
      }
      return { ok: true, url: mint(res.blob), status: res.status, errorCode: null };
    } catch {
      return { ok: false, url: null, status: 0, errorCode: 'network' };
    } finally {
      controllers.delete(ctrl);
    }
  }

  async function loadImage(bundleId, memberIndex) {
    closeLightbox();
    const startEpoch = epoch;
    const ctrl = new AbortController();
    lightboxController = ctrl;
    controllers.add(ctrl);
    try {
      const res = await client.fetchArtifactPreview(bundleId, memberIndex, 'image', { signal: ctrl.signal });
      if (startEpoch !== epoch || lightboxController !== ctrl || ctrl.signal.aborted) {
        return { ok: false, url: null, status: 0, errorCode: 'cancelled' };
      }
      if (!res?.ok || !res.blob) {
        return { ok: false, url: null, status: res?.status ?? 0, errorCode: res?.errorCode ?? 'preview-not-found' };
      }
      const url = mint(res.blob);
      lightboxUrl = url;
      return { ok: true, url, status: res.status, errorCode: null };
    } catch {
      return { ok: false, url: null, status: 0, errorCode: 'network' };
    } finally {
      controllers.delete(ctrl);
      if (lightboxController === ctrl) lightboxController = null;
    }
  }

  async function loadText(bundleId, memberIndex) {
    const startEpoch = epoch;
    const ctrl = new AbortController();
    controllers.add(ctrl);
    try {
      const res = await client.fetchArtifactPreview(bundleId, memberIndex, 'text', { signal: ctrl.signal });
      if (startEpoch !== epoch || ctrl.signal.aborted) {
        return { ok: false, text: null, status: 0, errorCode: 'cancelled' };
      }
      if (!res?.ok || !res.text) {
        return { ok: false, text: null, status: res?.status ?? 0, errorCode: res?.errorCode ?? 'preview-not-found' };
      }
      return { ok: true, text: res.text, status: res.status, errorCode: null };
    } catch {
      return { ok: false, text: null, status: 0, errorCode: 'network' };
    } finally {
      controllers.delete(ctrl);
    }
  }

  return {
    get activeCount() { return activeUrls.size; },
    get hasLightboxUrl() { return lightboxUrl !== null; },
    loadThumb,
    loadImage,
    loadText,
    closeLightbox,
    revokeAll
  };
}

export function createLightbox({ session }) {
  const dialog = el('dialog', null, 'artifact-lightbox');
  dialog.setAttribute('aria-labelledby', 'artifact-lightbox-title');
  const head = el('div', null, 'artifact-lightbox-head');
  const titleWrap = el('div', null, 'artifact-lightbox-title-wrap');
  const title = el('h3', '', 'artifact-lightbox-title');
  title.id = 'artifact-lightbox-title';
  const meta = el('span', '', 'artifact-lightbox-meta');
  titleWrap.append(title, meta);
  const controls = el('div', null, 'artifact-lightbox-controls');
  const prevBtn = el('button', 'Previous', 'artifact-lightbox-nav');
  prevBtn.type = 'button';
  prevBtn.setAttribute('aria-label', 'Previous image');
  const nextBtn = el('button', 'Next', 'artifact-lightbox-nav');
  nextBtn.type = 'button';
  nextBtn.setAttribute('aria-label', 'Next image');
  const closeBtn = el('button', 'Close', 'artifact-lightbox-close');
  closeBtn.type = 'button';
  closeBtn.setAttribute('aria-label', 'Close image preview');
  controls.append(prevBtn, nextBtn, closeBtn);
  head.append(titleWrap, controls);

  const stage = el('div', null, 'artifact-lightbox-stage');
  const statusEl = el('p', '', 'artifact-lightbox-status');
  statusEl.setAttribute('role', 'status');
  const img = el('img', null, 'artifact-lightbox-img');
  img.alt = '';
  img.hidden = true;
  stage.append(statusEl, img);
  dialog.append(head, stage);

  trapTab(dialog);

  let currentBundle = null;
  let items = [];
  let currentIndex = 0;
  let triggerElement = null;
  let loadRun = 0;
  let backdropDown = false;

  async function showAt(index) {
    if (!currentBundle || !items.length) return;
    const total = items.length;
    currentIndex = ((index % total) + total) % total;
    const item = items[currentIndex];
    const run = ++loadRun;
    const name = item.member.relative_path || item.member.path || `Image ${currentIndex + 1}`;
    title.textContent = name;
    meta.textContent = `${(currentIndex + 1).toLocaleString()} of ${total.toLocaleString()} · ${bytes(item.member.size)}`;
    prevBtn.disabled = total <= 1;
    nextBtn.disabled = total <= 1;
    img.hidden = true;
    img.removeAttribute('src');
    img.alt = name;
    statusEl.textContent = 'Loading full image…';
    statusEl.hidden = false;

    const res = await session.loadImage(currentBundle.id, item.index);
    if (run !== loadRun || !dialog.open) return;
    if (!res.ok || !res.url) {
      statusEl.textContent = previewErrorLabel(res.errorCode, res.status);
      statusEl.hidden = false;
      img.hidden = true;
      return;
    }
    img.src = res.url;
    img.hidden = false;
    statusEl.hidden = true;
  }

  function close({ restoreFocus = true } = {}) {
    loadRun++;
    session.closeLightbox();
    img.hidden = true;
    img.removeAttribute('src');
    statusEl.textContent = '';
    if (dialog.open) dialog.close();
    const target = triggerElement;
    triggerElement = null;
    currentBundle = null;
    items = [];
    if (restoreFocus && target?.isConnected) {
      target.focus({ preventScroll: true });
    }
  }

  prevBtn.addEventListener('click', () => { void showAt(currentIndex - 1); });
  nextBtn.addEventListener('click', () => { void showAt(currentIndex + 1); });
  closeBtn.addEventListener('click', () => { close({ restoreFocus: true }); });

  dialog.addEventListener('keydown', event => {
    if (event.key === 'ArrowLeft') {
      event.preventDefault();
      void showAt(currentIndex - 1);
    } else if (event.key === 'ArrowRight') {
      event.preventDefault();
      void showAt(currentIndex + 1);
    }
  });
  dialog.addEventListener('mousedown', event => {
    backdropDown = event.target === dialog && outsideDialogRect(dialog, event);
  });
  dialog.addEventListener('click', event => {
    const wasDown = backdropDown;
    backdropDown = false;
    if (event.detail > 0 && wasDown && event.target === dialog && outsideDialogRect(dialog, event)) {
      close({ restoreFocus: true });
    }
  });
  dialog.addEventListener('close', () => {
    loadRun++;
    session.closeLightbox();
    img.hidden = true;
    img.removeAttribute('src');
    const target = triggerElement;
    triggerElement = null;
    currentBundle = null;
    items = [];
    if (target?.isConnected) target.focus({ preventScroll: true });
  });

  return {
    element: dialog,
    get open() { return dialog.open; },
    openFor(bundle, imageItems, startIndex = 0, origin = null) {
      if (!bundle || !Array.isArray(imageItems) || !imageItems.length) return false;
      currentBundle = bundle;
      items = imageItems;
      triggerElement = origin || document.activeElement;
      if (!dialog.open) dialog.showModal();
      void showAt(startIndex);
      closeBtn.focus({ preventScroll: true });
      return true;
    },
    close
  };
}

export function renderContactSheet(container, bundle, { session, onOpenLightbox }) {
  if (!bundle || bundle.protected) return { imageItems: [], cleanup() {} };
  const members = Array.isArray(bundle.members) ? bundle.members : [];
  const allImages = [];
  members.forEach((member, index) => {
    if (isRasterImageMember(member)) allImages.push({ member, index });
  });
  if (!allImages.length) return { imageItems: [], cleanup() {} };

  const visibleImages = allImages.slice(0, MAX_CONTACT_SHEET_THUMBS);
  const section = el('section', null, 'artifact-detail-section artifact-contact-section');
  const headingRow = el('div', null, 'artifact-section-head');
  headingRow.append(
    el('h4', 'Image previews'),
    el('span', allImages.length > visibleImages.length
      ? `${visibleImages.length.toLocaleString()} shown of ${allImages.length.toLocaleString()} images`
      : `${visibleImages.length.toLocaleString()} ${visibleImages.length === 1 ? 'image' : 'images'}`, 'artifact-muted')
  );
  const grid = el('div', null, 'artifact-contact-sheet');
  section.append(headingRow, grid);
  container.append(section);

  let observer = null;
  let disposed = false;

  const cards = visibleImages.map((entry, imgPos) => {
    const btn = el('button', null, 'artifact-thumb-card');
    btn.type = 'button';
    const rel = entry.member.relative_path || entry.member.path || `Image ${imgPos + 1}`;
    btn.setAttribute('aria-label', `Preview ${rel} (${bytes(entry.member.size)})`);
    const frame = el('div', null, 'artifact-thumb-frame');
    const placeholder = el('span', 'Loading…', 'artifact-thumb-state');
    const img = el('img', null, 'artifact-thumb-img');
    img.alt = rel;
    img.hidden = true;
    frame.append(placeholder, img);

    const caption = el('span', null, 'artifact-thumb-caption');
    const nameEl = el('span', rel.split('/').at(-1) || rel, 'artifact-thumb-name');
    nameEl.title = rel;
    caption.append(nameEl, el('span', bytes(entry.member.size), 'artifact-thumb-size'));
    btn.append(frame, caption);
    btn.addEventListener('click', () => {
      onOpenLightbox(allImages, imgPos, btn);
    });
    grid.append(btn);

    let loaded = false;
    const load = async () => {
      if (loaded || disposed) return;
      loaded = true;
      const res = await session.loadThumb(bundle.id, entry.index);
      if (disposed || !btn.isConnected) return;
      if (!res.ok || !res.url) {
        placeholder.textContent = res.status === 415 || res.errorCode === 'preview-unsupported'
          ? 'Unsupported format'
          : res.status === 409 || res.errorCode === 'preview-changed'
            ? 'Changed since scan'
            : 'Preview unavailable';
        placeholder.hidden = false;
        img.hidden = true;
        return;
      }
      img.src = res.url;
      img.hidden = false;
      placeholder.hidden = true;
    };
    return { btn, load };
  });

  if (typeof IntersectionObserver === 'function') {
    observer = new IntersectionObserver(entries => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        observer?.unobserve(entry.target);
        entry.target._artifactThumbLoad?.();
      }
    }, { rootMargin: '120px 0px' });
    cards.forEach(({ btn, load }, idx) => {
      btn._artifactThumbLoad = load;
      if (idx < 4) void load();
      else observer.observe(btn);
    });
  } else {
    cards.forEach(({ load }) => { void load(); });
  }

  return {
    element: section,
    imageItems: allImages,
    firstTrigger: cards[0]?.btn || null,
    cleanup() {
      disposed = true;
      observer?.disconnect();
      observer = null;
      for (const { btn } of cards) {
        const img = btn.querySelector('img');
        if (img) {
          img.hidden = true;
          img.removeAttribute('src');
        }
      }
      section.remove();
    }
  };
}

export function renderMemberList(container, bundle, { session }) {
  const section = el('section', null, 'artifact-detail-section artifact-members-section');
  const members = Array.isArray(bundle.members) ? bundle.members : [];
  const totalCount = Number(bundle.members_total ?? bundle.files ?? members.length);
  const cappedMembers = members.slice(0, MAX_EXPANDED_MEMBER_ROWS);
  let expanded = false;
  let query = '';

  const head = el('div', null, 'artifact-section-head');
  head.append(el('h4', 'Members'));
  const summary = el('span', '', 'artifact-muted');
  head.append(summary);
  section.append(head);

  let filterInput = null;
  if (cappedMembers.length > 10) {
    const filterWrap = el('div', null, 'artifact-member-filter-wrap');
    filterInput = el('input', null, 'artifact-member-filter');
    filterInput.type = 'search';
    filterInput.placeholder = 'Filter indexed members';
    filterInput.setAttribute('aria-label', 'Filter indexed members');
    filterInput.autocomplete = 'off';
    filterInput.spellcheck = false;
    filterWrap.append(filterInput);
    section.append(filterWrap);
  }

  const list = el('ul', null, 'artifact-members');
  const expandBtn = el('button', '', 'artifact-members-more');
  expandBtn.type = 'button';
  expandBtn.hidden = true;
  section.append(list, expandBtn);
  container.append(section);

  const snippetStates = new Map();
  const renderedRows = new Map();
  let firstTextToggle = null;
  let disposed = false;

  function renderSnippetBox(li, state) {
    const existing = li.querySelector(':scope > .artifact-snippet-box');
    if (!state.open) {
      existing?.remove();
      return;
    }
    const box = existing || el('div', null, 'artifact-snippet-box');
    box.replaceChildren();
    if (state.loading) {
      box.append(el('p', 'Loading snippet…', 'artifact-muted'));
    } else if (state.error) {
      box.append(el('p', state.error, 'artifact-muted'));
    } else if (state.text) {
      const snippetHead = el('div', null, 'artifact-snippet-head');
      const lineCount = Number(state.text.lineCount ?? state.text.lines.length);
      snippetHead.append(el('span', `${lineCount.toLocaleString()} ${lineCount === 1 ? 'line' : 'lines'} · ${bytes(state.text.totalBytes)}`, 'artifact-muted'));
      if (state.text.truncated) {
        snippetHead.append(el('span', 'Truncated', 'artifact-badge-muted'));
      }
      const pre = el('pre', null, 'artifact-snippet');
      const code = el('code');
      // Strictly textContent, never HTML parsing.
      code.textContent = state.text.lines.join('\n');
      pre.append(code);
      box.append(snippetHead, pre);
    }
    if (!existing) li.append(box);
  }

  function updateToggleButton(toggle, rel, open) {
    toggle.textContent = open ? 'Hide snippet' : 'Preview';
    toggle.setAttribute('aria-expanded', String(open));
    toggle.setAttribute('aria-label', `${open ? 'Hide' : 'Preview'} ${rel}`);
  }

  function draw() {
    if (disposed) return;
    list.replaceChildren();
    renderedRows.clear();
    firstTextToggle = null;
    const q = query.trim().toLocaleLowerCase();
    const indexed = cappedMembers.map((member, index) => ({ member, index }));
    const matching = q
      ? indexed.filter(({ member }) => `${member.relative_path || member.path || ''} ${member.type || ''}`.toLocaleLowerCase().includes(q))
      : indexed;
    const shown = expanded || q ? matching : matching.slice(0, INITIAL_MEMBER_ROWS);
    const truncatedByServer = totalCount > members.length;
    summary.textContent = truncatedByServer
      ? `${shown.length.toLocaleString()} shown of ${members.length.toLocaleString()} indexed (${totalCount.toLocaleString()} total). Paths are text only.`
      : `${shown.length.toLocaleString()} shown of ${totalCount.toLocaleString()} members. Paths are text only.`;

    for (const { member, index } of shown) {
      const li = el('li', null, 'artifact-member-item');
      const row = el('div', null, 'artifact-member-row');
      const rel = member.relative_path ?? member.path ?? 'Unknown path';
      const pathCode = el('code', rel);
      const meta = el('span', `${member.type || 'file'} · ${bytes(member.size)}`, 'artifact-member-meta');

      const canTextPreview = !bundle.protected && isTextPreviewMember(member);
      const isImage = !bundle.protected && isRasterImageMember(member);
      const state = snippetStates.get(index) || { open: false, loading: false, text: null, error: null };

      if (canTextPreview) {
        const toggle = el('button', '', 'artifact-snippet-toggle');
        toggle.type = 'button';
        updateToggleButton(toggle, rel, state.open);
        renderedRows.set(index, { li, toggle, rel });
        if (!firstTextToggle) firstTextToggle = toggle;
        toggle.addEventListener('click', async () => {
          if (disposed) return;
          const current = snippetStates.get(index) || { open: false, loading: false, text: null, error: null };
          if (current.open) {
            current.open = false;
            snippetStates.set(index, current);
            const activeRow = renderedRows.get(index);
            if (activeRow && activeRow.li.isConnected) {
              updateToggleButton(activeRow.toggle, activeRow.rel, false);
              renderSnippetBox(activeRow.li, current);
            }
            return;
          }
          current.open = true;
          snippetStates.set(index, current);
          if (!current.text && !current.error && !current.loading) {
            current.loading = true;
            const activeBefore = renderedRows.get(index);
            if (activeBefore && activeBefore.li.isConnected) {
              updateToggleButton(activeBefore.toggle, activeBefore.rel, true);
              renderSnippetBox(activeBefore.li, current);
            }
            const res = await session.loadText(bundle.id, index);
            if (disposed) return;
            current.loading = false;
            if (res.ok && res.text) {
              current.text = res.text;
              current.error = null;
            } else if (res.errorCode !== 'cancelled') {
              current.error = previewErrorLabel(res.errorCode, res.status);
            } else {
              current.open = false;
            }
          }
          snippetStates.set(index, current);
          const activeAfter = renderedRows.get(index);
          if (activeAfter && activeAfter.li.isConnected) {
            updateToggleButton(activeAfter.toggle, activeAfter.rel, current.open);
            renderSnippetBox(activeAfter.li, current);
          }
        });
        row.append(pathCode, meta, toggle);
      } else {
        const noteText = bundle.protected
          ? 'Protected bundle: preview disabled'
          : isImage
            ? 'Shown in image previews above'
            : 'Preview not shown for this file type';
        const badge = el('span', noteText, 'artifact-member-note');
        row.append(pathCode, meta, badge);
      }
      li.append(row);

      if (canTextPreview && state.open) {
        renderSnippetBox(li, state);
      }
      list.append(li);
    }

    if (!shown.length) {
      list.append(el('li', q ? 'No indexed members match this filter.' : 'No member details available.', 'artifact-muted'));
    }

    const remaining = matching.length - shown.length;
    if (!expanded && !q && remaining > 0) {
      expandBtn.textContent = `Show all ${matching.length.toLocaleString()} indexed members`;
      expandBtn.hidden = false;
    } else if (expanded && !q && matching.length > INITIAL_MEMBER_ROWS) {
      expandBtn.textContent = `Show fewer members`;
      expandBtn.hidden = false;
    } else {
      expandBtn.hidden = true;
    }
  }

  expandBtn.addEventListener('click', () => {
    expanded = !expanded;
    draw();
  });
  if (filterInput) {
    filterInput.addEventListener('input', () => {
      query = filterInput.value;
      draw();
    });
  }
  draw();

  if (bundle.types && Object.keys(bundle.types).length) {
    section.append(el('p', Object.entries(bundle.types).map(([k, v]) => `${k || '(no extension)'}: ${Number(v).toLocaleString()}`).join(' · '), 'artifact-muted artifact-types-line'));
  }

  return {
    toggleFirstTextPreview() {
      if (disposed || !firstTextToggle) return false;
      firstTextToggle.click();
      return true;
    },
    cleanup() {
      disposed = true;
      snippetStates.clear();
      renderedRows.clear();
      firstTextToggle = null;
      section.remove();
    }
  };
}
