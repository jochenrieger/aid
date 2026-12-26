// Visual triage desk for Artifacts (Plan 032-04): scopes with Purge queue and
// Task / Expiring, By-Project grouping with scoped project rescan, quick filter
// chips, sort options, 1-click & bulk decisions, keyboard triage, and bounded
// authenticated previews with strict object-URL revocation.
import {
  SCOPES, FILTER_GROUPS, SORT_OPTIONS,
  scopeCounts, movableBundles, purgeQueueSummary, artifactStatus, bundleCount,
  choices, recreations, evidenceKinds, branchStatuses, provenanceSources,
  currentRecord, bundleState, effectiveLifecycle, stateLabel, bundleName,
  bytes, date, ageDays, formatAge, decisionReason, formatExpiry, formatRevisit, staleWords, formatSignalHint, formatCompactHint,
  issueSummary, filterBundles, groupBundlesByProject, normalizeProjectPath,
  bundleProjectLabel, bundleTypeSummary, gitStatusBadge,
  scanStaleness, decisionEligibility, decisionErrorMessage,
  formatPurgeActionLabel, formatPurgeReceiptSummary, purgeErrorMessage, purgeRefusalLabel,
  classifyPurgeReceiptOutcomes, readArtifactView, saveArtifactViewPatch, defaultArtifactView,
  decisionToastText, undoErrorMessage
} from './artifacts-model.js';
import {
  SHORTCUT_LEGEND, buildDecisionItem, buildDecisionPayload, bulkChoiceAvailability,
  formatBatchTriagePrompt, createBulkSelection, resolveTriageKeyAction
} from './artifacts-triage.js';
import {
  createPreviewSession, createLightbox, renderContactSheet, renderMemberList
} from './artifacts-preview-view.js';
import { ARTIFACTS_ROOT_MODE_LABELS } from './artifacts-config-model.js';
import { renderHarnessRollups } from './artifacts-harness-view.js';
import { createPurgeDialog } from './artifacts-purge-dialog.js';
import { outsideDialogRect, trapTab } from './dom-helpers.js';

const el = (tag, value, cls) => {
  const n = document.createElement(tag);
  if (value != null) n.textContent = String(value);
  if (cls) n.className = cls;
  return n;
};
function icon(name, cls = 'icon') {
  const n = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  n.setAttribute('class', cls);
  n.setAttribute('aria-hidden', 'true');
  n.setAttribute('focusable', 'false');
  const use = document.createElementNS(n.namespaceURI, 'use');
  use.setAttribute('href', `#i-${name}`);
  n.append(use);
  return n;
}
function utility(label, name, action) {
  const b = el('button', null, 'artifact-utility');
  b.type = 'button';
  b.title = label;
  b.setAttribute('aria-label', label);
  b.append(icon(name));
  b.addEventListener('click', action);
  return b;
}
const integer = v => Number(v ?? 0).toLocaleString();
const fileCount = v => `${integer(v)} ${Number(v) === 1 ? 'file' : 'files'}`;
const scrollToNode = node => {
  node.focus({ preventScroll: true });
  node.scrollIntoView({
    block: 'start',
    behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth'
  });
};
const string = v => typeof v === 'string' ? v : JSON.stringify(v);

export function mountArtifacts(root, client, {
  onState = () => {}, onGone = () => {}, onOpenSettings = null, now = () => new Date(),
  storage = () => window.localStorage,
  setTimer = (run, delay) => window.setTimeout(run, delay),
  clearTimer = id => window.clearTimeout(id)
} = {}) {
  let inventory = null, inventoryJSON = null, latestView = null;
  let selected = null, page = 0, filtered = [];
  let copyEpoch = 0, copyTimer = 0;
  const safeStorage = () => { try { return storage(); } catch { return null; } };
  const savedView = readArtifactView(safeStorage());
  let scope = savedView.scope, groupMode = savedView.groupMode, sortValue = savedView.sortValue, explicitSort = savedView.explicitSort;
  let activeProjects = [], activeProjectLabel = '', wanted = null, held = null;
  let decideBusy = false, detailError = null, detailNotice = '';
  let bulkBusy = false, bulkError = '', bulkNotice = '';
  let purgeBusy = false, purgeReceipt = null, pendingAnomalies = [];
  let taskTTL = 7, deferDays = 7;
  let noteDraftByBundle = new Map();
  let currentContactSheet = null, currentMemberView = null;
  let artifactsVisible = false, previewsCleared = false, harnessOpen = false;

  const activeFilters = new Set(savedView.filters);
  const collapsedGroups = new Set(savedView.collapsed);
  // Saves the layout field a control changed; programmatic navigation (open,
  // find, project cross-links) saves nothing and other saved fields stay.
  const saveView = patch => saveArtifactViewPatch(safeStorage(), patch);
  // Chips and folds are saved as changes to the saved set, so chips cleared or
  // groups unfolded by navigation are not written back as the user's choice.
  const saveSetChange = (field, keys, on) => {
    const saved = new Set(readArtifactView(safeStorage())[field]);
    for (const key of keys) { if (on) saved.add(key); else saved.delete(key); }
    saveView({ [field]: [...saved] });
  };
  function applyView(view = defaultArtifactView()) {
    scope = view.scope;
    groupMode = view.groupMode;
    sortValue = view.sortValue;
    explicitSort = view.explicitSort;
    activeFilters.clear();
    for (const id of view.filters) activeFilters.add(id);
    collapsedGroups.clear();
    for (const key of view.collapsed) collapsedGroups.add(key);
    updateGroupToggle();
    syncFilterControls();
    syncSortControl();
  }
  const bulk = createBulkSelection();
  const previewSession = createPreviewSession({ client });
  const lightbox = createLightbox({ session: previewSession });
  const isDeskVisible = () => artifactsVisible && (typeof document === 'undefined' || !document.hidden);

  function sameInventory(incoming, current) {
    if (incoming === current) return true;
    if (!incoming || !current) return false;
    if (incoming.scan?.completed_at !== current.scan?.completed_at || incoming.scan?.complete !== current.scan?.complete ||
      incoming.scan?.duration_seconds !== current.scan?.duration_seconds || incoming.bundles.length !== current.bundles.length ||
      incoming.totals?.bytes !== current.totals?.bytes || incoming.totals?.files !== current.totals?.files ||
      (incoming.scan?.roots?.length ?? 0) !== (current.scan?.roots?.length ?? 0)) return false;
    if (inventoryJSON === null) inventoryJSON = JSON.stringify(current);
    return JSON.stringify(incoming) === inventoryJSON;
  }

  const clearCopyTimer = () => { clearTimeout(copyTimer); copyTimer = 0; };
  const busy = (node, on) => { if (node.getAttribute('aria-disabled') !== String(on)) node.setAttribute('aria-disabled', String(on)); };
  const idle = node => node.getAttribute('aria-disabled') !== 'true';

  function disposePreviews() {
    currentContactSheet?.cleanup?.();
    currentContactSheet = null;
    currentMemberView?.cleanup?.();
    currentMemberView = null;
    lightbox.close({ restoreFocus: false });
    previewSession.revokeAll();
    previewsCleared = true;
  }

  // Heading for landmark navigation
  const title = el('h2', 'Artifacts', 'visually-hidden');

  // --- Top toolbar ---
  const toolbar = el('div', null, 'artifact-toolbar');
  const scopes = el('div', null, 'segmented artifact-scopes');
  scopes.setAttribute('role', 'group');
  scopes.setAttribute('aria-label', 'Show bundles');
  const scopeButtons = new Map();
  for (const [id, label] of SCOPES) {
    const button = el('button'), number = el('span', '', 'artifact-scope-count');
    button.type = 'button';
    button.dataset.scope = id;
    button.append(el('span', label), ' ', number);
    button.addEventListener('click', () => {
      wanted = null;
      scope = id;
      if (id === 'task') explicitSort = false;
      detailError = null;
      detailNotice = '';
      filter();
      saveView({ scope, explicitSort });
    });
    scopeButtons.set(id, { button, number });
    scopes.append(button);
  }

  const viewToggle = el('div', null, 'segmented artifact-group-toggle');
  viewToggle.setAttribute('role', 'group');
  viewToggle.setAttribute('aria-label', 'List layout');
  const groupButtons = new Map();
  for (const [mode, label] of [['project', 'By project'], ['flat', 'Flat list']]) {
    const btn = el('button');
    btn.append(el('span', label));
    btn.type = 'button';
    btn.dataset.groupMode = mode;
    btn.addEventListener('click', () => {
      if (groupMode === mode) return;
      groupMode = mode;
      page = 0;
      updateGroupToggle();
      drawList();
      saveView({ groupMode });
    });
    groupButtons.set(mode, btn);
    viewToggle.append(btn);
  }
  function updateGroupToggle() {
    for (const [mode, btn] of groupButtons) btn.setAttribute('aria-pressed', String(groupMode === mode));
  }
  updateGroupToggle();

  const scanWrap = el('div', null, 'artifact-scan-wrap');
  const scan = el('button', null, 'artifact-scan');
  scan.type = 'button';
  scan.title = 'Scan all your scan folders';
  const scanLabel = el('span', 'Scan folders');
  scan.append(icon('radar'), scanLabel);
  scan.addEventListener('click', () => {
    if (!idle(scan)) return;
    if (latestView?.scanBlocker === 'config-missing' && onOpenSettings) onOpenSettings(scan, true);
    else void client.scanArtifacts();
  });
  const staleAgeBadge = el('span', '', 'artifact-stale-age');
  staleAgeBadge.hidden = true;
  scanWrap.append(scan, staleAgeBadge);

  const refresh = utility('Refresh results', 'history', () => { if (idle(refresh)) void client.refreshArtifacts(); });

  const configureRootsBtn = onOpenSettings
    ? utility('Artifacts settings', 'settings', () => onOpenSettings(configureRootsBtn))
    : null;
  if (configureRootsBtn) {
    configureRootsBtn.setAttribute('aria-haspopup', 'dialog');
    configureRootsBtn.classList.add('artifact-configure-roots');
  }

  const helpBtn = el('button', null, 'artifact-help-toggle');
  helpBtn.append(el('span', '?'));
  helpBtn.type = 'button';
  helpBtn.title = 'Keyboard shortcuts';
  helpBtn.setAttribute('aria-label', 'Keyboard shortcuts');
  helpBtn.setAttribute('aria-haspopup', 'dialog');
  helpBtn.setAttribute('aria-expanded', 'false');
  helpBtn.setAttribute('aria-controls', 'artifact-shortcuts-dialog');

  toolbar.append(scopes, viewToggle, scanWrap, refresh, ...(configureRootsBtn ? [configureRootsBtn] : []), helpBtn);

  // --- Modal keyboard shortcut legend ---
  const shortcutsDialog = el('dialog', null, 'artifact-shortcuts-dialog');
  shortcutsDialog.id = 'artifact-shortcuts-dialog';
  shortcutsDialog.setAttribute('aria-labelledby', 'artifact-shortcuts-title');
  shortcutsDialog.setAttribute('aria-describedby', 'artifact-shortcuts-desc');

  const shortcutsHead = el('div', null, 'artifact-shortcuts-head');
  const shortcutsTitleWrap = el('div', null, 'artifact-shortcuts-title-wrap');
  const shortcutsTitle = el('h3', 'Keyboard shortcuts', 'artifact-shortcuts-title');
  shortcutsTitle.id = 'artifact-shortcuts-title';
  const shortcutsDesc = el('p', 'Active when focus is inside the bundle list.', 'artifact-shortcuts-desc');
  shortcutsDesc.id = 'artifact-shortcuts-desc';
  shortcutsTitleWrap.append(shortcutsTitle, shortcutsDesc);
  const shortcutsClose = utility('Close shortcuts', 'close', () => closeShortcuts({ restoreFocus: true }));
  shortcutsClose.classList.add('artifact-shortcuts-close');
  shortcutsHead.append(shortcutsTitleWrap, shortcutsClose);

  const shortcutsList = el('dl', null, 'artifact-shortcuts-list');
  const arrowNames = { '↓': 'Down arrow', '↑': 'Up arrow' };
  for (const item of SHORTCUT_LEGEND) {
    const row = el('div', null, 'artifact-shortcuts-row');
    const dt = el('dt', null, 'artifact-shortcuts-keys');
    dt.setAttribute('aria-label', item.keys);
    const groups = Array.isArray(item.keyGroups) && item.keyGroups.length ? item.keyGroups : [[item.keys]];
    groups.forEach((group, gIdx) => {
      if (gIdx > 0) dt.append(el('span', 'or', 'artifact-kbd-sep'));
      group.forEach((keyLabel, kIdx) => {
        if (kIdx > 0) dt.append(el('span', '/', 'artifact-kbd-sep'));
        const kbd = el('kbd', keyLabel, 'artifact-kbd');
        if (arrowNames[keyLabel]) kbd.title = arrowNames[keyLabel];
        dt.append(kbd);
      });
    });
    const dd = el('dd', item.description, 'artifact-shortcuts-action');
    row.append(dt, dd);
    shortcutsList.append(row);
  }

  const shortcutsFoot = el('div', null, 'artifact-shortcuts-foot');
  shortcutsFoot.append(el('span', 'Press Esc or ? to close', 'artifact-muted'));
  const shortcutsDone = el('button', 'Close', 'artifact-shortcuts-done');
  shortcutsDone.type = 'button';
  shortcutsDone.addEventListener('click', () => closeShortcuts({ restoreFocus: true }));
  shortcutsFoot.append(shortcutsDone);

  shortcutsDialog.append(shortcutsHead, shortcutsList, shortcutsFoot);
  trapTab(shortcutsDialog);

  let shortcutsTrigger = null;
  let shortcutsTriggerBundleId = null;
  let shortcutsBackdropDown = false;
  function restoreShortcutsFocus(trigger, bundleId) {
    if (trigger?.isConnected) {
      trigger.focus({ preventScroll: true });
      return;
    }
    const fallbackRow = bundleId ? (rowOf(bundleId) ?? rowOf(selected)) : null;
    if (fallbackRow?.isConnected) {
      fallbackRow.focus({ preventScroll: true });
      return;
    }
    if (helpBtn.isConnected) helpBtn.focus({ preventScroll: true });
  }
  function openShortcuts(trigger = null) {
    closeFilterMenus();
    shortcutsTrigger = trigger || document.activeElement || helpBtn;
    shortcutsTriggerBundleId = shortcutsTrigger?.closest?.('[data-bundle-id]')?.dataset?.bundleId || null;
    helpBtn.setAttribute('aria-expanded', 'true');
    if (!shortcutsDialog.open) shortcutsDialog.showModal();
    shortcutsClose.focus({ preventScroll: true });
  }
  function closeShortcuts({ restoreFocus = true } = {}) {
    const target = shortcutsTrigger;
    const bundleId = shortcutsTriggerBundleId;
    shortcutsTrigger = null;
    shortcutsTriggerBundleId = null;
    if (shortcutsDialog.open) shortcutsDialog.close();
    helpBtn.setAttribute('aria-expanded', 'false');
    if (restoreFocus) restoreShortcutsFocus(target, bundleId);
  }
  function toggleShortcuts(force, trigger = null) {
    const next = typeof force === 'boolean' ? force : !shortcutsDialog.open;
    if (next) openShortcuts(trigger);
    else closeShortcuts({ restoreFocus: force === undefined });
  }
  shortcutsDialog.addEventListener('cancel', event => {
    event.preventDefault();
    closeShortcuts({ restoreFocus: true });
  });
  shortcutsDialog.addEventListener('keydown', event => {
    if (event.key === '?' && !event.metaKey && !event.ctrlKey && !event.altKey) {
      event.preventDefault();
      closeShortcuts({ restoreFocus: true });
    }
  });
  shortcutsDialog.addEventListener('mousedown', event => {
    shortcutsBackdropDown = event.target === shortcutsDialog && outsideDialogRect(shortcutsDialog, event);
  });
  shortcutsDialog.addEventListener('click', event => {
    const wasDown = shortcutsBackdropDown;
    shortcutsBackdropDown = false;
    if (event.detail > 0 && wasDown && event.target === shortcutsDialog && outsideDialogRect(shortcutsDialog, event)) {
      closeShortcuts({ restoreFocus: true });
    }
  });
  shortcutsDialog.addEventListener('close', () => {
    const target = shortcutsTrigger;
    const bundleId = shortcutsTriggerBundleId;
    shortcutsTrigger = null;
    shortcutsTriggerBundleId = null;
    helpBtn.setAttribute('aria-expanded', 'false');
    if (target || bundleId) restoreShortcutsFocus(target, bundleId);
  });
  helpBtn.addEventListener('click', () => toggleShortcuts(undefined, helpBtn));

  // --- Unified search & grouped multi-select filter bar ---
  const filterBar = el('div', null, 'artifact-filters');
  filterBar.setAttribute('role', 'group');
  filterBar.setAttribute('aria-label', 'Search and artifact filters');

  const searchWrap = el('div', null, 'search-field artifact-search');
  const search = el('input');
  search.type = 'search';
  search.placeholder = 'Search bundles, projects, purpose';
  search.setAttribute('aria-label', 'Search artifact bundles');
  search.autocomplete = 'off';
  search.spellcheck = false;
  const searchClear = el('button', null, 'artifact-search-clear');
  searchClear.type = 'button';
  searchClear.setAttribute('aria-label', 'Clear search');
  searchClear.hidden = true;
  searchClear.append(icon('close'));
  function syncSearchClear() {
    searchClear.hidden = !search.value;
  }
  searchClear.addEventListener('click', () => {
    wanted = null;
    search.value = '';
    syncSearchClear();
    filter();
    search.focus({ preventScroll: true });
  });
  searchWrap.append(icon('search'), search, searchClear);
  filterBar.append(searchWrap);

  const filterGroupsUI = [];
  const chipCheckboxes = new Map();
  let openFilterGroup = null;

  function closeFilterMenus({ restoreFocus = false } = {}) {
    if (!openFilterGroup) return;
    const prev = openFilterGroup;
    openFilterGroup = null;
    prev.menu.hidden = true;
    prev.menu.classList.remove('is-align-end');
    prev.trigger.setAttribute('aria-expanded', 'false');
    if (restoreFocus && prev.trigger.isConnected) {
      prev.trigger.focus({ preventScroll: true });
    }
  }

  function alignFilterMenu(groupUI) {
    if (!groupUI) return;
    groupUI.menu.classList.remove('is-align-end');
    if (typeof window !== 'undefined' && typeof groupUI.menu.getBoundingClientRect === 'function') {
      const rect = groupUI.menu.getBoundingClientRect();
      const wrapRect = typeof groupUI.wrap.getBoundingClientRect === 'function' ? groupUI.wrap.getBoundingClientRect() : rect;
      if (rect.right > window.innerWidth - 12 && wrapRect.right >= rect.width + 12) {
        groupUI.menu.classList.add('is-align-end');
      }
    }
  }

  function openFilterMenu(groupUI) {
    if (openFilterGroup && openFilterGroup !== groupUI) {
      openFilterGroup.menu.hidden = true;
      openFilterGroup.menu.classList.remove('is-align-end');
      openFilterGroup.trigger.setAttribute('aria-expanded', 'false');
    }
    openFilterGroup = groupUI;
    groupUI.menu.hidden = false;
    groupUI.trigger.setAttribute('aria-expanded', 'true');
    alignFilterMenu(groupUI);
  }

  for (const group of FILTER_GROUPS) {
    const wrap = el('div', null, 'artifact-filter-group');
    wrap.dataset.filterGroup = group.id;

    const menuId = `artifact-filter-menu-${group.id}`;
    const trigger = el('button', null, 'artifact-filter-trigger');
    trigger.type = 'button';
    trigger.dataset.filterGroup = group.id;
    trigger.setAttribute('aria-expanded', 'false');
    trigger.setAttribute('aria-controls', menuId);
    const triggerLabel = el('span', group.label, 'artifact-filter-trigger-label');
    const triggerCount = el('span', '', 'artifact-filter-count');
    triggerCount.hidden = true;
    const triggerChevron = icon('chevron', 'icon artifact-filter-chevron');
    trigger.append(triggerLabel, triggerCount, triggerChevron);

    const menu = el('div', null, 'artifact-filter-menu');
    menu.id = menuId;
    menu.tabIndex = -1;
    menu.setAttribute('role', 'group');
    menu.setAttribute('aria-label', `${group.label} filters`);
    menu.hidden = true;

    const menuHead = el('div', null, 'artifact-filter-menu-head');
    menuHead.append(el('span', group.label));
    const groupClearBtn = el('button', 'Clear', 'artifact-filter-group-clear');
    groupClearBtn.type = 'button';
    groupClearBtn.hidden = true;
    groupClearBtn.setAttribute('aria-label', `Clear ${group.label} filters`);
    let firstCheckbox = null;
    groupClearBtn.addEventListener('click', () => {
      const hadFocus = document.activeElement === groupClearBtn;
      wanted = null;
      for (const [chipId] of group.chips) activeFilters.delete(chipId);
      syncFilterControls();
      filter();
      saveSetChange('filters', group.chips.map(([chipId]) => chipId), false);
      if (hadFocus) (firstCheckbox ?? trigger).focus({ preventScroll: true });
    });
    menuHead.append(groupClearBtn);
    menu.append(menuHead);

    for (const [chipId, label] of group.chips) {
      const option = el('label', null, 'artifact-filter-option');
      const checkbox = el('input', null, 'artifact-filter-check');
      checkbox.type = 'checkbox';
      checkbox.dataset.filterChip = chipId;
      checkbox.checked = false;
      if (!firstCheckbox) firstCheckbox = checkbox;
      checkbox.addEventListener('change', () => {
        wanted = null;
        if (checkbox.checked) activeFilters.add(chipId);
        else activeFilters.delete(chipId);
        syncFilterControls();
        filter();
        saveSetChange('filters', [chipId], checkbox.checked);
      });
      option.append(checkbox, el('span', label));
      chipCheckboxes.set(chipId, checkbox);
      menu.append(option);
    }

    const groupUI = { group, wrap, trigger, triggerLabel, triggerCount, menu, groupClearBtn };
    trigger.addEventListener('click', () => {
      if (openFilterGroup === groupUI) closeFilterMenus();
      else openFilterMenu(groupUI);
    });
    wrap.addEventListener('keydown', event => {
      if (event.key === 'Escape' && openFilterGroup === groupUI) {
        event.preventDefault();
        event.stopPropagation();
        closeFilterMenus({ restoreFocus: true });
      }
    });
    wrap.append(trigger, menu);
    filterGroupsUI.push(groupUI);
    filterBar.append(wrap);
  }

  if (typeof document !== 'undefined' && typeof document.addEventListener === 'function') {
    document.addEventListener('click', event => {
      if (openFilterGroup && !openFilterGroup.wrap.contains(event.target)) {
        closeFilterMenus();
      }
    }, true);
    document.addEventListener('focusin', event => {
      if (openFilterGroup && !openFilterGroup.wrap.contains(event.target)) {
        closeFilterMenus();
      }
    });
    document.addEventListener('keydown', event => {
      if (event.key !== 'Escape' || !openFilterGroup) return;
      if (document.querySelector?.('dialog[open]')) return;
      event.preventDefault();
      closeFilterMenus({ restoreFocus: openFilterGroup.wrap.contains(document.activeElement) });
    });
  }
  if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
    window.addEventListener('resize', () => {
      if (openFilterGroup) alignFilterMenu(openFilterGroup);
    });
  }

  const projectFilterChip = el('button', null, 'artifact-project-chip');
  projectFilterChip.type = 'button';
  projectFilterChip.hidden = true;
  const projectFilterLabel = el('span', '');
  projectFilterChip.append(projectFilterLabel, icon('close'));
  projectFilterChip.addEventListener('click', () => {
    activeProjects = [];
    activeProjectLabel = '';
    updateProjectFilterChip();
    filter();
  });
  filterBar.append(projectFilterChip);

  const clearFiltersBtn = el('button', 'Clear filters', 'artifact-chip-reset');
  clearFiltersBtn.type = 'button';
  clearFiltersBtn.hidden = true;
  clearFiltersBtn.addEventListener('click', () => {
    activeFilters.clear();
    activeProjects = [];
    activeProjectLabel = '';
    syncFilterControls();
    updateProjectFilterChip();
    closeFilterMenus();
    filter();
    saveView({ filters: [] });
  });
  filterBar.append(clearFiltersBtn);

  function syncFilterControls() {
    for (const [chipId, checkbox] of chipCheckboxes) {
      const checked = activeFilters.has(chipId);
      if (checkbox.checked !== checked) checkbox.checked = checked;
    }
    for (const { group, trigger, triggerLabel, triggerCount, groupClearBtn } of filterGroupsUI) {
      const selectedChips = group.chips.filter(([chipId]) => activeFilters.has(chipId));
      const n = selectedChips.length;
      if (n === 0) {
        triggerLabel.textContent = group.label;
        triggerCount.textContent = '';
        triggerCount.hidden = true;
        delete trigger.dataset.active;
        trigger.title = `Filter by ${group.label.toLowerCase()}`;
      } else if (n === 1) {
        triggerLabel.textContent = `${group.label}: ${selectedChips[0][1]}`;
        triggerCount.textContent = '';
        triggerCount.hidden = true;
        trigger.dataset.active = 'true';
        trigger.title = `${group.label}: ${selectedChips[0][1]}`;
      } else {
        triggerLabel.textContent = group.label;
        triggerCount.textContent = String(n);
        triggerCount.hidden = false;
        trigger.dataset.active = 'true';
        trigger.title = `${group.label}: ${selectedChips.map(([, lbl]) => lbl).join(', ')}`;
      }
      groupClearBtn.hidden = n === 0;
    }
    updateFilterResetButton();
  }

  function currentProjectDisplayName() {
    if (!activeProjects.length) return '';
    if (activeProjectLabel) return activeProjectLabel;
    const first = activeProjects[0].split('/').filter(Boolean).at(-1) || activeProjects[0];
    return activeProjects.length > 1 ? `${first} (+${activeProjects.length - 1})` : first;
  }

  function updateProjectFilterChip() {
    if (!activeProjects.length) {
      projectFilterChip.hidden = true;
      projectFilterLabel.textContent = '';
    } else {
      const name = currentProjectDisplayName();
      projectFilterLabel.textContent = `Project: ${name}`;
      projectFilterChip.title = `Clear project filter (${activeProjects.join(', ')})`;
      projectFilterChip.setAttribute('aria-label', `Clear project filter ${name}`);
      projectFilterChip.hidden = false;
    }
    updateFilterResetButton();
  }
  function updateFilterResetButton() {
    clearFiltersBtn.hidden = activeFilters.size === 0 && activeProjects.length === 0;
  }
  syncFilterControls();

  // --- Status & meta ---
  const status = el('p', '', 'artifact-status');
  status.setAttribute('role', 'status');

  // --- Decision toast with Undo ---
  // One toast at a time; a new decision replaces it. It closes after 9 s,
  // and the countdown pauses while the pointer or focus is on it.
  const TOAST_MS = 9000;
  const toast = el('div', null, 'artifact-toast');
  toast.setAttribute('role', 'status');
  toast.hidden = true;
  const toastMark = el('span', null, 'artifact-toast-mark');
  toastMark.append(icon('check'));
  const toastText = el('span', '', 'artifact-toast-text');
  const toastUndo = el('button', 'Undo', 'artifact-toast-undo');
  toastUndo.type = 'button';
  const toastClose = el('button', null, 'artifact-toast-close');
  toastClose.type = 'button';
  toastClose.setAttribute('aria-label', 'Dismiss notification');
  toastClose.title = 'Dismiss';
  toastClose.append(icon('close'));
  toast.append(toastMark, toastText, toastUndo, toastClose);
  let toastTimer = 0, toastUndoAction = null, toastHeld = false, undoBusy = false, toastSeq = 0;
  function stopToastTimer() { if (toastTimer) clearTimer(toastTimer); toastTimer = 0; }
  function startToastTimer() {
    stopToastTimer();
    if (!toast.hidden && !toastHeld && !undoBusy) toastTimer = setTimer(() => { toastTimer = 0; hideToast(); }, TOAST_MS);
  }
  function hideToast() {
    toastSeq++;
    stopToastTimer();
    const hadFocus = toast.contains(document.activeElement);
    toast.hidden = true;
    toastHeld = false;
    toastUndoAction = null;
    if (hadFocus) (rowOf(selected) ?? list.querySelector('.artifact-row') ?? scopeButtons.get(scope)?.button ?? search)?.focus({ preventScroll: true });
  }
  function showToast({ text, error = false, undo = null }) {
    toastSeq++;
    const actionFocused = document.activeElement === toastUndo;
    toastText.textContent = text;
    toast.dataset.tone = error ? 'error' : 'ok';
    toastMark.hidden = error;
    toastUndoAction = undo;
    toastUndo.hidden = !undo;
    toastUndo.textContent = error ? 'Try again' : 'Undo';
    busy(toastUndo, false);
    toast.hidden = false;
    // Keep keyboard focus inside the toast when its focused action goes away.
    if (actionFocused && !undo) toastClose.focus({ preventScroll: true });
    startToastTimer();
  }
  toastUndo.addEventListener('click', () => {
    if (!toastUndoAction || undoBusy) return;
    void toastUndoAction();
  });
  toastClose.addEventListener('click', () => hideToast());
  toast.addEventListener('pointerenter', () => { toastHeld = true; stopToastTimer(); });
  toast.addEventListener('pointerleave', () => { toastHeld = toast.contains(document.activeElement); startToastTimer(); });
  toast.addEventListener('focusin', () => { toastHeld = true; stopToastTimer(); });
  toast.addEventListener('focusout', event => {
    if (toast.contains(event.relatedTarget)) return;
    toastHeld = toast.matches(':hover');
    startToastTimer();
  });
  toast.addEventListener('keydown', event => {
    if (event.key === 'Escape') { event.preventDefault(); hideToast(); }
  });

  // Entries for one undo: the decision write the server must still hold.
  function undoEntries(view, ids) {
    const byId = new Map((view?.inventory?.bundles || []).map(b => [b.id, b]));
    const entries = [];
    for (const id of ids) {
      const b = byId.get(id);
      const writeId = b?.decision?.write_id;
      if (!b || typeof writeId !== 'string' || !writeId || !b.metadata_digest) return null;
      entries.push({ id, digest: b.metadata_digest, undoOf: writeId, name: bundleName(b) });
    }
    return entries.length ? entries : null;
  }
  function offerUndo(result, choice, bundles) {
    if (!artifactsVisible) return;
    const entries = undoEntries(result.view, bundles.map(b => b.id));
    showToast({ text: decisionToastText(choice, bundles), undo: entries ? () => runUndo(entries) : null });
  }
  async function runUndo(entries) {
    if (undoBusy) return;
    undoBusy = true;
    stopToastTimer();
    busy(toastUndo, true);
    toastText.textContent = 'Undoing…';
    const seq = toastSeq;
    const result = await client.decideArtifacts(entries.map(({ id, digest, undoOf }) => ({ id, digest, choice: 'undo', undoOf })));
    undoBusy = false;
    // Dismissed, replaced or left while pending: the inventory refresh shows the result.
    if (seq !== toastSeq || !artifactsVisible) return;
    if (result.outcome === 'cancelled') { hideToast(); return; }
    if (result.outcome === 'saved') {
      const first = entries[0].id;
      const active = document.activeElement;
      const moveFocus = isDeskVisible() && (!active || active === document.body || toast.contains(active) || list.contains(active));
      showToast({ text: entries.length === 1 ? `Undone: ${entries[0].name} is back to its previous state` : `Undone: ${entries.length.toLocaleString()} bundles are back to their previous state` });
      if (filtered.some(b => b.id === first)) {
        selected = first;
        detailError = null;
        detailNotice = '';
        if (groupMode === 'flat') page = Math.floor(filtered.findIndex(b => b.id === first) / 50);
        drawList();
        drawDetail();
      }
      if (moveFocus) (rowOf(first) ?? rowOf(selected))?.focus({ preventScroll: true });
      return;
    }
    const retry = ['scan-running', 'state-locked', 'busy', 'timeout', 'network'].includes(result.errorCode);
    showToast({ text: undoErrorMessage(result), error: true, undo: retry ? () => runUndo(entries) : null });
  }

  const purgeBanner = el('div', null, 'artifact-purge-banner');
  purgeBanner.hidden = true;
  const purgeBannerInfo = el('div', null, 'artifact-purge-banner-info');
  const purgeBannerText = el('strong', '');
  const purgeBannerHint = el('span', 'This is the total file size. You get disk space back only when you empty the Trash.', 'artifact-muted');
  const purgeBannerCue = el('span', '', 'artifact-purge-cue');
  purgeBannerCue.hidden = true;
  purgeBannerInfo.append(purgeBannerText, purgeBannerHint, purgeBannerCue);
  const purgeActionBtn = el('button', 'Move 0 items to Trash (0 B)', 'artifact-purge-action');
  purgeActionBtn.type = 'button';
  purgeBanner.append(purgeBannerInfo, purgeActionBtn);

  const purgeReceiptEl = el('div', null, 'artifact-purge-receipt');
  purgeReceiptEl.setAttribute('role', 'status');
  purgeReceiptEl.setAttribute('aria-live', 'polite');
  purgeReceiptEl.hidden = true;

  const meta = el('div', null, 'artifact-meta');
  const summary = el('div', null, 'artifact-summary');
  const coverageToggle = el('button', null, 'artifact-coverage-toggle');
  coverageToggle.type = 'button';
  coverageToggle.setAttribute('aria-expanded', 'false');
  coverageToggle.setAttribute('aria-controls', 'artifact-coverage');
  const coverageLabel = el('span');
  coverageToggle.append(coverageLabel, icon('chevron'));
  const coverage = el('div', null, 'artifact-coverage-body');
  coverage.id = 'artifact-coverage';
  coverage.hidden = true;
  coverageToggle.addEventListener('click', () => {
    coverage.hidden = !coverage.hidden;
    coverageToggle.setAttribute('aria-expanded', String(!coverage.hidden));
  });
  const closeCoverage = () => { coverage.hidden = true; coverageToggle.setAttribute('aria-expanded', 'false'); };
  const clearCoverage = () => { coverage.replaceChildren(); closeCoverage(); coverageLabel.textContent = ''; delete coverageLabel.dataset.mark; };
  meta.append(summary, coverageToggle);

  // --- Desk layout: register + detail ---
  function makeSelect(label, values, cls) {
    const n = el('select', null, cls);
    n.setAttribute('aria-label', label);
    for (const [value, text] of values) {
      const o = el('option', text);
      o.value = value;
      n.append(o);
    }
    return n;
  }
  const sortWrap = el('span', null, 'artifact-sort-wrap');
  const sort = makeSelect('Sort bundles', SORT_OPTIONS, 'artifact-sort-select');
  const sortBaseOptions = [...sort.children];
  const expiresOption = el('option', 'Due first');
  expiresOption.value = 'expires';
  let hasExpiresOption = false;
  const currentEffectiveSort = () => (scope === 'task' && !explicitSort ? 'expires' : sortValue);
  function syncSortControl() {
    const wantExpires = scope === 'task';
    if (wantExpires !== hasExpiresOption) {
      hasExpiresOption = wantExpires;
      sort.replaceChildren(...(wantExpires ? [expiresOption, ...sortBaseOptions] : sortBaseOptions));
    }
    sort.value = currentEffectiveSort();
  }
  syncSortControl();
  sortWrap.append(sort, icon('chevron', 'icon artifact-select-chevron'));

  const desk = el('div', null, 'artifact-desk');
  const register = el('section', null, 'artifact-register');
  const listHead = el('div', null, 'artifact-list-head');
  const listHeadLeft = el('div', null, 'artifact-list-head-left');
  const count = el('span');
  const selectVisibleBtn = el('button', 'Select visible', 'artifact-select-visible');
  selectVisibleBtn.type = 'button';
  selectVisibleBtn.addEventListener('click', () => {
    const visibleIds = currentVisibleIds();
    if (!visibleIds.length) return;
    const allSelected = visibleIds.every(id => bulk.has(id));
    if (allSelected) {
      for (const id of visibleIds) bulk.ids.delete(id);
    } else {
      bulk.selectMany(visibleIds);
    }
    bulkError = '';
    bulkNotice = '';
    syncCheckboxes();
    drawBulkBar();
  });
  const collapseAllBtn = el('button', 'Collapse all', 'artifact-collapse-all');
  collapseAllBtn.type = 'button';
  collapseAllBtn.dataset.groupCollapseAll = '';
  collapseAllBtn.hidden = true;
  collapseAllBtn.addEventListener('click', () => {
    if (groupMode !== 'project') return;
    const groups = groupBundlesByProject(filtered, now());
    if (!groups.length) return;
    const allCollapsed = groups.every(g => collapsedGroups.has(g.key));
    if (allCollapsed) {
      for (const g of groups) collapsedGroups.delete(g.key);
    } else {
      for (const g of groups) collapsedGroups.add(g.key);
    }
    drawList();
    saveSetChange('collapsed', groups.map(g => g.key), !allCollapsed);
  });
  listHeadLeft.append(count, selectVisibleBtn, collapseAllBtn);
  listHead.append(listHeadLeft, sortWrap);

  // Bulk triage sticky bar
  const bulkBar = el('div', null, 'artifact-bulk-bar');
  bulkBar.setAttribute('role', 'region');
  bulkBar.setAttribute('aria-label', 'Actions for the selected bundles');
  bulkBar.hidden = true;
  const bulkSummary = el('span', '', 'artifact-bulk-summary');
  const bulkActions = el('div', null, 'artifact-bulk-actions');
  const bulkExplain = el('p', '', 'artifact-bulk-explain');
  bulkExplain.hidden = true;
  const bulkStatus = el('p', '', 'artifact-bulk-status');
  bulkStatus.setAttribute('role', 'status');

  const bulkButtons = [
    ['ephemeral', 'Ephemeral', () => void runBulkDecision({ choice: 'ephemeral' })],
    ['task', 'Task (7d)', () => void runBulkDecision({ choice: 'task', ttlDays: 7 })],
    ['keep', 'Keep', () => void runBulkDecision({ choice: 'keep' })],
    ['defer', 'Defer', () => void runBulkDecision({ choice: 'defer', revisitDays: 7 })],
    ['prompt', 'Copy review request', () => void copyBatchPrompt(bulk.selectedBundles(inventory?.bundles || []))],
    ['clear', 'Clear', () => { bulk.clear(); bulkError = ''; bulkNotice = ''; syncCheckboxes(); drawBulkBar(); }]
  ].map(([kind, label, handler]) => {
    const btn = el('button', label, 'artifact-bulk-btn');
    btn.type = 'button';
    btn.dataset.bulkAction = kind;
    btn.addEventListener('click', () => {
      if (btn.disabled || !idle(btn)) return;
      handler();
    });
    bulkActions.append(btn);
    return { kind, btn };
  });
  bulkBar.append(bulkSummary, bulkActions, bulkExplain, bulkStatus);

  const list = el('ol', null, 'artifact-list');
  list.setAttribute('aria-label', 'Artifact bundles');
  const detail = el('section', null, 'artifact-detail');
  detail.setAttribute('aria-label', 'Selected artifact');
  detail.tabIndex = -1;

  const footer = el('div', null, 'artifact-pagination');
  const range = el('span');
  const previous = utility('Previous page', 'chevron', () => { page--; drawList(); });
  previous.classList.add('artifact-previous');
  const next = utility('Next page', 'chevron', () => { page++; drawList(); });
  footer.append(range, previous, next);

  function recordPurgeReceipt(receipt) {
    purgeReceipt = receipt;
    if (receipt && Array.isArray(receipt.results)) {
      const { anomalies } = classifyPurgeReceiptOutcomes(receipt.results);
      if (anomalies.length > 0) {
        const seen = new Set(pendingAnomalies.map(a => `${a.batchId || ''}:${a.id || ''}:${(a.anomalyDestinations || a.destinations || []).join('|')}`));
        for (const item of anomalies) {
          const recoveryMessage = receipt.error === 'purge-receipt-exceeded-response-limit'
            ? (receipt.summary || item.message || 'Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl.')
            : '';
          const entry = { ...item, batchId: receipt.batchId || '', ...(recoveryMessage ? { recoveryMessage } : {}) };
          const key = `${entry.batchId}:${entry.id || ''}:${(entry.anomalyDestinations || entry.destinations || []).join('|')}`;
          if (!seen.has(key)) {
            seen.add(key);
            pendingAnomalies.push(entry);
          }
        }
      }
    }
  }

  const purgeDialog = createPurgeDialog({
    loadBundleMembers: (bundleID, opts) => client.fetchArtifactBundleMembers(bundleID, opts),
    onConfirm: async (targetBundles, { overrideCooldown = false, cooldownChallenge = '' } = {}) => {
      if (purgeBusy || !targetBundles.length) return { keepOpen: false };
      purgeBusy = true;
      drawPurgeBanner();
      const targets = targetBundles.map(b => ({ id: b.id, digest: b.metadata_digest }));
      const res = await client.purgeArtifacts({ targets, confirm: true, overrideCooldown, cooldownChallenge });
      purgeBusy = false;
      if (res.outcome === 'cancelled') {
        drawPurgeBanner();
        return { keepOpen: false };
      }
      if (res.outcome === 'purged' && res.purge) {
        recordPurgeReceipt(res.purge);
        drawPurgeBanner();
        drawPurgeReceipt();
        return { keepOpen: false };
      }
      if (res.outcome === 'unavailable' && (res.errorCode === 'decisions-partially-published' || res.errorCode === 'purge-receipt-exceeded-response-limit') && res.purge) {
        recordPurgeReceipt(res.purge);
        drawPurgeBanner();
        drawPurgeReceipt();
        return { keepOpen: false };
      }
      drawPurgeBanner();
      return { keepOpen: true, error: purgeErrorMessage(res) };
    }
  });

  purgeActionBtn.addEventListener('click', () => {
    if (purgeActionBtn.disabled || purgeBusy || !inventory) return;
    const ready = purgeReadyBundles();
    if (!ready.length) return;
    purgeDialog.openFor(ready, { trigger: purgeActionBtn, overrideCooldown: false });
  });

  register.append(listHead, bulkBar, list, footer);
  desk.append(register, detail);
  const harnessHost = el('div', null, 'artifact-harness-host');
  harnessHost.hidden = true;
  const note = el('p', 'Sizes are file sizes, not the disk space you would free. AID compares names, sizes and dates, not file contents.', 'artifact-footnote');
  root.append(title, status, toolbar, filterBar, purgeBanner, purgeReceiptEl, meta, coverage, harnessHost, desk, note, lightbox.element, purgeDialog.element, shortcutsDialog, toast);

  let renderedVisibleIds = [];
  function currentVisibleIds() {
    return [...renderedVisibleIds];
  }

  function currentScopeLabel() {
    return SCOPES.find(([id]) => id === scope)?.[1] || scope;
  }

  async function copyText(value, statusTarget, fallbackAfterNode) {
    const epoch = ++copyEpoch;
    clearCopyTimer();
    if (statusTarget) statusTarget.textContent = '';
    try {
      await navigator.clipboard.writeText(value);
      if (epoch !== copyEpoch) return true;
      detail.querySelector('.artifact-copy-fallback')?.remove();
      if (statusTarget) {
        statusTarget.textContent = 'Copied';
        copyTimer = setTimeout(() => { if (epoch === copyEpoch) statusTarget.textContent = ''; }, 1500);
      }
      return true;
    } catch {
      if (epoch !== copyEpoch) return false;
      if (statusTarget) statusTarget.textContent = 'Select and copy the text below.';
      detail.querySelector('.artifact-copy-fallback')?.remove();
      const area = el('textarea', null, 'artifact-copy-fallback');
      area.value = value;
      area.readOnly = true;
      area.setAttribute('aria-label', 'Text to copy');
      (fallbackAfterNode || statusTarget)?.after(area);
      area.focus();
      area.select();
      return false;
    }
  }

  async function copyBatchPrompt(bundles) {
    const chosen = bundles.length ? bundles : filtered;
    const text = formatBatchTriagePrompt(chosen, {
      scopeLabel: currentScopeLabel(),
      projectLabel: currentProjectDisplayName()
    });
    const statusTarget = bulkBar.hidden ? detail.querySelector('.artifact-copy-status') : bulkStatus;
    const copied = await copyText(text, statusTarget, statusTarget);
    if (copied && !bulkBar.hidden) {
      bulkError = '';
      bulkNotice = `Copied a review request for ${chosen.length.toLocaleString()} ${chosen.length === 1 ? 'bundle' : 'bundles'}.`;
      drawBulkBar();
    }
  }

  function purgeReadyBundles() {
    if (!inventory || !Array.isArray(inventory.bundles)) return [];
    return movableBundles(inventory.bundles, now());
  }

  function drawPurgeReceipt() {
    purgeReceiptEl.replaceChildren();
    if (!purgeReceipt && pendingAnomalies.length === 0) {
      purgeReceiptEl.hidden = true;
      return;
    }
    const headRow = el('div', null, 'artifact-purge-receipt-head');
    const summaryLine = purgeReceipt
      ? (purgeReceipt.summary || formatPurgeReceiptSummary(purgeReceipt.movedCount, purgeReceipt.movedBytes))
      : `${pendingAnomalies.length.toLocaleString()} ${pendingAnomalies.length === 1 ? 'item' : 'items'} moved, but not verified (check the Trash)`;
    headRow.append(el('strong', summaryLine));
    const dismissBtn = el('button', 'Dismiss', 'artifact-purge-receipt-dismiss');
    dismissBtn.type = 'button';
    dismissBtn.addEventListener('click', () => {
      purgeReceipt = null;
      pendingAnomalies = [];
      drawPurgeReceipt();
    });
    headRow.append(dismissBtn);
    purgeReceiptEl.append(headRow);

    const { partial, anomalies: currentAnomalies, refused } = classifyPurgeReceiptOutcomes(purgeReceipt?.results || []);
    const anomalies = pendingAnomalies.length > 0 ? pendingAnomalies : currentAnomalies;
    if (anomalies.length > 0) {
      const anomalyHeading = el('p', `${anomalies.length.toLocaleString()} ${anomalies.length === 1 ? 'item' : 'items'} moved, but not verified (check the Trash):`, 'artifact-purge-anomaly-heading');
      const anomalyList = el('ul', null, 'artifact-purge-refused-list');
      for (const r of anomalies) {
        const li = el('li', null, 'artifact-purge-refused-item');
        li.append(el('code', r.path || r.id));
        const movedN = Number(r.movedFiles || r.movedMembers?.length || 0);
        const totalN = Number(r.files || 0);
        const reasonPrefix = movedN > 0
          ? `Moved ${movedN.toLocaleString()} of ${totalN.toLocaleString()} files before the check failed: `
          : '';
        li.append(el('span', `${reasonPrefix}${purgeRefusalLabel(r.errorCode)}`, 'artifact-purge-refused-reason'));
        if (typeof r.recoveryMessage === 'string' && r.recoveryMessage) {
          li.append(el('span', r.recoveryMessage, 'artifact-purge-anomaly-dest'));
        }
        const dests = Array.isArray(r.anomalyDestinations) && r.anomalyDestinations.length > 0
          ? r.anomalyDestinations
          : (Array.isArray(r.destinations) ? r.destinations : []);
        for (const dest of dests) {
          const destLine = el('span', 'In the Trash: ', 'artifact-purge-anomaly-dest');
          destLine.append(el('code', dest));
          li.append(destLine);
        }
        anomalyList.append(li);
      }
      purgeReceiptEl.append(anomalyHeading, anomalyList);
    }

    if (partial.length > 0) {
      const partialHeading = el('p', `${partial.length.toLocaleString()} ${partial.length === 1 ? 'bundle moved partially' : 'bundles moved partially'} to the Trash (the remaining files stayed and need review):`, 'artifact-purge-refused-heading');
      const partialList = el('ul', null, 'artifact-purge-refused-list');
      for (const r of partial) {
        const li = el('li', null, 'artifact-purge-refused-item');
        const movedN = Number(r.movedFiles || r.movedMembers?.length || 0);
        const totalN = Number(r.files || 0);
        li.append(
          el('code', r.path || r.id),
          el('span', `Moved ${movedN.toLocaleString()} of ${totalN.toLocaleString()} files to Trash; stopped: ${purgeRefusalLabel(r.errorCode)}`, 'artifact-purge-refused-reason')
        );
        partialList.append(li);
      }
      purgeReceiptEl.append(partialHeading, partialList);
    }

    if (refused.length > 0) {
      const refHeading = el('p', `${refused.length.toLocaleString()} ${refused.length === 1 ? 'item was' : 'items were'} not moved:`, 'artifact-purge-refused-heading');
      const refList = el('ul', null, 'artifact-purge-refused-list');
      for (const r of refused) {
        const li = el('li', null, 'artifact-purge-refused-item');
        li.append(el('code', r.path || r.id), el('span', purgeRefusalLabel(r.errorCode), 'artifact-purge-refused-reason'));
        refList.append(li);
      }
      purgeReceiptEl.append(refHeading, refList);

      // Offer explicit second-step cooldown override strictly against the LATEST
      // batch's outcomes (not retained pendingAnomalies from an earlier batch),
      // when EVERY refusal in the latest batch was solely `recently-modified`,
      // no partial move or anomaly occurred in the latest batch, the server
      // issued a bound cooldownChallenge, and targets still exist.
      const allCooldown = Boolean(purgeReceipt) && currentAnomalies.length === 0 && partial.length === 0 && refused.every(r => r.errorCode === 'recently-modified');
      const challenge = typeof purgeReceipt.cooldownChallenge === 'string' ? purgeReceipt.cooldownChallenge : '';
      if (allCooldown && challenge && latestView?.canScan && latestView?.scan?.state !== 'running') {
        const byID = new Map((inventory?.bundles || []).map(b => [b.id, b]));
        const retryTargets = refused.map(r => byID.get(r.id)).filter(Boolean);
        if (retryTargets.length > 0) {
          const overrideBtn = el(
            'button',
            `Move ${retryTargets.length.toLocaleString()} recently changed ${retryTargets.length === 1 ? 'item' : 'items'} anyway…`,
            'artifact-purge-override'
          );
          overrideBtn.type = 'button';
          overrideBtn.addEventListener('click', () => {
            purgeDialog.openFor(retryTargets, { trigger: overrideBtn, overrideCooldown: true, cooldownChallenge: challenge });
          });
          purgeReceiptEl.append(overrideBtn);
        }
      }
    }
    purgeReceiptEl.hidden = false;
  }

  function drawPurgeBanner() {
    const summaryData = inventory ? purgeQueueSummary(inventory.bundles, now()) : null;
    if (scope === 'purge' && summaryData) {
      purgeBannerText.textContent = summaryData.label;
      const cappedCount = Math.min(summaryData.count, 100);
      const ready = purgeReadyBundles().slice(0, 100);
      const cappedBytes = ready.reduce((sum, b) => sum + (Number(b.bytes) || 0), 0);
      purgeActionBtn.textContent = formatPurgeActionLabel(cappedCount, cappedBytes);
      const scanning = latestView?.scan?.state === 'running';
      const unavailable = !latestView?.canScan;
      purgeActionBtn.disabled = cappedCount === 0 || scanning || unavailable || purgeBusy;
      busy(purgeActionBtn, purgeBusy || scanning);
      const cues = [];
      if (scanning) cues.push('Move to Trash is disabled while a scan is running.');
      else if (unavailable) cues.push('Move to Trash is not available for sample data or when AID cannot write its results.');
      else if (summaryData.count > 100) cues.push('Batches move up to 100 items at a time.');
      if (summaryData.tooLarge > 0) cues.push(`${bundleCount(summaryData.tooLarge)} ${summaryData.tooLarge === 1 ? 'is' : 'are'} too large for AID to move. Use Finder instead.`);
      purgeBannerCue.textContent = cues.join(' ');
      purgeBannerCue.hidden = cues.length === 0;
      purgeBanner.hidden = false;
    } else {
      purgeBanner.hidden = true;
    }
    drawPurgeReceipt();
  }

  function drawHarnessSection() {
    const rollups = inventory?.harness_rollups;
    if (scope === 'protected' && Array.isArray(rollups) && rollups.length > 0) {
      harnessHost.replaceChildren(renderHarnessRollups(rollups, {
        open: harnessOpen,
        onToggle: nextOpen => { harnessOpen = nextOpen; },
        onCopyPath: (pathValue, statusTarget) => { void copyText(pathValue, statusTarget, statusTarget); }
      }));
      harnessHost.hidden = false;
    } else {
      harnessHost.replaceChildren();
      harnessHost.hidden = true;
    }
  }

  function drawStaleCue() {
    const staleness = scanStaleness(inventory?.scan, now());
    if (staleness.stale) {
      staleAgeBadge.textContent = staleness.label;
      staleAgeBadge.hidden = false;
      scan.classList.add('is-stale');
    } else {
      staleAgeBadge.textContent = '';
      staleAgeBadge.hidden = true;
      scan.classList.remove('is-stale');
    }
  }

  function drawCoverage(data) {
    coverage.replaceChildren();
    const s = data.scan, roots = s.roots || [], issues = issueSummary(roots.flatMap(r => r.errors || []));
    coverageLabel.textContent = `${s.complete ? 'Complete scan' : 'Partial scan'}: ${roots.length} ${roots.length === 1 ? 'folder' : 'folders'}${issues ? `, ${issues}` : ''}`;
    if (s.complete) delete coverageLabel.dataset.mark; else coverageLabel.dataset.mark = 'attention';
    coverage.append(el('p', `Completed ${date(s.completed_at)}. Duration: ${s.duration_seconds ?? 'unknown'} seconds. Only the folders listed here were scanned.`));
    if (!s.complete) coverage.append(el('p', 'The totals include only files AID could see. Check what was not scanned before you decide.', 'artifact-warning'));
    for (const r of roots) {
      const item = el('div', null, 'artifact-root');
      item.append(el('code', r.path), el('p', `${ARTIFACTS_ROOT_MODE_LABELS[r.mode] || 'Unknown mode'} · ${{ complete: 'Complete', incomplete: 'Partial' }[r.status] || 'Unknown status'} · ${fileCount(r.files)} · ${r.excluded_count ?? 0} excluded`));
      if (r.errors?.length) {
        const errors = el('details');
        errors.append(el('summary', issueSummary(r.errors)));
        for (const e of r.errors) errors.append(el('p', string(e), 'artifact-warning'));
        item.append(errors);
      }
      coverage.append(item);
    }
    for (const warning of s.warnings || []) coverage.append(el('p', string(warning), 'artifact-warning'));
  }

  function syncCheckboxes() {
    for (const check of list.querySelectorAll('.artifact-row-check')) {
      const want = bulk.has(check.dataset.bundleId);
      if (check.checked !== want) check.checked = want;
    }
    const orderedIds = currentVisibleIds();
    const visibleSelected = orderedIds.length > 0 && orderedIds.every(id => bulk.has(id));
    selectVisibleBtn.textContent = visibleSelected ? 'Deselect visible' : 'Select visible';
    selectVisibleBtn.disabled = orderedIds.length === 0;
  }

  function drawBulkBar() {
    const allBundles = inventory?.bundles || [];
    const chosen = bulk.selectedBundles(allBundles);
    const info = bulk.summary(allBundles);
    const avail = bulkChoiceAvailability(chosen);
    bulkBar.hidden = info.count === 0;
    bulkSummary.textContent = info.label;
    for (const { kind, btn } of bulkButtons) {
      if (kind === 'ephemeral' || kind === 'task' || kind === 'keep' || kind === 'defer') {
        btn.disabled = !avail.allowed[kind];
      } else {
        btn.disabled = false;
      }
      busy(btn, bulkBusy);
    }
    bulkExplain.textContent = avail.explanation;
    bulkExplain.hidden = !avail.explanation;
    bulkStatus.textContent = bulkError || bulkNotice;
    bulkStatus.classList.toggle('artifact-warning', Boolean(bulkError));
    bulkStatus.hidden = !bulkStatus.textContent;
  }

  function renderBundleRow(b, orderedIds) {
    const item = el('li', null, 'artifact-row-item');
    const wrap = el('div', null, 'artifact-row-wrap');
    wrap.dataset.bundleId = b.id;

    const check = el('input', null, 'artifact-row-check');
    check.type = 'checkbox';
    check.checked = bulk.has(b.id);
    check.dataset.bundleId = b.id;
    check.setAttribute('aria-label', `Select ${bundleName(b)}`);
    check.addEventListener('click', event => {
      event.stopPropagation();
      bulk.toggle(b.id, { shiftKey: event.shiftKey, orderedIds });
      bulkError = '';
      bulkNotice = '';
      // Update checkboxes in place so keyboard focus stays on this checkbox.
      syncCheckboxes();
      drawBulkBar();
    });
    // The whole left gutter toggles the checkbox, not just the 16 px box.
    const pick = el('label', null, 'artifact-row-pick');
    pick.append(check);

    const button = el('button', null, 'artifact-row');
    button.type = 'button';
    button.dataset.bundleId = b.id;
    button.setAttribute('aria-pressed', String(b.id === selected));

    const top = el('span', null, 'artifact-row-top');
    top.append(el('strong', bundleName(b)), el('span', bytes(b.bytes), 'artifact-size'));

    const pathEl = el('span', b.path, 'artifact-path');

    const metaRow = el('span', null, 'artifact-row-meta');
    const lc = effectiveLifecycle(b);
    const stateCls = `artifact-state ${bundleState(b)} lifecycle-${lc}`;
    metaRow.append(el('span', stateLabel(b), stateCls));
    metaRow.append(el('span', bundleProjectLabel(b), 'artifact-pill artifact-pill-project'));
    metaRow.append(el('span', bundleTypeSummary(b), 'artifact-pill'));

    const gitBadge = gitStatusBadge(b);
    metaRow.append(el('span', gitBadge.label, `artifact-pill artifact-git-${gitBadge.tone}`));

    const ageStr = formatAge(b.newest_mtime);
    if (ageStr !== 'Unknown') metaRow.append(el('span', ageStr, 'artifact-age'));

    if ((lc === 'active_task' || lc === 'expiring_soon') && b.decision?.expires_at) {
      const exp = formatExpiry(b.decision.expires_at);
      if (exp) metaRow.append(el('span', exp, lc === 'expiring_soon' ? 'artifact-warning' : 'artifact-pill'));
    }

    if (lc === 'deferred') metaRow.append(el('span', formatRevisit(b.decision?.revisit_at), 'artifact-pill'));

    const rowBranch = b.decision?.branch?.branch_name || b.provenance?.branch;
    if (rowBranch && (b.branch_status || lc === 'active_task' || lc === 'expiring_soon')) {
      const brCls = b.branch_status === 'merged-or-gone' ? 'artifact-pill artifact-branch-merged' : 'artifact-pill';
      const brLabel = b.branch_status === 'merged-or-gone' ? `${rowBranch} (merged)` : rowBranch;
      metaRow.append(el('span', brLabel, brCls));
    }

    if (!b.complete) metaRow.append(el('span', 'Partial', 'artifact-warning'));

    const compactHint = lc === 'needs_review' ? formatCompactHint(b.signals) : null;
    if (compactHint) {
      metaRow.append(el('span', compactHint, 'artifact-hint-pill'));
    }

    button.append(top, pathEl, metaRow);
    button.addEventListener('click', () => {
      wanted = null;
      if (selected !== b.id) {
        selected = b.id;
        detailError = null;
        detailNotice = '';
        for (const row of list.querySelectorAll('.artifact-row')) {
          row.setAttribute('aria-pressed', String(row.dataset.bundleId === selected));
        }
        drawDetail();
      }
      if (window.matchMedia('(max-width: 760px)').matches) scrollToNode(detail);
    });

    wrap.append(pick, button);
    item.append(wrap);
    return item;
  }

  function updateSelectVisibleButton() {
    const visibleSelected = renderedVisibleIds.length > 0 && renderedVisibleIds.every(id => bulk.has(id));
    selectVisibleBtn.textContent = visibleSelected ? 'Deselect visible' : 'Select visible';
    selectVisibleBtn.disabled = renderedVisibleIds.length === 0;
  }

  function drawList() {
    list.replaceChildren();
    count.textContent = bundleCount(filtered.length);

    if (!filtered.length) {
      renderedVisibleIds = [];
      updateSelectVisibleButton();
      collapseAllBtn.hidden = true;
      list.append(el('li', inventory ? 'No bundles match. Choose another tab, or change the filters or search.' : 'There are no scan results to show.', 'artifact-empty'));
      range.textContent = '0 bundles';
      previous.disabled = true;
      next.disabled = true;
      footer.hidden = false;
      drawBulkBar();
      return;
    }

    if (groupMode === 'project') {
      const groups = groupBundlesByProject(filtered, now(), { sort: currentEffectiveSort() });
      const orderedIds = [];
      for (const group of groups) {
        if (collapsedGroups.has(group.key)) continue;
        for (const b of group.bundles) orderedIds.push(b.id);
      }
      renderedVisibleIds = orderedIds;
      updateSelectVisibleButton();
      const allCollapsed = groups.length > 0 && groups.every(g => collapsedGroups.has(g.key));
      collapseAllBtn.hidden = groups.length === 0;
      collapseAllBtn.textContent = allCollapsed ? 'Expand all' : 'Collapse all';
      collapseAllBtn.setAttribute('aria-label', allCollapsed ? 'Expand all project groups' : 'Collapse all project groups');
      collapseAllBtn.setAttribute('aria-pressed', String(allCollapsed));
      const canScanProject = Boolean(latestView?.canScan && latestView?.scan?.state !== 'running');
      for (const group of groups) {
        const groupLi = el('li', null, 'artifact-project-group');
        groupLi.dataset.projectGroup = group.key;
        const collapsed = collapsedGroups.has(group.key);
        const head = el('div', null, 'artifact-project-head');

        const toggle = el('button', null, 'artifact-project-toggle');
        toggle.type = 'button';
        toggle.setAttribute('aria-expanded', String(!collapsed));
        const toggleTitle = el('span', group.label, 'artifact-project-name');
        toggleTitle.title = group.subLabel || group.label;
        const stats = el('span', null, 'artifact-project-stats');
        const parts = [`${group.bundles.length.toLocaleString()} ${group.bundles.length === 1 ? 'bundle' : 'bundles'}`];
        if (group.unreviewedCount > 0) parts.push(`${group.unreviewedCount.toLocaleString()} to review`);
        if (group.purgeReadyCount > 0) parts.push(`${group.purgeReadyCount.toLocaleString()} for the Trash`);
        parts.push(bytes(group.totalBytes));
        stats.textContent = parts.join(' · ');
        toggle.append(icon('chevron'), toggleTitle, stats);
        toggle.addEventListener('click', () => {
          if (collapsedGroups.has(group.key)) collapsedGroups.delete(group.key);
          else collapsedGroups.add(group.key);
          drawList();
          saveSetChange('collapsed', [group.key], collapsedGroups.has(group.key));
        });
        head.append(toggle);

        if (group.canRescan && group.projectPath) {
          const rescanBtn = el('button', null, 'artifact-project-rescan');
          rescanBtn.type = 'button';
          rescanBtn.title = `Rescan project ${group.label}`;
          rescanBtn.setAttribute('aria-label', `Rescan project ${group.label}`);
          rescanBtn.disabled = !latestView?.canScan;
          busy(rescanBtn, !canScanProject);
          rescanBtn.append(icon('radar'), el('span', 'Rescan'));
          rescanBtn.addEventListener('click', event => {
            event.stopPropagation();
            if (!rescanBtn.disabled && idle(rescanBtn)) {
              void client.scanArtifacts(group.projectPath);
            }
          });
          head.append(rescanBtn);
        }

        groupLi.append(head);
        if (!collapsed) {
          const subList = el('ol', null, 'artifact-project-bundles');
          for (const b of group.bundles) subList.append(renderBundleRow(b, orderedIds));
          groupLi.append(subList);
        }
        list.append(groupLi);
      }
      range.textContent = `${integer(filtered.length)} ${filtered.length === 1 ? 'bundle' : 'bundles'} in ${integer(groups.length)} ${groups.length === 1 ? 'group' : 'groups'}`;
      previous.disabled = true;
      next.disabled = true;
      footer.hidden = false;
      drawBulkBar();
      return;
    }

    collapseAllBtn.hidden = true;
    const start = page * 50;
    const slice = filtered.slice(start, start + 50);
    const orderedIds = slice.map(b => b.id);
    renderedVisibleIds = orderedIds;
    updateSelectVisibleButton();
    for (const b of slice) list.append(renderBundleRow(b, orderedIds));
    range.textContent = `${integer(start + 1)} to ${integer(Math.min(start + 50, filtered.length))} of ${integer(filtered.length)}`;
    previous.disabled = page === 0;
    next.disabled = start + 50 >= filtered.length;
    footer.hidden = false;
    drawBulkBar();
  }

  async function submitDecision(bundle, options, { advanceInReview = false, focusAfter = null } = {}) {
    if (decideBusy || !bundle) return false;
    const built = buildDecisionItem(bundle, options);
    if (!built.item) {
      detailError = { message: built.error, canRefresh: false };
      detailNotice = '';
      drawDetail();
      return false;
    }
    const orderedBefore = filtered.map(item => item.id);
    const currentIdx = orderedBefore.indexOf(bundle.id);
    const nextCandidateId = advanceInReview && scope === 'review'
      ? (orderedBefore[currentIdx + 1] ?? orderedBefore[currentIdx - 1] ?? null)
      : bundle.id;

    decideBusy = true;
    detailError = null;
    detailNotice = 'Saving decision…';
    drawDetail();

    const result = await client.decideArtifacts([built.item]);
    decideBusy = false;
    if (result.outcome === 'cancelled') return false;

    if (result.outcome === 'saved') {
      noteDraftByBundle.delete(bundle.id);
      detailError = null;
      // The note belongs to the decided bundle only; when the decision moved
      // it out of the current scope, the next bundle shows no note (the toast
      // reports the decision).
      detailNotice = selected === bundle.id ? `Saved: ${choices[built.item.choice] || built.item.choice}.` : '';
      offerUndo(result, built.item.choice, [bundle]);
      if (advanceInReview && scope === 'review' && nextCandidateId) {
        // The toast reports the saved decision; the next bundle starts clean.
        detailNotice = '';
        selected = nextCandidateId;
        filter();
        if (isDeskVisible()) rowOf(selected)?.focus({ preventScroll: true });
      } else {
        // Re-render detail after decideBusy is cleared so controls and duration selectors exit busy state immediately.
        drawDetail();
        if (focusAfter && isDeskVisible()) {
          const target = detail.querySelector(`[data-decide-choice="${focusAfter}"]`);
          if (target && !target.disabled) target.focus({ preventScroll: true });
          else rowOf(selected)?.focus({ preventScroll: true });
        }
      }
      return true;
    }

    detailNotice = '';
    detailError = {
      message: decisionErrorMessage(result),
      canRefresh: result.errorCode === 'digest-mismatch' || result.errorCode === 'bundle-not-found' || result.errorCode === 'decisions-partially-published'
    };
    drawDetail();
    return false;
  }

  async function runBulkDecision(options) {
    if (bulkBusy) return;
    const chosen = bulk.selectedBundles(inventory?.bundles || []);
    const built = buildDecisionPayload(chosen, options);
    if (!built.payload) {
      bulkError = built.error;
      bulkNotice = '';
      drawBulkBar();
      return;
    }
    bulkBusy = true;
    bulkError = '';
    bulkNotice = `Saving ${built.eligible.length.toLocaleString()} ${built.eligible.length === 1 ? 'decision' : 'decisions'}…`;
    drawBulkBar();

    const result = await client.decideArtifacts(built.payload.decisions);
    bulkBusy = false;
    if (result.outcome === 'cancelled') return;

    if (result.outcome === 'saved') {
      bulk.clear();
      bulkError = '';
      bulkNotice = `Saved ${built.eligible.length.toLocaleString()} ${built.eligible.length === 1 ? 'decision' : 'decisions'}.`;
      offerUndo(result, options.choice, built.eligible);
      // Uncheck remaining visible rows and clear busy state immediately.
      syncCheckboxes();
      drawBulkBar();
      return;
    }

    bulkNotice = '';
    bulkError = decisionErrorMessage(result);
    drawBulkBar();
  }

  function renderDecisionBar(b) {
    const box = el('section', null, 'artifact-decide-bar');
    box.setAttribute('aria-label', 'Decide what happens to this bundle');

    const eligibility = decisionEligibility(b);
    const activeChoice = currentRecord(b.decision, b) ? (b.decision.choice === 'cleanup-candidate' ? 'ephemeral' : b.decision.choice) : '';

    const actionsRow = el('div', null, 'artifact-decide-actions');
    const noteValue = () => noteDraftByBundle.get(b.id) || '';

    const makeDecisionBtn = (choice, label, extraOpts = () => ({})) => {
      const btn = el('button', label, `artifact-decide-btn choice-${choice}`);
      btn.type = 'button';
      btn.dataset.decideChoice = choice;
      btn.setAttribute('aria-pressed', String(activeChoice === choice));
      const allowed = eligibility.allowedChoices.has(choice);
      btn.disabled = !allowed;
      busy(btn, decideBusy);
      btn.addEventListener('click', () => {
        if (btn.disabled || decideBusy) return;
        void submitDecision(b, { choice, reason: noteValue(), ...extraOpts() }, { focusAfter: choice });
      });
      return btn;
    };

    const ephemeralBtn = makeDecisionBtn('ephemeral', 'Ephemeral');

    const taskDisabled = !eligibility.allowedChoices.has('task') || decideBusy;
    const taskGroup = el('div', null, 'artifact-decide-combo');
    taskGroup.classList.toggle('is-disabled', taskDisabled);
    taskGroup.classList.toggle('is-active', activeChoice === 'task');
    const taskBtn = makeDecisionBtn('task', 'Task', () => ({ ttlDays: taskTTL }));
    const syncTaskLabel = () => {
      const lbl = `Task (${taskTTL}d)`;
      taskBtn.setAttribute('aria-label', lbl);
      taskBtn.title = `Keep for a task, ${taskTTL} days`;
    };
    syncTaskLabel();
    const ttlWrap = el('span', null, 'artifact-select-wrap');
    const ttlSelect = el('select', null, 'artifact-decide-select');
    ttlSelect.setAttribute('aria-label', 'Task duration');
    ttlSelect.disabled = taskDisabled;
    for (const d of [7, 14, 30]) {
      const o = el('option', `${d}d`);
      o.value = String(d);
      ttlSelect.append(o);
    }
    ttlSelect.value = String(taskTTL);
    ttlSelect.addEventListener('change', () => {
      taskTTL = Number(ttlSelect.value) || 7;
      syncTaskLabel();
    });
    ttlWrap.append(ttlSelect, icon('chevron', 'icon artifact-select-chevron'));
    taskGroup.append(taskBtn, ttlWrap);

    const keepBtn = makeDecisionBtn('keep', 'Keep');
    const archiveBtn = makeDecisionBtn('preserve', 'Archive');

    const deferDisabled = !eligibility.allowedChoices.has('defer') || decideBusy;
    const deferGroup = el('div', null, 'artifact-decide-combo');
    deferGroup.classList.toggle('is-disabled', deferDisabled);
    deferGroup.classList.toggle('is-active', activeChoice === 'defer');
    const deferBtn = makeDecisionBtn('defer', 'Defer', () => (deferDays ? { revisitDays: deferDays } : {}));
    const syncDeferLabel = () => {
      const lbl = deferDays ? `Defer (${deferDays}d)` : 'Defer (no date)';
      deferBtn.setAttribute('aria-label', lbl);
      deferBtn.title = lbl;
    };
    syncDeferLabel();
    const deferWrap = el('span', null, 'artifact-select-wrap');
    const deferSelect = el('select', null, 'artifact-decide-select');
    deferSelect.setAttribute('aria-label', 'Decide again after');
    deferSelect.disabled = deferDisabled;
    for (const [val, lbl] of [['0', 'No date'], ['7', '7d'], ['14', '14d'], ['30', '30d']]) {
      const o = el('option', lbl);
      o.value = val;
      deferSelect.append(o);
    }
    deferSelect.value = String(deferDays);
    deferSelect.addEventListener('change', () => {
      deferDays = Number(deferSelect.value) || 0;
      syncDeferLabel();
    });
    deferWrap.append(deferSelect, icon('chevron', 'icon artifact-select-chevron'));
    deferGroup.append(deferBtn, deferWrap);

    actionsRow.append(ephemeralBtn, taskGroup, keepBtn, archiveBtn, deferGroup);
    box.append(actionsRow);

    if (eligibility.canDecide) {
      const noteRow = el('div', null, 'artifact-decide-note-row');
      const noteInput = el('input', null, 'artifact-decide-note');
      noteInput.type = 'text';
      noteInput.placeholder = 'Optional note or reason';
      noteInput.setAttribute('aria-label', 'Decision note');
      noteInput.value = noteValue();
      noteInput.disabled = decideBusy;
      noteInput.addEventListener('input', () => {
        noteDraftByBundle.set(b.id, noteInput.value);
      });
      noteRow.append(noteInput);
      box.append(noteRow);
    }

    if (eligibility.reasons.length) {
      const explain = el('p', `${eligibility.reasons.join(' ')} Only Keep and Defer are available for this bundle.`, 'artifact-decide-explain');
      box.append(explain);
    }

    if (detailError) {
      const errWrap = el('div', null, 'artifact-decide-error');
      errWrap.setAttribute('role', 'alert');
      errWrap.append(el('span', detailError.message));
      if (detailError.canRefresh) {
        const refreshNow = el('button', 'Refresh results', 'artifact-decide-refresh');
        refreshNow.type = 'button';
        refreshNow.addEventListener('click', () => {
          detailError = null;
          void client.refreshArtifacts();
        });
        errWrap.append(refreshNow);
      }
      box.append(errWrap);
    } else if (detailNotice) {
      const okEl = el('p', detailNotice, 'artifact-decide-notice');
      okEl.setAttribute('role', 'status');
      box.append(okEl);
    }

    return box;
  }

  function drawDetail() {
    copyEpoch++;
    clearCopyTimer();
    disposePreviews();
    detail.replaceChildren();

    const b = filtered.find(item => item.id === selected);
    if (!b) {
      detail.append(el('div', 'Select a bundle to see its files and decide what happens to it.', 'artifact-empty'));
      return;
    }

    const head = el('div', null, 'artifact-detail-head');
    const names = el('div');
    names.append(el('span', stateLabel(b), `artifact-state ${bundleState(b)} lifecycle-${effectiveLifecycle(b)}`), el('h3', bundleName(b)));

    const actions = el('div', null, 'artifact-tools');
    const copyStatus = el('p', '', 'artifact-copy-status');
    copyStatus.setAttribute('role', 'status');

    const back = utility('Back to bundles', 'chevron', () => {
      const row = rowOf(selected);
      if (row) scrollToNode(row);
    });
    back.classList.add('artifact-back');
    actions.append(back);
    actions.append(
      utility('Copy bundle ID', 'copy', () => { void copyText(b.id, copyStatus, copyStatus); }),
      utility('Copy path', 'folder', () => { void copyText(b.path, copyStatus, copyStatus); }),
      utility('Copy review request', 'evidence', () => {
        void copyText(`Please review artifact bundle ${b.id} at ${b.path}. Explain its purpose, value, recreation options and supporting evidence before I choose a decision.`, copyStatus, copyStatus);
      }),
      utility('Copy review request for selected or listed bundles', 'note', () => {
        const target = bulk.size > 0 ? bulk.selectedBundles(inventory?.bundles || []) : filtered;
        void copyText(formatBatchTriagePrompt(target, {
          scopeLabel: currentScopeLabel(),
          projectLabel: currentProjectDisplayName()
        }), copyStatus, copyStatus);
      })
    );

    head.append(names, actions);
    detail.append(head, el('code', b.path, 'artifact-detail-path'), el('code', b.id, 'artifact-id'), copyStatus);

    // Quick decision bar at top of detail pane
    detail.append(renderDecisionBar(b));

    // Screenshot contact sheet (authenticated blob thumbnails + modal lightbox).
    // Never start preview fetches while Artifacts or the browser tab is hidden.
    if (isDeskVisible()) {
      currentContactSheet = renderContactSheet(detail, b, {
        session: previewSession,
        onOpenLightbox: (imageItems, startIndex, trigger) => {
          lightbox.openFor(b, imageItems, startIndex, trigger);
        }
      });
      previewsCleared = false;
    } else {
      previewsCleared = true;
    }

    const facts = el('dl', null, 'artifact-facts');
    const modifiedLabel = ageDays(b.newest_mtime) !== null ? `${date(b.newest_mtime)} (${formatAge(b.newest_mtime)})` : date(b.newest_mtime);
    const factRows = [
      ['Project', b.project || 'Unknown / not assigned'],
      ['Contents', `${fileCount(b.files)} · ${bytes(b.bytes)}`],
      ['Last modified', modifiedLabel],
      ['Scan', b.complete ? 'Complete' : 'Partial'],
      ['Type of bundle', b.kind || 'Unknown'],
      ['Git status', Object.entries(b.git || {}).map(([k, v]) => `${v} ${k.replaceAll('_', ' ')}`).join(' · ') || 'Unknown']
    ];
    const hintText = formatSignalHint(b.signals);
    if (hintText) factRows.push(['Guess from names and types', hintText]);
    if (b.branch_status) {
      const brName = b.decision?.branch?.branch_name || b.provenance?.branch || '';
      const brLabel = branchStatuses[b.branch_status] || b.branch_status;
      factRows.push(['Branch status', brName ? `${brName} (${brLabel})` : brLabel]);
    }
    for (const [label, value] of factRows) {
      const pair = el('div');
      pair.append(el('dt', label), el('dd', value));
      facts.append(pair);
    }
    detail.append(facts);

    function section(heading) {
      const n = el('section', null, 'artifact-detail-section');
      n.append(el('h4', heading));
      detail.append(n);
      return n;
    }

    if (b.provenance) {
      const p = b.provenance;
      const provSection = section('Where it comes from');
      const badges = el('div', null, 'artifact-provenance-badges');
      badges.append(
        el('span', `Declared: ${choices[p.declared_lifespan] || p.declared_lifespan}`, 'artifact-pill'),
        el('span', `Source: ${provenanceSources[p.source] || p.source}`, 'artifact-pill')
      );
      if (p.branch) {
        const brCls = b.branch_status === 'merged-or-gone' ? 'artifact-pill artifact-branch-merged' : 'artifact-pill';
        badges.append(el('span', `Branch: ${p.branch}`, brCls));
      }
      const ttlHours = p.ttl_hours ?? p.default_ttl_hours;
      if (ttlHours) {
        badges.append(el('span', `Default time limit: ${integer(ttlHours)}h`, 'artifact-pill'));
      }
      provSection.append(badges);
      if (p.purpose) {
        provSection.append(el('p', p.purpose));
      }
      if (b.branch_status_reason) {
        provSection.append(el('p', b.branch_status_reason, b.branch_status === 'merged-or-gone' ? 'artifact-warning' : 'artifact-muted'));
      }
    }

    if (b.signals) {
      const hintSection = section('Why AID guesses this');
      if (Array.isArray(b.signals.suggestion_reasons) && b.signals.suggestion_reasons.length) {
        hintSection.append(el('p', b.signals.suggestion_reasons.join(' · ')));
      }
      hintSection.append(el('p', 'This is a guess from names, types and dates. It decides nothing and never moves a file.', 'artifact-muted'));
    }

    if (b.protected) {
      const n = section('Protection');
      n.append(el('p', 'Protected. AID never moves it. Use the tool that created it to clean it up.'));
      for (const reason of b.protection_reasons || []) n.append(el('p', reason, 'artifact-muted'));
    }

    if (b.members_truncated && !b.protected) {
      section('Too large to move').append(el('p', `This bundle holds ${fileCount(b.files)}, more than AID can check one by one. You can still decide on it, but AID does not move it to the Trash. Open it in Finder to move it yourself.`));
    }

    const purpose = section('Purpose and value'), a = b.assessment;
    if (!a) {
      purpose.append(el('p', 'Nobody has recorded what this is for.'), el('p', 'It may be the only copy.', 'artifact-muted'));
    } else {
      purpose.append(
        el('p', currentRecord(a, b) ? 'Current (names, sizes and dates matched at the last scan)' : `Stale: ${staleWords(a, b)}. Review it again.`, currentRecord(a, b) ? 'artifact-muted' : 'artifact-warning'),
        el('p', a.purpose || 'Purpose unknown.'),
        el('p', `Value: ${a.value || 'Unknown'}`)
      );
      section('Can it be recreated?').append(
        el('p', recreations[a.recreation] || 'Unique or unknown'),
        el('p', a.basis || 'No reason recorded.'),
        el('p', `Evidence: ${evidenceKinds[a.evidence_kind] || 'Unknown'}\nSource: ${a.source || 'Not recorded'}\nAssessed: ${date(a.date)}`, 'artifact-evidence')
      );
    }

    const decision = section('Decision'), d = b.decision;
    if (d) {
      const revisitDue = d.choice === 'defer' && !d.stale && d.digest === b.metadata_digest && b.lifecycle_state === 'needs_review';
      const decisionCurrent = currentRecord(d, b) && !revisitDue;
      const decisionStatus = decisionCurrent ? 'In effect (names, sizes and dates matched at the last scan)' : revisitDue ? 'Time to decide again' : `Stale: ${staleWords(d, b)}, so this decision is not applied`;
      const metaLines = [`Recorded: ${date(d.date)}`];
      if (d.expires_at) metaLines.push(`Expires: ${date(d.expires_at)}`);
      if (d.revisit_at) metaLines.push(`Decide again: ${date(d.revisit_at)}`);
      if (d.branch?.branch_name) {
        const brSuffix = b.branch_status ? ` (${branchStatuses[b.branch_status] || b.branch_status})` : '';
        metaLines.push(`Branch: ${d.branch.branch_name}${brSuffix}`);
      }
      if (b.branch_status_reason && !b.provenance) {
        metaLines.push(b.branch_status_reason);
      }
      decision.append(
        el('p', choices[d.choice] || d.choice || 'Unknown'),
        el('p', decisionStatus, decisionCurrent ? 'artifact-muted' : 'artifact-warning'),
        el('p', decisionReason(d.reason) || 'No reason recorded.'),
        el('p', metaLines.join('\n'), 'artifact-evidence')
      );
    } else {
      decision.append(el('p', 'No decision recorded.'));
    }

    // Member list with progressive disclosure & inline UTF-8 text snippets
    currentMemberView = renderMemberList(detail, b, { session: previewSession });
  }

  function filter() {
    for (const [id, { button }] of scopeButtons) button.setAttribute('aria-pressed', String(id === scope));
    syncSortControl();
    filtered = filterBundles(inventory?.bundles || [], search.value, scope, sortValue, {
      filters: activeFilters,
      projects: activeProjects,
      explicitSort,
      now: now()
    });
    page = 0;
    if (!filtered.some(b => b.id === selected)) {
      selected = filtered[0]?.id ?? null;
      detailError = null;
      detailNotice = '';
    }
    drawPurgeBanner();
    drawHarnessSection();
    drawList();
    drawDetail();
  }

  // Keyboard triage inside the Artifacts bundle list only
  list.addEventListener('keydown', event => {
    const action = resolveTriageKeyAction(event, list);
    if (!action) return;
    if (action === 'toggle-help') {
      event.preventDefault();
      toggleShortcuts(undefined, document.activeElement);
      return;
    }
    const rows = [...list.querySelectorAll('.artifact-row')];
    if (!rows.length) return;
    const focusedWrap = document.activeElement?.closest?.('[data-bundle-id]');
    const focusedId = focusedWrap?.dataset?.bundleId || selected;
    const currentIndex = rows.findIndex(r => r.dataset.bundleId === focusedId);

    if (action === 'move-next' || action === 'move-prev') {
      event.preventDefault();
      const delta = action === 'move-next' ? 1 : -1;
      const targetIndex = currentIndex < 0 ? 0 : Math.max(0, Math.min(rows.length - 1, currentIndex + delta));
      const targetRow = rows[targetIndex];
      if (!targetRow) return;
      const nextId = targetRow.dataset.bundleId;
      if (selected !== nextId) {
        wanted = null;
        selected = nextId;
        detailError = null;
        detailNotice = '';
        for (const r of rows) r.setAttribute('aria-pressed', String(r.dataset.bundleId === selected));
        drawDetail();
      }
      targetRow.focus({ preventScroll: true });
      targetRow.scrollIntoView({ block: 'nearest' });
      return;
    }

    const activeBundle = filtered.find(b => b.id === (focusedId || selected));
    if (!activeBundle) return;

    if (action === 'toggle-select') {
      event.preventDefault();
      bulk.toggle(activeBundle.id, { orderedIds: currentVisibleIds() });
      syncCheckboxes();
      drawBulkBar();
      return;
    }

    if (action === 'toggle-preview') {
      event.preventDefault();
      if (selected !== activeBundle.id) {
        selected = activeBundle.id;
        drawDetail();
      }
      if (currentContactSheet?.imageItems?.length) {
        lightbox.openFor(activeBundle, currentContactSheet.imageItems, 0, rowOf(activeBundle.id));
      } else {
        currentMemberView?.toggleFirstTextPreview?.();
      }
      return;
    }

    if (action === 'decide-ephemeral') {
      event.preventDefault();
      if (decisionEligibility(activeBundle).allowedChoices.has('ephemeral')) {
        void submitDecision(activeBundle, { choice: 'ephemeral' }, { advanceInReview: true });
      }
      return;
    }

    if (action === 'decide-task-7d') {
      event.preventDefault();
      if (decisionEligibility(activeBundle).allowedChoices.has('task')) {
        void submitDecision(activeBundle, { choice: 'task', ttlDays: 7 }, { advanceInReview: true });
      }
    }
  });

  search.addEventListener('input', () => { wanted = null; syncSearchClear(); filter(); });
  sort.addEventListener('change', () => {
    wanted = null;
    if (sort.value === 'expires') {
      explicitSort = false;
    } else {
      sortValue = sort.value;
      explicitSort = true;
    }
    filter();
    saveView({ sortValue, explicitSort });
  });

  function drawCounts() {
    const counts = inventory ? scopeCounts(inventory.bundles, now()) : null;
    for (const [id, { number }] of scopeButtons) number.textContent = counts ? integer(counts[id]) : '';
  }

  client.watchArtifacts(({ view, error, pending }) => {
    latestView = view;
    onState({ view, error, pending });
    busy(refresh, pending);
    const firstScan = view?.status === 'missing' && !view.inventory;
    const needsFolders = view?.scanBlocker === 'config-missing' && Boolean(onOpenSettings);
    root.classList.toggle('artifact-first-scan', firstScan);
    title.classList.toggle('visually-hidden', !firstScan);
    title.textContent = firstScan ? 'Your first artifact scan' : 'Artifacts';
    for (const node of [scopes, viewToggle, filterBar, desk, note, helpBtn]) node.hidden = firstScan;
    if (configureRootsBtn) configureRootsBtn.hidden = needsFolders;
    scanLabel.textContent = needsFolders ? 'Review scan folders' : firstScan ? 'Scan folders' : 'Scan folders';
    scan.title = needsFolders ? 'Review scan folders in Artifacts settings' : 'Scan all your scan folders';
    if (needsFolders) scan.setAttribute('aria-haspopup', 'dialog');
    else scan.removeAttribute('aria-haspopup');
    const scanHadFocus = document.activeElement === scan;
    scan.disabled = !needsFolders && !view?.canScan;
    if (scan.disabled && scanHadFocus) refresh.focus({ preventScroll: true });
    scan.classList.toggle('primary', firstScan && !scan.disabled);
    busy(scan, pending || view?.scan.state === 'running');
    scan.classList.toggle('is-scanning', view?.scan.state === 'running');
    const message = artifactStatus(view, error, pending);
    if (status.textContent !== message) status.textContent = message;
    status.hidden = !status.textContent;
    status.classList.toggle('artifact-warning', Boolean(error || view?.scan.state === 'failed' || view?.status === 'unavailable'));

    const answered = view !== held;
    held = view;
    if (!view) { purgeReceipt = null; pendingAnomalies = []; }
    const incoming = view?.inventory ?? null;
    if (sameInventory(incoming, inventory)) {
      // Recompute 24-hour staleness cue even when the inventory snapshot is unchanged.
      drawStaleCue();
      drawPurgeBanner();
      if (answered) wanted = null;
      if (groupMode === 'project') {
        const active = document.activeElement;
        const focusedBundle = list.contains(active) ? active?.dataset?.bundleId : null;
        const focusedCheck = Boolean(focusedBundle && active?.classList?.contains('artifact-row-check'));
        const focusedGroupKey = !focusedBundle && list.contains(active)
          ? active?.closest?.('[data-project-group]')?.dataset?.projectGroup
          : null;
        const focusedRescan = Boolean(focusedGroupKey && active?.classList?.contains('artifact-project-rescan'));
        drawList();
        if (focusedBundle) {
          const target = focusedCheck
            ? [...list.querySelectorAll('.artifact-row-check')].find(c => c.dataset.bundleId === focusedBundle)
            : (rowOf(focusedBundle) ?? rowOf(selected));
          target?.focus({ preventScroll: true });
        } else if (focusedGroupKey) {
          const groupEl = [...list.querySelectorAll('.artifact-project-group')].find(g => g.dataset.projectGroup === focusedGroupKey);
          const rescanBtn = focusedRescan ? groupEl?.querySelector('.artifact-project-rescan') : null;
          const target = rescanBtn && !rescanBtn.disabled ? rescanBtn : groupEl?.querySelector('.artifact-project-toggle');
          target?.focus({ preventScroll: true });
        }
      }
      return;
    }
    inventory = incoming;
    inventoryJSON = null;
    summary.replaceChildren();
    meta.hidden = !inventory;
    drawCounts();
    drawStaleCue();

    if (inventory) {
      bulk.prune(inventory.bundles.map(b => b.id));
      const t = inventory.totals || {};
      for (const [value, label] of [
        [inventory.bundles.length, inventory.bundles.length === 1 ? 'bundle' : 'bundles'],
        [bytes(t.bytes), 'total file size'],
        [t.files ?? 0, 'files']
      ]) {
        const stat = el('span');
        stat.append(el('strong', typeof value === 'number' ? value.toLocaleString() : value), ` ${label}`);
        summary.append(stat);
      }
      drawCoverage(inventory);
    } else {
      disposePreviews();
      bulk.clear();
      clearCoverage();
      search.value = '';
      syncSearchClear();
      applyView(readArtifactView(safeStorage()));
      activeProjects = [];
      activeProjectLabel = '';
      closeFilterMenus();
      updateProjectFilterChip();
      selected = null;
    }

    const focused = list.contains(document.activeElement) ? document.activeElement.dataset?.bundleId : null;
    filter();
    if (groupMode === 'flat') {
      const index = filtered.findIndex(b => b.id === selected);
      if (index >= 50) { page = Math.floor(index / 50); drawList(); }
    }
    if (focused) (rowOf(focused) ?? rowOf(selected))?.focus({ preventScroll: true });
    if (wanted !== null && inventory && !filtered.some(b => b.id === wanted)) onGone();
    wanted = null;
  });

  meta.hidden = true;
  filter();

  const rowOf = id => [...list.querySelectorAll('.artifact-row')].find(row => row.dataset.bundleId === id);

  return {
    get modalOpen() { return lightbox.open || purgeDialog.open || shortcutsDialog.open; },
    open(id) {
      wanted = null;
      search.value = '';
      syncSearchClear();
      activeProjects = [];
      activeProjectLabel = '';
      activeFilters.clear();
      syncFilterControls();
      closeFilterMenus();
      updateProjectFilterChip();
      scope = 'all';
      filter();
      const index = filtered.findIndex(b => b.id === id);
      if (index < 0) return false;
      const targetBundle = filtered[index];
      selected = id;
      wanted = id;
      if (groupMode === 'project') {
        const groupKey = groupBundlesByProject([targetBundle], now())[0]?.key;
        if (groupKey) collapsedGroups.delete(groupKey);
        drawList();
      } else {
        page = Math.floor(index / 50);
        drawList();
      }
      drawDetail();
      const row = rowOf(id);
      row?.focus({ preventScroll: true });
      row?.scrollIntoView({ block: 'nearest' });
      return true;
    },
    find(query) {
      wanted = null;
      activeProjects = [];
      activeProjectLabel = '';
      updateProjectFilterChip();
      closeFilterMenus();
      search.value = query;
      syncSearchClear();
      scope = 'all';
      filter();
      search.focus({ preventScroll: true });
    },
    filterProject(projectOrPaths, { scope: nextScope = 'review', label = '' } = {}) {
      wanted = null;
      search.value = '';
      syncSearchClear();
      activeFilters.clear();
      syncFilterControls();
      closeFilterMenus();
      const rawList = Array.isArray(projectOrPaths) ? projectOrPaths : [projectOrPaths];
      const unique = [];
      const seen = new Set();
      for (const p of rawList) {
        const norm = normalizeProjectPath(p);
        if (norm && !seen.has(norm)) { seen.add(norm); unique.push(norm); }
      }
      activeProjects = unique;
      activeProjectLabel = typeof label === 'string' ? label.trim() : '';
      scope = SCOPES.some(([id]) => id === nextScope) ? nextScope : 'all';
      updateProjectFilterChip();
      filter();
      // If Needs review has zero matches for this project, fall back to All so the user always lands on their project bundles.
      if (activeProjects.length && (scope === 'review' || scope === 'purge') && filtered.length === 0) {
        scope = 'all';
        filter();
      }
    },
    enter() {
      artifactsVisible = true;
      drawStaleCue();
      if (previewsCleared && selected && isDeskVisible()) {
        drawDetail();
      }
    },
    leave() {
      artifactsVisible = false;
      hideToast();
      disposePreviews();
      purgeDialog.close({ restoreFocus: false });
      closeFilterMenus();
      closeShortcuts({ restoreFocus: false });
    },
    visibilityChanged(isPageVisible) {
      if (!isPageVisible) {
        disposePreviews();
        return;
      }
      if (artifactsVisible) {
        drawStaleCue();
        if (previewsCleared && selected) drawDetail();
      }
    },
    clear() {
      artifactsVisible = false;
      disposePreviews();
      purgeDialog.close({ restoreFocus: false });
      closeFilterMenus();
      closeShortcuts({ restoreFocus: false });
      inventory = null;
      inventoryJSON = null;
      latestView = null;
      selected = null;
      copyEpoch++;
      clearCopyTimer();
      search.value = '';
      syncSearchClear();
      applyView(readArtifactView(safeStorage()));
      activeProjects = [];
      activeProjectLabel = '';
      updateProjectFilterChip();
      hideToast();
      bulk.clear();
      noteDraftByBundle.clear();
      detailError = null;
      detailNotice = '';
      bulkError = '';
      bulkNotice = '';
      purgeBusy = false;
      purgeReceipt = null;
      wanted = null;
      summary.replaceChildren();
      clearCoverage();
      meta.hidden = true;
      purgeBanner.hidden = true;
      harnessOpen = false;
      harnessHost.replaceChildren();
      harnessHost.hidden = true;
      purgeReceiptEl.hidden = true;
      staleAgeBadge.hidden = true;
      scan.classList.remove('is-stale');
      drawCounts();
      status.textContent = '';
      filter();
    }
  };
}
