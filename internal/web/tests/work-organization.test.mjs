import test from "node:test";
import assert from "node:assert/strict";
import { assign, assignmentCount, assignmentFor, migrationPreview, organizationAdapters, removeNamespace, rename, reorder } from "../static/work-organization.js";
const ns = [{id:"ns-one",label:"Work"},{id:"ns-two",label:"Empty"}];
const organization = () => ({namespaces:structuredClone(ns),assignments:[{bindingId:"bd-one",namespaceId:"ns-one",displayName:"Personal title"}],legacyMigration:"available"});
const binding = (key, id) => ({bindingId:id,recordKey:key,projectId:"same",path:`/synthetic/${id}`,state:"resolved",reason:null});
test("namespace operations retain identity, empty groups and aliases, and deletion reassigns atomically",()=>{
  const source = organization(), renamed = rename(source,"ns-one","Agency");
  assert.equal(renamed.namespaces[0].id,"ns-one"); assert.deepEqual(source.namespaces,ns);
  assert.equal(assignmentCount(renamed,"ns-one"),1);
  assert.deepEqual(reorder(renamed,"ns-two",-1).namespaces.map(n=>n.id),["ns-two","ns-one"]);
  const deleted = removeNamespace(renamed,"ns-one",null);
  assert.equal(deleted.namespaces[0].id,"ns-two"); assert.deepEqual(deleted.assignments,[{bindingId:"bd-one",namespaceId:null,displayName:"Personal title"}]);
  assert.throws(()=>removeNamespace(source,"ns-one","ns-one")); assert.throws(()=>removeNamespace(source,"ns-one","unknown"));
  assert.deepEqual(assign(source,"bd-one",null,null).assignments,[]);
});
test("adapters require matching resolved proofs, keep duplicate checkouts separate and never mutate source",()=>{
  const one = binding("project:same@one","bd-one"), two = binding("project:same@two","bd-two");
  const s={available:true,setup:{bindings:[one,two]}}, o={available:true,organization:organization(),bindings:[one,two].map(({path,reason,...b})=>b)};
  o.organization=assign(o.organization,"bd-two",null,"Personal title");
  const a=organizationAdapters(()=>s,()=>o), first={kind:"project",record_key:one.recordKey,id:"same",name:"Declared"}, second={...first,record_key:two.recordKey};
  const before=JSON.stringify([first,second]);
  assert.equal(a.name(first),"Personal title"); assert.equal(a.namespace(second),null); assert.equal(a.checkout(first),"/synthetic/bd-one");
  assert.notEqual(a.checkout(first),a.checkout(second)); assert.equal(JSON.stringify([first,second]),before);
  one.state="unresolved"; a.refresh(); assert.equal(a.name(first),"Declared"); assert.equal(a.namespace(first),null);
  two.projectId="different"; a.refresh(); assert.equal(a.name(second),"Declared");
  o.available=false; a.refresh(); assert.deepEqual(a.namespaces(),[]); assert.equal(a.name(first),"Declared");
});
test("migration uses only checked current bindings with explicit skip counts and never future projects",()=>{
  const b=binding("project:same@one","bd-one"), records={projects:[{kind:"project",record_key:b.recordKey,collection:"customers"},{kind:"project",record_key:"new",collection:"customers"}]};
  const o={...organization(),assignments:[]};
  assert.deepEqual(migrationPreview(records,{bindings:[b]},o,["customers"],[b.recordKey,"new"]),{bindingIds:["bd-one"],skipped:{unregistered:1,unresolved:0,"collection-unmapped":0,"already-assigned":0}});
  assert.deepEqual(migrationPreview(records,{bindings:[b]},o,[],[b.recordKey]).bindingIds,[]);
  assert.equal(migrationPreview(records,{bindings:[b]},organization(),["customers"],[b.recordKey]).skipped["already-assigned"],1);
  b.state="unresolved"; assert.equal(migrationPreview(records,{bindings:[b]},o,["customers"],[b.recordKey]).skipped.unresolved,1);
  assert.equal(assignmentFor(o,"new").namespaceId,null);
});

test("incomplete resolved bindings can have private choices, while absent and changed identities cannot inherit them",()=>{
  const b={...binding("project:incomplete@one","bd-incomplete"),projectId:null};
  const organization={namespaces:[],assignments:[{bindingId:b.bindingId,namespaceId:null,displayName:"Incomplete alias"}],legacyMigration:"not-applicable"};
  const s={available:true,setup:{bindings:[b]}},o={available:true,organization,bindings:[{bindingId:b.bindingId,recordKey:b.recordKey,projectId:null,state:"resolved"}]};
  const adapters=organizationAdapters(()=>s,()=>o),item={kind:"project",record_key:b.recordKey,id:null,name:"Declared incomplete"};
  assert.equal(adapters.name(item),"Incomplete alias");assert.equal(adapters.namespace(item),null);
  const replacement={...item,record_key:"project:incomplete@replacement"};
  assert.equal(adapters.name(replacement),"Declared incomplete");
  b.state="unresolved";b.reason="record-absent";adapters.refresh();assert.equal(adapters.name(item),"Declared incomplete");
  assert.equal(o.organization.assignments[0].displayName,"Incomplete alias");
});
