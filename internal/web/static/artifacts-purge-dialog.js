// Accessible confirmation <dialog> for reversible Move to macOS Trash (Plan 032-05).
// Strictly modular ES, zero inline styles, zero DOM HTML injection, strict CSP compatible.
import { bytes, formatPurgeActionLabel } from './artifacts-model.js';
import { outsideDialogRect, trapTab } from './dom-helpers.js';

const el = (tag, value, cls) => {
  const n = document.createElement(tag);
  if (value != null) n.textContent = String(value);
  if (cls) n.className = cls;
  return n;
};

const fileCount = n => `${Number(n ?? 0).toLocaleString()} ${Number(n) === 1 ? 'file' : 'files'}`;

export function createPurgeDialog({ onConfirm, loadBundleMembers = null }) {
  const dialog = el('dialog', null, 'artifact-purge-dialog');
  dialog.setAttribute('aria-labelledby', 'artifact-purge-dialog-title');
  dialog.setAttribute('aria-describedby', 'artifact-purge-dialog-desc');

  const head = el('div', null, 'artifact-purge-dialog-head');
  const title = el('h3', 'Move items to macOS Trash', 'artifact-purge-dialog-title');
  title.id = 'artifact-purge-dialog-title';
  const closeBtn = el('button', 'Cancel', 'artifact-purge-dialog-cancel-top');
  closeBtn.type = 'button';
  closeBtn.setAttribute('aria-label', 'Cancel move to Trash');
  head.append(title, closeBtn);

  const desc = el('p', '', 'artifact-purge-dialog-desc');
  desc.id = 'artifact-purge-dialog-desc';

  const verifyNote = el(
    'p',
    '0 Git-tracked files verified at scan. Live Git, open-file, lockfile, symlink, hard-link, and digest checks run again immediately before any move.',
    'artifact-purge-dialog-verify'
  );

  const cooldownWarning = el('p', '', 'artifact-purge-dialog-cooldown');
  cooldownWarning.hidden = true;

  const listWrap = el('div', null, 'artifact-purge-dialog-list-wrap');
  const targetList = el('ul', null, 'artifact-purge-dialog-list');
  targetList.setAttribute('aria-label', 'Items to move to macOS Trash');
  listWrap.append(targetList);

  const errorBox = el('p', '', 'artifact-purge-dialog-error');
  errorBox.setAttribute('role', 'alert');
  errorBox.hidden = true;

  const footer = el('div', null, 'artifact-purge-dialog-actions');
  const cancelBtn = el('button', 'Cancel', 'artifact-purge-dialog-cancel');
  cancelBtn.type = 'button';
  const confirmBtn = el('button', '', 'artifact-purge-dialog-confirm');
  confirmBtn.type = 'button';
  footer.append(cancelBtn, confirmBtn);

  dialog.append(head, desc, verifyNote, cooldownWarning, listWrap, errorBox, footer);
  trapTab(dialog);

  let currentTargets = [];
  let overrideCooldown = false;
  let cooldownChallenge = '';
  let triggerElement = null;
  let submitting = false;
  let loadingMembers = false;
  let membersLoadFailed = false;
  let memberLoadController = null;
  let openEpoch = 0;
  let backdropDown = false;

  function abortMemberLoad() {
    if (memberLoadController) {
      memberLoadController.abort();
      memberLoadController = null;
    }
  }

  function syncButtons() {
    cancelBtn.disabled = submitting;
    closeBtn.disabled = submitting;
    const confirmDisabled = submitting || loadingMembers || membersLoadFailed || !currentTargets.length;
    confirmBtn.disabled = confirmDisabled;
    confirmBtn.setAttribute('aria-disabled', String(confirmDisabled));
    if (submitting) {
      confirmBtn.textContent = 'Moving to Trash…';
    } else if (loadingMembers) {
      confirmBtn.textContent = 'Loading the file list…';
    } else {
      updateConfirmLabel();
    }
  }

  function setBusy(busy) {
    submitting = busy;
    syncButtons();
  }

  function updateConfirmLabel() {
    const totalBytes = currentTargets.reduce((sum, b) => sum + (Number(b.bytes) || 0), 0);
    if (overrideCooldown) {
      confirmBtn.textContent = `${formatPurgeActionLabel(currentTargets.length, totalBytes)} anyway`;
    } else {
      confirmBtn.textContent = formatPurgeActionLabel(currentTargets.length, totalBytes);
    }
  }

  function renderMemberPaths(memberList, baseDir, members) {
    memberList.replaceChildren();
    for (const m of members) {
      const fullPath = m?.path || (m?.relative_path ? `${baseDir}/${m.relative_path}` : '');
      if (!fullPath) continue;
      const mli = el('li', null, 'artifact-purge-dialog-member');
      mli.append(el('code', fullPath, 'artifact-purge-dialog-member-path'));
      memberList.append(mli);
    }
  }

  function close({ restoreFocus = true } = {}) {
    if (submitting) return;
    openEpoch++;
    abortMemberLoad();
    if (dialog.open) dialog.close();
    const target = triggerElement;
    triggerElement = null;
    currentTargets = [];
    overrideCooldown = false;
    cooldownChallenge = '';
    loadingMembers = false;
    membersLoadFailed = false;
    errorBox.textContent = '';
    errorBox.hidden = true;
    if (restoreFocus && target?.isConnected) {
      target.focus({ preventScroll: true });
    }
  }

  async function submit() {
    if (submitting || loadingMembers || membersLoadFailed || !currentTargets.length) return;
    errorBox.textContent = '';
    errorBox.hidden = true;
    setBusy(true);
    try {
      const outcome = await onConfirm(currentTargets, { overrideCooldown, cooldownChallenge });
      if (outcome?.keepOpen) {
        setBusy(false);
        if (outcome.error) {
          errorBox.textContent = outcome.error;
          errorBox.hidden = false;
        }
        return;
      }
      submitting = false;
      close({ restoreFocus: true });
    } catch {
      setBusy(false);
      errorBox.textContent = 'The items could not be moved to the Trash. Refresh the results and try again.';
      errorBox.hidden = false;
    }
  }

  cancelBtn.addEventListener('click', () => close({ restoreFocus: true }));
  closeBtn.addEventListener('click', () => close({ restoreFocus: true }));
  confirmBtn.addEventListener('click', () => { void submit(); });

  dialog.addEventListener('cancel', event => {
    if (submitting) {
      event.preventDefault();
      return;
    }
    event.preventDefault();
    close({ restoreFocus: true });
  });
  dialog.addEventListener('mousedown', event => {
    backdropDown = event.target === dialog && outsideDialogRect(dialog, event);
  });
  dialog.addEventListener('click', event => {
    const wasDown = backdropDown;
    backdropDown = false;
    if (!submitting && event.detail > 0 && wasDown && event.target === dialog && outsideDialogRect(dialog, event)) {
      close({ restoreFocus: true });
    }
  });
  dialog.addEventListener('close', () => {
    if (submitting) return;
    openEpoch++;
    abortMemberLoad();
    const target = triggerElement;
    triggerElement = null;
    currentTargets = [];
    overrideCooldown = false;
    cooldownChallenge = '';
    loadingMembers = false;
    membersLoadFailed = false;
    errorBox.textContent = '';
    errorBox.hidden = true;
    if (target?.isConnected) target.focus({ preventScroll: true });
  });

  return {
    element: dialog,
    get open() { return dialog.open; },
    openFor(bundles, { trigger = null, overrideCooldown: override = false, cooldownChallenge: challenge = '' } = {}) {
      const list = Array.isArray(bundles) ? bundles.filter(Boolean).slice(0, 100) : [];
      if (!list.length) return false;
      const epoch = ++openEpoch;
      abortMemberLoad();
      currentTargets = list;
      overrideCooldown = Boolean(override);
      cooldownChallenge = typeof challenge === 'string' ? challenge : '';
      triggerElement = trigger || document.activeElement;
      submitting = false;
      loadingMembers = false;
      membersLoadFailed = false;
      errorBox.textContent = '';
      errorBox.hidden = true;

      const totalFiles = list.reduce((sum, b) => sum + (Number(b.files) || 0), 0);
      const totalBytes = list.reduce((sum, b) => sum + (Number(b.bytes) || 0), 0);

      title.textContent = overrideCooldown
        ? 'Move recently changed items to the Trash anyway?'
        : 'Move items to macOS Trash';

      desc.textContent = `Destination: macOS Trash (~/.Trash). ${list.length.toLocaleString()} ${list.length === 1 ? 'bundle' : 'bundles'} (${fileCount(totalFiles)}, ${bytes(totalBytes)}). You can drag moved items back from the Trash. You get disk space back only when you empty it.`;

      if (overrideCooldown) {
        cooldownWarning.textContent = 'These items changed within the last 5 minutes. Continue only if no agent or program is still writing to them.';
        cooldownWarning.hidden = false;
      } else {
        cooldownWarning.textContent = '';
        cooldownWarning.hidden = true;
      }

      targetList.replaceChildren();
      const pendingLoads = [];
      for (const b of list) {
        const li = el('li', null, 'artifact-purge-dialog-item');
        const pathCode = el('code', b.path, 'artifact-purge-dialog-path');
        const meta = el(
          'span',
          `${fileCount(b.files)} · ${bytes(b.bytes)} · no files tracked by Git · goes to the Trash`,
          'artifact-purge-dialog-meta'
        );
        li.append(pathCode, meta);

        // For file-group bundles, ALWAYS render every exact member file path
        // (fetching the full indexed list whenever members_total exceeds the
        // 20-member inline summary cap, keeping Confirm disabled until loaded).
        if (b.kind === 'file-group') {
          const baseDir = String(b.path || '').replace(/\/+$/, '');
          const inlineMembers = Array.isArray(b.members) ? b.members : [];
          const expectedTotal = Math.max(Number(b.members_total || 0), Number(b.files || 0), inlineMembers.length);
          const memberList = el('ul', null, 'artifact-purge-dialog-members');
          memberList.setAttribute('aria-label', 'Files to move to the Trash');
          if (expectedTotal > inlineMembers.length) {
            memberList.append(el('li', `Loading all ${expectedTotal.toLocaleString()} file paths…`, 'artifact-purge-dialog-meta'));
            pendingLoads.push({ bundle: b, baseDir, expectedTotal, memberList });
          } else {
            renderMemberPaths(memberList, baseDir, inlineMembers);
          }
          li.append(memberList);
        }
        targetList.append(li);
      }

      if (pendingLoads.length > 0) {
        if (typeof loadBundleMembers !== 'function') {
          membersLoadFailed = true;
          errorBox.textContent = 'The complete file list could not be loaded. Refresh the results and try again.';
          errorBox.hidden = false;
        } else {
          loadingMembers = true;
          const controller = new AbortController();
          memberLoadController = controller;
          void (async () => {
            let failedMessage = '';
            const pageLimit = 1000;
            for (const item of pendingLoads) {
              const collected = [];
              let offset = 0;
              let expectedTotal = item.expectedTotal;
              while (true) {
                if (epoch !== openEpoch || controller.signal.aborted) return;
                const res = await loadBundleMembers(item.bundle.id, { offset, limit: pageLimit, signal: controller.signal });
                if (epoch !== openEpoch || controller.signal.aborted) return;
                if (!res?.ok || !res.data || !Array.isArray(res.data.members)) {
                  failedMessage = 'Not all file paths could be loaded. Close this dialog and refresh the results.';
                  break;
                }
                if (res.data.metadata_digest !== item.bundle.metadata_digest) {
                  failedMessage = 'The scan results changed while the file list was loading. Close this dialog and refresh the results.';
                  break;
                }
                if (Number.isSafeInteger(res.data.members_total) && res.data.members_total > expectedTotal) {
                  expectedTotal = res.data.members_total;
                }
                collected.push(...res.data.members);
                if (res.data.has_more === true) {
                  const nextOffset = res.data.next_offset;
                  if (!Number.isSafeInteger(nextOffset) || nextOffset <= offset || res.data.members.length === 0) {
                    failedMessage = 'The file list of this bundle was not valid. Close this dialog and refresh the results.';
                    break;
                  }
                  offset = nextOffset;
                  continue;
                }
                if (res.data.has_more !== false) {
                  failedMessage = 'The file list of this bundle was not complete. Close this dialog and refresh the results.';
                  break;
                }
                break;
              }
              if (failedMessage) break;
              if (collected.length < expectedTotal) {
                failedMessage = 'The file list of this bundle was not complete. Close this dialog and refresh the results.';
                break;
              }
              renderMemberPaths(item.memberList, item.baseDir, collected);
            }
            if (epoch !== openEpoch || controller.signal.aborted) return;
            memberLoadController = null;
            loadingMembers = false;
            if (failedMessage) {
              membersLoadFailed = true;
              errorBox.textContent = failedMessage;
              errorBox.hidden = false;
            }
            syncButtons();
          })();
        }
      }

      syncButtons();
      if (!dialog.open) dialog.showModal();
      cancelBtn.focus({ preventScroll: true });
      return true;
    },
    close
  };
}
