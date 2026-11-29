import test from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { PROJECT_CHOICES, FLEET_CHOICES, validSourceRequest, validateSourcePreview, validateSourceApply, confirmsSourceTargets, sourceReady, sourceOutcome, sourceResultText } from "../static/setup-source-model.js";
const iid = p => `${p}_${Buffer.alloc(16).toString("base64url")}`;
const project = {schema:"cag-project/2",name:"Atlas",kind:"personal",org:"jr",hosting:"local",phase:"build",cadence:"weekly",importance:"normal",entry:"README.md"};
const fleet = {classification:"project",development_state:"active",note:"",work_context:null};
const body = () => ({rootId:iid("rt"),candidateId:iid("cd"),project:{...project},fleet:{...fleet}});
const file = target => ({target,relativePath:target === "fleet.yml" ? target : "atlas/PROJECT.yml",digestBefore:null,patch:"@@ -0,0 +1 @@\n+<script>literal</script>"});
const preview = () => ({previewId:iid("pv"),expiresAt:"2026-10-16T20:00:00Z",applyAllowed:true,files:[file("PROJECT.yml"),file("fleet.yml")],refusals:[]});
test("optional project schema has no mandatory fields and fleet schema choices match",async()=>{
 const p=JSON.parse(await readFile(new URL("../../../internal/catalogue/internal/schema/project.schema.json",import.meta.url)));
 const f=JSON.parse(await readFile(new URL("../../../internal/catalogue/internal/schema/fleet.schema.json",import.meta.url)));
 assert.equal(p.required, undefined);
 for(const [k,v] of Object.entries(FLEET_CHOICES))assert.deepEqual(v,k==="work_context"?f.$defs.workContext.enum:f.properties.projects.items.properties[k].enum);
});
test("source forms require exactly selected schema-complete targets and explicit nullable context",()=>{
 assert.ok(validSourceRequest(body()));
 for(const target of ["project","fleet"]){const b=body();b[target]=null;assert.ok(validSourceRequest(b));}
 for(const edit of [b=>{b.project=b.fleet=null;},b=>delete b.project.entry,b=>b.project.org="personal",b=>b.project.namespace="mine",b=>delete b.fleet.work_context,b=>b.fleet.work_context="choice-required",b=>b.project.entry="../escape",b=>b.project.name="x".repeat(65536)]){const b=body();edit(b);assert.equal(validSourceRequest(b),false);}
});
test("preview shape is closed, ordered and has no fabricated request correlation",()=>{
 assert.equal(validateSourcePreview(preview()).files.length,2);
 const deep=preview();deep.files[0].relativePath=Array(16).fill("deep").join("/")+"/PROJECT.yml";assert.equal(validateSourcePreview(deep),deep);
 assert.ok(confirmsSourceTargets(preview(),["PROJECT.yml","fleet.yml"],"files"));
 assert.equal(confirmsSourceTargets(preview(),["fleet.yml"],"files"),false);
 for(const edit of [p=>p.rootId=iid("rt"),p=>p.previewId="pv_arbitrary",p=>p.expiresAt="yesterday",p=>p.applyAllowed=1,p=>p.refusals=[{reason:"guess"}],p=>p.files.reverse(),p=>p.files.push(file("fleet.yml")),p=>p.files[0].relativePath="../PROJECT.yml",p=>p.files[0].relativePath="line\nbreak/PROJECT.yml",p=>p.files[0].digestBefore="bad",p=>p.files[0].patch=null]){const p=preview();edit(p);assert.throws(()=>validateSourcePreview(p));}
});
test("apply preserves partial, no-op and published uncertain outcomes with strict reason vocabulary",()=>{
 const a={results:[{target:"PROJECT.yml",outcome:"failed",reason:"durability-uncertain",visible:true},{target:"fleet.yml",outcome:"refused",reason:"earlier-file-failed",visible:false}],refreshed:false};
 assert.equal(validateSourceApply(a),a);assert.match(sourceResultText(a.results[0]),/failed.*published.*Durability is unknown/);
 assert.match(sourceResultText({target:"PROJECT.yml",outcome:"applied",reason:null,visible:false}),/No replacement was needed/);
 for(const edit of [v=>v.refreshed=true,v=>v.results.reverse(),v=>v.results[0].reason="arbitrary",v=>v.results[0].visible=false,v=>v.results[0].outcome="applied",v=>v.results[1].visible=true]){const v=structuredClone(a);edit(v);assert.throws(()=>validateSourceApply(v));}
});
test("source failures do not use private revision conflicts or generic save semantics",()=>{
 for(const [s,c,o] of [[409,"preview-drift","drift"],[410,"preview-expired","expired"],[422,"external-owner","refused"],[503,"preview-capacity","unavailable"],[500,"unknown","unknown"],[403,"unexpected-origin","refused"]])assert.equal(sourceOutcome(s,c),o);
 assert.equal(sourceReady(null,null),false);
});
