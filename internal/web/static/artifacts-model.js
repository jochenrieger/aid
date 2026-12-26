export const choices = { ephemeral: 'Ephemeral', task: 'Task', keep: 'Keep', preserve: 'Archive', 'cleanup-candidate': 'Ephemeral', defer: 'Deferred' };
export const recreations = { 'verified-deterministic': 'Can be recreated exactly (verified)', 'programmatically-repeatable': 'Can be recreated by running it again', 'recoverable-copy': 'A copy exists elsewhere', 'unique-or-unknown': 'Unique, or unknown' };
export const evidenceKinds = { 'project-source': 'Project files', 'tool-event': 'Recorded by a tool', 'assistant-report': 'Reported by an assistant', 'user-judgment': 'Your own judgement', 'filename-inference': 'Guessed from the filename', 'no-evidence': 'No evidence found' };
export const lifespanHints = { ephemeral: 'Ephemeral', task: 'Task', review: 'Needs review', protected: 'Protected' };
export const lifecycleStates = { needs_review: 'Needs review', purge_ready: 'Trash queue', expiring_soon: 'Expiring soon', active_task: 'Active task', kept: 'Keep', preserve: 'Archive', deferred: 'Deferred', protected: 'Protected' };
export const branchStatuses = { open: 'Branch open', 'merged-or-gone': 'Branch merged or deleted', unknown: 'Branch status unknown' };
export const provenanceSources = { 'agent-tmp-layout': '.agent-tmp layout', manifest: '.artifact.json manifest', register: 'agent-artifacts register command' };
export const staleReasons = new Set(['members-added', 'members-removed', 'member-modified', 'bundle-absent', 'scan-incomplete', 'bundle-protected']);

const DAY_MS = 86400000;
const HOUR_MS = 3600000;
const MEDIA_EXTS = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'mp4', 'webm', 'mov', 'svg', 'avif', 'bmp', 'heic', 'm4v']);
const SCRIPT_EXTS = new Set(['sh', 'bash', 'zsh', 'py', 'js', 'mjs', 'cjs', 'ts', 'mts', 'sql', 'rb', 'php']);
const LIFESPAN_SORT_RANK = { ephemeral: 0, task: 1, review: 2, protected: 3 };

export function ageDays(value, now = new Date()) {
  if (!value || !Number.isFinite(Date.parse(value))) return null;
  const diff = now.getTime() - Date.parse(value);
  return diff <= 0 ? 0 : Math.floor(diff / DAY_MS);
}

export function formatAge(value, now = new Date()) {
  const days = ageDays(value, now);
  if (days === null) return 'Unknown';
  return days === 0 ? '< 1d ago' : `${days}d ago`;
}

export function formatRelativeAge(value, now = new Date()) {
  if (!value || !Number.isFinite(Date.parse(value))) return 'at an unknown time';
  const diff = now.getTime() - Date.parse(value);
  if (diff <= 0) return 'just now';
  const hours = Math.floor(diff / HOUR_MS);
  if (hours < 1) return '< 1h ago';
  if (hours < 24) return `${hours.toLocaleString()}h ago`;
  const days = Math.floor(diff / DAY_MS);
  if (days < 14) return `${days.toLocaleString()} ${days === 1 ? 'day' : 'days'} ago`;
  const weeks = Math.floor(days / 7);
  if (days < 60) return `${weeks.toLocaleString()} ${weeks === 1 ? 'week' : 'weeks'} ago`;
  const months = Math.floor(days / 30);
  return `${months.toLocaleString()} ${months === 1 ? 'month' : 'months'} ago`;
}

export function scanStaleness(scan, now = new Date()) {
  const completed = scan?.completed_at;
  if (!completed || !Number.isFinite(Date.parse(completed))) {
    return { stale: false, ageMs: null, label: '' };
  }
  const ageMs = Math.max(0, now.getTime() - Date.parse(completed));
  return {
    stale: ageMs > DAY_MS,
    ageMs,
    label: `Scanned ${formatRelativeAge(completed, now)}`
  };
}

export function formatExpiry(value, now = new Date()) {
  if (!value || !Number.isFinite(Date.parse(value))) return '';
  const diff = Date.parse(value) - now.getTime();
  if (diff <= 0) return 'Expired';
  const hours = Math.ceil(diff / HOUR_MS);
  if (hours <= 48) return `Expires in ${hours.toLocaleString()}h`;
  const days = Math.ceil(diff / DAY_MS);
  return `Expires in ${days.toLocaleString()}d`;
}

export function formatRevisit(value, now = new Date()) {
  if (!value || !Number.isFinite(Date.parse(value))) return 'No date set';
  const days = Math.ceil((Date.parse(value) - now.getTime()) / DAY_MS);
  return days <= 0 ? 'Time to decide' : `Decide again in ${days.toLocaleString()}d`;
}

export function formatSignalHint(signals) {
  if (!signals || !signals.suggested_lifespan) return null;
  const label = lifespanHints[signals.suggested_lifespan] || signals.suggested_lifespan;
  const category = signals.category ? ` · ${signals.category}` : '';
  return `${label}${category} (guess)`;
}

export function formatCompactHint(signals) {
  if (!signals || !signals.suggested_lifespan || signals.suggested_lifespan === 'protected') return null;
  return `Guess: ${signals.suggested_lifespan === 'review' ? 'needs review' : signals.suggested_lifespan}`;
}

const completeExemptChoice = record => record?.choice === 'keep' || record?.choice === 'defer';
export const currentRecord = (record, b) => Boolean(record && !record.stale && record.digest && record.digest === b.metadata_digest && (b.complete || completeExemptChoice(record)));
// Why a recorded assessment or decision no longer counts. The scan compares names, sizes and dates, so this says what the
// last scan saw, never that the contents changed or what is on the disk now.
const STALE_WORDS = {
  'members-added': 'the last scan found added files', 'members-removed': 'the last scan found files missing', 'member-modified': 'names, sizes or dates differed at the last scan',
  'bundle-absent': 'a scan did not find this bundle', 'scan-incomplete': 'the last scan of this bundle was incomplete', 'bundle-protected': 'the bundle was protected or tracked by Git at the last scan'
};
export function staleWords(record, b) {
  if (Object.hasOwn(STALE_WORDS, record?.stale_reason)) return STALE_WORDS[record.stale_reason];
  if (record?.digest && record.digest !== b?.metadata_digest) return 'names, sizes or dates had changed at the last scan';
  return b?.complete === false ? STALE_WORDS['scan-incomplete'] : 'it did not match the last scan';
}
// Reasons AID filled in before the decisions had their present names. They are shown in the new words; what is saved stays.
const EARLIER_REASONS = {
  'Marked ephemeral in Artifacts desk': 'Marked Ephemeral in Artifacts', 'Marked task-scoped in Artifacts desk': 'Marked Task in Artifacts', 'Marked keep in Artifacts desk': 'Marked Keep in Artifacts',
  'Marked preserve elsewhere in Artifacts desk': 'Marked Archive in Artifacts', 'Deferred in Artifacts desk': 'Deferred in Artifacts', 'Recorded in Artifacts desk': 'Recorded in Artifacts'
};
export const decisionReason = reason => Object.hasOwn(EARLIER_REASONS, reason) ? EARLIER_REASONS[reason] : reason;
export const bundleState = b => b.protected ? 'protected' : (b.review_state === 'changed' || b.decision?.stale || b.assessment?.stale) ? 'changed' : (b.lifecycle_state === 'needs_review' ? (b.decision ? 'changed' : 'new') : currentRecord(b.decision, b) ? 'decided' : (b.decision || (b.assessment && !currentRecord(b.assessment, b))) ? 'changed' : 'new');

export function effectiveLifecycle(b, now = new Date()) {
  if (!b) return 'needs_review';
  if (b.protected) return 'protected';
  if (b.review_state === 'changed' || b.decision?.stale) return 'needs_review';
  if (b.lifecycle_state && Object.hasOwn(lifecycleStates, b.lifecycle_state)) {
    if (b.lifecycle_state === 'needs_review' || b.lifecycle_state === 'protected') return b.lifecycle_state;
    // Preserve safety invariants even if a synthetic fixture supplies lifecycle_state on a mismatched/incomplete bundle.
    if (!b.decision || !currentRecord(b.decision, b)) return 'needs_review';
    return b.lifecycle_state;
  }
  const s = bundleState(b);
  if (s === 'protected') return 'protected';
  if (s === 'new' || s === 'changed') return 'needs_review';
  const d = b.decision;
  if (!d) return 'needs_review';
  const choice = d.choice === 'cleanup-candidate' ? 'ephemeral' : d.choice;
  if (choice === 'keep') return 'kept';
  if (choice === 'defer') {
    if (d.revisit_at && Number.isFinite(Date.parse(d.revisit_at)) && Date.parse(d.revisit_at) <= now.getTime()) return 'needs_review';
    return 'deferred';
  }
  if (!b.complete) return 'needs_review';
  if (b.git && ((b.git.tracked || 0) > 0 || (b.git.unknown || 0) > 0)) return 'needs_review';
  if (choice === 'preserve') return 'preserve';
  if (choice === 'ephemeral') return 'purge_ready';
  if (choice === 'task') {
    if (b.branch_status === 'merged-or-gone') return 'purge_ready';
    if (d.expires_at && Number.isFinite(Date.parse(d.expires_at))) {
      const remaining = Date.parse(d.expires_at) - now.getTime();
      if (remaining <= 0) return 'purge_ready';
      if (remaining <= 48 * HOUR_MS) return 'expiring_soon';
    }
    return 'active_task';
  }
  return 'needs_review';
}

export const stateLabel = (b, now = new Date()) => {
  const s = bundleState(b);
  if (s === 'protected') return 'Protected';
  if (s === 'changed') {
    if (b.decision?.choice === 'defer' && !b.decision.stale && b.decision.digest === b.metadata_digest && b.lifecycle_state === 'needs_review') {
      return 'Time to decide';
    }
    return 'Review again';
  }
  if (s === 'new') return 'Needs review';
  const lc = effectiveLifecycle(b, now);
  if (lc === 'purge_ready') {
    if (b.members_truncated) return 'Too large to move';
    if (b.decision?.choice === 'task') return b.branch_status === 'merged-or-gone' ? 'Branch merged' : 'Task expired';
    return 'Trash queue';
  }
  if (lc === 'expiring_soon') return 'Expiring soon';
  if (lc === 'active_task') return 'Active task';
  return choices[b.decision?.choice] || lifecycleStates[lc] || 'Decided';
};

export const bundleName = b => b.path?.split('/').filter(Boolean).at(-1) || b.id;
export const bytes = value => { let n = Number(value) || 0, i = 0; while (n >= 1024 && i < 4) { n /= 1024; i++; } return `${n.toLocaleString(undefined, { maximumFractionDigits: i ? 1 : 0 })} ${['B', 'KiB', 'MiB', 'GiB', 'TiB'][i]}`; };
export const date = value => value && Number.isFinite(Date.parse(value)) ? new Date(value).toLocaleString() : 'Unknown';
export function issueSummary(entries = []) { const depth = entries.filter(v => typeof v === 'string' && v.startsWith('Depth limit at ')).length; return [depth ? `${depth} ${depth === 1 ? 'subfolder' : 'subfolders'} below the depth limit` : '', entries.length - depth ? `${entries.length - depth} ${entries.length - depth === 1 ? 'error' : 'errors'}` : ''].filter(Boolean).join(', '); }

export function normalizeProjectPath(value) {
  if (typeof value !== 'string') return '';
  const trimmed = value.trim();
  if (!trimmed) return '';
  if (trimmed === '/') return '/';
  return trimmed.replace(/\/+$/, '');
}

export function outsideBucket(path) {
  const p = typeof path === 'string' ? path : '';
  if (p.includes('/.agent-runtime/') || p.endsWith('/.agent-runtime')) {
    return { key: 'outside:agent-runtime', label: 'Outside projects · .agent-runtime', subLabel: '.agent-runtime', order: 0 };
  }
  if (p.startsWith('/private/tmp/') || p === '/private/tmp' || p.startsWith('/tmp/') || p === '/tmp') {
    return { key: 'outside:tmp', label: 'Outside projects · /private/tmp', subLabel: '/private/tmp', order: 1 };
  }
  return { key: 'outside:other', label: 'Outside projects · Other folders', subLabel: 'Other folders', order: 2 };
}

export function bundleProjectLabel(b) {
  const proj = normalizeProjectPath(b?.project);
  if (proj) return proj.split('/').filter(Boolean).at(-1) || proj;
  return outsideBucket(b?.path).subLabel;
}

export function bundleTypeSummary(b) {
  const entries = Object.entries(b?.types || {})
    .filter(([, count]) => Number(count) > 0)
    .sort((a, c) => Number(c[1]) - Number(a[1]) || a[0].localeCompare(c[0]));
  if (!entries.length) {
    const n = Number(b?.files ?? 0);
    return `${n.toLocaleString()} ${n === 1 ? 'file' : 'files'}`;
  }
  const parts = entries.slice(0, 2).map(([ext, count]) => {
    const n = Number(count);
    const clean = ext ? ext.replace(/^\./, '').toUpperCase() : 'FILE';
    return `${n.toLocaleString()} ${n === 1 ? clean : `${clean}s`}`;
  });
  if (entries.length > 2) parts.push(`+${entries.length - 2} more`);
  return parts.join(' · ');
}

export function gitStatusBadge(b) {
  const g = b?.git || {};
  const summary = b?.signals?.git_summary;
  if ((g.tracked || 0) > 0 || summary === 'has-tracked') return { code: 'tracked', label: 'tracked', tone: 'warning' };
  if ((g.unknown || 0) > 0 || summary === 'uncertain') return { code: 'unknown', label: 'Git status unknown', tone: 'warning' };
  if (summary === 'all-untracked' || ((g.untracked || 0) > 0 && !(g.ignored || 0) && !(g.not_repo || 0))) return { code: 'untracked', label: 'untracked', tone: 'neutral' };
  if (summary === 'all-ignored' || ((g.ignored || 0) > 0 && !(g.untracked || 0) && !(g.not_repo || 0))) return { code: 'ignored', label: 'ignored', tone: 'neutral' };
  if (summary === 'outside-repo' || ((g.not_repo || 0) > 0 && !(g.untracked || 0) && !(g.ignored || 0))) return { code: 'outside', label: 'not in Git', tone: 'muted' };
  if (summary === 'mixed-untracked-ignored' || ((g.untracked || 0) > 0 && (g.ignored || 0) > 0)) return { code: 'mixed', label: 'untracked + ignored', tone: 'neutral' };
  return { code: 'unknown', label: 'Git status unknown', tone: 'muted' };
}

export const FILTER_GROUPS = [
  {
    id: 'type',
    label: 'Type',
    combine: 'any',
    chips: [
      ['screenshots', 'Screenshots & media'],
      ['scripts', 'Scripts'],
      ['playwright', 'Test results']
    ]
  },
  {
    id: 'age',
    label: 'Age',
    combine: 'all',
    chips: [
      ['older-7d', 'Older than 7d'],
      ['older-30d', 'Older than 30d']
    ]
  },
  {
    id: 'signals',
    label: 'More',
    combine: 'all',
    chips: [
      ['untracked', 'Not tracked by Git'],
      ['likely-ephemeral', 'Probably ephemeral (guess)']
    ]
  }
];

const FILTER_GROUP_BY_CHIP = new Map();
for (const group of FILTER_GROUPS) {
  for (const [chipId] of group.chips) FILTER_GROUP_BY_CHIP.set(chipId, group);
}

function matchesActiveFilters(b, filters, now) {
  if (!filters.length) return true;
  const anyBuckets = new Map();
  for (const chipId of filters) {
    const group = FILTER_GROUP_BY_CHIP.get(chipId);
    if (group?.combine === 'any') {
      let bucket = anyBuckets.get(group.id);
      if (!bucket) { bucket = []; anyBuckets.set(group.id, bucket); }
      bucket.push(chipId);
    } else if (!matchesFilterChip(b, chipId, now)) {
      return false;
    }
  }
  for (const bucket of anyBuckets.values()) {
    if (!bucket.some(chipId => matchesFilterChip(b, chipId, now))) return false;
  }
  return true;
}

export const FILTER_CHIPS = [
  ['screenshots', 'Screenshots & media'],
  ['scripts', 'Scripts'],
  ['playwright', 'Test results'],
  ['untracked', 'Not tracked by Git'],
  ['older-7d', 'Older than 7d'],
  ['older-30d', 'Older than 30d'],
  ['likely-ephemeral', 'Probably ephemeral (guess)']
];

export const SORT_OPTIONS = [
  ['recent', 'Most recent'],
  ['oldest', 'Oldest first'],
  ['bytes', 'Largest first'],
  ['suggested-ephemeral', 'Probably ephemeral first'],
  ['name', 'Name']
];

export function matchesFilterChip(b, chipId, now = new Date()) {
  if (!b) return false;
  const exts = Object.keys(b.types || {}).map(k => k.replace(/^\./, '').toLowerCase());
  const cat = b.signals?.category;
  if (chipId === 'screenshots') {
    return cat === 'screenshots' || cat === 'recordings' || exts.some(e => MEDIA_EXTS.has(e));
  }
  if (chipId === 'scripts') {
    return cat === 'scripts' || exts.some(e => SCRIPT_EXTS.has(e));
  }
  if (chipId === 'playwright') {
    if (cat === 'playwright') return true;
    const hay = [b.path, ...(b.members || []).map(m => m.relative_path || m.path || '')].join('\n').toLowerCase();
    return /playwright|test-results|trace\.zip/.test(hay);
  }
  if (chipId === 'untracked') {
    if (b.signals?.git_summary === 'all-untracked') return true;
    const g = b.git || {};
    return (g.untracked || 0) > 0 && !(g.tracked || 0) && !(g.ignored || 0) && !(g.not_repo || 0) && !(g.unknown || 0);
  }
  if (chipId === 'older-7d') {
    const days = ageDays(b.newest_mtime, now);
    return days !== null && days >= 7;
  }
  if (chipId === 'older-30d') {
    const days = ageDays(b.newest_mtime, now);
    return days !== null && days >= 30;
  }
  if (chipId === 'likely-ephemeral') {
    return b.signals?.suggested_lifespan === 'ephemeral';
  }
  return true;
}

export function matchesScope(b, scope = 'review', now = new Date()) {
  if (scope === 'all') return true;
  if (scope === 'decided') return bundleState(b) === 'decided';
  if (scope === 'assessed') return Boolean(b.assessment);
  const lc = effectiveLifecycle(b, now);
  if (scope === 'review') return lc === 'needs_review';
  if (scope === 'purge') return lc === 'purge_ready';
  if (scope === 'task') return lc === 'active_task' || lc === 'expiring_soon' || lc === 'deferred';
  if (scope === 'keep') return lc === 'kept' || lc === 'preserve';
  if (scope === 'protected') return lc === 'protected';
  return true;
}

function compareBySort(a, b, sort) {
  if (sort === 'expires') {
    // A task is due when it expires, a deferred decision when it is to be made.
    const due = v => { const at = Date.parse(v.decision?.expires_at ?? v.decision?.revisit_at ?? ''); return Number.isFinite(at) ? at : Infinity; };
    const ta = due(a), tb = due(b);
    return ta - tb || (b.bytes || 0) - (a.bytes || 0) || a.id.localeCompare(b.id);
  }
  if (sort === 'name') {
    return bundleName(a).localeCompare(bundleName(b)) || a.path.localeCompare(b.path);
  }
  if (sort === 'recent') {
    const ta = a.newest_mtime && Number.isFinite(Date.parse(a.newest_mtime)) ? Date.parse(a.newest_mtime) : -Infinity;
    const tb = b.newest_mtime && Number.isFinite(Date.parse(b.newest_mtime)) ? Date.parse(b.newest_mtime) : -Infinity;
    return tb - ta || (b.bytes || 0) - (a.bytes || 0) || a.id.localeCompare(b.id);
  }
  if (sort === 'oldest') {
    const ta = a.newest_mtime && Number.isFinite(Date.parse(a.newest_mtime)) ? Date.parse(a.newest_mtime) : Infinity;
    const tb = b.newest_mtime && Number.isFinite(Date.parse(b.newest_mtime)) ? Date.parse(b.newest_mtime) : Infinity;
    return ta - tb || (b.bytes || 0) - (a.bytes || 0) || a.id.localeCompare(b.id);
  }
  if (sort === 'suggested-ephemeral') {
    const ra = LIFESPAN_SORT_RANK[a.signals?.suggested_lifespan] ?? 4;
    const rb = LIFESPAN_SORT_RANK[b.signals?.suggested_lifespan] ?? 4;
    return ra - rb || (b.bytes || 0) - (a.bytes || 0) || a.id.localeCompare(b.id);
  }
  return (b.bytes || 0) - (a.bytes || 0) || a.id.localeCompare(b.id);
}

export function filterBundles(bundles, query = '', scope = 'review', sort = 'bytes', options = {}) {
  const now = options.now instanceof Date ? options.now : new Date();
  const filters = options.filters ? [...options.filters] : [];
  const targetProjects = new Set();
  if (options.projects) {
    for (const p of options.projects) {
      const norm = normalizeProjectPath(p);
      if (norm) targetProjects.add(norm);
    }
  }
  const singleProject = normalizeProjectPath(options.project || '');
  if (singleProject) targetProjects.add(singleProject);
  const q = query.trim().toLocaleLowerCase();
  const effectiveSort = scope === 'task' && !options.explicitSort ? 'expires' : sort;
  return bundles.filter(b => {
    if (!matchesScope(b, scope, now)) return false;
    if (targetProjects.size > 0 && !targetProjects.has(normalizeProjectPath(b.project))) return false;
    if (!matchesActiveFilters(b, filters, now)) return false;
    if (!q) return true;
    return [b.path, b.id, b.project, b.assessment?.purpose, b.assessment?.value, b.provenance?.purpose, b.provenance?.branch, b.decision?.branch?.branch_name, b.signals?.category, b.signals?.suggested_lifespan]
      .join('\n').toLocaleLowerCase().includes(q);
  }).sort((a, b) => compareBySort(a, b, effectiveSort));
}

const compareFiniteAsc = (a, b) => (a === b ? 0 : a - b);
const compareFiniteDesc = (a, b) => (a === b ? 0 : b - a);

export function groupBundlesByProject(bundles = [], now = new Date(), { sort = 'default' } = {}) {
  const groups = new Map();
  for (const b of bundles) {
    const canonical = normalizeProjectPath(b.project);
    let key, label, subLabel, outside, projectPath, outsideOrder = -1;
    if (canonical) {
      key = `project:${canonical}`;
      label = canonical.split('/').filter(Boolean).at(-1) || canonical;
      subLabel = canonical;
      outside = false;
      projectPath = canonical;
    } else {
      const bucket = outsideBucket(b.path);
      key = bucket.key;
      label = bucket.label;
      subLabel = bucket.subLabel;
      outside = true;
      projectPath = null;
      outsideOrder = bucket.order;
    }
    let group = groups.get(key);
    if (!group) {
      group = {
        key, label, subLabel, projectPath, outside, canRescan: !outside, outsideOrder,
        bundles: [], unreviewedCount: 0, purgeReadyCount: 0, totalBytes: 0,
        newestMtime: -Infinity, oldestMtime: Infinity, soonestExpires: Infinity,
        bestLifespanRank: 4, ephemeralCount: 0
      };
      groups.set(key, group);
    }
    group.bundles.push(b);
    group.totalBytes += Number(b.bytes) || 0;
    const lc = effectiveLifecycle(b, now);
    if (lc === 'needs_review') group.unreviewedCount++;
    if (lc === 'purge_ready') group.purgeReadyCount++;
    const mtime = b.newest_mtime && Number.isFinite(Date.parse(b.newest_mtime)) ? Date.parse(b.newest_mtime) : NaN;
    if (Number.isFinite(mtime)) {
      if (mtime > group.newestMtime) group.newestMtime = mtime;
      if (mtime < group.oldestMtime) group.oldestMtime = mtime;
    }
    const exp = b.decision?.expires_at && Number.isFinite(Date.parse(b.decision.expires_at)) ? Date.parse(b.decision.expires_at) : NaN;
    if (Number.isFinite(exp) && exp < group.soonestExpires) group.soonestExpires = exp;
    const rank = LIFESPAN_SORT_RANK[b.signals?.suggested_lifespan] ?? 4;
    if (rank < group.bestLifespanRank) group.bestLifespanRank = rank;
    if (b.signals?.suggested_lifespan === 'ephemeral') group.ephemeralCount++;
  }
  return [...groups.values()].sort((a, b) => {
    if (a.outside !== b.outside) return a.outside ? 1 : -1;
    if (sort === 'default') {
      if (a.outside) return a.outsideOrder - b.outsideOrder;
      return b.unreviewedCount - a.unreviewedCount || b.purgeReadyCount - a.purgeReadyCount || b.totalBytes - a.totalBytes || a.label.localeCompare(b.label);
    }
    let primary = 0;
    if (sort === 'bytes') {
      primary = b.totalBytes - a.totalBytes || b.unreviewedCount - a.unreviewedCount;
    } else if (sort === 'recent') {
      primary = compareFiniteDesc(a.newestMtime, b.newestMtime) || b.totalBytes - a.totalBytes;
    } else if (sort === 'oldest') {
      primary = compareFiniteAsc(a.oldestMtime, b.oldestMtime) || b.totalBytes - a.totalBytes;
    } else if (sort === 'expires') {
      primary = compareFiniteAsc(a.soonestExpires, b.soonestExpires) || b.totalBytes - a.totalBytes;
    } else if (sort === 'suggested-ephemeral') {
      primary = a.bestLifespanRank - b.bestLifespanRank || b.ephemeralCount - a.ephemeralCount || b.totalBytes - a.totalBytes;
    } else if (sort === 'name') {
      primary = a.label.localeCompare(b.label) || b.totalBytes - a.totalBytes;
    } else {
      primary = b.unreviewedCount - a.unreviewedCount || b.purgeReadyCount - a.purgeReadyCount || b.totalBytes - a.totalBytes;
    }
    if (primary !== 0) return primary;
    if (a.outside) return a.outsideOrder - b.outsideOrder;
    return a.label.localeCompare(b.label);
  });
}

// Matches internal/artifactscan/state.go decisionChoiceAllowed exactly:
// keep and defer are always allowed; ephemeral, task and preserve require
// non-protected, complete coverage, zero Git-tracked and zero Git-unknown files.
export function decisionEligibility(b) {
  if (!b) return { canDecide: false, canCleanupOrTask: false, allowedChoices: new Set(), reasons: ['No bundle selected.'] };
  const reasons = [];
  if (b.protected) reasons.push('Protected bundle.');
  if (b.complete !== true) reasons.push('The bundle was not scanned completely.');
  if ((b.git?.tracked ?? 0) > 0) reasons.push('Contains Git-tracked files.');
  if (!b.git || (b.git.unknown ?? 0) > 0) reasons.push('Its Git status is unknown.');
  if (reasons.length > 0) {
    return {
      canDecide: true,
      canCleanupOrTask: false,
      allowedChoices: new Set(['keep', 'defer']),
      reasons
    };
  }
  return {
    canDecide: true,
    canCleanupOrTask: true,
    allowedChoices: new Set(['ephemeral', 'task', 'keep', 'preserve', 'defer']),
    reasons: []
  };
}

export function decisionErrorMessage(result) {
  const code = result?.errorCode;
  if (code === 'digest-mismatch') return 'This bundle changed since the last scan. Refresh the results before you save a decision.';
  if (code === 'scan-running') return 'A scan is currently running. Wait for it to finish before saving decisions.';
  if (code === 'state-locked') return 'Another Artifacts action is still running. Try again shortly.';
  if (code === 'decision-not-allowed') return 'This choice is not available, because the bundle is protected, tracked by Git or not scanned completely.';
  if (code === 'bundle-not-found') return 'That bundle is no longer in the scan results. Refresh to see the current list.';
  if (code === 'decisions-partially-published') return 'Your decisions were saved, but the scan results could not be updated. Scan again.';
  if (code === 'decisions-unavailable') return 'Decisions cannot be saved here.';
  if (code === 'timeout') return 'Saving the decision timed out. Refresh to check whether it was saved.';
  if (code === 'busy') return 'Another decision is still being saved.';
  return 'The decision could not be saved. Refresh the results and try again.';
}

export function summarizeArtifactsByProject(inventory, now = new Date()) {
  if (!inventory || !Array.isArray(inventory.bundles)) return null;
  const map = new Map();
  for (const b of inventory.bundles) {
    const projectPath = normalizeProjectPath(b.project);
    if (!projectPath) continue;
    let entry = map.get(projectPath);
    if (!entry) {
      entry = { projectPath, total: 0, purgeReady: 0, needsReview: 0, totalBytes: 0, bundleIds: new Set() };
      map.set(projectPath, entry);
    }
    if (entry.bundleIds.has(b.id)) continue;
    entry.bundleIds.add(b.id);
    entry.total++;
    entry.totalBytes += Number(b.bytes) || 0;
    const lc = effectiveLifecycle(b, now);
    if (lc === 'purge_ready') entry.purgeReady++;
    if (lc === 'needs_review') entry.needsReview++;
  }
  return map;
}

export function matchWorkProjectArtifacts(summaryMap, paths = []) {
  if (!(summaryMap instanceof Map) || !Array.isArray(paths) || !paths.length) return null;
  const seenProjects = new Set();
  const matchedProjects = [];
  let total = 0, purgeReady = 0, needsReview = 0, totalBytes = 0;
  for (const raw of paths) {
    const normalized = normalizeProjectPath(raw);
    if (!normalized || seenProjects.has(normalized)) continue;
    seenProjects.add(normalized);
    const hit = summaryMap.get(normalized);
    if (!hit) continue;
    matchedProjects.push(hit.projectPath);
    total += hit.total;
    purgeReady += hit.purgeReady;
    needsReview += hit.needsReview;
    totalBytes += hit.totalBytes;
  }
  if (total === 0) return null;
  const label = purgeReady > 0 ? `${purgeReady.toLocaleString()} for the Trash` : `${total.toLocaleString()} ${total === 1 ? 'artifact' : 'artifacts'}`;
  const scope = purgeReady > 0 ? 'purge' : (needsReview > 0 && needsReview === total ? 'review' : 'all');
  const badgeCount = purgeReady > 0 ? purgeReady : total;
  return {
    projectPath: matchedProjects[0],
    projectPaths: matchedProjects,
    total,
    purgeReady,
    needsReview,
    totalBytes,
    label,
    scope,
    badgeCount
  };
}

export function validateArtifacts(data) {
  const object = v => v !== null && typeof v === 'object' && !Array.isArray(v);
  if (!object(data) || data.schema !== 'aid.artifacts/v1' || !['ok', 'missing', 'unavailable'].includes(data.status) || typeof data.canScan !== 'boolean' || !object(data.scan) || !['idle', 'running', 'failed'].includes(data.scan.state) || (data.scan.detail !== undefined && typeof data.scan.detail !== 'string')) throw new Error('Invalid artifacts response');
  if (data.inventory !== null) {
    const inv = data.inventory;
    if (!object(inv) || (inv.schema !== 'agent-artifacts.inventory/v1' && inv.schema !== 'agent-artifacts.inventory/v2') || !Array.isArray(inv.bundles) || !object(inv.scan) || !Array.isArray(inv.scan.roots)) throw new Error('Invalid inventory');
    const ids = new Set();
    for (const b of inv.bundles) {
      if (!object(b) || typeof b.id !== 'string' || typeof b.path !== 'string' || ids.has(b.id) || typeof b.complete !== 'boolean' || (b.members != null && !Array.isArray(b.members)) || (b.members_truncated !== undefined && typeof b.members_truncated !== 'boolean')) throw new Error('Invalid bundle');
      if (b.lifecycle_state !== undefined && !Object.hasOwn(lifecycleStates, b.lifecycle_state)) throw new Error('Invalid lifecycle state');
      if (b.stale_reason !== undefined && !staleReasons.has(b.stale_reason)) throw new Error('Invalid stale reason');
      if (b.branch_status !== undefined && !Object.hasOwn(branchStatuses, b.branch_status)) throw new Error('Invalid branch status');
      if (b.branch_status_reason !== undefined && typeof b.branch_status_reason !== 'string') throw new Error('Invalid branch status reason');
      if (b.provenance !== undefined) {
        const p = b.provenance;
        if (!object(p) || !Object.hasOwn(provenanceSources, p.source) || !['ephemeral', 'task', 'keep'].includes(p.declared_lifespan)) throw new Error('Invalid bundle provenance');
      }
      if (b.decision != null) {
        if (!object(b.decision) || !Object.hasOwn(choices, b.decision.choice)) throw new Error('Invalid bundle decision');
        if (b.decision.expires_at !== undefined && (typeof b.decision.expires_at !== 'string' || !Number.isFinite(Date.parse(b.decision.expires_at)))) throw new Error('Invalid decision expires_at');
        if (b.decision.revisit_at !== undefined && (typeof b.decision.revisit_at !== 'string' || !Number.isFinite(Date.parse(b.decision.revisit_at)))) throw new Error('Invalid decision revisit_at');
        if (b.decision.stale_reason !== undefined && !staleReasons.has(b.decision.stale_reason)) throw new Error('Invalid decision stale_reason');
        if (b.decision.branch !== undefined) {
          const br = b.decision.branch;
          if (!object(br) || typeof br.repo !== 'string' || !br.repo || typeof br.branch_name !== 'string' || !br.branch_name || typeof br.head_oid !== 'string') throw new Error('Invalid decision branch');
        }
      }
      ids.add(b.id);
    }
    if (inv.harness_rollups !== undefined) {
      if (!Array.isArray(inv.harness_rollups)) throw new Error('Invalid harness rollups');
      for (const r of inv.harness_rollups) {
        if (!object(r) || typeof r.id !== 'string' || !r.id || typeof r.harness !== 'string' || typeof r.bucket !== 'string' || typeof r.path !== 'string' || r.protected !== true || !object(r.age_buckets) || !Array.isArray(r.top_dirs) || typeof r.complete !== 'boolean') {
          throw new Error('Invalid harness rollup entry');
        }
      }
    }
  } else if (data.status === 'ok') throw new Error('Missing inventory');
  return data;
}

// Display only known explanations; service reason codes are not user-facing prose.
const artifactReasons = {
  'artifact-home-unavailable': 'AID could not find the folder with the scan results.',
  'inventory-unsafe': 'The folder or file with the scan results did not pass the safety check (owner, permissions and links).',
  'inventory-invalid': 'The saved scan results have an unexpected format. Scan again.',
  'inventory-size-limit': 'The saved scan results are larger than AID reads. Scan fewer folders or add exclusions in Settings, then scan again.',
  'inventory-response-limit': 'The scan results are too large to show. Scan fewer folders or add exclusions in Settings, then scan again.',
  'inventory-unreadable': 'AID could not read the saved scan results. Check the file permissions.',
  'decisions-partially-published': 'Your decisions were saved, but the scan results could not be updated. Scan again.',
  'purge-receipt-exceeded-response-limit': 'The move to the Trash finished, but its result was too long to show. See purge-log.jsonl and refresh before you continue.',
  'scan-failed': 'The scanner did not finish. If it happens again, add exclusions for large folders in Settings, or rescan one project at a time.',
  'scan-timeout': 'The scanner reached its time limit. Add exclusions for large folders in Settings, or rescan one project at a time.',
  'scan-cancelled': 'The scan was cancelled.'
};
export function artifactStatus(view, error = '', pending = false) {
  if (error) return error;
  if (view?.scan.state === 'running') {
    if (!view.inventory) return 'Scanning your folders. Results will appear here when the scan finishes.';
    return 'Scanning your folders… The earlier results stay visible until the scan finishes.';
  }
  if (view?.status === 'unavailable' && (view.reason === 'purge-receipt-exceeded-response-limit' || view.reason === 'decisions-partially-published')) {
    return `Scan results unavailable. ${artifactReasons[view.reason]}`;
  }
  if (view?.scan.state === 'failed') {
    const finished = view.scan.finishedAt;
    // The scanner's own message says what to do; without one, a general hint has to.
    const cause = view.scan.detail ? `The scanner reported: ${view.scan.detail.replace(/\.$/, '')}.` : artifactReasons[view.scan.error] || 'The scan did not finish successfully.';
    let message = `The last scan failed${finished ? ` at ${date(finished)}` : ''}. ${cause}`;
    const saved = view.inventory?.scan.completed_at;
    if (saved && finished && Date.parse(saved) > Date.parse(finished)) {
      message += ` Newer results from ${date(saved)} are shown.`;
    } else if (saved) {
      message += ` Showing the results from ${date(saved)}.`;
    }
    return message;
  }
  if (view?.status === 'missing') {
    if (view.canScan) return 'Your folders are saved. Scan them for generated files such as screenshots and test results. Your files stay in place.';
    if (view.scanBlocker === 'config-missing') return 'Review the suggested folders and save your choices. A scan finds generated files such as screenshots and test results. Your files stay in place.';
  }
  if (view?.status === 'unavailable') {
    return `Scan results unavailable. ${artifactReasons[view.reason] || 'Check your scan folders in Settings, then refresh.'}`;
  }
  if (pending) return 'Loading scan results…';
  if (view && !view.canScan) {
    switch (view.scanBlocker) {
      case 'collector-unavailable': return 'AID could not use its scanner (agent-artifacts). Reinstall AID, then refresh.';
      case 'git-unavailable': return 'The scanner needs Git. Make Git available to AID, then refresh.';
      case 'config-unavailable': return 'AID cannot safely read the scan settings. Open Artifacts settings to check the configuration file and its permissions.';
      case 'config-missing': return 'Review and save your scan folders before running another scan.';
      case 'service-closed': return 'The scanner has shut down. Reopen AID to scan.';
      case 'fixture': return view.inventory ? '' : 'The sample data cannot be scanned.';
    }
    if (!view.inventory) return 'Scanning is unavailable. Check Artifacts settings and refresh to see the current scan status.';
  }
  return '';
}

// The scopes of the triage desk in toolbar order, and how many bundles each holds. A deferred bundle waits for a date
// as a task does, so both are found under one tab.
export const SCOPES = [
  ['review', 'Needs review'],
  ['purge', 'Trash queue'],
  ['task', 'Task & deferred'],
  ['keep', 'Keep & archive'],
  ['protected', 'Protected'],
  ['all', 'All']
];

export function scopeCounts(bundles = [], now = new Date()) {
  const counts = { review: 0, purge: 0, task: 0, keep: 0, protected: 0, all: bundles.length };
  for (const b of bundles) {
    const lc = effectiveLifecycle(b, now);
    if (lc === 'needs_review') counts.review++;
    else if (lc === 'purge_ready') counts.purge++;
    else if (lc === 'active_task' || lc === 'expiring_soon' || lc === 'deferred') counts.task++;
    else if (lc === 'kept' || lc === 'preserve') counts.keep++;
    else if (lc === 'protected') counts.protected++;
  }
  return counts;
}

// What Move to Trash takes. AID cannot check a bundle with a shortened file list, so it stays in the queue.
export function movableBundles(bundles = [], now = new Date()) {
  return bundles.filter(b => effectiveLifecycle(b, now) === 'purge_ready' && !b.members_truncated);
}

export function purgeQueueSummary(bundles = [], now = new Date()) {
  let count = 0, totalBytes = 0, tooLarge = 0;
  for (const b of bundles) {
    if (effectiveLifecycle(b, now) !== 'purge_ready') continue;
    if (b.members_truncated) { tooLarge++; continue; }
    count++;
    totalBytes += Number(b.bytes) || 0;
  }
  const label = `${count.toLocaleString()} ${count === 1 ? 'item' : 'items'} · ${bytes(totalBytes)} queued for Trash`;
  return { count, bytes: totalBytes, label, tooLarge };
}

export function formatPurgeActionLabel(count, totalBytes) {
  const n = Number(count) || 0;
  return `Move ${n.toLocaleString()} ${n === 1 ? 'item' : 'items'} to Trash (${bytes(totalBytes)})`;
}

export function formatPurgeReceiptSummary(movedCount, movedBytes) {
  const n = Number(movedCount) || 0;
  return `Moved ${n.toLocaleString()} ${n === 1 ? 'item' : 'items'} (${bytes(movedBytes)}) to Trash`;
}

export function purgeRefusalLabel(errorCode) {
  switch (errorCode) {
    case 'bundle-too-large': return 'It holds more files than AID can check one by one. Open it in Finder to move it yourself.';
    case 'purge-not-eligible': return 'Cannot be moved: it is protected, not scanned completely or not in the Trash queue.';
    case 'digest-mismatch': return 'Bundle changed since the last scan. Refresh and review it again before moving it to the Trash.';
    case 'bundle-changed-since-scan': return 'Files in this bundle changed since the last scan.';
    case 'target-symlink': return 'Its path contains a symbolic link.';
    case 'hard-link-refused': return 'A file in it is also linked from another place (hard link).';
    case 'uid-mismatch': return 'It or a folder above it belongs to another account.';
    case 'path-outside-root': return 'It is outside your scan folders.';
    case 'path-protected': return 'It overlaps a protected folder, the folder of a coding tool or the root of a repository.';
    case 'refuse-disqualified-member': return 'It contains a file AID treats as sensitive, such as credentials, a lock file or Git data.';
    case 'git-tracked-or-uncertain': return 'Git tracks a file in it, it is a linked worktree, or its Git status is unclear.';
    case 'recently-modified': return 'Changed within the last 5 minutes, so it may still be in use. Wait, or confirm that you want to move it anyway.';
    case 'target-in-use': return 'A running process is using it.';
    case 'repo-git-locked': return 'A Git lock file exists (.git/index.lock or HEAD.lock), so a Git command may be running.';
    case 'process-check-unavailable': return 'AID could not check whether a process is using it.';
    case 'cross-volume-refused': return 'It is on another volume than the Trash. AID does not copy and delete.';
    case 'trash-atomic-rename-unsupported': return 'This file system does not support a safe move to the Trash.';
    case 'post-move-identity-mismatch': return 'Moved, but AID could not verify it in the Trash. Check the Trash and purge-log.jsonl.';
    case 'batch-halted-after-anomaly': return 'AID stopped after an earlier item could not be verified.';
    case 'request-timeout': return 'Time ran out before this item.';
    case 'request-cancelled': return 'The action was cancelled before this item.';
    case 'bundle-not-found': return 'The bundle is no longer in the scan results.';
    default: return 'A safety check failed.';
  }
}

export function classifyPurgeReceiptOutcomes(results = []) {
  const moved = [];
  const partial = [];
  const anomalies = [];
  const refused = [];
  for (const r of Array.isArray(results) ? results : []) {
    if (!r || typeof r !== 'object') continue;
    if (r.errorCode === 'post-move-identity-mismatch') {
      anomalies.push(r);
    } else if (r.outcome === 'moved') {
      moved.push(r);
    } else if (r.outcome === 'partial') {
      partial.push(r);
    } else if (r.outcome === 'refused') {
      refused.push(r);
    }
  }
  return { moved, partial, anomalies, refused };
}

export function purgeErrorMessage(result) {
  const code = result?.errorCode;
  if (code === 'scan-running') return 'A scan is currently running. Wait for it to finish before moving items to Trash.';
  if (code === 'state-locked') return 'Another Artifacts action is still running. Try again shortly.';
  if (code === 'cooldown-override-requires-prior-refusal') return 'Use Move to Trash first. You can override the 5-minute limit only for the items it holds back.';
  if (code === 'decisions-partially-published') return 'Some changes were saved, but the scan results could not be updated. Scan again.';
  if (code === 'purge-receipt-exceeded-response-limit') {
    return result?.purge?.hasAnomalies
      ? 'Some moved items could not be verified, and the result was too long to show. Check the Trash and purge-log.jsonl, then rescan.'
      : 'The move to the Trash finished, but its result was too long to show. See purge-log.jsonl and refresh before you continue.';
  }
  if (code === 'purge-unavailable') return 'Items cannot be moved to the Trash here.';
  if (code === 'timeout') return 'Moving to the Trash timed out. Refresh to check what was moved.';
  if (code === 'busy') return 'Another Artifacts action is still running.';
  return 'The items could not be moved to the Trash. Refresh the results and try again.';
}

// The rail's chip while the artifacts area is shown: what the page holds of the
// saved inventory. The tone is never ok: green is the mark of a snapshot this
// browser keeps receiving, and a saved inventory is not refreshed by polling.
// A scan time short enough for the chip: day, month and minute, with the year only when it is not this one.
export const scanTime = (value, now = new Date()) => {
  if (!value || !Number.isFinite(Date.parse(value))) return 'at an unknown time';
  const when = new Date(value);
  return when.toLocaleString(undefined, { ...(when.getFullYear() === now.getFullYear() ? {} : { year: 'numeric' }), month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
};
export function inventoryReceipt(view, error = '', pending = false) {
  if (view?.scan.state === 'running') return { text: 'Scanning folders…', tone: 'attention' };
  const scan = view?.inventory?.scan;
  if (scan) {
    const settled = scan.complete === true && !error && view.scan.state !== 'failed' && view.status === 'ok';
    return { text: `Scanned ${scanTime(scan.completed_at)}${scan.complete === true ? '' : ' · partial'}`, tone: settled ? 'present' : 'attention' };
  }
  if (view?.status === 'missing') return { text: 'Not scanned yet', tone: 'attention' };
  if (view?.status === 'unavailable') return { text: 'Scan results unavailable', tone: 'attention' };
  if (pending) return { text: 'Loading scan results…', tone: 'attention' };
  return { text: 'Scan results not loaded', tone: 'attention' };
}
// What a search outside the artifacts area can use of the client's inventory state: ready with the bundles and the
// words naming their scan, pending while the read runs, none when the service holds no usable inventory, else unread.
export function searchableInventory({ view = null, error = '', pending = false } = {}) {
  const scan = view?.inventory?.scan;
  if (scan) return { state: 'ready', bundles: view.inventory.bundles, scan: `scanned ${scanTime(scan.completed_at)}${scan.complete === true ? '' : ' · partial'}` };
  if (view) return { state: 'none' };
  return { state: pending && !error ? 'pending' : 'unread' };
}
// The line under the services search: how many bundles of every scope its query matches, or null for none.
export function bundleMatches(searchable, query = '') {
  if (searchable?.state !== 'ready' || !query.trim()) return null;
  const count = filterBundles(searchable.bundles, query, 'all').length;
  return count ? { count, text: `${count.toLocaleString()} artifact ${count === 1 ? 'bundle matches' : 'bundles match'} this search. The folders were ${searchable.scan}.` } : null;
}
export const bundleCount = count => `${count.toLocaleString()} ${count === 1 ? 'bundle' : 'bundles'}`;

// Saved Artifacts desk layout: scope, grouping, sort, filter chips and folded
// project groups survive a reload. Search text and cross-link project filters
// are navigation, not layout, and are not saved.
export const ARTIFACT_VIEW_KEY = 'aid.artifacts.view/v1';
const MAX_SAVED_COLLAPSED = 500;
const MAX_SAVED_VIEW_CHARS = 65536;
const validCollapsedKey = key => typeof key === 'string' && key.length > 0 && key.length <= 4096;
export const defaultArtifactView = () => ({ scope: 'review', groupMode: 'flat', sortValue: 'recent', explicitSort: false, filters: [], collapsed: [] });

export function readArtifactView(storage) {
  const view = defaultArtifactView();
  let raw = null;
  try { raw = storage?.getItem(ARTIFACT_VIEW_KEY) ?? null; } catch { return view; }
  if (typeof raw !== 'string' || raw.length > MAX_SAVED_VIEW_CHARS) return view;
  let saved;
  try { saved = JSON.parse(raw); } catch { return view; }
  if (!saved || typeof saved !== 'object' || Array.isArray(saved)) return view;
  if (SCOPES.some(([id]) => id === saved.scope)) view.scope = saved.scope;
  if (saved.groupMode === 'project' || saved.groupMode === 'flat') view.groupMode = saved.groupMode;
  if (SORT_OPTIONS.some(([id]) => id === saved.sortValue)) view.sortValue = saved.sortValue;
  if (typeof saved.explicitSort === 'boolean') view.explicitSort = saved.explicitSort;
  const chipIds = new Set(FILTER_GROUPS.flatMap(group => group.chips.map(([id]) => id)));
  if (Array.isArray(saved.filters)) view.filters = [...new Set(saved.filters.filter(id => chipIds.has(id)))];
  if (Array.isArray(saved.collapsed)) {
    view.collapsed = [...new Set(saved.collapsed.filter(validCollapsedKey))].slice(-MAX_SAVED_COLLAPSED);
  }
  return view;
}

// Saves only the given layout fields over the saved ones, so a view reached by
// navigation (a Work cross-link, Find, Open) never overwrites the rest.
export function saveArtifactViewPatch(storage, patch) {
  return writeArtifactView(storage, { ...readArtifactView(storage), ...patch });
}

export function writeArtifactView(storage, view) {
  const clean = {
    scope: view.scope,
    groupMode: view.groupMode,
    sortValue: view.sortValue,
    explicitSort: Boolean(view.explicitSort),
    filters: [...(view.filters || [])],
    collapsed: [...new Set(view.collapsed || [])].filter(validCollapsedKey).slice(-MAX_SAVED_COLLAPSED)
  };
  // Stay within what readArtifactView accepts: drop the oldest folds first.
  let text = JSON.stringify(clean);
  while (text.length > MAX_SAVED_VIEW_CHARS && clean.collapsed.length) {
    clean.collapsed.splice(0, Math.ceil(clean.collapsed.length / 10));
    text = JSON.stringify(clean);
  }
  try { storage?.setItem(ARTIFACT_VIEW_KEY, text); return true; } catch { return false; }
}

// The toast text after a decision was saved, and after it was undone.
export function decisionToastText(choice, bundles) {
  const label = choices[choice] || choice;
  const list = Array.isArray(bundles) ? bundles : [];
  if (list.length === 1) return `Marked ${label}: ${bundleName(list[0])}`;
  return `Marked ${list.length.toLocaleString()} bundles ${label}`;
}

export function undoErrorMessage(result) {
  const code = result?.errorCode;
  if (code === 'undo-unavailable') return 'Cannot undo: this decision changed since. Set it again on the bundle.';
  if (code === 'decision-not-allowed') return 'Cannot undo: the earlier decision is no longer allowed for this bundle (its protection, Git status or scan changed).';
  if (code === 'digest-mismatch') return 'Cannot undo: the bundle changed since the last scan. Refresh, then set the decision again.';
  if (code === 'scan-running') return 'A scan is running. Try Undo again when it finishes.';
  return decisionErrorMessage(result);
}
