// Bulk triage selection, decision payload builders, batch prompt helper,
// and keyboard shortcut routing for the Artifacts triage desk.
import { bytes, decisionEligibility, gitStatusBadge } from './artifacts-model.js';

export const ALLOWED_DECISION_CHOICES = new Set(['ephemeral', 'task', 'keep', 'preserve', 'defer']);
export const MAX_BATCH_DECISIONS = 200;

export const SHORTCUT_LEGEND = Object.freeze([
  { keys: 'j / k or ArrowDown / ArrowUp', keyGroups: [['j', 'k'], ['↓', '↑']], description: 'Move between bundles in the list' },
  { keys: 'e', keyGroups: [['e']], description: 'Mark the bundle Ephemeral and go to the next one in Needs review' },
  { keys: 't', keyGroups: [['t']], description: 'Mark the bundle Task (7d) and go to the next one in Needs review' },
  { keys: 'p or v', keyGroups: [['p'], ['v']], description: 'Open the image viewer, or show or hide the first text preview' },
  { keys: 'x', keyGroups: [['x']], description: 'Select or deselect the bundle' },
  { keys: '?', keyGroups: [['?']], description: 'Show or hide this list' }
]);

export function buildDecisionItem(bundle, { choice, ttlDays = null, revisitDays = null, reason = '' } = {}) {
  if (!bundle || typeof bundle.id !== 'string' || !bundle.id || typeof bundle.metadata_digest !== 'string' || !bundle.metadata_digest) {
    return { item: null, error: 'This bundle has no ID or checksum. Scan again.' };
  }
  if (!ALLOWED_DECISION_CHOICES.has(choice)) {
    return { item: null, error: 'This choice is not supported.' };
  }
  const eligibility = decisionEligibility(bundle);
  if (!eligibility.allowedChoices.has(choice)) {
    return { item: null, error: eligibility.reasons.join(' ') || 'This choice is not available for this bundle.' };
  }
  const item = { id: bundle.id, digest: bundle.metadata_digest, choice };
  if (choice === 'task' && ttlDays != null) {
    const days = Number(ttlDays);
    if (!Number.isInteger(days) || days < 1 || days > 365) {
      return { item: null, error: 'A task can last 1 to 365 days.' };
    }
    item.ttlDays = days;
  }
  if (choice === 'defer' && revisitDays != null) {
    const days = Number(revisitDays);
    if (!Number.isInteger(days) || days < 1 || days > 365) {
      return { item: null, error: 'A decision can be deferred for 1 to 365 days.' };
    }
    item.revisitDays = days;
  }
  const trimmedReason = typeof reason === 'string' ? reason.trim() : '';
  if (trimmedReason) {
    item.reason = trimmedReason;
  }
  return { item, error: null };
}

export function bulkChoiceAvailability(bundles) {
  const list = Array.isArray(bundles) ? bundles.filter(Boolean) : [];
  if (!list.length) {
    return {
      allowed: { ephemeral: false, task: false, keep: false, preserve: false, defer: false },
      blockedCount: 0,
      explanation: ''
    };
  }
  let blockedCount = 0;
  const reasonSet = new Set();
  for (const b of list) {
    const elig = decisionEligibility(b);
    if (!elig.canCleanupOrTask) {
      blockedCount++;
      for (const r of elig.reasons) reasonSet.add(r);
    }
  }
  const canCleanup = blockedCount === 0;
  const explanation = canCleanup
    ? ''
    : `Ephemeral and Task are not available, because ${blockedCount.toLocaleString()} selected ${blockedCount === 1 ? 'bundle does' : 'bundles do'} not allow them (${[...reasonSet].join(' ')}). Keep and Defer remain available.`;
  return {
    allowed: {
      ephemeral: canCleanup,
      task: canCleanup,
      keep: true,
      preserve: canCleanup,
      defer: true
    },
    blockedCount,
    explanation
  };
}

export function buildDecisionPayload(bundles, options = {}) {
  const list = Array.isArray(bundles) ? bundles : [];
  const decisions = [];
  const eligible = [];
  const ineligible = [];
  const seen = new Set();
  for (const b of list) {
    if (!b || !b.id || seen.has(b.id)) continue;
    seen.add(b.id);
    if (decisions.length >= MAX_BATCH_DECISIONS) {
      ineligible.push({ bundle: b, reason: `You can decide on up to ${MAX_BATCH_DECISIONS} bundles at once.` });
      continue;
    }
    const built = buildDecisionItem(b, options);
    if (built.item) {
      decisions.push(built.item);
      eligible.push(b);
    } else {
      ineligible.push({ bundle: b, reason: built.error });
    }
  }
  // Never silently omit ineligible items from a batch decision.
  if (ineligible.length > 0) {
    return {
      payload: null,
      eligible,
      ineligible,
      skipped: ineligible,
      error: `${ineligible.length.toLocaleString()} selected ${ineligible.length === 1 ? 'bundle is' : 'bundles are'} not available for this choice: ${ineligible[0].reason}`
    };
  }
  if (!decisions.length) {
    return {
      payload: null,
      eligible,
      ineligible,
      skipped: ineligible,
      error: 'No bundles selected for this decision.'
    };
  }
  return {
    payload: { schema: 'aid.artifacts-decide/v1', decisions },
    eligible,
    ineligible,
    skipped: ineligible,
    error: null
  };
}
export const buildBatchDecisionPayload = buildDecisionPayload;

export function formatBatchTriagePrompt(bundles, { scopeLabel = '', projectLabel = '' } = {}) {
  const list = (Array.isArray(bundles) ? bundles : []).slice(0, 50);
  const header = [
    `Please review these ${list.length.toLocaleString()} artifact ${list.length === 1 ? 'bundle' : 'bundles'}`,
    scopeLabel ? `from ${scopeLabel}` : '',
    projectLabel ? `in project ${projectLabel}` : ''
  ].filter(Boolean).join(' ') + '.';
  const lines = [
    header,
    'For each bundle, assess its purpose, value, recreation options and supporting evidence, then recommend one of ephemeral, task (with a time limit), keep, archive (called preserve on the command line) or defer, before any decision is recorded:',
    ''
  ];
  for (const b of list) {
    const git = gitStatusBadge(b).label;
    const hint = b.signals?.suggested_lifespan ? `guess: ${b.signals.suggested_lifespan}` : 'no guess';
    const coverage = b.complete ? 'complete' : 'partial';
    lines.push(`- ${b.id} | ${b.path} | ${bytes(b.bytes)} | ${git} | ${coverage} | ${hint}`);
  }
  if (Array.isArray(bundles) && bundles.length > list.length) {
    lines.push(`... and ${(bundles.length - list.length).toLocaleString()} more bundles not listed.`);
  }
  return lines.join('\n');
}

export function createBulkSelection() {
  const selectedIds = new Set();
  let lastAnchorId = null;

  return {
    get ids() { return selectedIds; },
    get size() { return selectedIds.size; },
    has(id) { return selectedIds.has(id); },
    toggle(id, { shiftKey = false, orderedIds = [] } = {}) {
      if (!id) return;
      if (shiftKey && lastAnchorId && Array.isArray(orderedIds) && orderedIds.length) {
        const from = orderedIds.indexOf(lastAnchorId);
        const to = orderedIds.indexOf(id);
        if (from >= 0 && to >= 0) {
          const [start, end] = from <= to ? [from, to] : [to, from];
          const shouldSelect = !selectedIds.has(id);
          for (let i = start; i <= end; i++) {
            if (shouldSelect) selectedIds.add(orderedIds[i]);
            else selectedIds.delete(orderedIds[i]);
          }
          lastAnchorId = id;
          return;
        }
      }
      if (selectedIds.has(id)) selectedIds.delete(id);
      else selectedIds.add(id);
      lastAnchorId = id;
    },
    selectMany(ids = []) {
      for (const id of ids) {
        if (id) selectedIds.add(id);
      }
      if (ids.length) lastAnchorId = ids[ids.length - 1];
    },
    clear() {
      selectedIds.clear();
      lastAnchorId = null;
    },
    prune(validIds) {
      const valid = validIds instanceof Set ? validIds : new Set(validIds);
      for (const id of [...selectedIds]) {
        if (!valid.has(id)) selectedIds.delete(id);
      }
      if (lastAnchorId && !valid.has(lastAnchorId)) lastAnchorId = null;
    },
    selectedBundles(bundles = []) {
      return bundles.filter(b => selectedIds.has(b.id));
    },
    summary(bundles = []) {
      const chosen = bundles.filter(b => selectedIds.has(b.id));
      const totalBytes = chosen.reduce((sum, b) => sum + (Number(b.bytes) || 0), 0);
      return {
        count: chosen.length,
        bytes: totalBytes,
        label: `${chosen.length.toLocaleString()} selected (${bytes(totalBytes)})`
      };
    }
  };
}

export function isTriageShortcutTarget(event, listContainer) {
  if (!event || !listContainer) return false;
  if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) return false;
  if (typeof document !== 'undefined' && document.querySelector?.('dialog[open]')) return false;
  const target = event.target;
  if (!target || !listContainer.contains(target)) return false;
  const tag = (target.tagName || '').toUpperCase();
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable) return false;
  return true;
}

export function resolveTriageKeyAction(event, listContainer) {
  if (!isTriageShortcutTarget(event, listContainer)) return null;
  const key = event.key;
  if (key === 'j' || key === 'ArrowDown') return 'move-next';
  if (key === 'k' || key === 'ArrowUp') return 'move-prev';
  if (key === 'e') return 'decide-ephemeral';
  if (key === 't') return 'decide-task-7d';
  if (key === 'p' || key === 'v') return 'toggle-preview';
  if (key === 'x') return 'toggle-select';
  if (key === '?') return 'toggle-help';
  return null;
}
