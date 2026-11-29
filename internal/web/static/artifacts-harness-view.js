// Read-only Harness & System Temp visibility section (Plan 032-06).
// Renders owner-managed storage rollups inside the Protected scope with age
// buckets, zero-subprocess Git worktree orphan counts, top largest directories,
// and Copy path actions. Never offers delete, move, or purge controls.
import { bytes } from './artifacts-model.js';

const el = (tag, value, cls) => {
  const n = document.createElement(tag);
  if (value != null) n.textContent = String(value);
  if (cls) n.className = cls;
  return n;
};

const integer = v => Number(v ?? 0).toLocaleString();
const fileCount = v => `${integer(v)} ${Number(v) === 1 ? 'file' : 'files'}`;

const HARNESS_LABELS = {
  t3: 'T3 Code',
  codex: 'Codex',
  claude: 'Claude Code',
  gemini: 'Gemini / Antigravity',
  cursor: 'Cursor',
  'system-temp': 'System Temp'
};

const WORKTREE_STATUS_LABELS = {
  registered: 'Registered',
  orphaned: 'Orphaned',
  unknown: 'Unknown'
};

function harnessLabel(name) {
  return HARNESS_LABELS[name] || name || 'Harness';
}

export function summarizeHarnessRollups(rollups = []) {
  let totalBytes = 0;
  let totalFiles = 0;
  let orphanedWorktrees = 0;
  let orphanedBytes = 0;
  for (const r of rollups) {
    totalBytes += Number(r?.bytes) || 0;
    totalFiles += Number(r?.files) || 0;
    if (r?.worktrees) {
      orphanedWorktrees += Number(r.worktrees.orphaned) || 0;
      orphanedBytes += Number(r.worktrees.orphaned_bytes) || 0;
    }
  }
  return {
    buckets: rollups.length,
    files: totalFiles,
    bytes: totalBytes,
    orphanedWorktrees,
    orphanedBytes
  };
}

export function renderHarnessRollups(rollups = [], { onCopyPath = () => {}, open = false, onToggle = () => {} } = {}) {
  const details = el('details', null, 'artifact-harness-section');
  details.dataset.harnessSection = 'true';
  if (open) details.open = true;
  details.addEventListener('toggle', () => onToggle(details.open));

  const totals = summarizeHarnessRollups(rollups);
  const summary = el('summary', null, 'artifact-harness-summary');
  const titleWrap = el('span', null, 'artifact-harness-title-wrap');
  titleWrap.append(
    el('strong', 'Harness & System Temp'),
    el('span', 'Owner-managed · Read-only', 'artifact-pill artifact-harness-ro-pill')
  );
  if (totals.orphanedWorktrees > 0) {
    titleWrap.append(
      el(
        'span',
        `${integer(totals.orphanedWorktrees)} orphaned ${totals.orphanedWorktrees === 1 ? 'worktree' : 'worktrees'} (${bytes(totals.orphanedBytes)})`,
        'artifact-pill artifact-harness-orphan-pill'
      )
    );
  }
  const stats = el(
    'span',
    `${integer(totals.buckets)} ${totals.buckets === 1 ? 'bucket' : 'buckets'} · ${fileCount(totals.files)} · ${bytes(totals.bytes)}`,
    'artifact-harness-summary-stats'
  );
  summary.append(titleWrap, stats);
  details.append(summary);

  const body = el('div', null, 'artifact-harness-body');
  const intro = el(
    'p',
    'Owner-managed harness storage and shared temp directories stay read-only in AID. Clean them via the owning tool, or use Purge to clean orphaned Git worktrees directly.',
    'artifact-muted artifact-harness-intro'
  );
  const copyFeedback = el('p', '', 'artifact-copy-status artifact-harness-copy-status');
  copyFeedback.setAttribute('role', 'status');
  body.append(intro, copyFeedback);

  const grid = el('div', null, 'artifact-harness-grid');
  for (const r of rollups) {
    const card = el('article', null, 'artifact-harness-card');
    card.dataset.harnessId = r.id;

    const head = el('div', null, 'artifact-harness-card-head');
    const headingWrap = el('div', null, 'artifact-harness-card-heading');
    headingWrap.append(
      el('h4', `${harnessLabel(r.harness)} · ${r.bucket}`),
      el('span', 'Owner-managed · Read-only', 'artifact-pill artifact-harness-ro-pill')
    );
    if (!r.complete) {
      headingWrap.append(el('span', 'Partial rollup', 'artifact-warning'));
    }
    const copyRootBtn = el('button', 'Copy path', 'artifact-harness-copy');
    copyRootBtn.type = 'button';
    copyRootBtn.dataset.copyPath = r.path;
    copyRootBtn.setAttribute('aria-label', `Copy path ${r.path}`);
    copyRootBtn.addEventListener('click', () => onCopyPath(r.path, copyFeedback));
    head.append(headingWrap, copyRootBtn);

    const pathLine = el('code', r.path, 'artifact-harness-path');
    const totalsLine = el('p', `${fileCount(r.files)} · ${bytes(r.bytes)} logical bytes`, 'artifact-harness-totals');

    const ages = el('dl', null, 'artifact-harness-ages');
    for (const [label, bucket] of [
      ['<7d', r.age_buckets?.under_7d],
      ['7-30d', r.age_buckets?.days_7_30],
      ['>30d', r.age_buckets?.over_30d]
    ]) {
      const cell = el('div', null, 'artifact-harness-age-cell');
      cell.append(
        el('dt', label),
        el('dd', `${bytes(bucket?.bytes ?? 0)} (${integer(bucket?.files ?? 0)})`)
      );
      ages.append(cell);
    }

    card.append(head, pathLine, totalsLine, ages);

    if (r.worktrees) {
      const wt = r.worktrees;
      const wtBox = el('div', null, 'artifact-harness-worktrees');
      const wtCounts = el('div', null, 'artifact-harness-wt-badges');
      wtCounts.append(
        el('span', `${integer(wt.registered)} registered`, 'artifact-pill'),
        el(
          'span',
          `${integer(wt.orphaned)} orphaned (${bytes(wt.orphaned_bytes)})`,
          wt.orphaned > 0 ? 'artifact-pill artifact-harness-orphan-pill' : 'artifact-pill'
        )
      );
      if ((wt.unknown || 0) > 0) {
        wtCounts.append(el('span', `${integer(wt.unknown)} unknown`, 'artifact-pill artifact-git-warning'));
      }
      wtBox.append(wtCounts);
      if ((wt.orphaned || 0) > 0) {
        wtBox.append(el('p', 'Purge can clean orphaned worktrees directly.', 'artifact-muted'));
      }
      card.append(wtBox);
    }

    if (Array.isArray(r.top_dirs) && r.top_dirs.length > 0) {
      const topList = el('ul', null, 'artifact-harness-topdirs');
      for (const td of r.top_dirs) {
        const li = el('li', null, 'artifact-harness-topdir');
        const left = el('div', null, 'artifact-harness-topdir-info');
        const nameRow = el('div', null, 'artifact-harness-topdir-name');
        nameRow.append(el('code', td.name));
        if (td.worktree_status) {
          const badgeCls = td.worktree_status === 'orphaned'
            ? 'artifact-pill artifact-harness-orphan-pill'
            : td.worktree_status === 'unknown'
              ? 'artifact-pill artifact-git-warning'
              : 'artifact-pill';
          nameRow.append(el('span', WORKTREE_STATUS_LABELS[td.worktree_status] || td.worktree_status, badgeCls));
        }
        left.append(nameRow, el('span', `${fileCount(td.files)} · ${bytes(td.bytes)}`, 'artifact-muted'));
        const copyBtn = el('button', 'Copy path', 'artifact-harness-copy-sm');
        copyBtn.type = 'button';
        copyBtn.dataset.copyPath = td.path;
        copyBtn.setAttribute('aria-label', `Copy path ${td.path}`);
        copyBtn.addEventListener('click', () => onCopyPath(td.path, copyFeedback));
        li.append(left, copyBtn);
        topList.append(li);
      }
      card.append(topList);
    }

    for (const w of r.warnings || []) {
      card.append(el('p', String(w), 'artifact-warning'));
    }

    grid.append(card);
  }
  body.append(grid);
  details.append(body);
  return details;
}
