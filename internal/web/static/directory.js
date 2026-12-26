/* No network or storage authority: hosts own pairing, snapshots and persistence. */
(function (global) {
  'use strict';
  const STATES = {'checking':'Checking','ready':'Ready','reachable':'Reachable','unreachable':'Unreachable','auth-required':'Sign-in required','unknown':'Unknown','stale':'Stale'};
  const TABS = [['favourites','Favourites'],['helper','Helper'],['projects','Projects'],['skills','AI Skills'],['unassigned','Unassigned'],['all','All']];
  const TAB = Object.fromEntries(TABS);
  const KINDS = [['app','Apps','Open in the browser'],['cli','Command-line tools','Run in a terminal'],['script','Scripts','Run from their project folder'],['workflow','Workflows','Slash commands and hooks']];
  const OWNERS = [['customer','Clients'],['internal','Internal'],['personal','Personal'],['friends','Shared']];
  const SCOPES = [['agency','Scope in project files: internal','candidates for Internal'],['customer','Scope in project files: client','candidates for Clients'],['personal','Scope in project files: personal','candidates for Personal'],['unknown','No scope set','optional metadata']];
  // The fixed sentences a project list carries about its own update, in plain words. Any other notice is shown as it came.
  const NOTICES = {
    'Fleet configuration is invalid.':'fleet.yml is not valid.','Fleet source could not be parsed.':'fleet.yml could not be read as YAML.','Fleet source is unavailable.':'fleet.yml could not be opened.',
    'Discovery directory budget exceeded.':'Your workspace folders hold more folders than AID searches. Choose a smaller folder.','Project budget exceeded.':'AID found more projects than it can list.',
    'Record budget exceeded.':'AID found more entries than it can list.','Metadata cache budget exceeded.':'The project details are larger than AID can keep.',
    'Project registration escapes the authorized root.':'A project in fleet.yml is outside your workspace folder.','Catalogue collection failed.':'AID could not collect the project list.',
    'Catalogue validator is unavailable.':'AID could not check the project list.','Last refresh failed; snapshot retained.':'The last update failed. The earlier list is shown.'
  };
  // One ordered table places every skill in exactly one group from its declared work areas; the first match wins.
  const SKILL_GROUPS = [['media','Images, video and audio',['media-workflows','music-audio']],['cms','CMS, upgrades and migrations',['cms-engineering','frontend-development','upgrades-migrations']],
    ['business','Tickets and reporting',['business-processes']],['review','Review and verification',['quality-verification']],
    ['research','Research and documents',['knowledge-research','structured-data','search-discovery']],['agents','Delegation and sessions',['agentic-development']],['other','Other skills',[]]];
  // Saved defaults and links from the collections layout keep working.
  const LEGACY = {helpers:['helper','all'],personal:['projects','personal'],customers:['projects','customer'],friends:['projects','friends'],skills:['skills','all']};
  const COLLECTION_OWNER = {customers:'customer',friends:'friends',personal:'personal',internal:'internal'};
  const ICONS = {chevron:['M2 4.5 6 8.5 10 4.5',12],compact:['M3 5h14M3 10h14M3 15h14',20],cards:['M3.75 3.75h5v5h-5zM11.25 3.75h5v5h-5zM3.75 11.25h5v5h-5zM11.25 11.25h5v5h-5z',20],copy:['M6 6h8v8H6zM10 6V2H2v8h4',16],open:['M4.5 11.5 11.5 4.5M6 4.5h5.5V10',16]};
  const text = value => value == null ? '' : String(value);
  const list = value => Array.isArray(value) ? value : [];
  function node(tag, attrs, ...children) {
    const element = document.createElement(tag);
    Object.entries(attrs || {}).forEach(([key, value]) => {
      if (key.startsWith('on')) element.addEventListener(key.slice(2).toLowerCase(), value);
      else if (value != null) element.setAttribute(key, text(value));
    });
    children.flat(Infinity).forEach(child => { if (child != null) element.append(child instanceof Node ? child : document.createTextNode(text(child))); });
    return element;
  }
  function icon(name) {
    const [path, size] = ICONS[name], svg = document.createElementNS('http://www.w3.org/2000/svg','svg'), shape = document.createElementNS('http://www.w3.org/2000/svg','path');
    Object.entries({width:size,height:size,viewBox:`0 0 ${size} ${size}`,'aria-hidden':'true'}).forEach(([key,value])=>svg.setAttribute(key,value));
    Object.entries({d:path,fill:'none',stroke:'currentColor','stroke-width':'1.5'}).forEach(([key,value])=>shape.setAttribute(key,value));
    svg.append(shape);
    return svg;
  }
  function safeUrl(value, image, trusted) {
    try {
      const url = new URL(value, location.href);
      // A blob URL is an image only when the host minted it and listed it; without that set blob URLs stay refused.
      if (image && url.protocol === 'blob:') return trusted instanceof Set && trusted.has(value) && url.origin === location.origin ? url.href : null;
      if (image) return url.origin === location.origin && ['http:','https:','chrome-extension:','file:'].includes(url.protocol) || /^data:image\/(png|jpeg|webp);base64,/.test(value) ? url.href : null;
      return ['http:','https:'].includes(url.protocol) ? url.href : null;
    } catch { return null; }
  }
  function date(value) { const d = new Date(value); return value && Number.isFinite(+d) ? d.toLocaleString(undefined,{dateStyle:'medium',timeStyle:'short'}) : 'Not recorded'; }
  function clock(value) { const d = new Date(value); return d.toDateString() === new Date().toDateString() ? d.toLocaleTimeString(undefined,{hour:'2-digit',minute:'2-digit'}) : date(value); }
  function endpointState(endpoint, offline, now) {
    const raw = Object.hasOwn(STATES, endpoint.state) ? endpoint.state : 'unknown';
    const expired = !endpoint.expires_at || !Number.isFinite(Date.parse(endpoint.expires_at)) || Date.parse(endpoint.expires_at) <= now;
    return (offline || expired) && raw !== 'unknown' ? 'stale' : raw;
  }

  /* Where an entry is listed. Only declared and operator-assigned fields decide; nothing is guessed from names. */
  const isTool = item => item.kind === 'tool';
  const defaultHomeTab = item => isTool(item) ? (item.tool_kind === 'skill' ? 'skills' : 'helper') : item.collection === 'helpers' ? 'helper' : Object.hasOwn(COLLECTION_OWNER, item.collection) ? 'projects' : 'unassigned';
  const helperKind = item => !isTool(item) ? 'app' : KINDS.some(([value]) => value === item.tool_kind) ? item.tool_kind : 'script';
  const ownerGroup = item => COLLECTION_OWNER[item.collection] || (item.scope === 'agency' ? 'internal' : item.scope === 'customer' ? 'customer' : 'personal');
  const skillGroup = item => SKILL_GROUPS.find(([, , areas]) => areas.some(area => list(item.work_areas).includes(area)))?.[0] || 'other';
  const scopeGroup = item => SCOPES.some(([value]) => value === item.scope) ? item.scope : 'unknown';
  const kindLabel = item => isTool(item) ? (['app','cli','script','workflow','skill'].includes(item.tool_kind) ? item.tool_kind : 'tool') : defaultHomeTab(item) === 'helper' ? 'app' : 'project';
  const description = item => item.short_description || item.purpose || '';
  const toolUse = item => item.tool_use==='cross-project'?'Cross-project':item.tool_use==='project-specific'?`Project-specific${list(item.applies_to).length?`: ${list(item.applies_to).map(target=>target.name || target.id).join(', ')}`:''}`:'Not specified';

  /* What one press does. Commands and skill calls are copied as text, never run. */
  const shortCommand = command => command.replace(/^cd\s+(?:'[^']*'|\S+)\s+&&\s+/, '');
  const hostOf = url => { const parsed = new URL(url); return parsed.host + (parsed.pathname.length > 1 ? parsed.pathname.replace(/\/$/, '') : ''); };
  function actionsOf(item) {
    const actions = [];
    list(item.endpoints).forEach(entry => { const url = safeUrl(entry.url); if (url) actions.push({type:'open',title:entry.label || 'Address',target:hostOf(url),url,endpoint:entry}); });
    list(item.run_commands).filter(command => typeof command.command === 'string' && command.command.trim())
      .forEach(command => actions.push({type:'copy',title:command.label || 'Run command',target:shortCommand(command.command),text:command.command,command}));
    list(item.entry_instructions).filter(entry => text(entry.name).trim()).forEach(entry => actions.push(entry.kind === 'skill'
      ? {type:'copy',title:'Skill call',target:text(entry.name),text:text(entry.name),note:'Type this in an agent session.'}
      : {type:'info',title:entry.kind === 'workflow' ? 'Runs through' : 'Instruction',target:text(entry.name)}));
    return actions;
  }
  const launchOf = item => actionsOf(item).find(action => action.type !== 'info') || null;
  const commandOf = item => actionsOf(item).find(action => action.type === 'copy' && action.command) || null;
  const rank = item => { const action = launchOf(item); return !action ? 2 : action.type === 'open' ? 0 : 1; };
  const sorted = items => [...items].sort((a,b) => rank(a) - rank(b) || text(a.name).localeCompare(text(b.name),undefined,{sensitivity:'base'}) || text(a.id).localeCompare(text(b.id)));
  const haystack = item => [item.name,item.purpose,item.short_description,item.customer,item.owner?.name,item.tool_kind,...list(item.aliases),...list(item.work_areas),
    ...list(item.capabilities).map(entry => typeof entry === 'string' ? entry : (Array.isArray(entry) ? entry : [entry.name,entry.summary,entry.id]).filter(value => typeof value === 'string').join(' ')),
    ...list(item.run_commands).map(entry => entry.command),...list(item.entry_instructions).map(entry => entry.name),...list(item.endpoints).map(entry => entry.url)].map(text).join(' ').toLocaleLowerCase();

  function mount(root, options = {}) {
    // Optional private presentation adapter. The raw item still goes to every
    // launch/local callback; names never alter identity or declared actions.
    const organization = options.organization;
    const nameOf = item => projectGroup(item)?.main === null ? item.name : organization?.name?.(item) || item.name;
    const homeTab = item => organization && !isTool(item) ? 'projects' : defaultHomeTab(item);
    const kindLabel = item => organization && !isTool(item) ? 'project' : (isTool(item) ? (['app','cli','script','workflow','skill'].includes(item.tool_kind) ? item.tool_kind : 'tool') : defaultHomeTab(item) === 'helper' ? 'app' : 'project');
    const tabs = organization ? TABS.filter(([id]) => id !== 'unassigned') : TABS;
    const spaces = () => list(organization?.namespaces?.());
    const ns = item => projectGroup(item)?.main === null ? 'unassigned' : organization?.namespace?.(item) || 'unassigned';
    const nsLabel = value => value === 'unassigned' ? 'Unassigned' : spaces().find(n => n.id === value)?.label || 'Unavailable group';
    const sorted = items => [...items].sort((a,b) => rank(a) - rank(b) || text(nameOf(a)).localeCompare(text(nameOf(b)),undefined,{sensitivity:'base'}) || text(organization ? a.record_key || a.id : a.id).localeCompare(text(organization ? b.record_key || b.id : b.id)));
    let snapshot = options.snapshot || null;
    let connection = options.connection || {state:snapshot ? 'connected':'unpaired'};
    let rawRecords = list(snapshot?.projects), projectGroups = [], records = [], groupsByItem = new Map(), identityCounts = new Map();
    const projectGroup = item => groupsByItem.get(item);
    function groupRecords() {
      projectGroups = typeof organization?.projectGroups === 'function' ? organization.projectGroups(rawRecords) : [];
      records = projectGroups.length ? projectGroups.map(group => group.item) : rawRecords;
      groupsByItem = new Map(projectGroups.map(group => [group.item, group]));
      identityCounts = new Map();
      rawRecords.forEach(item=>identityCounts.set(item.id,(identityCounts.get(item.id)||0)+1));
    }
    groupRecords();
    const keyOf = item => item.record_key || item.id;
    const unambiguous = item => identityCounts.get(item.id)===1;
    let destroyed = false;
    let previousFocus = null;
    let previousEntryId = '';
    let previousProjectId = '';
    let detailPending = false;
    let theme = options.theme || 'system';
    let view = options.view === 'cards' ? 'cards' : 'compact';
    let privacyEpoch = 0;
    let selected = -1;
    let menuOpen = false;
    let suspended = false;
    let timer = null;
    // Covers a host loads itself: the consumers of the current list, the observer that asks for them near the viewport,
    // and the covers that did not load since the last update. Every list render releases what the previous one held.
    let coverRun = 0, coverHandles = [], coverObserver = null;
    const coverMissing = new Set();
    const coverKey = item => `${item.cover.file}\n${item.cover.captured_at || ''}`;
    const hostCover = item => Boolean(options.loadCover && typeof item.cover?.file === 'string' && item.cover.file && !coverMissing.has(coverKey(item)));
    const staticCover = item => !options.loadCover && item.cover?.url ? safeUrl(item.cover.url,true,options.trustedImages) : null;
    function releaseCovers() {
      coverRun++;coverObserver?.disconnect();coverObserver=null;
      const held = coverHandles;coverHandles=[];
      held.forEach(handle => { try { handle.release?.(); } catch { /* A host's bookkeeping never breaks a render. */ } });
    }
    const params = new URL(location.href).searchParams;
    const defaults = options.defaultFilters || {};
    const state = {group:'favourites',filter:'all',q:params.get('q') || '',detail:params.get('entry') || ''};
    function place(group, filter) {
      const legacy = LEGACY[group];
      state.group = legacy ? legacy[0] : Object.hasOwn(TAB, group) ? group : 'all';
      state.filter = legacy ? legacy[1] : filter || 'all';
      if (organization && group === 'unassigned') { state.group='projects';state.filter='unassigned'; }
      else if (organization && legacy && state.group === 'projects') state.filter=`legacy:${legacy[1]}`;
    }
    if (params.has('group')) place(params.get('group'), params.get('filter')); else if (defaults.group) place(defaults.group, defaults.filter);
    if (!params.has('q') && !params.has('group') && defaults.q != null) state.q = text(defaults.q);
    const shell = node('div',{class:'directory','data-embedded':Boolean(options.embedded),'data-view':view});
    const grid = node('div',{class:'dir-results'});
    const groups = node('nav',{class:'dir-groups','aria-label':'Directory groups'});
    const resultCount = node('span',{class:'dir-sr','aria-live':'polite'});
    const connectionEl = node('div',{class:'dir-connection',role:'status'});
    const filterSlot = node('div',{class:'dir-filter'});
    const viewButton = node('button',{type:'button',class:'dir-view',onclick:()=>{view = view === 'cards' ? 'compact' : 'cards';shell.dataset.view=view;options.onView?.(view);renderChrome();renderResults();viewButton.focus();}});
    const dialog = node('dialog',{class:'dir-dialog','aria-labelledby':'dir-detail-title'});
    const search = node('input',{type:'search',autocomplete:'off',spellcheck:'false',value:state.q,oninput:event=>{state.q=event.target.value;selected=state.q.trim()?0:-1;writeUrl();renderResults();}});

    const pinnedItems = () => records.filter(item => item.pinned && unambiguous(item)).sort((a,b) => (a.pin_order ?? Infinity) - (b.pin_order ?? Infinity) || text(nameOf(a)).localeCompare(text(nameOf(b)),undefined,{sensitivity:'base'}));
    // Projects also lists helper apps, and an app tool the operator placed in an owner collection.
    const inProjects = item => organization ? !isTool(item) : Object.hasOwn(COLLECTION_OWNER, item.collection) || item.collection === 'helpers' && !isTool(item);
    const inTab = (item, tab) => tab === 'all' || (tab === 'favourites' ? Boolean(item.pinned) && unambiguous(item) : tab === 'projects' ? inProjects(item) : homeTab(item) === tab);
    function filterOptions(tab) {
      const items = records.filter(item => inTab(item, tab));
      const option = (value, label, test, hint) => ({value,label,hint,test,count:items.filter(test).length});
      if (tab === 'helper') return [{value:'all',label:'All helpers',count:items.length},{section:'Kind'},...KINDS.map(([value,label,hint]) => option(value,label,item=>helperKind(item)===value,hint)),
        {section:'Reach'},option('cross','Used across projects',item=>item.tool_use!=='project-specific'),option('specific','Tied to one project',item=>item.tool_use==='project-specific')];
      if (tab === 'projects' && organization) return [{value:'all',label:'All projects',count:items.length},{section:'Group'},...spaces().map(n => option(n.id,n.label,item=>ns(item)===n.id)),option('unassigned','Unassigned',item=>ns(item)==='unassigned'),...(organization.manageGroups ? [{action:'Manage groups',run:organization.manageGroups}] : [])];
      if (tab === 'projects') return [{value:'all',label:'All projects',count:items.length},{section:'Owner'},...OWNERS.map(([value,label]) => option(value,label,item=>ownerGroup(item)===value))];
      if (tab === 'skills') return [{value:'all',label:'All skills',count:items.length},{section:'Used for'},...SKILL_GROUPS.map(([value,label]) => option(value,label,item=>skillGroup(item)===value)).filter(entry=>entry.count)];
      return null;
    }
    const currentFilter = () => { const entries = filterOptions(state.group); return entries && (entries.find(entry => entry.value === state.filter) || (organization && state.group==='projects' && state.filter!=='all' ? {value:state.filter,label:'Unavailable group',count:0,test:()=>false,missing:true} : entries[0])); };
    const scopeLabel = () => { const filter = currentFilter(); return TAB[state.group] + (filter && filter.value !== 'all' ? ` › ${filter.label}` : ''); };
    function listed() { const filter = currentFilter(), items = records.filter(item => inTab(item, state.group)); return filter?.test ? items.filter(filter.test) : items; }
    function find(items, query) {
      const terms = query.toLocaleLowerCase().split(/\s+/).filter(Boolean);
      return items.map(item => {
        const name = text(nameOf(item)).toLocaleLowerCase(), all = `${(projectGroup(item)?.members || [item]).map(member=>`${haystack(member)} ${organization?.name?.(member) || member.name} ${organization && !isTool(member) ? nsLabel(organization.namespace?.(member) || 'unassigned') : ''}`).join(" ")} ${nameOf(item)} ${organization && !isTool(item) ? nsLabel(ns(item)) : ''}`.toLocaleLowerCase(), about = description(item).toLocaleLowerCase();
        let score = 2 - rank(item) + (item.pinned ? 4 : 0);
        for (const term of terms) { if (!all.includes(term)) return null; score += name.startsWith(term) ? 100 : name.includes(term) ? 60 : about.includes(term) ? 20 : 5; }
        return [score, item];
      }).filter(Boolean).sort((a,b) => b[0] - a[0] || text(nameOf(a[1])).localeCompare(text(nameOf(b[1]))) || (organization ? text(a[1].record_key || a[1].id).localeCompare(text(b[1].record_key || b[1].id)) : 0)).map(entry => entry[1]);
    }
    function byKey(items, key, order, title) {
      const map = new Map();
      items.forEach(item => map.set(key(item), [...(map.get(key(item)) || []), item]));
      const keys = order || [...map.keys()].sort((a,b) => map.get(b).length - map.get(a).length || text(a).localeCompare(text(b)));
      return keys.filter(value => map.has(value)).map(value => { const [label, note] = [].concat(title(value)); return {title:label,note,items:sorted(map.get(value))}; });
    }
    function byOwner(items) {
      const apps = items.filter(item => helperKind(item) === 'app'), tools = items.filter(item => helperKind(item) !== 'app');
      const owner = item => item.owner?.name || item.owner?.id || 'No owner given', counts = new Map();
      tools.forEach(item => counts.set(owner(item), (counts.get(owner(item)) || 0) + 1));
      const single = tools.filter(item => counts.get(owner(item)) === 1);
      return [...(apps.length ? [{title:'Apps',items:sorted(apps)}] : []),...byKey(tools.filter(item => counts.get(owner(item)) > 1), owner, null, value => [value,'owner project']),
        ...(single.length ? [{title:'One tool per owner',items:sorted(single),owners:true}] : [])];
    }
    function sections() {
      const items = listed(), filter = currentFilter(), label = (table, value) => table.find(entry => entry[0] === value).slice(1);
      if (state.q.trim()) { const hits = find(items, state.q); return [{title:hits.length === 1 ? '1 match' : `${hits.length} matches`,note:`in ${scopeLabel()}`,items:hits,search:true,tagged:state.group === 'all'}]; }
      if (state.group === 'helper') return byOwner(items);
      if (state.group === 'projects' && organization) return filter.value === 'all' ? [...spaces().map(n=>({title:n.label,items:sorted(items.filter(item=>ns(item)===n.id))})),{title:'Unassigned',items:sorted(items.filter(item=>ns(item)==='unassigned'))}] : [{title:filter.label,items:sorted(items)}];
      if (state.group === 'projects') return filter.value === 'all' ? byKey(items, ownerGroup, OWNERS.map(entry=>entry[0]), value => label(OWNERS,value)[0]) : [{title:filter.label,items:sorted(items)}];
      if (state.group === 'skills') return filter.value === 'all' ? byKey(items, skillGroup, SKILL_GROUPS.map(entry=>entry[0]), value => label(SKILL_GROUPS,value)[0]) : [{title:filter.label,items:sorted(items)}];
      if (state.group === 'unassigned') return byKey(items, scopeGroup, SCOPES.map(entry=>entry[0]), value => label(SCOPES,value));
      // Apps and tools are separate groups here too, so a card grid shows covers for apps only.
      const everything = [['apps','Helper apps'],['tools','Helper tools'],['projects',TAB.projects],['skills',TAB.skills],['unassigned',TAB.unassigned]];
      return byKey(items, item => homeTab(item) !== 'helper' ? homeTab(item) : helperKind(item) === 'app' ? 'apps' : 'tools', everything.map(entry=>entry[0]), value => label(everything,value)[0]);
    }

    function writeUrl() {
      if(suspended)return;
      const url = new URL(location.href);
      ['q','scope','kind','lifecycle','involvement','area','entry','group','filter'].forEach(key=>url.searchParams.delete(key));
      if(state.q)url.searchParams.set('q',state.q);
      if(state.group !== 'favourites')url.searchParams.set('group',state.group);
      if(state.filter !== 'all' && currentFilter()?.value === state.filter)url.searchParams.set('filter',state.filter);
      if(state.detail)url.searchParams.set('entry',state.detail);
      try { history.replaceState(null,'',url); } catch { /* Embedded previews may not own their URL. */ }
    }
    function change() { writeUrl(); renderChrome(); renderResults(); }
    function chooseGroup(value, keepQuery) {
      state.group=value;state.filter='all';menuOpen=false;
      if(!keepQuery){state.q='';search.value='';}
      selected=state.q.trim()?0:-1;options.onGroup?.(value);change();
      groups.querySelector('[aria-pressed=true]')?.focus();
    }
    function toggleMenu(open, focus = true) {
      menuOpen = open ?? !menuOpen;renderFilter();
      if(!focus)return;
      (menuOpen ? filterSlot.querySelector('[aria-selected=true]') || filterSlot.querySelector('[role=option]') : filterSlot.querySelector('button'))?.focus();
    }
    function menuKey(event) {
      const entries = Array.from(filterSlot.querySelectorAll('[role=option]:not([aria-disabled])')), index = entries.indexOf(document.activeElement);
      if(event.key==='Escape'){event.preventDefault();event.stopPropagation();toggleMenu(false);}
      else if(event.key==='Tab')toggleMenu(false,false);
      else if(['ArrowDown','ArrowUp','Home','End'].includes(event.key)){event.preventDefault();entries[event.key==='Home'?0:event.key==='End'?entries.length-1:(index+(event.key==='ArrowDown'?1:entries.length-1))%entries.length]?.focus();}
      else if(event.key==='Enter' || event.key===' '){event.preventDefault();document.activeElement?.click();}
    }
    function renderFilter() {
      const entries = filterOptions(state.group);
      filterSlot.hidden = !entries;
      if(!entries){menuOpen=false;filterSlot.replaceChildren();return;}
      const current = currentFilter();
      // Native replaceChildren stringifies null and arrays; spread a filtered list.
      filterSlot.replaceChildren(...[
        node('button',{type:'button',class:'dir-filter-button','aria-haspopup':'listbox','aria-expanded':menuOpen,'aria-label':`Filter ${TAB[state.group]}: ${current.label}`,'data-set':current.value!=='all',
          onclick:()=>toggleMenu(),onkeydown:event=>{if(event.key==='ArrowDown' && !menuOpen){event.preventDefault();toggleMenu(true);}}},node('span',{},current.label,node('small',{},current.count)),icon('chevron')),
        menuOpen ? node('ul',{class:'dir-menu',role:'listbox','aria-label':`Filter ${TAB[state.group]}`,onkeydown:menuKey},entries.map(entry=>entry.section
          ? node('li',{class:'dir-menu-section',role:'presentation'},entry.section)
          : entry.action ? node('li',{class:'dir-menu-action',role:'option',tabindex:'-1','aria-selected':'false',onclick:()=>{toggleMenu(false,false);entry.run();}},node('b',{},entry.action))
          : node('li',{role:'option',tabindex:'-1','aria-selected':entry.value===current.value,'aria-disabled':entry.count || organization && state.group==='projects' ? null:'true','data-value':entry.value,
              onclick:()=>{if(!entry.count && !(organization && state.group==='projects'))return;state.filter=entry.value;menuOpen=false;selected=state.q.trim()?0:-1;change();filterSlot.querySelector('button')?.focus();}},
              node('b',{},entry.label),node('small',{},entry.count),entry.hint?node('span',{},entry.hint):null))) : null].filter(Boolean));
    }
    function renderChrome() {
      const pinnedCount = pinnedItems().length;
      const count = tab => tab === 'favourites' ? pinnedCount : records.filter(item => inTab(item, tab)).length;
      groups.replaceChildren(...tabs.map(([value,label])=>node('button',{type:'button','aria-pressed':state.group===value,onclick:()=>chooseGroup(value)},node('span',{},label),node('small',{},count(value)))));
      renderFilter();
      search.placeholder=`Find in ${scopeLabel()}`;
      search.setAttribute('aria-label',`Search ${scopeLabel()}`);
      viewButton.hidden=state.group==='favourites';
      viewButton.setAttribute('aria-pressed',view==='cards');
      viewButton.setAttribute('aria-label',view==='cards'?'Switch to compact list':'Switch to card grid');
      viewButton.title=view==='cards'?'Compact list':'Card grid';
      viewButton.replaceChildren(icon(view==='cards'?'compact':'cards'));
    }

    const copyStates = new WeakMap();
    async function copy(value, button, label) {
      const held = copyStates.get(button);
      if (held) clearTimeout(held.timer);
      const original = held ? held.original : label.textContent;
      const run = { original, timer: null };
      copyStates.set(button, run);
      delete button.dataset.failed;
      let ok = false;
      try { await (options.onCopyCommand ? options.onCopyCommand(value) : navigator.clipboard.writeText(value)); ok = true; }
      catch { ok = false; }
      if (copyStates.get(button) !== run) return;
      if (ok) {
        label.textContent = 'Copied';
        delete button.dataset.failed;
      } else {
        label.textContent = 'Copy failed';
        button.dataset.failed = 'true';
      }
      button.dataset.done='true';
      run.timer = setTimeout(()=>{
        if (copyStates.get(button) !== run) return;
        copyStates.delete(button);
        if(button.isConnected){label.textContent=original;delete button.dataset.done;delete button.dataset.failed;}
      },1400);
    }
    /* The address and its state first, one arrow last, which says Open. A start command is never hidden behind an address. */
    const openWord = () => [icon('open'),node('span',{class:'dir-sr'},'Open')];
    const addressState = action => endpointState(action.endpoint, connection.state!=='connected', Date.now());
    function primaryOf(item) {
      const action = launchOf(item);
      // A declared address that does not answer: the start command is what helps now.
      return action?.type === 'open' && addressState(action) === 'unreachable' ? commandOf(item) || action : action;
    }
    function copyButton(item, entry, extra) {
      const label = node('b',{},'Copy');
      const button = node('button',{type:'button',class:'dir-go','data-type':'copy',...extra,'aria-label':`Copy ${entry.title.toLocaleLowerCase()} for ${nameOf(item)}`,title:entry.text,onclick:()=>copy(entry.text,button,label)},node('code',{},entry.target),label);
      return button;
    }
    function commandIcon(item, entry) {
      const label = node('span',{class:'dir-sr'},'Copy');
      const button = node('button',{type:'button',class:'dir-cmd','aria-label':`Copy ${entry.title.toLocaleLowerCase()} for ${nameOf(item)}`,title:`Copy: ${entry.text}`,onclick:()=>copy(entry.text,button,label)},icon('copy'),label);
      return button;
    }
    // Each launch control remembers the action it performs, so a host is told what was rendered, not what was declared.
    const performs = new WeakMap();
    const performing = (element, action) => { performs.set(element, action); return element; };
    function go(item) {
      const action = launchOf(item);
      if(!action)return node('button',{type:'button',class:'dir-go','data-type':'none','aria-label':`Details for ${nameOf(item)}`,onclick:event=>openDetail(keyOf(item),true,event.currentTarget)},'Details');
      if(action.type!=='open')return performing(copyButton(item, action), action);
      const state = addressState(action), command = commandOf(item);
      if(state==='unreachable' && command)return performing(copyButton(item, command, {'data-state':state}), command);
      return [performing(node('a',{class:'dir-go','data-type':'open','data-state':state,href:action.url,target:'_blank',rel:'noopener noreferrer','aria-label':`Open ${nameOf(item)}`,title:`${action.url} · ${STATES[state]}`},node('span',{class:'dir-dot','aria-hidden':'true'}),node('code',{},action.target),node('b',{},openWord())), action),
        command ? performing(commandIcon(item, command), command) : null];
    }
    function pin(item) {
      if(!unambiguous(item))return null;
      if(!options.onPin)return item.pinned?node('span',{class:'dir-pin','aria-label':'Favourite'},'★'):null;
      return node('button',{type:'button',class:'dir-pin','aria-pressed':Boolean(item.pinned),'aria-label':`${item.pinned?'Remove':'Add'} ${nameOf(item)} ${item.pinned?'from':'to'} favourites`,onclick:event=>{
        const next=!item.pinned, epoch=privacyEpoch, button=event.currentTarget;button.disabled=true;
        Promise.resolve().then(()=>options.onPin(item.id,next,keyOf(item))).then(()=>{if(destroyed || epoch!==privacyEpoch)return;item.pinned=next;renderChrome();renderResults();Array.from(grid.querySelectorAll('[data-entry-id]')).find(entry=>entry.dataset.entryId===keyOf(item))?.querySelector('.dir-pin')?.focus();}).catch(()=>{if(destroyed || epoch!==privacyEpoch)return;button.disabled=false;if(typeof options.onPinError==='function')options.onPinError('pin');else connectionEl.querySelector('.dir-status')?.replaceChildren('Favourite could not be saved. Try again.');});
      }},item.pinned?'★':'☆');
    }
    /* A host may place one node of its own in a row, a card and the details (options.local). The renderer asks for it
       on every build, attaches what it gets and never looks inside; without the option nothing changes. The third
       argument lists the launch controls the renderer actually drew there, each with a copy of the action it performs
       (never the record itself), so the host may hide a control whose destination its own node offers. The first is the
       primary one (primary and node name it again); a separate command beside it is listed on its own. container holds
       them; asWebsite(on) shows a primary Open as a quiet Website link and back; openDetails opens the details. A host
       that takes two arguments is served as before. */
    const actionCopy = action => Object.freeze({type:action.type,title:action.title,url:action.url || '',text:action.text || '',
      endpoint:action.endpoint ? Object.freeze({...action.endpoint}) : null,command:action.command ? Object.freeze({...action.command}) : null});
    function website(element, item, action, on) {
      if(!(element instanceof HTMLAnchorElement) || !element.classList.contains('dir-go') || element.hasAttribute('data-site')===Boolean(on))return;
      element.toggleAttribute('data-site',Boolean(on));
      element.querySelector('b').replaceChildren(...(on?['Website']:openWord()));
      element.setAttribute('aria-label',on?`Website of ${nameOf(item)}: ${action.target}`:`Open ${nameOf(item)}`);
    }
    function hostSlot(item, place, container, drawn) {
      if(typeof options.local !== 'function' || projectGroup(item)?.main === null)return null;
      const controls = Object.freeze(drawn.map(([element, action]) => Object.freeze({action:actionCopy(action),node:element})));
      const lead = drawn[0];
      const context = Object.freeze({controls,primary:controls[0]?.action ?? null,node:controls[0]?.node ?? null,container:container || null,
        asWebsite:on => { if(lead && place!=='detail')website(lead[0], item, lead[1], on); },
        openDetails:place==='detail' ? null : () => openDetail(keyOf(item))});
      try { const slot = options.local(item, place, context); return slot instanceof Node ? slot : null; } catch { return null; }
    }
    const drawnIn = container => Array.from(container.children).filter(element => performs.has(element)).map(element => [element, performs.get(element)]);
    const flag = item => !unambiguous(item) ? 'Duplicate ID' : item.provenance?.stale ? 'Details may be stale' : list(item.provenance?.errors).length ? 'Project files need review' : '';
    const title = item => node('button',{type:'button',class:'dir-title',title:`Details for ${nameOf(item)}`,onclick:event=>openDetail(keyOf(item),true,event.currentTarget)},nameOf(item));
    const purpose = (item, tag) => node(tag,{class:'dir-purpose','data-missing':description(item)?null:'true'},description(item) || 'No description');
    function row(item, section) {
      const act = node('span',{class:'dir-act'},go(item));
      return node('li',{class:'dir-row','data-entry-id':keyOf(item),'data-nav':'','aria-label':nameOf(item)},node('span',{class:'dir-pin-cell'},pin(item)),title(item),purpose(item,'span'),
        node('span',{class:'dir-meta'},flag(item)?node('span',{class:'dir-flag'},flag(item)):null,section.tagged?node('span',{},TAB[homeTab(item)]):null,
          (section.owners || section.search) && item.owner?node('span',{},item.owner.name || item.owner.id):null,node('span',{class:'dir-kind'},kindLabel(item))),
        act,hostSlot(item,'row',act,drawnIn(act)));
    }
    /* Favourites reorder by dragging the card itself; Option+Arrow moves a focused card. The host persists the order. */
    let dragging = null;
    const clearOver = () => grid.querySelectorAll('[data-over]').forEach(element => element.removeAttribute('data-over'));
    function sortable(item, favourites = pinnedItems()) {
      if(!options.onReorder || favourites.length < 2)return {};
      const key = keyOf(item);
      return {draggable:'true',tabindex:'0','aria-roledescription':'sortable favourite',
        ondragstart:event=>{dragging=key;event.dataTransfer.effectAllowed='move';event.dataTransfer.setData('text/plain',key);event.currentTarget.setAttribute('data-dragging','');},
        ondragend:event=>{dragging=null;event.currentTarget.removeAttribute('data-dragging');clearOver();},
        ondragover:event=>{if(!dragging || dragging===key)return;event.preventDefault();event.dataTransfer.dropEffect='move';const rect=event.currentTarget.getBoundingClientRect();clearOver();event.currentTarget.setAttribute('data-over',event.clientX < rect.left + rect.width/2 ? 'before' : 'after');},
        ondrop:event=>{if(!dragging || dragging===key)return;event.preventDefault();const before=event.currentTarget.getAttribute('data-over')==='before';clearOver();const items=pinnedItems(),from=items.find(entry=>keyOf(entry)===dragging);dragging=null;if(!from)return;const next=items.filter(entry=>entry!==from);next.splice(next.indexOf(item)+(before?0:1),0,from);reorder(next,from);},
        onkeydown:event=>{if(event.target!==event.currentTarget || !event.altKey)return;const step=['ArrowLeft','ArrowUp'].includes(event.key)?-1:['ArrowRight','ArrowDown'].includes(event.key)?1:0;if(!step)return;event.preventDefault();event.stopPropagation();const items=pinnedItems(),index=items.indexOf(item),target=index+step;if(target<0 || target>=items.length)return;const next=[...items];[next[index],next[target]]=[next[target],next[index]];reorder(next,item);}};
    }
    function reorder(next, focus) {
      const epoch = privacyEpoch;
      Promise.resolve().then(()=>options.onReorder(next.map(entry=>entry.id))).then(()=>{
        if(destroyed || epoch!==privacyEpoch)return;
        next.forEach((entry,index)=>{entry.pin_order=index;});
        renderChrome();renderResults();
        grid.querySelector(`[data-entry-id="${CSS.escape(keyOf(focus))}"]`)?.focus();
      }).catch(()=>{if(destroyed || epoch!==privacyEpoch)return;if(typeof options.onPinError==='function')options.onPinError('reorder');else connectionEl.querySelector('.dir-status')?.replaceChildren('Favourite order could not be saved. Try again.');});
    }
    function card(item, index, kind, favourites = null) {
      const pinned = kind === 'favourite' ? (favourites ?? pinnedItems()) : null;
      const order = pinned ? pinned.indexOf(item) : -1;
      const lazy = kind === 'cover' && hostCover(item);
      const image = lazy || kind === 'cover' && staticCover(item);
      // Without a thumbnail the title is the cover, so it is not repeated below.
      const cover = kind !== 'cover' ? null : lazy
        ? node('div',{class:'dir-cover','data-loading':'true'},node('img',{alt:'',width:'640',height:'400'}))
        : image
        ? node('div',{class:'dir-cover'},node('img',{src:image,alt:'',loading:index<4?'eager':'lazy',width:'640',height:'400',onerror:event=>event.target.remove()}))
        : node('div',{class:'dir-cover','data-titled':'true'},title(item),pin(item));
      const element = cardBody(item, index, kind, order, cover, image, pinned);
      if(lazy)watchCover(element, item, index);
      return element;
    }
    /* A host that loads covers itself is asked once a card comes within one viewport. A result is attached only to the
       list it was asked for; anything later is handed straight back, and a cover that does not load becomes the title. */
    function watchCover(element, item, index) {
      const run = coverRun, key = coverKey(item);
      const titled = () => { if(run!==coverRun || destroyed)return;coverMissing.add(key);if(element.isConnected)element.replaceWith(card(item,index,'cover'));paintSelection(); };
      const ask = () => {
        Promise.resolve().then(()=>options.loadCover(item.cover.file,item.cover.captured_at || '')).then(result=>{
          const handle = typeof result === 'string' ? {url:result} : result, url = handle?.url && safeUrl(handle.url,true,options.trustedImages);
          if(run!==coverRun || destroyed || !element.isConnected || !url){ try { handle?.release?.(); } catch { /* See releaseCovers. */ } if(!url)titled();return; }
          const img = element.querySelector('.dir-cover img');
          coverHandles.push(handle);
          img.addEventListener('error',()=>{const at=coverHandles.indexOf(handle);if(at>-1){coverHandles.splice(at,1);try { handle.release?.(); } catch { /* See releaseCovers. */ }}titled();});
          img.src=url;element.querySelector('.dir-cover').removeAttribute('data-loading');
        }).catch(titled);
      };
      if(typeof IntersectionObserver !== 'function'){ask();return;}
      coverObserver ||= new IntersectionObserver(entries=>entries.forEach(entry=>{if(!entry.isIntersecting)return;coverObserver?.unobserve(entry.target);entry.target.dirAsk?.();}),{rootMargin:'100% 0px'});
      element.dirAsk=ask;coverObserver.observe(element);
    }
    function cardBody(item, index, kind, order, cover, image, favourites = null) {
      const actions = node('div',{class:'dir-card-actions'},go(item));
      return node('article',{class:'dir-card','data-entry-id':keyOf(item),'data-nav':'','aria-label':nameOf(item),'data-tool':isTool(item),...(order > -1 ? sortable(item, favourites) : {})},cover,node('div',{class:'dir-card-body'},
        cover && !image ? null : node('div',{class:'dir-card-title'},node('h3',{},title(item)),order > -1 && order < 9 ? node('kbd',{title:`Option+${order+1} launches this favourite`},`⌥${order+1}`) : null,pin(item)),
        purpose(item,'p'),
        kind === 'favourite' ? null : node('div',{class:'dir-tags'},node('span',{class:'dir-kind'},kindLabel(item)),item.owner?node('span',{},item.owner.name || item.owner.id):null,flag(item)?node('span',{class:'dir-flag'},flag(item)):null),
        hostSlot(item,'card',actions,drawnIn(actions)),
        actions));
    }
    function section(entry) {
      const covers = entry.items.some(item => hostCover(item) || staticCover(item));
      return node('section',{class:'dir-section'},node('h2',{},entry.title,entry.search?null:node('small',{},entry.items.length),entry.note?node('em',{},entry.note):null),
        view==='cards' ? node('div',{class:'dir-grid'},entry.items.map((item,index)=>card(item,index,covers?'cover':'plain'))) : node('ul',{class:'dir-rows'},entry.items.map(item=>row(item,entry))));
    }
    const navs = () => Array.from(grid.querySelectorAll('[data-nav]'));
    function paintSelection(scroll) {
      const entries = navs();
      if(selected >= entries.length)selected = entries.length - 1;
      entries.forEach((entry,index)=>{
        entry.toggleAttribute('data-selected',index===selected);
      });
      const active = selected >= 0 ? entries[selected] : null;
      if(scroll && active)active.scrollIntoView({block:'nearest'});
      return active;
    }
    function empty(heading, body, label, action) { return node('div',{class:'dir-empty'},node('h2',{},heading),body?node('p',{},body):null,label?node('button',{type:'button',onclick:action},label):null); }
    function renderResults() {
      const query = state.q.trim(), favourites = pinnedItems(), searchAll = () => chooseGroup('all', true);
      let shown = 0;
      releaseCovers();
      const custom = !snapshot && options.unavailable?.(connection);
      if(custom){grid.replaceChildren(empty(custom.heading,custom.body,options.onRefresh?custom.label:null,()=>options.onRefresh?.()));}
      else if(!snapshot || !records.length){
        const unpaired = connection.state==='unpaired';
        grid.replaceChildren(!snapshot
          ? empty(unpaired?'No project list connected yet':'Project list unavailable',unpaired?'Connect a project list to see your projects and tools. A saved copy stays available when its source is stopped.':'The project list could not be loaded, and there is no saved copy. Try again once its source is running.',unpaired&&options.onPair?'Connect project list':'Retry',unpaired&&options.onPair?()=>options.onPair():()=>options.onRefresh?.())
          : empty('No projects yet','Refresh after adding a project to one of your folders.','Retry',()=>options.onRefresh?.()));
      }
      else if(currentFilter()?.missing){
        grid.replaceChildren(empty('This group filter is unavailable','The group in this filter no longer exists. Choose All projects to reset the filter.','All projects',()=>{state.filter='all';change();}));
      }
      else if(state.group==='favourites'){
        const items = query ? find(favourites, query) : favourites;shown = items.length;
        grid.replaceChildren(items.length ? node('section',{class:'dir-section dir-favourites'},options.onReorder && !query && items.length > 1 ? node('p',{class:'dir-order-hint'},'Drag a card or use Option+Arrow to reorder. Option+1 to Option+9 follow this order.') : null,node('div',{class:'dir-grid'},items.map((item,index)=>card(item,index,'favourite',favourites))))
          : query ? empty(`No favourite matches “${query}”.`,null,'Search all',searchAll) : empty('No favourites yet','Select the star on a project or tool to keep it here.','Show all',()=>chooseGroup('all')));
      }
      else {
        // Favourites above a list follow the tab's filter, like the list itself.
        const parts = sections().filter(entry => entry.items.length || organization && state.group==='projects' && !query), here = new Set(listed()), mine = query ? [] : favourites.filter(item => here.has(item));
        const outside = query && state.group !== 'all' ? find(records.filter(item => !here.has(item)), query).length : 0;
        const more = outside ? node('p',{class:'dir-more'},`${outside} more ${outside===1?'match':'matches'} outside ${scopeLabel()}. `,node('button',{type:'button',onclick:searchAll},'Search all')) : null;
        shown = parts.reduce((total,entry)=>total+entry.items.length,0);
        grid.replaceChildren(...[
          mine.length ? node('section',{class:'dir-section dir-favourites'},node('h2',{},state.group==='all'?'Favourites':`Favourites in ${scopeLabel()}`,node('small',{},mine.length)),node('div',{class:'dir-grid'},mine.map((item,index)=>card(item,index,'favourite',favourites)))) : null,
          ...(parts.length ? parts.map(section) : [empty(query?`Nothing in ${scopeLabel()} matches “${query}”.`:'Nothing here yet.',null)]),more].filter(Boolean));
      }
      resultCount.textContent=`${shown} of ${records.length} entries`;
      paintSelection();
    }

    function clearDetail() {
      state.detail='';
      detailPending=false;
      // Erase synchronously: close events may run after a cross-tab cache clear.
      dialog.replaceChildren();
      if(dialog.open)dialog.close();
      syncTicker();
      writeUrl();
    }
    function folderDetails(group, explained) {
      if(!group || isTool(group.item))return null;
      const select = node('select',{'aria-label':'Main project folder'},node('option',{value:''},'Choose a main folder'),group.members.map(member=>node('option',{value:keyOf(member)},member.repository || member.name)));
      select.value=group.main ? keyOf(group.main) : '';
      const status=node('p',{role:'status'},organization?.mainNotice?.(group.id) || '');
      const save=node('button',{type:'submit'},'Use as main folder');
      const available=typeof organization?.selectMain==='function' && organization.canSelectMain?.();
      select.disabled=save.disabled=!available;
      const form=node('form',{class:'setup-stack',onsubmit:async event=>{
        event.preventDefault();
        const item=group.members.find(member=>keyOf(member)===select.value);
        if(!item || !available)return;
        const epoch=privacyEpoch;detailPending=true;select.disabled=save.disabled=true;status.textContent='Saving main folder…';
        try { await organization.selectMain(item); if(epoch!==privacyEpoch || destroyed)return;status.textContent='Main folder saved.'; }
        catch(error) { if(epoch!==privacyEpoch || destroyed)return;status.textContent=error.message || 'The choice was not confirmed. Reload settings and retry.';select.disabled=save.disabled=false; }
        finally { if(epoch===privacyEpoch)detailPending=false; }
      }},node('label',{class:'setup-field'},node('span',{},'Main project folder'),select),save,status);
      return node('section',{class:'dir-project-folders'},node('h3',{},'Project folders'),
        group.reason ? node('p',{},group.reason) : node('p',{},'Only the main folder appears in the project list.'),
        node('ul',{},group.folders.map(folder=>node('li',{},node('code',{},folder.path),folder.path===group.main?.repository ? ' (main)' : '',folder.available===false ? ' (unavailable)' : '',folder.branch ? ` · ${folder.branch}` : ''))),
        ...group.members.map(member=>node('div',{},node('p',{},`${member.name}: ${member.repository || 'Folder not recorded'}`),
          ...list(member.provenance?.warnings).map(warning=>node('p',{},warning)),...list(member.provenance?.errors).map(error=>node('p',{},error)))),
        form,!available && !explained ? node('p',{},'Open Work settings and confirm the source of the project list before you change the main folder.') : null);
    }
    function openDetail(id, remember = true, invoking = null) {
      const group = projectGroups.find(g=>`aid-project:${g.id}`===id || keyOf(g.item)===id || g.members.some(member=>keyOf(member)===id));
      const item = group?.item || records.find(p=>keyOf(p)===id); if(!item){clearDetail();return;}
      if(remember){
        const origin = invoking || document.activeElement;
        previousFocus = origin && origin !== document.body && origin !== document.documentElement ? origin : null;
        previousEntryId = origin?.closest?.('[data-entry-id]')?.dataset.entryId || keyOf(item);
        previousProjectId = group?.id || item.id || '';
      }
      state.detail=group?.id ? `aid-project:${group.id}` : id;writeUrl();
      const capabilities = list(item.capabilities).map(capability => {
        if (typeof capability === 'string') return capability;
        if (Array.isArray(capability)) return capability.filter(value => typeof value === 'string').join(' ');
        const label = [capability.name, capability.summary, capability.id].find(value => typeof value === 'string' && value);
        return label ? `${label} (${typeof capability.state === 'string' && capability.state || 'unknown'})` : '';
      }).filter(Boolean);
      const actions = actionsOf(item), first = actions.find(action => action.type !== 'info');
      let main = null;
      const organizationSource = item.organization_basis==='user'?'Selected by you':item.organization_basis==='source'?'From project files':'Not specified';
      const where = organization && !isTool(item) ? `Projects › ${nsLabel(ns(item))}` : homeTab(item)==='projects' ? `Projects › ${OWNERS.find(entry=>entry[0]===ownerGroup(item))[1]}` : TAB[homeTab(item)];
      const facts = [...(organization && !isTool(item) ? [['Original name',item.name],['Folder',organization.checkout?.(item) || item.repository || 'Unknown'],['Group',nsLabel(ns(item))],['Collection',item.collection || 'Not specified']] : []),['Kind',kindLabel(item)],['Listed in',where],['Collection set by',item.collection_basis==='user'?'Selected by you':item.collection_basis==='source'?'From project files':item.collection_basis==='declared-kind'?'Type of tool':'Not specified'],
        ['Scope',item.customer ? `${item.scope || 'unknown'} / ${item.customer}`:item.scope || 'unknown'],['Work areas',list(item.work_areas).join(', ') || 'Not specified'],
        [isTool(item)?'Owner involvement':'Involvement',options.involvementLabels?.[item.involvement] || item.involvement || 'Not specified'],['Lifecycle',item.lifecycle || 'Not specified'],
        ['Repository',item.repository || 'Not specified'],['Entry document',item.entry_document || 'Not specified'],
        ['Thumbnail',(options.loadCover ? item.cover?.file : item.cover?.url) ? `${item.cover.source || 'Selected local image'}. Captured: ${date(item.cover.captured_at)}` : 'None. The title is shown instead.']];
      if(group?.main === null)facts.splice(0,facts.length,['Project ID',group.id],['Main folder','Not selected']);
      const block = action => {
        if(action.type==='info')return node('section',{class:'dir-instructions'},node('h3',{},action.title),node('pre',{},node('code',{},action.target)),node('small',{},'Not something to start by hand.'));
        const main = action === first ? 'true' : null;
        if(action.type==='open'){
          const entry = action.endpoint, current = endpointState(entry,connection.state!=='connected',Date.now());
          return node('section',{class:'dir-endpoints'},node('h3',{},action.title),node('div',{class:'dir-command-line'},node('pre',{},node('code',{},action.url)),
            node('a',{class:'dir-mini','data-main':main,href:action.url,target:'_blank',rel:'noopener noreferrer','aria-label':`Open ${entry.label || 'address'}`},'Open')),
            node('small',{},node('span',{class:'dir-state','data-state':current,'data-raw-state':entry.state || 'unknown','data-expires':entry.expires_at || ''},STATES[current]),` ${entry.check || 'Check not described'}`));
        }
        const label = node('span',{},'Copy'), button = node('button',{type:'button',class:'dir-mini','data-main':main,onclick:()=>copy(action.text,button,label)},label);
        const command = action.command;
        return node('section',{class:action.command?'dir-command':'dir-instructions'},node('h3',{},action.title),node('div',{class:'dir-command-line'},node('pre',{},node('code',{},action.text)),button),
          command?.note || action.note ? node('small',{},command?.note || action.note) : null,
          command && (command.source || command.verified_at) ? node('small',{},[command.source,command.verified_at ? `Source read: ${date(command.verified_at)}` : ''].filter(Boolean).join('. ')) : null);
      };
      const editing = organization?.editProject && !isTool(item), noMain = group?.main === null, canEdit = editing && !noMain && organization.canEditProject(item);
      // Native replaceChildren stringifies null. Keep optional content inside the
      // null-safe node builder so every detail variant uses the same boundary.
      dialog.replaceChildren(node('div',{},
        node('div',{class:'dir-detail-head'},node('h2',{id:'dir-detail-title',tabindex:'-1'},nameOf(item)),
          node('div',{class:'dir-detail-controls'},
            editing ? node('button',{type:'button',disabled:canEdit ? null : '',onclick:event=>{if(!organization.canEditProject(item))return;const trigger=event.currentTarget;dialog.close();organization.editProject(item,trigger);}},'Edit group / name') : null,
            node('button',{type:'button',onclick:()=>dialog.close(),'aria-label':'Close details'},'Close'))),
        editing && !canEdit ? node('p',{class:'dir-declared'},organization.canSelectMain?.() ? noMain ? 'Choose the main folder below before you change the group or name.' : 'Groups and names cannot be changed right now. Open Work settings to see why.' : 'Open Work settings, choose a workspace folder and confirm the source of the project list before you change the group, name or main folder.') : null,
        node('p',{class:'dir-detail-purpose'},description(item) || 'No description'),
        item.short_description && item.purpose ? node('p',{class:'dir-declared'},`Purpose: ${item.purpose}`) : null,
        !unambiguous(item) ? node('p',{},'Another entry has the same ID. It can be a favourite only once each ID is unique.') : null,
        folderDetails(group,editing && !canEdit),
        list(item.provenance?.errors).length ? node('p',{},`Problem in the project files: ${item.provenance.errors.join('; ')}`) : null,
        actions.length ? actions.map(action=>{const section=block(action);if(action===first)main=section;return section;}) : node('section',{class:'dir-endpoints'},node('small',{},'Nothing to open or start is listed here: no address, command or skill.')),
        hostSlot(item,'detail',main,main ? [[main, first]] : []),
        isTool(item) ? node('section',{class:'dir-tool-detail'},node('dl',{class:'dir-detail-facts'},
          node('dt',{},'Owner'),node('dd',{},item.owner?.name || item.owner?.id || 'Not specified'),
          node('dt',{},'Use'),node('dd',{},toolUse(item))),
          node('small',{},item.owner ? 'Owner from the project list. ' : 'Owner not specified. ',organizationSource,item.organization_reason?`. ${item.organization_reason}`:'')) : null,
        node('section',{},node('dl',{class:'dir-detail-facts'},facts.map(([key,val])=>[node('dt',{},key),node('dd',{},val)]))),
        // A tool carries its owner's next action in the projection. That is the owner's status, not the tool's.
        isTool(item) || group?.main === null ? null : node('section',{},node('h3',{},'Recorded next step'),node('p',{},item.next_action || 'None recorded.'),item.pulse_stale ? node('p',{},'This next step is from a stale reading.') : null),
        capabilities.length ? node('section',{},node('h3',{},'Capabilities'),node('ul',{},capabilities.map(label=>node('li',{},label)))) : null,
        node('details',{class:'dir-disclosure'},node('summary',{},'Dates'),...list(item.endpoints).map(entry=>node('p',{},`${entry.label || 'Address'}: ${entry.check || 'Check not described'}. Checked: ${date(entry.checked_at)}`)),node('p',{},`Project details read: ${date(item.metadata_at || snapshot?.metadata_at)}. List saved: ${date(snapshot?.generated_at)}`),item.source_revision ? node('p',{},`Git revision: ${item.source_revision}`) : null,...Object.entries(item.evidence_dates || {}).map(([key,value])=>node('p',{},`${key.replaceAll('_',' ')}: ${date(value)}`)))));
      if(!dialog.open)dialog.showModal();
      syncTicker();
    }
    let dialogBackdropPress = false;
    const outsideRect = event => {
      const rect = dialog.getBoundingClientRect();
      return event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom;
    };
    dialog.addEventListener('mousedown',event=>{dialogBackdropPress = event.target === dialog && outsideRect(event);});
    dialog.addEventListener('click',event=>{
      const pressed = dialogBackdropPress; dialogBackdropPress = false;
      if(event.detail > 0 && pressed && event.target === dialog && outsideRect(event) && !detailPending)dialog.close();
    });
    dialog.addEventListener('cancel',event=>{if(detailPending)event.preventDefault();});
    dialog.addEventListener('keydown',event=>{
      if(event.key!=='Tab')return;
      const controls = Array.from(dialog.querySelectorAll('button, a[href], input, select, textarea, summary, [tabindex]'))
        .filter(n => !n.disabled && n.tabIndex >= 0 && n.offsetParent !== null);
      const first = controls[0], last = controls.at(-1);
      if(first && ((event.shiftKey && (document.activeElement === first || document.activeElement === dialog)) || (!event.shiftKey && (document.activeElement === last || document.activeElement === dialog)))){
        event.preventDefault();(event.shiftKey ? last : first).focus();
      }
    });
    dialog.addEventListener('close',()=>{
      if(dialog.open)return;
      syncTicker();
      state.detail='';detailPending=false;writeUrl();dialog.replaceChildren();
      if(previousFocus?.isConnected)previousFocus.focus();
      else if(previousEntryId || previousProjectId){
        const entries = Array.from(grid.querySelectorAll('[data-entry-id]'));
        let entry = previousEntryId ? entries.find(e => e.dataset.entryId === previousEntryId) : null;
        if(!entry && previousProjectId){
          const targetItem = projectGroups.find(g => g.id === previousProjectId)?.item || records.find(r => r.id === previousProjectId);
          if(targetItem)entry = entries.find(e => e.dataset.entryId === keyOf(targetItem));
        }
        (entry?.querySelector('.dir-title') || entry)?.focus();
      }
    });

    // Explicit cache/grant revocation, not a transient service outage. Hosts also
    // clear their persisted snapshot and preferences. Theme is intentionally kept.
    function resetPrivacy() {
      if(destroyed)return;
      privacyEpoch++;snapshot=null;rawRecords=[];projectGroups=[];groupsByItem.clear();identityCounts.clear();records=[];connection={state:'unpaired'};previousFocus=null;previousEntryId='';previousProjectId='';detailPending=false;selected=-1;menuOpen=false;coverMissing.clear();
      Object.assign(state,{group:'favourites',filter:'all',q:'',detail:''});
      search.value='';search.defaultValue='';
      clearDetail();renderChrome();renderConnection();renderResults();
    }
    function renderConnection(){
      const offline=connection.state!=='connected';
      const failed=snapshot?.last_attempt?.success===false;
      const warnings=list(snapshot?.warnings);
      const errors=list(snapshot?.last_attempt?.errors);
      const notices=[...new Set([...warnings,...(failed?errors:[])])];
      const wasOpen=Boolean(connectionEl.querySelector('details')?.open);
      connectionEl.dataset.offline=text(Boolean(snapshot) && (offline || failed));
      const age=snapshot?.generated_at?`Project details read: ${date(snapshot.metadata_at)}. List saved: ${date(snapshot.generated_at)}.`:'';
      const service=offline?'Saved project list. Address states may be stale.':`Project list updated ${clock(snapshot?.metadata_at)}`;
      const failure=failed?` The update at ${date(snapshot.last_attempt.attempted_at)} failed. Showing the last good list.`:'';
      connectionEl.replaceChildren(node('span',{class:'dir-status'},snapshot?`${service}${failure}`:connection.state==='unpaired'?'No project list connected.':'No saved project list.'),...(connection.message && (offline || failed)?[node('span',{},connection.message)]:[]),
        ...((notices.length || age || connection.message)?[node('details',{...(wasOpen?{open:''}:{})},node('summary',{},notices.length?`${notices.length} ${notices.length===1?'notice':'notices'}`:'Update details'),node('div',{},age?node('p',{},age):null,connection.message && !offline && !failed?node('p',{},connection.message):null,notices.length?node('p',{},'These are about the project list, not about the projects themselves.'):null,node('ul',{},notices.map(message=>node('li',{},NOTICES[message] || message)))))]:[]),
        ...(options.onRefresh?[node('button',{type:'button',onclick:()=>options.onRefresh()},options.refreshLabel || 'Refresh')]:[]));
    }
    function onKey(event) {
      // Another handler's key, and any open dialog of the page around this view, are not this view's.
      if(destroyed || suspended || event.defaultPrevented || dialog.open || menuOpen || document.querySelector('dialog[open]'))return;
      const target = event.target, free = target === document.body || target === document.documentElement, typing = target === search;
      if(!free && !shell.contains(target))return;
      if(event.altKey && /^Digit[1-9]$/.test(event.code)){
        const item = pinnedItems()[Number(event.code.slice(5)) - 1];
        if(!item)return;
        event.preventDefault();
        const entry = Array.from(grid.querySelectorAll('[data-entry-id]')).find(element=>element.dataset.entryId===keyOf(item))?.querySelector('.dir-go');
        const action = entry && performs.has(entry) ? performs.get(entry) : entry?.dataset.type==='none' ? null : primaryOf(item);
        if(hostLaunch(item, action))return;
        if(!action)openDetail(keyOf(item));
        else if(action.type==='open')global.open(action.url,'_blank','noopener,noreferrer');
        else if(entry)entry.click(); else Promise.resolve(options.onCopyCommand ? options.onCopyCommand(action.text) : navigator.clipboard.writeText(action.text)).catch(()=>{});
        return;
      }
      if(event.key==='/' && !event.metaKey && !event.ctrlKey && !event.altKey && !typing && !/^(INPUT|SELECT|TEXTAREA)$/.test(target.tagName)){event.preventDefault();search.focus();return;}
      if(event.key==='ArrowDown' || event.key==='ArrowUp'){
        const entries = navs(), count = entries.length;
        if(!count || !(typing || free || target.closest('[data-nav]')))return;
        event.preventDefault();
        const currentNav = !typing ? target.closest('[data-nav]') : null;
        const base = currentNav ? entries.indexOf(currentNav) : selected;
        selected = event.key==='ArrowDown' ? Math.min(count-1,base+1) : Math.max(0,base-1);
        const active = paintSelection(true);
        if(active){if(!active.hasAttribute('tabindex'))active.setAttribute('tabindex','-1');active.focus({preventScroll:true});}
        return;
      }
      if(event.key==='Enter' && (typing || free || target.matches('[data-nav]'))){
        const entries = navs();
        const entry = target.matches('[data-nav]') ? target : entries[selected];
        if(!entry)return;
        if(target.matches('[data-nav]')){selected = entries.indexOf(entry);paintSelection(false);}
        event.preventDefault();
        if(event.shiftKey){openDetail(entry.dataset.entryId);return;}
        const control = entry.querySelector('.dir-go'), item = records.find(p=>keyOf(p)===entry.dataset.entryId);
        if(item && hostLaunch(item, control && performs.has(control) ? performs.get(control) : null))return;
        control?.click();
      }
    }
    /* Enter and Option+digit ask the host first (options.launch) with the entry and a copy of the action its primary
       control performs. A host that answers true took the press: it opened its own destination, the details or nothing,
       and the renderer launches nothing. Any other answer, or no host, leaves the launch as before. A host that throws
       took it too, so a press never reaches a control the host may have put aside. */
    function hostLaunch(item, action) {
      if(typeof options.launch !== 'function')return false;
      if(projectGroup(item)?.main === null){openDetail(keyOf(item));return true;}
      try { return options.launch(item, action ? actionCopy(action) : null, Object.freeze({openDetails:() => openDetail(keyOf(item))})) === true; } catch { return true; }
    }
    const onOutside = event => { if(menuOpen && !filterSlot.contains(event.target))toggleMenu(false,false); };
    const tick = () => {if(!document.hidden && dialog.open){dialog.querySelectorAll('[data-raw-state]').forEach(el=>{const next=endpointState({state:el.dataset.rawState,expires_at:el.dataset.expires},connection.state!=='connected',Date.now());el.dataset.state=next;el.textContent=STATES[next];});}};
    /* One listener pair while the view is live, and one ticker only while the details dialog is open. A host that shows
       other areas suspends the view: no key or pointer reaches it, its details close and its URL parameters leave the address until it resumes. */
    let listening = false;
    function syncTicker() {
      const want = listening && dialog.open;
      if(want && timer === null)timer = setInterval(tick, 1000);
      else if(!want && timer !== null){clearInterval(timer);timer = null;}
    }
    function listen(on) {
      if(on === listening)return;
      listening = on;
      document[on?'addEventListener':'removeEventListener']('keydown',onKey);
      document[on?'addEventListener':'removeEventListener']('pointerdown',onOutside);
      syncTicker();
    }
    const URL_KEYS = ['q','scope','kind','lifecycle','involvement','area','entry','group','filter'];
    function closeDetails() { if(destroyed)return;if(menuOpen)toggleMenu(false,false);if(dialog.open || state.detail)clearDetail(); }
    function suspend() {
      if(destroyed || suspended)return;
      closeDetails();suspended=true;listen(false);
      const url = new URL(location.href);URL_KEYS.forEach(key=>url.searchParams.delete(key));
      try { history.replaceState(null,'',url); } catch { /* Embedded previews may not own their URL. */ }
    }
    function resume() { if(destroyed || !suspended)return;suspended=false;listen(true);writeUrl();tick(); }
    listen(true);

    function openEntry(id) {
      if(destroyed || suspended)return false;
      const group = projectGroups.find(g=>`aid-project:${g.id}`===id || keyOf(g.item)===id || g.members.some(member=>keyOf(member)===id));
      const item = group?.item || records.find(p=>keyOf(p)===id);
      if(!item)return false;
      openDetail(id, true);
      return dialog.open;
    }
    const themeSelect=node('select',{'aria-label':'Colour theme',onchange:event=>{theme=event.target.value;shell.dataset.theme=theme;if(!options.embedded)document.documentElement.dataset.theme=theme;options.onTheme?.(theme);}},['system','light','dark'].map(v=>node('option',{value:v,...(theme===v?{selected:''}:{})},v[0].toUpperCase()+v.slice(1))));
    shell.append(node('header',{class:'dir-mast'},node('div',{class:'dir-brand'},'AID',node('span',{},'Work')),node('div',{class:'dir-tools'},options.onUnpair?node('button',{type:'button',onclick:()=>options.onUnpair()},'Disconnect and clear'):null,options.hideTheme?null:themeSelect)),
      node(options.embedded ? 'div' : 'main',options.embedded ? {class:'dir-main'} : {},node('div',{class:'dir-intro'},options.hideTitle?null:node('h1',{},options.title || 'Projects'),connectionEl),
        /* A host with its own toolbar row asks for inlineToolbar: tabs first, then the search and filter that depend on
           them, in one .dir-toolbar and without the key hints. The keys themselves are unchanged. */
        ...(options.inlineToolbar
          ? [node('div',{class:'dir-toolbar'},node('div',{class:'dir-tabrow'},groups,viewButton),node('div',{class:'dir-find'},search,filterSlot))]
          : [node('div',{class:'dir-find'},search,node('span',{class:'dir-hints','aria-hidden':'true'},node('span',{},node('kbd',{},'↵'),'launch'),node('span',{},node('kbd',{},'⇧↵'),'details')),filterSlot),
             node('div',{class:'dir-tabrow'},groups,viewButton)]),resultCount,grid),dialog);
    if(options.embedded)shell.querySelector('.dir-mast').remove();
    root.replaceChildren(shell);shell.dataset.theme=theme;if(!options.embedded)document.documentElement.dataset.theme=theme;
    renderChrome();renderConnection();renderResults();if(state.detail)openDetail(state.detail,false);
    return {resetPrivacy,suspend,resume,closeDetails,openEntry,get detailsOpen(){return dialog.open;},get detailsPending(){return detailPending;},update(next,nextConnection){if(destroyed)return;coverMissing.clear();snapshot=next;rawRecords=list(next?.projects);groupRecords();connection=nextConnection || {state:next?'connected':'error'};if(state.detail && !records.some(item=>keyOf(item)===state.detail) && !projectGroups.some(group=>`aid-project:${group.id}`===state.detail || group.members.some(member=>keyOf(member)===state.detail)))clearDetail();renderChrome();renderConnection();renderResults();if(dialog.open && state.detail)openDetail(state.detail,false);else dialog.replaceChildren();},destroy(){if(destroyed)return;releaseCovers();destroyed=true;listen(false);root.replaceChildren();}};
  }
  global.Directory=Object.freeze({mount,endpointState});
})(window);
