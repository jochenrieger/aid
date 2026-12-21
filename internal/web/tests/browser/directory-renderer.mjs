// Browser-level regressions of the shared launcher renderer, synthetic data only; no server and no saved state.
// Moved from Tower with the renderer. The first part is Tower's suite unchanged; the second covers what a host
// such as AID's Work area may opt into: suspension, its own covers, a hidden title and its own unavailable text.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

const asset = name => readFile(new URL(`../../static/${name}`, import.meta.url), 'utf8');
export async function rendererChecks(browser) {
  const page = await browser.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(String(error)));
  await page.route('https://directory.invalid/**', route=>route.fulfill({contentType:'text/html',body:'<div id="directory"></div>'}));
  await page.goto('https://directory.invalid/');
  await page.addStyleTag({content:await asset('directory.css')});
  await page.addScriptTag({content:await asset('directory.js')});
  const result = await page.evaluate(() => {
    const snapshot={generated_at:'2026-10-09T12:00:00Z',metadata_at:'2026-10-08T12:00:00Z',projects:[{id:'synthetic-private',record_key:'project:synthetic-private',name:'Synthetic private title',purpose:'Synthetic private details',scope:'personal',collection:'personal',pinned:true,endpoints:[]}]};
    snapshot.projects[0].capabilities = [['<img src=x>', {toString: null}], [], {name: 'Build'}];
    const view=Directory.mount(document.getElementById('directory'),{snapshot});
    const open=()=>document.querySelector('.dir-title').click();
    open();
    const dialog=document.querySelector('dialog');
    const initiallyOpen=dialog.open;
    const capabilityLabels=[...dialog.querySelectorAll('li')].map(item=>item.textContent);
    const safeCapabilities=capabilityLabels.includes('<img src=x>') && capabilityLabels.includes('Build (unknown)') &&
      !dialog.querySelector('img[src=x]') && !dialog.textContent.includes('undefined (unknown)');
    view.update(null,{state:'unpaired'});
    const unpairedClosed=!document.querySelector('dialog').open;
    const unpairedScrubbed=!document.body.textContent.includes('Synthetic private');
    view.update(snapshot,{state:'connected'});open();
    view.update({...snapshot,projects:[]},{state:'connected'});
    const deletionClosed=!document.querySelector('dialog').open;
    const deletionScrubbed=!document.body.textContent.includes('Synthetic private');
    view.update({...snapshot,last_attempt:{success:false,attempted_at:'2026-10-09T13:00:00Z',errors:['Synthetic root unavailable']},warnings:['Last refresh failed; snapshot retained.','2 stale record(s).']},{state:'connected'});
    const status=document.querySelector('.dir-connection').textContent;
    const cardsRemain=document.querySelectorAll('.dir-card').length===1;
    const metadataPreserved=status.includes(new Date(snapshot.metadata_at).toLocaleString(undefined,{dateStyle:'medium',timeStyle:'short'}));
    const failedVisible=/The update at .+ failed\. Showing the last good list/.test(status);
    const sourceDiagnostics=status.includes('Synthetic root unavailable')&&status.includes('2 stale record(s).');
    const connectedIndependent=status.includes('Project list updated');
    view.update({...snapshot,warnings:['1 unknown scope record(s).'],last_attempt:{success:true,attempted_at:'2026-10-09T14:00:00Z',errors:[]}},{state:'connected'});
    const recovered=!/The update at .+ failed|Showing the last good list/.test(document.querySelector('.dir-connection').textContent);
    const warningPreserved=document.querySelector('.dir-connection').textContent.includes('1 unknown scope record(s).');
    view.destroy();
    const privateSnapshot={...snapshot,projects:[{...snapshot.projects[0],work_areas:['Sensitive account'],pinned:true}]};
    const privateView=Directory.mount(document.getElementById('directory'),{snapshot:privateSnapshot,theme:'dark',defaultFilters:{q:'Synthetic private'}});
    document.querySelector('.dir-title').click();
    const privateUrlWritten=location.search.includes('Synthetic+private')&&location.search.includes('entry=')&&document.querySelector('dialog').textContent.includes('Sensitive account');
    privateView.resetPrivacy();
    const privateDomRemoved=!document.body.innerHTML.includes('Sensitive account')&&!document.body.innerHTML.includes('Synthetic private');
    const privateInputRemoved=document.querySelector('input[type=search]').value===''&&document.querySelector('input[type=search]').defaultValue==='';
    const privateUrlRemoved=['q','scope','kind','lifecycle','involvement','area','entry','group','filter'].every(key=>!new URL(location.href).searchParams.has(key));
    const privateDetailsRemoved=!document.querySelector('dialog').open&&document.querySelector('dialog').textContent==='';
    const privatePinsRemoved=document.querySelectorAll('.dir-pin').length===0;
    const privateDefaultsRemoved=document.querySelector('.dir-groups [aria-pressed=true]').textContent.startsWith('Favourites')&&document.querySelector('input[type=search]').placeholder==='Find in Favourites';
    const themeKept=document.documentElement.dataset.theme==='dark';
    privateView.resetPrivacy();
    privateView.update(privateSnapshot,{state:'offline'});
    const laterSnapshotUsable=document.querySelectorAll('.dir-card').length===1&&document.querySelector('input[type=search]').value==='';
    privateView.destroy();
    const cachedView=Directory.mount(document.getElementById('directory'),{snapshot:privateSnapshot,connection:{state:'unpaired'}});
    const coldCachedUnpairedUsable=document.querySelectorAll('.dir-card').length===1;
    cachedView.destroy();
    return {safeCapabilities,privateUrlWritten,privateDomRemoved,privateInputRemoved,privateUrlRemoved,privateDetailsRemoved,privatePinsRemoved,privateDefaultsRemoved,themeKept,laterSnapshotUsable,coldCachedUnpairedUsable,initiallyOpen,unpairedClosed,unpairedScrubbed,deletionClosed,deletionScrubbed,cardsRemain,metadataPreserved,failedVisible,sourceDiagnostics,connectedIndependent,recovered,warningPreserved};
  });
  for (const [name,passed] of Object.entries(result)) assert.equal(passed,true,name);
  const launcher = await page.evaluate(async () => {
    history.replaceState(null,'','/');
    let groupSaved, viewSaved, copied;
    const beforeTheme=document.documentElement.dataset.theme;
    const tooling={id:'jr-tooling',name:'JR Tooling'};
    const projects=[
      {id:'research',name:'Research',scope:'personal',collection:'helpers',purpose:'Find saved references',short_description:'Saved links',pinned:true,pin_order:1,cover:{url:'data:image/png;base64,iVBORw0KGgo='},endpoints:[{label:'Research app',url:'https://research.invalid',state:'unknown',check:'Not enrolled for endpoint checks'}],run_commands:[{label:'Start locally',command:'pnpm dev <safe>',source:'package.json scripts.dev'}]},
      {id:'agency',name:'Agency',scope:'agency',collection:'helpers',next_action:'Review the agency helper'},
      {id:'client',name:'Client',scope:'customer',collection:'customers',pinned:true,pin_order:0},
      {id:'pad',name:'Pad',scope:'personal',collection:'personal'},
      {id:'friend',name:'Friend',scope:'personal',collection:'friends'},
      {id:'sweep',name:'Asset sweep',kind:'tool',tool_kind:'cli',scope:'personal',tool_use:'cross-project',owner:tooling,organization_basis:'user',run_commands:[{label:'Declared command',command:"cd '/synthetic/with space' && asset-sweep"}]},
      {id:'specific',name:'Brain setup',kind:'tool',tool_kind:'script',tool_use:'project-specific',owner:tooling,applies_to:[{id:'jr-brain',name:'Brain'}]},
      {id:'hook',name:'Cleanup',kind:'tool',tool_kind:'workflow',entry_instructions:[{kind:'workflow',name:'SessionEnd hook'}]},
      {id:'dumper',name:'Dumper',kind:'tool',tool_kind:'app',collection:'internal',owner:{id:'agency',name:'Agency'}},
      {id:'banana',name:'Banana',kind:'tool',tool_kind:'skill',work_areas:['media-workflows'],owner:tooling,organization_basis:'source',involvement:'active',next_action:'Owner next step',entry_instructions:[{kind:'skill',name:'/banana'}]},
      {id:'review',name:'Code review',kind:'tool',tool_kind:'skill',work_areas:['agentic-development','quality-verification'],entry_instructions:[{kind:'skill',name:'/code-review'}]},
      {id:'mixed',name:'Mixed',scope:'agency'},
      {id:'unknown',name:'Unknown'},
      {id:'dup',record_key:'one',name:'Duplicate one',scope:'personal',collection:'helpers',pinned:true},
      {id:'dup',record_key:'two',name:'Duplicate two',scope:'personal',collection:'helpers',pinned:true},
    ];
    const view=Directory.mount(document.getElementById('directory'),{snapshot:{projects},embedded:true,title:'Your tools',connection:{state:'connected',message:'Routine service explanation'},onPin:()=>{},onGroup:value=>groupSaved=value,onView:value=>viewSaved=value,onCopyCommand:value=>copied=value});
    const ids=selector=>Array.from(document.querySelectorAll(selector)).map(entry=>entry.dataset.entryId);
    const rows=()=>ids('.dir-row'), entry=id=>document.querySelector(`.dir-rows [data-entry-id=${id}]`);
    const headings=()=>Array.from(document.querySelectorAll('.dir-section>h2')).map(heading=>heading.firstChild.textContent);
    const tab=label=>Array.from(document.querySelectorAll('.dir-groups button')).find(button=>button.firstChild.textContent===label).click();
    const choose=value=>{document.querySelector('.dir-filter-button').click();document.querySelector(`.dir-menu [data-value=${value}]`).click();};
    const routineMessageDisclosed=document.querySelector('.dir-connection details').textContent.includes('Routine service explanation')&&!document.querySelector('.dir-connection details').open;
    const tabCounts=Array.from(document.querySelectorAll('.dir-groups button')).map(button=>button.textContent).join('|')==='Favourites2|Helper8|Projects8|AI Skills2|Unassigned2|All15';
    const favouritesInPinOrder=ids('.dir-card').join(',')==='client,research'&&!document.querySelector('.dir-rows')&&document.querySelector('.dir-view').hidden&&document.querySelector('.dir-filter').hidden;
    tab('Helper');
    const helperByOwner=headings().join('|')==='Favourites in Helper|Apps|JR Tooling|One tool per owner'&&rows().length===8&&groupSaved==='helper'&&location.search.includes('group=helper');
    const tabFavouritesAbove=ids('.dir-favourites .dir-card').join(',')==='research';
    const launchableFirst=rows()[0]==='research';
    const duplicateGuard=document.querySelector('[data-entry-id=one] .dir-pin')===null;
    const directLaunch=entry('research').querySelector('.dir-go').href==='https://research.invalid/'&&entry('research').querySelector('.dir-go').target==='_blank'&&entry('research').querySelector('.dir-go').rel==='noopener noreferrer';
    const shortDescriptionShown=entry('research').querySelector('.dir-purpose').textContent==='Saved links';
    const quotedDirectoryStripped=entry('sweep').querySelector('.dir-go code').textContent==='asset-sweep';
    entry('sweep').querySelector('.dir-go').click();await Promise.resolve();await Promise.resolve();
    const copyOnly=copied==="cd '/synthetic/with space' && asset-sweep"&&entry('sweep').querySelector('.dir-go b').textContent==='Copied';
    const workflowNotLaunchable=entry('hook').querySelector('.dir-go').dataset.type==='none';
    entry('agency').querySelector('.dir-go').click();
    const detail=document.querySelector('dialog');
    const nothingDeclared=detail.open&&detail.textContent.includes('Nothing to open or start is listed here')&&detail.textContent.includes('Review the agency helper');
    detail.close();
    entry('research').querySelector('.dir-title').click();
    const noNullText=!detail.textContent.includes('null');
    const bothDescriptions=detail.querySelector('.dir-detail-purpose').textContent==='Saved links'&&detail.querySelector('.dir-declared').textContent==='Purpose: Find saved references';
    const evidenceCollapsed=detail.querySelectorAll('details').length===1&&!detail.querySelector('details').open&&detail.querySelector('details').textContent.includes('Not enrolled for endpoint checks');
    const quietEndpoint=detail.querySelector('.dir-endpoints h3').textContent==='Research app'&&detail.querySelector('.dir-endpoints .dir-state').textContent==='Unknown'&&detail.querySelector('.dir-endpoints a').href==='https://research.invalid/';
    const commandText=detail.querySelector('.dir-command code').textContent==='pnpm dev <safe>';
    detail.querySelector('.dir-command button').click();await Promise.resolve();await Promise.resolve();
    const detailCopy=copied==='pnpm dev <safe>';
    detail.close();
    choose('script');
    const kindFilter=rows().join(',')==='specific'&&location.search.includes('filter=script')&&document.querySelector('.dir-filter-button').dataset.set==='true'&&document.querySelector('input[type=search]').placeholder==='Find in Helper › Scripts';
    choose('cross');
    const reachFilter=rows().length===7&&!rows().includes('specific');
    tab('Projects');
    const projectsByOwner=headings().join('|')==='Favourites in Projects|Clients|Internal|Personal|Shared'&&rows().length===8&&!location.search.includes('filter=');
    choose('internal');
    const helperAppsAreProjects=rows().join(',')==='agency,dumper';
    const favouritesFollowFilter=!document.querySelector('.dir-favourites');
    choose('customer');
    const filteredFavouritesNamed=ids('.dir-favourites .dir-card').join(',')==='client'&&headings()[0]==='Favourites in Projects › Clients';
    tab('AI Skills');
    const skillGroups=headings().join('|')==='Images, video and audio|Review and verification'&&rows().join(',')==='banana,review';
    entry('banana').querySelector('.dir-go').click();await Promise.resolve();await Promise.resolve();
    const skillCallCopied=copied==='/banana';
    entry('banana').querySelector('.dir-title').click();
    const toolDetail=detail.querySelector('.dir-tool-detail').textContent.includes('From project files')&&detail.textContent.includes('Owner involvement')&&detail.querySelector('.dir-instructions').textContent.includes('/banana')&&!detail.querySelector('.dir-command');
    const ownerNextStepHidden=!detail.textContent.includes('Owner next step')&&!detail.textContent.includes('Recorded next step');
    detail.close();
    const search=document.querySelector('input[type=search]');
    search.value='sweep';search.dispatchEvent(new Event('input'));
    const searchStaysInTab=rows().length===0&&document.querySelector('.dir-more').textContent.startsWith('1 more match outside AI Skills.');
    document.querySelector('.dir-more button').click();
    const searchAllKeepsQuery=rows().join(',')==='sweep'&&search.value==='sweep'&&groupSaved==='all'&&headings()[0]==='1 match';
    tab('Unassigned');
    const unassignedByScope=headings().join('|')==='Scope in project files: internal|No scope set'&&rows().join(',')==='mixed,unknown'&&search.value==='';
    tab('All');
    const allEntries=headings().join('|')==='Favourites|Helper apps|Helper tools|Projects|AI Skills|Unassigned'&&rows().length===15;
    tab('Helper');
    document.querySelector('.dir-view').click();
    const cardGrid=viewSaved==='cards'&&document.querySelector('.directory').dataset.view==='cards'&&!document.querySelector('.dir-rows')&&document.querySelectorAll('.dir-section:not(.dir-favourites) .dir-card').length===8;
    const apps=Array.from(document.querySelectorAll('.dir-section')).find(section=>section.querySelector('h2').firstChild.textContent==='Apps');
    const tools=Array.from(document.querySelectorAll('.dir-section')).find(section=>section.querySelector('h2').firstChild.textContent==='JR Tooling');
    const thumbnailOrTitle=Boolean(apps.querySelector('[data-entry-id=research] .dir-cover img'))&&apps.querySelector('[data-entry-id=agency] .dir-cover[data-titled] .dir-title').textContent==='Agency'&&!apps.querySelector('[data-entry-id=agency] .dir-card-title')&&!tools.querySelector('.dir-cover');
    const favouriteCardsStayText=!document.querySelector('.dir-favourites .dir-cover');
    const embeddedSafe=!document.querySelector('.dir-mast')&&document.documentElement.dataset.theme===beforeTheme;
    document.documentElement.style.colorScheme='light';
    const light=getComputedStyle(document.querySelector('.directory')).colorScheme==='light';
    const lightInk=getComputedStyle(document.querySelector('.directory')).color;
    document.documentElement.style.colorScheme='dark';
    const inheritedTheme=light&&getComputedStyle(document.querySelector('.directory')).colorScheme==='dark'&&getComputedStyle(document.querySelector('.directory')).color!==lightInk;
    document.documentElement.style.removeProperty('color-scheme');
    view.destroy();
    history.replaceState(null,'','/');
    const legacy=Directory.mount(document.getElementById('directory'),{snapshot:{projects},embedded:true,view:'cards',defaultFilters:{group:'customers'}});
    const legacyCollectionOpensItsTab=document.querySelector('.dir-groups [aria-pressed=true]').firstChild.textContent==='Projects'&&document.querySelector('.dir-filter-button span').firstChild.textContent==='Clients'&&document.querySelector('.directory').dataset.view==='cards';
    legacy.destroy();
    return {routineMessageDisclosed,tabCounts,favouritesInPinOrder,helperByOwner,tabFavouritesAbove,launchableFirst,duplicateGuard,directLaunch,shortDescriptionShown,quotedDirectoryStripped,copyOnly,workflowNotLaunchable,nothingDeclared,noNullText,bothDescriptions,evidenceCollapsed,quietEndpoint,commandText,detailCopy,kindFilter,reachFilter,projectsByOwner,helperAppsAreProjects,favouritesFollowFilter,filteredFavouritesNamed,skillGroups,skillCallCopied,toolDetail,ownerNextStepHidden,searchStaysInTab,searchAllKeepsQuery,unassignedByScope,allEntries,cardGrid,thumbnailOrTitle,favouriteCardsStayText,embeddedSafe,inheritedTheme,legacyCollectionOpensItsTab};
  });
  for (const [name,passed] of Object.entries(launcher)) assert.equal(passed,true,name);
  await page.setViewportSize({width:1280,height:800});
  await page.evaluate(() => {
    history.replaceState(null,'','/');
    window.copied=[];
    const names=['Research','Tower','Fin','Pad'];
    window.keyboardView=Directory.mount(document.getElementById('directory'),{embedded:true,onCopyCommand:value=>window.copied.push(value),snapshot:{projects:[
      ...names.map((id,index)=>({id,name:id,scope:'personal',collection:'helpers',pinned:true,pin_order:index,purpose:'A familiar daily helper',run_commands:[{command:`start ${id}`}]})),
      {id:'cli',name:'Sweep',kind:'tool',tool_kind:'cli',run_commands:[{command:'sweep --plan'}]},{id:'script',name:'Builder',kind:'tool',tool_kind:'script',run_commands:[{command:'build'}]}]}});
  });
  const rects=await page.locator('.dir-favourites .dir-card').evaluateAll(cards=>cards.map(card=>{const rect=card.getBoundingClientRect();return {top:rect.top,bottom:rect.bottom};}));
  assert.equal(rects.length===4&&rects.every(rect=>rect.top===rects[0].top&&rect.bottom<800),true,'fourFavouritesInOneRow');
  await page.keyboard.press('/');
  assert.equal(await page.locator('input[type=search]').evaluate(input=>input===document.activeElement),true,'slashFocusesSearch');
  await page.keyboard.type('fin');
  await page.keyboard.press('Enter');
  assert.deepEqual(await page.evaluate(()=>window.copied),['start Fin'],'enterLaunchesFirstMatch');
  await page.keyboard.press('Shift+Enter');
  assert.equal(await page.locator('dialog').evaluate(dialog=>dialog.open&&dialog.querySelector('h2').textContent==='Fin'),true,'shiftEnterOpensDetails');
  await page.keyboard.press('Escape');
  await page.keyboard.press('Alt+Digit2');
  assert.equal(await page.evaluate(()=>window.copied.at(-1)),'start Tower','optionDigitLaunchesFavourite');
  await page.locator('.dir-groups button',{hasText:'Helper'}).click();
  await page.locator('.dir-filter-button').focus();
  await page.keyboard.press('ArrowDown');
  assert.equal(await page.locator('.dir-menu [role=option]').count(),7,'arrowOpensFilter');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Enter');
  assert.deepEqual(await page.evaluate(()=>({rows:Array.from(document.querySelectorAll('.dir-row')).map(row=>row.dataset.entryId),closed:!document.querySelector('.dir-menu'),focus:document.activeElement.className})),{rows:['cli'],closed:true,focus:'dir-filter-button'},'keyboardChoosesFilter');
  await page.locator('.dir-filter-button').click();
  await page.locator('h1').click();
  assert.equal(await page.locator('.dir-menu').count(),0,'outsideClickClosesFilter');
  await page.locator('input[type=search]').focus();
  await page.keyboard.press('ArrowDown');
  assert.equal(await page.evaluate(()=>document.querySelector('[data-selected]')?.dataset.entryId),'cli','arrowSelectsFilteredRow');
  await page.locator('.dir-filter-button').click();
  await page.locator('.dir-menu [data-value=all]').click();
  await page.locator('input[type=search]').focus();
  // Four favourite cards come first, then the rows.
  for (let step = 0; step < 5; step += 1) await page.keyboard.press('ArrowDown');
  assert.equal(await page.evaluate(()=>document.querySelector('[data-selected]')?.matches('.dir-row')),true,'arrowsMoveThroughCardsAndRows');
  assert.equal(await page.evaluate(()=>document.querySelector('.dir-card[draggable]')===null&&!document.querySelector('.dir-order-hint')),true,'noReorderWithoutHost');
  await page.evaluate(()=>window.keyboardView.destroy());
  // Launch states and favourite reordering: the host persists, the renderer applies the order it was given.
  await page.evaluate(()=>{
    history.replaceState(null,'','/');
    window.reordered=[];
    const live={label:'App',url:'https://live.invalid',state:'reachable',checked_at:'2026-10-12T12:00:00Z',expires_at:'2099-01-01T00:00:00Z'};
    window.reorderView=Directory.mount(document.getElementById('directory'),{embedded:true,onCopyCommand:()=>{},onReorder:ids=>{window.reordered.push(ids);},snapshot:{projects:[
      {id:'Live',name:'Live',scope:'personal',collection:'helpers',pinned:true,pin_order:0,endpoints:[live],run_commands:[{label:'Declared startup',command:'start Live'}]},
      {id:'Down',name:'Down',scope:'personal',collection:'helpers',pinned:true,pin_order:1,endpoints:[{...live,url:'https://down.invalid',state:'unreachable'}],run_commands:[{label:'Declared startup',command:'start Down'}]},
      {id:'Quiet',name:'Quiet',scope:'personal',collection:'helpers',pinned:true,pin_order:2,endpoints:[{label:'App',url:'https://quiet.invalid',state:'unknown'}]},
      {id:'Pad',name:'Pad',scope:'personal',collection:'personal',pinned:true,pin_order:3,run_commands:[{label:'Declared startup',command:'start Pad'}]}]}});
  });
  const states=await page.evaluate(()=>{
    const entry=id=>document.querySelector(`.dir-favourites [data-entry-id=${id}]`), go=id=>entry(id).querySelector('.dir-go');
    return {
      reachableOpensWithCommandCopy:go('Live').dataset.type==='open'&&go('Live').dataset.state==='reachable'&&go('Live').querySelector('b').textContent==='Open'&&entry('Live').querySelector('.dir-cmd').getAttribute('aria-label')==='Copy declared startup for Live',
      unreachableCopiesStartCommand:go('Down').dataset.type==='copy'&&go('Down').dataset.state==='unreachable'&&go('Down').querySelector('code').textContent==='start Down'&&!entry('Down').querySelector('.dir-cmd'),
      unknownStaysOpen:go('Quiet').dataset.type==='open'&&go('Quiet').dataset.state==='unknown'&&!entry('Quiet').querySelector('.dir-cmd'),
      commandOnlyCopies:go('Pad').dataset.type==='copy'&&!go('Pad').dataset.state,
      favouritesDraggable:Array.from(document.querySelectorAll('.dir-favourites .dir-card')).every(card=>card.draggable&&card.tabIndex===0)&&Boolean(document.querySelector('.dir-order-hint')),
    };
  });
  for (const [name,passed] of Object.entries(states)) assert.equal(passed,true,name);
  await page.locator('.dir-favourites .dir-card').first().focus();
  await page.keyboard.press('Alt+ArrowRight');
  assert.deepEqual(await page.evaluate(()=>({saved:window.reordered.at(-1),shown:Array.from(document.querySelectorAll('.dir-favourites .dir-card')).map(card=>card.dataset.entryId),badge:document.querySelector('.dir-favourites .dir-card kbd').textContent,focused:document.activeElement.dataset.entryId})),{saved:['Down','Live','Quiet','Pad'],shown:['Down','Live','Quiet','Pad'],badge:'⌥1',focused:'Live'},'optionArrowMovesFavourite');
  assert.deepEqual(await page.evaluate(async ()=>{
    const card=id=>document.querySelector(`.dir-favourites [data-entry-id=${id}]`), transfer=new DataTransfer();
    const fire=(id,type,init)=>card(id).dispatchEvent(new DragEvent(type,{bubbles:true,cancelable:true,dataTransfer:transfer,...init}));
    const rect=card('Down').getBoundingClientRect();
    fire('Pad','dragstart');fire('Down','dragover',{clientX:rect.left+2,clientY:rect.top+2});
    const marker=card('Down').dataset.over;
    fire('Down','drop',{clientX:rect.left+2,clientY:rect.top+2});fire('Pad','dragend');
    await new Promise(resolve=>setTimeout(resolve,0));
    return {marker,saved:window.reordered.at(-1),shown:Array.from(document.querySelectorAll('.dir-favourites .dir-card')).map(card=>card.dataset.entryId),clean:!document.querySelector('[data-over],[data-dragging]')};
  }),{marker:'before',saved:['Pad','Down','Live','Quiet'],shown:['Pad','Down','Live','Quiet'],clean:true},'dropBeforeTargetReorders');
  await page.evaluate(()=>window.reorderView.destroy());
  await page.setViewportSize({width:393,height:852});
  await page.evaluate(()=>{
    history.replaceState(null,'','/?group=skills');
    window.mobileView=Directory.mount(document.getElementById('directory'),{snapshot:{projects:[{id:'skill',name:'Single file builder',kind:'tool',tool_kind:'skill',collection:'skills',tool_use:'project-specific',owner:{name:'Skatepark project'},applies_to:[{name:'Skatepark project'}],entry_instructions:[{kind:'skill',name:'/single-file-builder'}]}]},embedded:true});
  });
  await page.locator('.dir-title').focus();
  await page.keyboard.press('Enter');
  assert.equal(await page.locator('dialog').evaluate(dialog=>dialog.open),true,'keyboardEnterOpensDetails');
  await page.keyboard.press('Escape');
  const mobile=await page.evaluate(()=>({mobileNoOverflow:document.documentElement.scrollWidth<=innerWidth,mobileControlsFit:['.dir-find','.dir-tabrow','.dir-filter-button','.dir-view'].every(selector=>document.querySelector(selector).getBoundingClientRect().right<=innerWidth),mobileLegacyLinkOpensSkills:document.querySelector('.dir-groups [aria-pressed=true]').firstChild.textContent==='AI Skills',mobileActionBesideTitle:document.querySelector('.dir-row .dir-go').getBoundingClientRect().top<document.querySelector('.dir-row .dir-purpose').getBoundingClientRect().top}));
  for (const [name,passed] of Object.entries(mobile)) assert.equal(passed,true,name);
  await page.evaluate(()=>window.mobileView.destroy());
  // What a host may opt into. Every option is absent above, so the suite above is the unchanged default.
  await page.setViewportSize({width:1280,height:800});
  const host = await page.evaluate(async () => {
    const root=document.getElementById('directory'), tick=()=>new Promise(resolve=>setTimeout(resolve,0));
    const key=(init,target=document.body)=>target.dispatchEvent(new KeyboardEvent('keydown',{bubbles:true,cancelable:true,...init}));
    // Count the tickers the renderer holds.
    const live=new Set(), setI=window.setInterval, clearI=window.clearInterval;
    window.setInterval=(...args)=>{const id=setI(...args);live.add(id);return id;};
    window.clearInterval=id=>{live.delete(id);clearI(id);};
    history.replaceState(null,'','/?group=helper&q=sta');
    let copied=[];
    const projects=[{id:'one',name:'One',scope:'personal',collection:'helpers',pinned:true,pin_order:0,run_commands:[{command:'start one'}]},{id:'two',name:'Two',scope:'personal',collection:'helpers',run_commands:[{command:'start two'}]}];
    const view=Directory.mount(root,{snapshot:{projects},embedded:true,hideTitle:true,connection:{state:'connected'},onCopyCommand:value=>{copied.push(value);}});
    const search=()=>root.querySelector('input[type=search]');
    const out={};
    out.titleHidden=!root.querySelector('h1')&&Boolean(root.querySelector('.dir-intro .dir-connection'))&&root.querySelector('.dir-status').textContent.startsWith('Project list updated');
    out.noIdleTicker=live.size===0;
    root.querySelector('.dir-title').click();
    out.detailsOpen=view.detailsOpen===true&&location.search.includes('entry=')&&live.size===1;
    view.closeDetails();
    out.closeDetails=view.detailsOpen===false&&!root.querySelector('dialog').open&&!location.search.includes('entry=')&&location.search.includes('q=sta')&&live.size===0;
    view.closeDetails();
    // Another handler's key and another dialog of the page are not the launcher's.
    const swallow=event=>{if(event.key==='/')event.preventDefault();};
    document.addEventListener('keydown',swallow,true);
    key({key:'/'});
    out.defaultPreventedIgnored=document.activeElement!==search();
    document.removeEventListener('keydown',swallow,true);
    const foreign=document.createElement('dialog');document.body.append(foreign);foreign.showModal();
    key({key:'1',code:'Digit1',altKey:true});key({key:'/'});
    out.foreignDialogIgnored=copied.length===0&&document.activeElement!==search();
    foreign.close();foreign.remove();
    key({key:'1',code:'Digit1',altKey:true});await tick();
    out.keysWorkWhenFree=copied.join()==='start one';
    // Suspended: no key, no ticker, no parameter in the address; details closed.
    root.querySelector('.dir-title').click();
    view.suspend();view.suspend();
    copied=[];
    key({key:'1',code:'Digit1',altKey:true});key({key:'/'});key({key:'ArrowDown'});await tick();
    out.suspendedIgnoresKeys=copied.length===0&&document.activeElement!==search()&&!root.querySelector('[data-selected]');
    out.suspendedClosesDetails=!root.querySelector('dialog').open&&view.detailsOpen===false;
    out.suspendedLeavesAddress=location.search===''&&live.size===0;
    view.update({projects},{state:'connected'});
    out.suspendedUpdateKeepsAddress=location.search==='';
    view.resume();view.resume();
    out.resumeRestoresAddress=location.search.includes('group=helper')&&location.search.includes('q=sta')&&!location.search.includes('entry=')&&live.size===0;
    root.querySelector('.dir-title').click();
    out.reopenRestartsTicker=view.detailsOpen===true&&live.size===1;
    view.closeDetails();
    out.closeStopsTicker=view.detailsOpen===false&&live.size===0;
    key({key:'1',code:'Digit1',altKey:true});await tick();
    out.oneListenerAfterResume=copied.join()==='start one';
    view.destroy();view.destroy();view.suspend();view.resume();
    out.destroyIdempotent=live.size===0&&root.childElementCount===0;
    copied=[];key({key:'1',code:'Digit1',altKey:true});await tick();
    out.destroyedIgnoresKeys=copied.length===0;
    window.setInterval=setI;window.clearInterval=clearI;

    // A failed copy says so and is marked as failed, not as done alone.
    history.replaceState(null,'','/?group=helper');
    let fail=true;
    const copyView=Directory.mount(root,{snapshot:{projects},embedded:true,onCopyCommand:()=>fail?Promise.reject(new Error('denied')):Promise.resolve()});
    out.embeddedNoNestedMain=!root.querySelector('main')&&Boolean(root.querySelector('.dir-main'));
    const go=root.querySelector('.dir-rows [data-entry-id=two] .dir-go');
    go.click();await tick();await tick();
    out.copyFailureMarked=go.dataset.failed==='true'&&go.dataset.done==='true'&&go.querySelector('b').textContent==='Copy failed';
    // Immediate retry after failure clears dataset.failed without waiting for timer reset, and rapid double-click keeps original label.
    fail=false;go.click();await tick();await tick();
    out.copyRetryClearsFailed=go.dataset.done==='true'&&!('failed' in go.dataset)&&go.querySelector('b').textContent==='Copied';
    go.click();await tick();await tick();
    out.copyDoubleClickStillCopied=go.dataset.done==='true'&&go.querySelector('b').textContent==='Copied';
    await new Promise(resolve=>setTimeout(resolve,1500));
    out.copyDoubleClickRestoresOriginal=!('failed' in go.dataset)&&!('done' in go.dataset)&&go.querySelector('b').textContent==='Copy';
    copyView.destroy();

    // A late failure from an earlier copy attempt must never overwrite a newer successful copy.
    history.replaceState(null,'','/?group=helper');
    let rejectFirst;
    let copyCalls = 0;
    const raceView=Directory.mount(root,{snapshot:{projects},embedded:true,onCopyCommand:()=>++copyCalls===1?new Promise((_,reject)=>{rejectFirst=reject;}):Promise.resolve()});
    const raceGo=root.querySelector('.dir-rows [data-entry-id=two] .dir-go');
    raceGo.click();await tick();
    raceGo.click();await tick();await tick();
    rejectFirst(new Error('late-failure'));await tick();await tick();
    out.lateCopyFailureIgnored=raceGo.dataset.done==='true'&&!('failed' in raceGo.dataset)&&raceGo.querySelector('b').textContent==='Copied';
    raceView.destroy();

    // Tabbing to a sortable favourite after selecting another entry activates the focused entry on Enter.
    history.replaceState(null,'','/');
    const launchedFavs=[];
    const favProjects=[
      {id:'fav-a',name:'Fav A',scope:'personal',collection:'helpers',pinned:true,pin_order:0,run_commands:[{command:'start A'}]},
      {id:'fav-b',name:'Fav B',scope:'personal',collection:'helpers',pinned:true,pin_order:1,run_commands:[{command:'start B'}]}
    ];
    const favView=Directory.mount(root,{snapshot:{projects:favProjects},embedded:true,onReorder:()=>{},onCopyCommand:v=>{launchedFavs.push(v);}});
    key({key:'ArrowDown'});
    const favB=root.querySelector('.dir-favourites [data-entry-id="fav-b"]');
    favB.focus();
    key({key:'Enter'},favB);await tick();
    out.focusedSortableEnterLaunchesFocused=launchedFavs.join()==='start B';
    // Clicking inside dialog padding must not dismiss .dir-dialog; clicking outside its rect dismisses it.
    favB.querySelector('.dir-title').click();
    const dlg=root.querySelector('.dir-dialog'), rect=dlg.getBoundingClientRect();
    const fireClick=(x,y)=>{
      dlg.dispatchEvent(new MouseEvent('mousedown',{bubbles:true,clientX:x,clientY:y,detail:1}));
      dlg.dispatchEvent(new MouseEvent('click',{bubbles:true,clientX:x,clientY:y,detail:1}));
    };
    fireClick(rect.left + 4, rect.top + 4);
    const stayedOpenOnPadding=dlg.open;
    fireClick(Math.max(0, rect.left - 10), Math.max(0, rect.top - 10));
    out.dialogPaddingSafeBackdropDismisses=stayedOpenOnPadding && !dlg.open;
    favView.destroy();

    // Covers: blob addresses are refused unless the host lists them; other hosts keep cover.url.
    const png=Uint8Array.from(atob('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=='),c=>c.charCodeAt(0));
    const mint=()=>URL.createObjectURL(new Blob([png],{type:'image/png'}));
    const listed=mint(), unlisted=mint();
    const app=(id,cover)=>({id,name:id,scope:'personal',collection:'helpers',cover});
    history.replaceState(null,'','/?group=helper');
    const staticView=Directory.mount(root,{view:'cards',embedded:true,trustedImages:new Set([listed]),snapshot:{projects:[app('listed',{url:listed}),app('unlisted',{url:unlisted}),app('data',{url:'data:image/png;base64,iVBORw0KGgo='}),app('foreign',{url:'blob:https://elsewhere.invalid/1'})]}});
    const cover=id=>root.querySelector(`.dir-section:not(.dir-favourites) [data-entry-id=${id}] .dir-cover`);
    out.trustedBlobShown=cover('listed').querySelector('img')?.src===listed&&Boolean(cover('data').querySelector('img'));
    out.untrustedBlobRefused=cover('unlisted').dataset.titled==='true'&&!cover('unlisted').querySelector('img')&&cover('foreign').dataset.titled==='true';
    staticView.destroy();
    const plain=Directory.mount(root,{view:'cards',embedded:true,snapshot:{projects:[app('unlisted',{url:unlisted})]}});
    out.blobRefusedWithoutSet=!root.querySelector('.dir-cover');
    plain.destroy();

    // A host that loads covers itself.
    const trusted=new Set(), asked=[], released=[], waiting=new Map();
    const loadCover=(file,capturedAt)=>{asked.push(`${file}|${capturedAt}`);return new Promise(resolve=>waiting.set(file,value=>resolve(value)));};
    const give=file=>{const url=mint();trusted.add(url);waiting.get(file)({url,release:()=>released.push(file)});return url;};
    const covered=[app('a',{file:'a.png',captured_at:'t1'}),app('b',{file:'b.png',captured_at:'t1'}),app('c',{file:'c.png',captured_at:'t1'}),app('d',{file:'d.png',captured_at:'t1'}),app('ignored',{url:listed}),app('none',null)];
    history.replaceState(null,'','/?group=helper');
    const lazy=Directory.mount(root,{view:'compact',embedded:true,trustedImages:trusted,loadCover,snapshot:{projects:covered}});
    await tick();await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
    out.compactAsksNothing=asked.length===0;
    root.querySelector('.dir-view').click();
    await new Promise(resolve=>setTimeout(resolve,150));
    out.cardsAskOncePerCover=asked.slice().sort().join()==='a.png|t1,b.png|t1,c.png|t1,d.png|t1';
    out.pendingCoverHasNoSource=cover('a').dataset.loading==='true'&&!cover('a').querySelector('img').hasAttribute('src');
    out.projectionAddressIgnored=cover('ignored').dataset.titled==='true'&&!cover('ignored').querySelector('img')&&cover('none').dataset.titled==='true';
    const urlA=give('a.png');await tick();await tick();
    out.loadedCoverAttached=cover('a').querySelector('img').src===urlA&&!cover('a').dataset.loading;
    waiting.get('b.png')(null);await tick();await tick();
    out.failedCoverBecomesTitle=cover('b').dataset.titled==='true'&&cover('b').querySelector('.dir-title').textContent==='b'&&!root.querySelector('[data-entry-id=b] .dir-card-title');
    const stray=mint();waiting.get('c.png')({url:stray,release:()=>released.push('c.png')});await tick();await tick();
    out.unlistedLoaderAddressRefused=cover('c').dataset.titled==='true'&&released.includes('c.png');
    // A result for a list that was replaced is handed straight back and never attached.
    const before=asked.length;
    lazy.update({projects:covered},{state:'connected'});
    out.rerenderReleasesShown=released.filter(file=>file==='a.png').length===1;
    const lateD=waiting.get('d.png');
    await new Promise(resolve=>setTimeout(resolve,150));
    out.updateAsksAgain=asked.length===before+4;
    const staleUrl=mint();trusted.add(staleUrl);lateD({url:staleUrl,release:()=>released.push('stale-d')});await tick();await tick();
    out.staleResultReleased=released.includes('stale-d')&&!Array.from(root.querySelectorAll('img')).some(img=>img.src===staleUrl);
    const urlD=give('d.png');await tick();await tick();
    out.currentResultAttached=cover('d').querySelector('img').src===urlD;
    lazy.destroy();
    out.destroyReleases=released.includes('d.png');
    const late=waiting.get('a.png');late({url:mint(),release:()=>released.push('after-destroy')});await tick();await tick();
    out.resultAfterDestroyReleased=released.includes('after-destroy');

    // A host's own words when nothing can be shown.
    history.replaceState(null,'','/');
    let refreshed=0;
    const none=Directory.mount(root,{snapshot:null,embedded:true,connection:{state:'error',message:''},onRefresh:()=>{refreshed++;},unavailable:connection=>connection.state==='error'?{heading:'Work is not set up',body:'Synthetic setup words.',label:'Reload'}:null});
    out.hostUnavailableWords=root.querySelector('.dir-empty h2').textContent==='Work is not set up'&&root.querySelector('.dir-empty p').textContent==='Synthetic setup words.';
    root.querySelector('.dir-empty button').click();
    out.hostUnavailableAction=refreshed===1;
    none.update(null,{state:'unpaired'});
    out.defaultWordsWithoutHostAnswer=root.querySelector('.dir-empty h2').textContent==='No project list connected yet';
    none.destroy();
    // One toolbar when the host asks for it: tabs, then the search and filter that depend on them, no key hints.
    const order=()=>Array.from(root.querySelectorAll('.dir-toolbar,.dir-tabrow,.dir-groups,.dir-view,.dir-find,input[type=search],.dir-hints,.dir-filter')).map(element=>element.className||'search').join(' ');
    const plainBar=Directory.mount(root,{snapshot:{projects},embedded:true});
    out.defaultToolbarUnchanged=order()==='dir-find search dir-hints dir-filter dir-tabrow dir-groups dir-view'&&root.querySelector('.dir-find').parentElement.matches('div.dir-main')&&root.querySelector('.dir-hints').textContent==='↵launch⇧↵details';
    plainBar.destroy();
    copied=[];
    const inlineBar=Directory.mount(root,{snapshot:{projects},embedded:true,inlineToolbar:true,defaultFilters:{group:'all'},onCopyCommand:value=>{copied.push(value);}});
    out.inlineToolbarOrder=order()==='dir-toolbar dir-tabrow dir-groups dir-view dir-find search dir-filter'&&root.querySelector('.dir-toolbar').parentElement.matches('div.dir-main')&&!root.querySelector('[tabindex]:not([tabindex="0"]):not([tabindex="-1"])');
    key({key:'/'});
    const slashFocused=document.activeElement===search();
    search().value='two';search().dispatchEvent(new Event('input',{bubbles:true}));
    key({key:'Enter'},search());await tick();
    key({key:'Enter',shiftKey:true},search());
    out.inlineToolbarKeepsKeys=slashFocused&&copied.join()==='start two'&&root.querySelector('dialog').open&&root.querySelector('dialog h2').textContent==='Two';
    inlineBar.destroy();
    // A host's own node (options.local). A two-argument host is served as before; the third argument describes the
    // primary action as a frozen copy, names the node that holds it and opens the details.
    history.replaceState(null,'','/?group=helper');
    const declared=[{id:'served',record_key:'app:served',name:'Served',scope:'personal',collection:'helpers',endpoints:[{id:'development',label:'Dev',url:'http://localhost:4321/',state:'ready'}],run_commands:[{command:'pnpm dev',source:'PROJECT.yml surfaces.development.up'}]},
      {id:'bare',name:'Bare',scope:'personal',collection:'helpers'}];
    const unchanged=JSON.stringify(declared);
    const twoArgs=Directory.mount(root,{snapshot:{projects:declared},embedded:true,local:(item,place)=>Object.assign(document.createElement('span'),{className:'host-node',textContent:`${item.id}:${place}`})});
    out.twoArgumentHostServed=root.querySelector('[data-entry-id="app:served"] .host-node')?.textContent==='served:row'&&!root.querySelector('[data-entry-id="app:served"] .dir-act').hidden;
    twoArgs.destroy();
    const contexts=[];
    const withContext=Directory.mount(root,{snapshot:{projects:declared},embedded:true,local:(item,place,context)=>{contexts.push({id:item.id,place,context});return document.createElement('span');}});
    const contextOf=(id,place)=>contexts.filter(entry=>entry.id===id&&entry.place===place).at(-1)?.context;
    const rowContext=contextOf('served','row');
    out.contextPrimaryIsFrozenCopy=rowContext.primary.type==='open'&&rowContext.primary.endpoint.id==='development'&&rowContext.primary.url==='http://localhost:4321/'&&rowContext.primary.command===null
      &&Object.isFrozen(rowContext)&&Object.isFrozen(rowContext.primary)&&Object.isFrozen(rowContext.primary.endpoint)&&rowContext.primary.endpoint!==declared[0].endpoints[0];
    try { rowContext.primary.endpoint.id='changed'; } catch { /* Frozen in strict code. */ }
    out.contextLeavesRecordsUntouched=JSON.stringify(declared)===unchanged&&rowContext.primary.endpoint.id==='development';
    out.contextContainerHoldsPrimary=rowContext.container.classList.contains('dir-act')&&Boolean(rowContext.container.querySelector('.dir-go[data-type=open]'))&&rowContext.container.parentElement.dataset.entryId==='app:served';
    out.contextWithoutLaunch=contextOf('bare','row').primary===null&&contextOf('bare','row').container.classList.contains('dir-act');
    rowContext.openDetails();
    const sheet=root.querySelector('dialog'), detailContext=contextOf('served','detail');
    out.contextOpensDetails=sheet.open&&sheet.querySelector('h2').textContent==='Served';
    out.detailContextNamesMainBlock=detailContext.openDetails===null&&detailContext.primary.endpoint.id==='development'&&detailContext.container.classList.contains('dir-endpoints')&&detailContext.container.textContent.includes('localhost:4321');
    sheet.close();
    root.querySelector('.dir-view').click();
    const cardContext=contextOf('served','card');
    out.cardContextNamesActions=cardContext.container.classList.contains('dir-card-actions')&&cardContext.container.previousElementSibling?.tagName==='SPAN'&&Boolean(cardContext.container.querySelector('.dir-go'));
    out.contextListsDrawnControls=rowContext.controls.length===2&&rowContext.controls[0].node===rowContext.node&&rowContext.node.matches('.dir-go[data-type=open]')
      &&rowContext.controls[1].node.matches('.dir-cmd')&&rowContext.controls[1].action.command.source==='PROJECT.yml surfaces.development.up'&&Object.isFrozen(rowContext.controls)&&contextOf('bare','row').controls.length===0;
    withContext.destroy();
    // The host is told what was drawn, not what was declared: an unreachable address draws its start command (A); a
    // reachable one draws Open with a command beside it, here one of something else (B). The host hides what matches
    // and leaves B. Enter and Option+digit ask the host first with the drawn primary action.
    history.replaceState(null,'','/?group=helper');
    const far='2099-01-01T00:00:00Z', drawn=[], launches=[], opened=[], clicks=[], ownOpen=window.open;
    const pair=[{id:'down',record_key:'app:down',name:'Down',scope:'personal',collection:'helpers',pinned:true,pin_order:0,endpoints:[{id:'development',label:'Dev',url:'http://localhost:4321/',state:'unreachable',expires_at:far}],run_commands:[{command:'pnpm dev',source:'PROJECT.yml surfaces.development.up'}]},
      {id:'up',record_key:'app:up',name:'Up',scope:'personal',collection:'helpers',pinned:true,pin_order:1,endpoints:[{id:'development',label:'Dev',url:'http://localhost:4321/',state:'ready',expires_at:far}],run_commands:[{command:'pnpm build',source:'package.json scripts.build'}]},
      {id:'site',record_key:'app:site',name:'Site',scope:'personal',collection:'helpers',endpoints:[{id:'live',label:'Live',url:'https://example.com/',state:'ready',expires_at:far}]}];
    const matches=action=>action.endpoint?.id==='development'||action.command?.source==='PROJECT.yml surfaces.development.up';
    let answer=true;
    window.open=url=>{opened.push(url);return null;};
    const anchors=event=>{if(event.target.closest?.('a.dir-go')){clicks.push(event.target.closest('a').getAttribute('href'));event.preventDefault();}};
    root.addEventListener('click',anchors,true);
    copied=[];
    const hosted=Directory.mount(root,{snapshot:{projects:pair},embedded:true,onCopyCommand:value=>{copied.push(value);},
      local:(item,place,context)=>{drawn.push({id:item.id,place,context});if(place!=='detail'){context.controls.forEach(control=>{control.node.hidden=matches(control.action);});if(item.id==='site')context.asWebsite(true);}return document.createElement('span');},
      launch:(item,action)=>{launches.push([item.id,action?.type,action?.command?.source||action?.endpoint?.id||'']);if(answer==='throw')throw new Error('host');return answer;}});
    const drawnOf=(id,place)=>drawn.filter(entry=>entry.id===id&&entry.place===place).at(-1)?.context;
    const down=drawnOf('down','row'), up=drawnOf('up','row'), site=drawnOf('site','row');
    out.drawnCommandFallback=down.controls.length===1&&down.primary.type==='copy'&&down.primary.command.source==='PROJECT.yml surfaces.development.up'&&down.node.matches('.dir-go[data-type=copy]')&&down.node.hidden;
    out.distinctCommandKept=up.controls.length===2&&up.controls[0].node.hidden&&up.controls[0].action.endpoint.id==='development'&&!up.controls[1].node.hidden&&up.controls[1].node.matches('.dir-cmd')&&!up.container.hidden;
    const siteLink=site.node;
    out.websiteQuiet=siteLink.hasAttribute('data-site')&&siteLink.querySelector('b').textContent==='Website'&&siteLink.getAttribute('aria-label')==='Website of Site: example.com'&&siteLink.getAttribute('href')==='https://example.com/';
    site.asWebsite(false);
    out.websiteReverts=!siteLink.hasAttribute('data-site')&&siteLink.querySelector('b').textContent==='Open'&&siteLink.getAttribute('aria-label')==='Open Site';
    key({key:'1',code:'Digit1',altKey:true});key({key:'2',code:'Digit2',altKey:true});await tick();
    search().value='up';search().dispatchEvent(new Event('input',{bubbles:true}));
    key({key:'Enter'},search());await tick();
    out.hostTakesLaunch=JSON.stringify(launches)===JSON.stringify([['down','copy','PROJECT.yml surfaces.development.up'],['up','open','development'],['up','open','development']])&&!opened.length&&!clicks.length&&!copied.length;
    answer=false;
    key({key:'Enter'},search());await tick();
    search().value='';search().dispatchEvent(new Event('input',{bubbles:true}));
    key({key:'1',code:'Digit1',altKey:true});key({key:'2',code:'Digit2',altKey:true});await tick();
    out.declinedLaunchUnchanged=clicks.join()==='http://localhost:4321/'&&copied.join()==='pnpm dev'&&opened.join()==='http://localhost:4321/';
    answer='throw';
    key({key:'2',code:'Digit2',altKey:true});await tick();
    out.failingHostLaunchesNothing=opened.length===1&&launches.length===7;
    hosted.destroy();
    root.removeEventListener('click',anchors,true);window.open=ownOpen;
    history.replaceState(null,'','/');
    const css=Array.from(document.styleSheets).flatMap(sheet=>Array.from(sheet.cssRules));
    out.noFontFace=!css.some(rule=>rule instanceof CSSFontFaceRule);
    out.bodyFontToken=getComputedStyle(document.documentElement).getPropertyValue('--dir-body').includes('Plus Jakarta Sans');
    return out;
  });
  for (const [name,passed] of Object.entries(host)) assert.equal(passed,true,name);
  const hostChecks = Object.keys(host).length;
  const organization = await page.evaluate(() => {
    const root=document.getElementById('directory'); history.replaceState(null,'','/?group=projects');
    const original=[{id:'same',record_key:'project:same@one',name:'Declared one',kind:'project',collection:'helpers',repository:'/synthetic/one',aliases:['Source alias']},
      {id:'same',record_key:'project:same@two',name:'Declared two',kind:'project',collection:'unclassified',repository:'/synthetic/two'},
      {id:'tool',record_key:'tool:tool',name:'Tool',kind:'tool',tool_kind:'cli',collection:'customers'}];
    const raw=JSON.stringify(original); let spaces=[{id:'ns-one',label:'Agency'},{id:'ns-empty',label:'Empty'}], launchName='';
    const adapter={namespaces:()=>spaces,name:item=>item.kind==='project'?'Same alias':item.name,namespace:item=>item.record_key.endsWith('@one')?'ns-one':null,checkout:item=>item.repository};
    const hosted=Directory.mount(root,{snapshot:{projects:original},organization:adapter,launch:item=>{launchName=item.name;return true;}});
    const out={}, rows=()=>Array.from(root.querySelectorAll('.dir-row')), tab=value=>Array.from(root.querySelectorAll('.dir-groups button')).find(b=>b.firstChild.textContent===value).click();
    out.projectsOnly=rows().length===2&&rows().every(r=>r.textContent.includes('Same alias'));
    out.emptyNamespacesKept=Array.from(root.querySelectorAll('.dir-section>h2')).some(h=>h.firstChild.textContent==='Empty');
    out.noCheckoutOnCards=root.querySelectorAll('.dir-checkout').length===0;
    out.noTopUnassigned=!Array.from(root.querySelectorAll('.dir-groups button')).some(b=>b.firstChild.textContent==='Unassigned');
    root.querySelector('.dir-title').click();
    const sheet=root.querySelector('dialog').textContent;
    out.declaredFactsRetained=sheet.includes('Declared one')&&sheet.includes('/synthetic/one')&&sheet.includes('Collection')&&sheet.includes('helpers')&&sheet.includes('Agency');
    hosted.closeDetails();
    const search=root.querySelector('input[type=search]'); search.value='Source alias';search.dispatchEvent(new Event('input',{bubbles:true}));
    out.sourceAliasSearch=rows().length===1;
    search.value='Agency';search.dispatchEvent(new Event('input',{bubbles:true}));out.namespaceSearch=rows().length===1;
    search.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true}));out.rawCallback=launchName==='Declared one';
    search.value='';search.dispatchEvent(new Event('input',{bubbles:true}));
    root.querySelector('.dir-filter-button').click();root.querySelector('[data-value="ns-empty"]').click();
    out.emptyFilterSelected=location.search.includes('ns-empty')&&rows().length===0;
    spaces=spaces.filter(n=>n.id!=='ns-empty');hosted.update({projects:original});
    out.danglingFilterExplained=root.textContent.includes('This group filter is unavailable')&&location.search.includes('ns-empty');
    spaces.push({id:'ns-renamed',label:'Empty'});hosted.update({projects:original});out.noLabelRetarget=rows().length===0&&location.search.includes('ns-empty');
    Array.from(root.querySelectorAll('.dir-empty button')).find(b=>b.textContent==='All projects').click();
    out.explicitReset=rows().length===2&&!location.search.includes('filter=');
    tab('Helper');out.toolsStayHelpers=rows().length===1&&rows()[0].textContent.includes('Tool');
    out.sourceUnchanged=JSON.stringify(original)===raw;
    hosted.resetPrivacy();out.logoutRemovesNames=!root.textContent.includes('Same alias');hosted.destroy();history.replaceState(null,'','/');
    return out;
  });
  for (const [name,passed] of Object.entries(organization)) assert.equal(passed,true,name);
  await page.addScriptTag({content:(await asset('work-projects.js')).replace('export function projectGroups', 'window.aidProjectGroups = function projectGroups')});
  let projectChecks = 0;
  for (const width of [1280, 390]) {
    await page.setViewportSize({width,height:900});
    const projects = await page.evaluate(async () => {
      const root=document.getElementById('directory');history.replaceState(null,'','/?group=projects');
      const one={id:'site',record_key:'project:site@one',kind:'project',name:'Original',repository:'/synthetic/original',aliases:['first-alias'],pinned:true,run_commands:[{label:'Run',command:'run-original'}],provenance:{warnings:['original warning']}},
        two={...one,record_key:'project:site@two',name:'Secondary',repository:'/synthetic/secondary',aliases:['copy-search'],run_commands:[{label:'Run',command:'run-secondary'}],provenance:{warnings:['secondary warning']}},
        other={...one,id:'other',record_key:'project:other',name:'Separate project'},tool={...one,id:'tool',kind:'tool',record_key:'tool:tool',name:'Tool',tool_kind:'cli'};
      const raw=[one,two,other,tool], before=JSON.stringify(raw), bindings=[];let copies=[],launches=[],locals=[],selected=null;
      const adapter={name:item=>item===one?'Private original':item.name,namespace:item=>item===two?'ns-copy':null,namespaces:()=>[{id:'ns-copy',label:'Copy namespace'}],
        projectGroups:items=>window.aidProjectGroups(items,null,bindings,item=>bindings.find(b=>b.recordKey===item.record_key)||null),canSelectMain:()=>true,
        selectMain:async item=>{selected=item;bindings.push({bindingId:'main',main:true,projectId:item.id,recordKey:item.record_key,path:item.repository,state:'resolved'});hosted.update({projects:raw});}};
      const hosted=Directory.mount(root,{snapshot:{projects:raw},organization:adapter,embedded:true,onCopyCommand:command=>copies.push(command),
        local:(item,place)=>{locals.push([item,place]);return document.createElement('span');},launch:item=>{launches.push(item);return true;}});
      const out={}, rows=()=>[...root.querySelectorAll('.dir-row')], title=()=>root.querySelector('.dir-title'),search=root.querySelector('input[type=search]');
      const searchFor=value=>{search.value=value;search.dispatchEvent(new Event('input',{bubbles:true}));};
      out.oneGroupPerID=rows().length===2&&root.querySelector('.dir-groups button[aria-pressed=true] small').textContent==='2';
      out.noArbitraryControl=!locals.some(([item])=>item.id==='site')&&!rows().find(row=>row.querySelector('.dir-title').textContent==='site').querySelector('.dir-go[data-type=copy]');
      out.noCheckoutPaths=!root.querySelector('.dir-checkout')&&rows().every(row=>!row.textContent.includes('/synthetic/')&&!row.textContent.includes('copies'));
      searchFor('copy-search');out.memberAliasSearch=rows().length===1&&title().textContent==='site';
      search.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true}));
      out.ambiguousKeyboardDetails=root.querySelector('dialog').open&&!copies.length&&!launches.length;
      const sheet=()=>root.querySelector('dialog');
      out.neutralFacts=sheet().textContent.includes('Project IDsite')&&sheet().textContent.includes('Main folderNot selected')&&!sheet().textContent.includes('Original nameProject folder selection');
      out.relatedEvidence=sheet().textContent.includes('/synthetic/original')&&sheet().textContent.includes('/synthetic/secondary')&&sheet().textContent.includes('original warning')&&sheet().textContent.includes('secondary warning');
      const chooser=sheet().querySelector('select');chooser.value=one.record_key;sheet().querySelector('form').dispatchEvent(new Event('submit',{bubbles:true,cancelable:true}));
      await new Promise(resolve=>setTimeout(resolve,0));
      out.explicitRawSelection=selected===one;
      out.originalOnly=title().textContent==='Private original'&&rows().length===1&&!rows()[0].textContent.includes('/synthetic/');
      out.secondaryNamespaceNotTransferred=sheet().textContent.includes('GroupUnassigned');
      searchFor('Copy namespace');out.secondaryNamespaceSearch=rows().length===1&&title().textContent==='Private original';searchFor('copy-search');
      out.rawCallbacks=locals.filter(([item])=>item.id==='site').every(([item])=>item===one);
      out.rawDuplicatePinRestriction=!root.querySelector('.dir-row .dir-pin');
      hosted.closeDetails();search.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true}));out.launchUsesMain=launches.length===1&&launches[0]===one;
      searchFor('');root.querySelector('.dir-view').click();out.cardsNoPaths=[...root.querySelectorAll('.dir-card')].every(card=>!card.textContent.includes('/synthetic/')&&!card.querySelector('.dir-checkout'));
      hosted.destroy();history.replaceState(null,'','/?group=projects&entry='+encodeURIComponent(two.record_key));
      const linked=Directory.mount(root,{snapshot:{projects:raw},organization:adapter});out.secondaryDeepLink=root.querySelector('dialog').open&&root.querySelector('dialog h2').textContent==='Private original';
      linked.update({projects:[two,other,tool]});out.missingChoiceNoPromotion=root.querySelector('dialog').open&&root.querySelector('dialog').textContent.includes('AID cannot match the main folder you chose right now')&&!root.querySelector('dialog .dir-command');
      linked.resetPrivacy();out.privacyScrub=!root.textContent.includes('/synthetic/')&&!root.querySelector('dialog').open;linked.destroy();history.replaceState(null,'','/');
      out.recordsUnchanged=JSON.stringify(raw)===before;
      return out;
    });
    for (const [name,passed] of Object.entries(projects)) assert.equal(passed,true,`${width}px project folders: ${name}`);
    projectChecks += Object.keys(projects).length;
  }
  assert.deepEqual(errors,[],'no page error');
  await page.close();
  return Object.keys(result).length + Object.keys(launcher).length + Object.keys(mobile).length + 11 + hostChecks + Object.keys(organization).length + projectChecks;
}
