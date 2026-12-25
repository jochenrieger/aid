// AID presentation only. Members stay intact and raw duplicate IDs keep their
// favourite restriction. Git storage never joins different declared IDs.
export function projectGroups(records, presentation, bindings = [], bindingFor = () => null, privateReady = true) {
  const groups = new Map(), result = [];
  for (const item of records) {
    if (item.kind !== "project") { result.push({ item, members: [item], folders: [], main: item }); continue; }
    if (!groups.has(item.id)) { const group = { id: item.id, members: [] }; groups.set(item.id, group); result.push(group); }
    groups.get(item.id).members.push(item);
  }
  const evidence = new Map((presentation?.projects ?? []).map(row => [row.recordKey, row]));
  for (const group of groups.values()) {
    const { members, id } = group, folders = new Map();
    const saved = bindings.filter(b => b.main && b.projectId === id);
    const roots = new Set(); let complete = true;
    for (const member of members) {
      const row = evidence.get(member.record_key);
      if (row && row.id === id && row.path === member.repository) {
        for (const folder of row.folders) folders.set(folder.path, { ...folder });
        if (row.mainPath) {
          roots.add(row.mainPath);
          if (!folders.has(row.mainPath)) folders.set(row.mainPath, { path: row.mainPath, available: false, branch: null });
        } else complete = false;
      } else complete = false;
      if (!folders.has(member.repository) && member.repository) folders.set(member.repository, { path: member.repository, available: null, branch: null });
    }
    let main = null, reason = "Choose the main project folder. Other folders stay in these details.";
    if (saved.length) {
      const choice = saved.length === 1 ? saved[0] : null;
      main = privateReady && choice?.state === "resolved" ? members.find(m => bindingFor(m)?.bindingId === choice.bindingId) ?? null : null;
      if (!main) reason = "AID cannot match the main folder you chose right now. Choose a folder to replace it.";
      if (choice?.path && !folders.has(choice.path)) folders.set(choice.path, { path: choice.path, available: false, branch: null });
    } else if (complete && roots.size === 1) {
      const path = [...roots][0], matches = members.filter(m => m.repository === path);
      // A reporting row from a linked worktree cannot stand in for the root.
      if (matches.length === 1 && folders.get(path)?.available === true) main = matches[0];
      if (!main) reason = "The original Git folder is missing from the project list. AID did not choose another one for you.";
    } else if (members.length === 1) main = members[0]; // Missing optional evidence does not replace a unique catalogue entry.
    group.main = main; group.folders = [...folders.values()]; group.reason = main ? "" : reason;
    group.item = main ?? { id, record_key: members.length === 1 ? members[0].record_key : `aid-project:${id}`, kind: "project", name: members.every(member => member.name === members[0].name) ? members[0].name : id, pinned: members.length === 1 && members[0].pinned, pin_order: members.length === 1 ? members[0].pin_order : undefined, purpose: "Choose the main folder in details", collection: "unclassified", cover: members.find(member => member.cover)?.cover };
  }
  return result;
}
