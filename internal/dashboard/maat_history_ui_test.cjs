'use strict';
// Inert node:test controller/DOM controls. No browser, network, engine or model.
const test=require('node:test');const assert=require('node:assert/strict');
const ui=require('./ui/maat-history.js');
const page=(snapshot='s',next='')=>({cases:[],summary:{total:0},history:{coverage:'complete',snapshot,query_id:'q',next_cursor:next,count_scope:'query',total_complete:true,total:0}});
function pending(){let resolve,reject;const promise=new Promise((a,b)=>{resolve=a;reject=b});return{promise,resolve,reject}}
function response(value){return{ok:true,json:async()=>value}}
test('late success and failure cannot overwrite latest committed page',async()=>{
 for(const failure of [false,true]){
  const a=pending(),b=pending();let calls=0;const c=ui.createRead(()=>[a,b][calls++].promise,'/read',()=>{},ui.validateCases);
  const first=c.start({q:'old'}),second=c.start({q:'new'});b.resolve(response(page('new')));await second;
  if(failure)a.reject(Error('late old failure'));else a.resolve(response(page('old')));await first;
  assert.equal(c.state.data.history.snapshot,'new');assert.equal(c.state.error,'');assert.equal(c.state.params.q,'new');c.dispose();
 }
});
test('continuation retains filters and rejects changed snapshot without committing',async()=>{
 const urls=[];const c=ui.createRead(async url=>{urls.push(url);return response(page(urls.length===1?'s':'changed','opaque'))},'/read',()=>{},ui.validateCases);
 await c.start({q:'needle',scope:'system-one',limit:50});await c.start(c.state.params,'opaque');
 assert.match(urls[1],/cursor=opaque/);assert.match(urls[1],/q=needle/);assert.equal(c.state.data.history.snapshot,'s');assert.match(c.state.error,/Snapshot changed/);
 const count=urls.length;await c.start({q:'other'},'opaque');assert.equal(urls.length,count);c.dispose();
});
test('cancelled draft and disposed view own no late commits',async()=>{
 for(const mode of ['invalidate','dispose']){const p=pending();let commits=0;const c=ui.createRead(()=>p.promise,'/read',()=>{commits++},ui.validateCases);
  const read=c.start({q:'old'});c[mode]();const before=commits;p.resolve(response(page('late')));await read;assert.equal(commits,before);assert.equal(c.state.data,null);
 }
});
test('partial is not complete empty and never exposes provisional cases',()=>{
 const partial=page();partial.history.coverage='partial';partial.history.total_complete=false;delete partial.history.total;
 ui.validateCases(partial);partial.cases=[{id:'provisional'}];assert.throws(()=>ui.validateCases(partial),/Provisional/);
 assert.throws(()=>ui.validateCases({}),/Invalid/);const d=page();d.history.count_scope='after-cursor';d.history.total_complete=false;delete d.history.total;ui.validateCases(d);
});
test('existing System One basis and prescribed recovery remain visible text',()=>{
 const text=ui.caseBasis({status:'resolved',kind:'system one screen',system_one:{gate:'block',feather_weight:80,subject:{head_sha:'abc'},floor:{checks:[{name:'floor',passed:false}]},findings:[{claim:'retained claim',fix_hint:'guided action'}],escalation:{reason:'owner review'}},next_action:{steps:[{level:1,title:'Recover',detail:'safe next step'}]},system_one_calibration:{frontier_evidence:'receipt:independent'}});
 for(const value of ['retained claim','guided action','safe next step','receipt:independent','owner review','abc'])assert.ok(text.includes(value),value);
});
// Minimal browser DOM seam drives the shipped mount/control callbacks; its
// assertions inspect actual textContent, never synthesized backend records.
class Node{constructor(tag){this.tag=tag;this.children=[];this.value='';this.textContent='';this.disabled=false;this.parent=null}appendChild(n){n.parent=this;this.children.push(n)}replaceChildren(){this.children=[]}setAttribute(){}remove(){if(this.parent)this.parent.children=this.parent.children.filter(n=>n!==this)} }
function descendants(n){return[n,...n.children.flatMap(descendants)]}
function text(n){return[n.textContent,...n.children.map(text)].join(' ')}
test('real Continue Load older Retry and canonical archive detail/history controls',async()=>{
 const beforeDoc=global.document,beforeFetch=global.fetch;global.document={createElement:t=>new Node(t)};
 const calls=[];let caseCalls=0;
 global.fetch=async url=>{calls.push(url);const q=new URL(url,'http://inert').searchParams;
  if(url.startsWith('/api/maat/casebook')){caseCalls++;const p=page();if(caseCalls===1){p.history.coverage='partial';p.history.total_complete=false;p.history.next_cursor='scan-cursor'}else if(caseCalls===2){p.history.next_cursor='older-cursor';p.history.count_scope='after-cursor';p.history.total_complete=false;delete p.history.total}else if(caseCalls===3){return{ok:false,json:async()=>({code:'snapshot_changed'})}}return response(p)}
  if(q.get('mode')==='detail')return response({id:'a'.repeat(64),revision:2,title:'Retained',content:'Canonical detail',origins:[],references:[]});
  if(q.get('mode')==='history')return response({items:[],total:2,next_cursor:'archive-cursor'});
  return response({items:[{id:'a'.repeat(64),revision:2,title:'Retained'}],total:1,withheld:0,coverage:{}});
 };
 const root=new Node('root');let dispose;
 const flush=async()=>{for(let i=0;i<10;i++)await Promise.resolve()};
 const click=label=>{const b=descendants(root).find(n=>n.tag==='button'&&n.textContent===label);assert.ok(b,label);assert.equal(b.disabled,false,label);b.onclick()};
 try{dispose=ui.mount(root);await flush();assert.match(text(root),/Scan incomplete; no provisional/);click('Continue scan');await flush();assert.match(text(root),/Whole-query total not established/);click('Load older');await flush();assert.match(text(root),/snapshot_changed/);click('Retry');await flush();
  click('Detail / provenance');await flush();assert.match(text(root),/Canonical detail/);click('Version history');await flush();assert.ok(calls.some(u=>u.includes('mode=history')));assert.ok(calls.some(u=>u.includes('cursor=scan-cursor')));assert.ok(calls.some(u=>u.includes('cursor=older-cursor')));
 }finally{if(dispose)dispose();global.document=beforeDoc;global.fetch=beforeFetch}
});

test('literal search guidance stays actionable without manufacturing an empty result',async()=>{
 let count=0;const retained={items:[],total:0,withheld:0,coverage:{}};
 const message='invalid_search_query: enter literal words; advanced search operators are not supported';
 const c=ui.createRead(async()=>++count===1?response(retained):{ok:false,json:async()=>({code:'invalid_search_query',message})},'/api/maat/knowledge',()=>{},ui.validateKnowledge);
 await c.start({query:'archive-drift'});assert.equal(c.state.data,retained);
 await c.start({query:'---'});assert.equal(c.state.error,message);assert.equal(c.state.data,null);c.dispose();
});

test('disk growth presents exact safe measurements and refuses rounded integers',()=>{
 const growth={schema:'sirsi.maat.disk-growth-alert.v1',before_at:'2026-12-01T00:00:00Z',after_at:'2026-12-02T00:00:00Z',before_allocated_bytes:10,after_allocated_bytes:110,bytes_per_day:100,threshold_bytes_per_day:1,max_depth:0,excluded_count:1};
 const normal=ui.caseBasis({disk_growth_alert:growth});
 assert.match(normal,/10 → 110 bytes; 100 bytes\/day; threshold 1 bytes\/day/);
 assert.match(normal,/not guaranteed reclaimable/);assert.match(normal,/no cleanup is authorized/);
 const unsafe=JSON.parse('{"schema":"sirsi.maat.disk-growth-alert.v1","before_at":"a","after_at":"b","before_allocated_bytes":10,"after_allocated_bytes":9007199254740993,"bytes_per_day":9007199254740993,"threshold_bytes_per_day":1,"max_depth":0,"excluded_count":0}');
 const basis=ui.caseBasis({disk_growth_alert:unsafe});assert.match(basis,/exact measurements unavailable/);assert.doesNotMatch(basis,/9007199254740992/);
 const receipt=ui.caseReceiptJSON({disk_growth_alert:unsafe});assert.match(receipt,/Exact number unavailable/);assert.doesNotMatch(receipt,/9007199254740992/);
 assert.match(ui.caseBasis({disk_growth_alert:{schema:'future.v2'}}),/unsupported advisory format/);
 const future=JSON.parse('{"schema":"future.v2","nested":{"observations":[9007199254740993,1.0000000000000001]}}');
 const futureReceipt=ui.caseReceiptJSON({disk_growth_alert:future});
 assert.match(futureReceipt,/Exact number unavailable/);assert.doesNotMatch(futureReceipt,/9007199254740992/);
 assert.equal(JSON.parse(futureReceipt).disk_growth_alert.nested.observations[1],'Exact number unavailable in browser; inspect the CLI receipt.');
});

test('mounted history does not render rounded nested future receipt numbers',async()=>{
 const beforeDoc=global.document,beforeFetch=global.fetch;global.document={createElement:t=>new Node(t)};
 const p=page();p.cases=[JSON.parse('{"id":"future","why":"retained evidence","disk_growth_alert":{"schema":"future.v2","values":[{"bytes":9007199254740993}]}}')];
 global.fetch=async url=>url.startsWith('/api/maat/casebook')?response(p):response({items:[],total:0,withheld:0,coverage:{}});
 const root=new Node('root');let dispose;
 try{dispose=ui.mount(root);for(let i=0;i<10;i++)await Promise.resolve();
  assert.match(text(root),/unsupported advisory format/);assert.match(text(root),/Exact number unavailable/);
  assert.match(text(root),/retained evidence/);assert.doesNotMatch(text(root),/9007199254740992/);
 }finally{if(dispose)dispose();global.document=beforeDoc;global.fetch=beforeFetch}
});

test('historical receipt binds the selected case and never authorizes action',()=>{
 const a='a'.repeat(64),b='b'.repeat(64),c='c'.repeat(64);
 const row={kind:'failure memory preflight',determination:'pass',evidence:`maat-failure-memory:receipt-sha256=${a};action-sha256=${b};registry-sha256=${c}`,failure_memory_receipt:{receipt_sha256:a,action_sha256:b,registry_sha256:c,store_binding:{state:'initialized'}}};
 const projection={schema:'sirsi.maat.historical-receipt-projection.v1',receipt_sha256:a,action_manifest_sha256:b,registry_snapshot_sha256:c,historical_decision:'pass',evaluated_at_utc:'time',read_at_utc:'time',registry_relation:'same',freshness:'historical',action_authorized:false,details_withheld:true};
 assert.ok(ui.receiptReference(row));ui.validateReceipt(projection,row);
 for(const bad of [{...projection,action_authorized:true},{...projection,receipt_sha256:'d'.repeat(64)},{...projection,details_withheld:false},{...projection,freshness:'current'}])assert.throws(()=>ui.validateReceipt(bad,row),/unavailable/);
 assert.equal(ui.receiptReference({...row,evidence:row.evidence+';extra'}),null);
 assert.equal(ui.receiptReference({...row,failure_memory_receipt:{...row.failure_memory_receipt,store_binding:{state:'legacy-explicit'}}}),null);
});

test('case query change cancels a pending receipt and discards its late response',async()=>{
 const beforeDoc=global.document,beforeFetch=global.fetch;global.document={createElement:t=>new Node(t)};
 const a='a'.repeat(64),b='b'.repeat(64),c='c'.repeat(64),request=pending();let signal;
 const row={kind:'failure memory preflight',determination:'pass',evidence:`maat-failure-memory:receipt-sha256=${a};action-sha256=${b};registry-sha256=${c}`,failure_memory_receipt:{receipt_sha256:a,action_sha256:b,registry_sha256:c,store_binding:{state:'initialized'}}};
 const p=page();p.cases=[row];
 global.fetch=async (url,options)=>{if(url.startsWith('/api/maat/historical-receipt')){signal=options.signal;return request.promise}return url.startsWith('/api/maat/casebook')?response(p):response({items:[],total:0,withheld:0,coverage:{}})};
 const root=new Node('root');let dispose;const flush=async()=>{for(let i=0;i<12;i++)await Promise.resolve()};
 try{dispose=ui.mount(root);await flush();const button=descendants(root).find(n=>n.tag==='button'&&n.textContent==='View historical receipt');assert.ok(button);const pendingClick=button.onclick();
  const form=descendants(root).find(n=>n.tag==='form');form.oninput();assert.equal(signal.aborted,true);
  request.resolve(response({schema:'sirsi.maat.historical-receipt-projection.v1',receipt_sha256:a,action_manifest_sha256:b,registry_snapshot_sha256:c,historical_decision:'pass',evaluated_at_utc:'time',read_at_utc:'time',registry_relation:'same',freshness:'historical',action_authorized:false,details_withheld:true}));await pendingClick;await flush();assert.doesNotMatch(text(root),/Historical only/);
 }finally{if(dispose)dispose();global.document=beforeDoc;global.fetch=beforeFetch}
});

test('case receipt control displays only the verified historical projection',async()=>{
 const beforeDoc=global.document,beforeFetch=global.fetch;global.document={createElement:t=>new Node(t)};
 const a='a'.repeat(64),b='b'.repeat(64),c='c'.repeat(64),calls=[];
 const row={kind:'failure memory preflight',determination:'pass',evidence:`maat-failure-memory:receipt-sha256=${a};action-sha256=${b};registry-sha256=${c}`,failure_memory_receipt:{receipt_sha256:a,action_sha256:b,registry_sha256:c,store_binding:{state:'initialized'}}};
 const p=page('journal-snapshot');p.cases=[row];
 const projection={schema:'sirsi.maat.historical-receipt-projection.v1',receipt_sha256:a,action_manifest_sha256:b,registry_snapshot_sha256:c,historical_decision:'pass',evaluated_at_utc:'time',read_at_utc:'time',registry_relation:'same',freshness:'historical',action_authorized:false,details_withheld:true};
 global.fetch=async (url,options)=>{calls.push({url,options});return url.startsWith('/api/maat/historical-receipt')?response(projection):url.startsWith('/api/maat/casebook')?response(p):response({items:[],total:0,withheld:0,coverage:{}})};
 const root=new Node('root');let dispose;const flush=async()=>{for(let i=0;i<12;i++)await Promise.resolve()};
 try{dispose=ui.mount(root);await flush();const button=descendants(root).find(n=>n.tag==='button'&&n.textContent==='View historical receipt');assert.ok(button);await button.onclick();await flush();
  assert.match(text(root),/Historical only · no action authorized/);assert.match(text(root),/details_withheld/);
  const request=calls.find(x=>x.url.startsWith('/api/maat/historical-receipt'));assert.equal(request.options.cache,'no-store');assert.equal(request.options.headers['X-Sirsi-Receipt-Read'],'1');const query=new URL(request.url,'http://inert').searchParams;assert.equal(query.get('evidence'),row.evidence);assert.equal(query.get('snapshot'),'journal-snapshot');
 }finally{if(dispose)dispose();global.document=beforeDoc;global.fetch=beforeFetch}
});

test('case receipt tells the user to restart when history changes',async()=>{
 const beforeDoc=global.document,beforeFetch=global.fetch;global.document={createElement:t=>new Node(t)};
 const a='a'.repeat(64),b='b'.repeat(64),c='c'.repeat(64);
 const row={kind:'failure memory preflight',determination:'pass',evidence:`maat-failure-memory:receipt-sha256=${a};action-sha256=${b};registry-sha256=${c}`,failure_memory_receipt:{receipt_sha256:a,action_sha256:b,registry_sha256:c,store_binding:{state:'initialized'}}};
 const p=page();p.cases=[row];global.fetch=async url=>url.startsWith('/api/maat/historical-receipt')?{ok:false,status:409}:url.startsWith('/api/maat/casebook')?response(p):response({items:[],total:0,withheld:0,coverage:{}});
 const root=new Node('root');let dispose;try{dispose=ui.mount(root);for(let i=0;i<12;i++)await Promise.resolve();const button=descendants(root).find(n=>n.tag==='button'&&n.textContent==='View historical receipt');assert.ok(button);await button.onclick();assert.match(text(root),/History changed. Restart the history query/);}finally{if(dispose)dispose();global.document=beforeDoc;global.fetch=beforeFetch}
});

test('unavailable casebook reports a useful local-dashboard message',async()=>{
 const c=ui.createRead(async()=>({ok:false,status:404,json:async()=>{throw Error('not JSON')}}),'/api/maat/casebook',()=>{},ui.validateCases);
 await c.start({});assert.match(c.state.error,/compatible local dashboard/);c.dispose();
});

test('mounted casebook shows local guidance and retry when unavailable',async()=>{
 const beforeDoc=global.document,beforeFetch=global.fetch;global.document={createElement:t=>new Node(t)};
 global.fetch=async url=>url.startsWith('/api/maat/casebook')?{ok:false,status:404}:response({items:[],total:0,withheld:0,coverage:{}});
 const root=new Node('root');let dispose;
 try{dispose=ui.mount(root);for(let i=0;i<12;i++)await Promise.resolve();assert.match(text(root),/compatible local dashboard/);assert.ok(descendants(root).some(n=>n.tag==='button'&&n.textContent==='Retry'));}
 finally{if(dispose)dispose();global.document=beforeDoc;global.fetch=beforeFetch}
});
