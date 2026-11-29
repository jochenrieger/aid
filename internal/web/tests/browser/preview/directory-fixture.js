/* Synthetic examples only. Never serve or package this file. */
(function () {
  const now = new Date().toISOString();
  const expires = new Date(Date.now()+3600000).toISOString();
  const endpoint = (label,state) => ({id:label.toLowerCase(),label,url:'https://example.com',state,checked_at:now,expires_at:expires,check:state==='ready'?'Declared application identity':'HTTP response'});
  window.DIRECTORY_FIXTURE={generated_at:now,metadata_at:now,projects:[
    {id:'field-notes',record_key:'project:field-notes',name:'Field notes',purpose:'Keep the articles, references and ideas you want to find again.',scope:'personal',kind:'project',involvement:'active',work_areas:['Research','Writing'],pinned:true,capabilities:['Save links','Compare sourced product offers'],endpoints:[endpoint('Local','unreachable'),endpoint('Live','ready')]},
    {id:'studio-atlas',record_key:'project:studio-atlas',name:'Studio atlas',purpose:'Explore the studio’s selected work and the thinking behind it.',scope:'agency',kind:'project',involvement:'parked',work_areas:['Design'],endpoints:[endpoint('Live','reachable')]},
    {id:'type-check',record_key:'tool:type-check',owner_id:'studio-atlas',name:'Type check',purpose:'Inspect font coverage before handing a website to production.',scope:'personal',kind:'tool',involvement:'active',work_areas:['Design','Development'],capabilities:['Audit fonts','Check glyph coverage'],entry_document:'README.md',endpoints:[]},
    {id:'northwind',record_key:'project:northwind',name:'Northwind portal',purpose:'A shared workspace for a fictional customer’s project resources.',scope:'customer',customer:'Example customer',kind:'project',involvement:'to-review',work_areas:['Development'],endpoints:[endpoint('Local','unknown'),endpoint('Live','auth-required')]},
    {id:'weekend-index',record_key:'project:weekend-index',name:'Weekend index',purpose:'Collect places to visit and routes to explore on a free afternoon.',scope:'personal',kind:'project',involvement:'parked',work_areas:['Research'],endpoints:[{...endpoint('Local','ready'),expires_at:'2020-01-01T00:00:00Z'}],provenance:{stale:true,errors:[]}},
    {id:'archive-kit',record_key:'tool:archive-kit',name:'Archive kit',purpose:'Read the original examples from a completed tooling experiment.',scope:'unknown',kind:'tool',lifecycle:'reference',work_areas:['Development'],endpoints:[]}
  ]};
})();
