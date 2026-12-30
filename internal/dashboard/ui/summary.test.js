const assert=require("node:assert/strict");
const {summary}=require("./ledger.js");
const at="2026-01-01T00:00:00Z",now=Date.parse(at);
const snap={lanes:{list:[
 {agent:"agent-zulu",verdict:"LIVE",host:"host-beta",on:"item-7",workstream:"stream-q"},
 {agent:"agent-alpha",verdict:"LIVE",host:"host-acme",detail:"warning-text"}]},
 items:[{id:"item-7",from:"agent-alpha",to:"owner",title:"subject-secret",for_owner:true},{id:"item-8",to:"agent-zulu",title:"subject-other"}],
 attention:[{severity:"critical",title:"attention-text",detail:"command-text"}]};
const lane=(agent,done,active)=>({agent,done,active});
const fabric={generated_at:at,work:{total:20,done:17,in_progress:6},lanes:[lane("agent-zulu",9,2),lane("agent-mike",0,1),lane("agent-bravo",4,0),lane("agent-alpha",4,3)],
 tasks:{rows:[{agent:"agent-zulu",subject:"subject-task",status:"in-progress"}]},activity:[{agent:"agent-zulu",task_id:"task-id-x"}]};
const h=summary(snap,fabric,{now});
assert.doesNotMatch(h,/agent-|host-|subject-|item-|task-|stream-|-text/);
assert.match(h,/>20<[\s\S]*17 · 85%[\s\S]*>6<[\s\S]*>1<\/div><div class="l">Needs you/);
// Letters follow the rank, ties by sorted id; a worker with nothing done is not ranked.
assert.match(h,/Worker A<\/td><td class="num">9 done[\s\S]*Worker B<\/td><td class="num">4 done[\s\S]*Worker C<\/td><td class="num">4 done/);
assert.doesNotMatch(h,/Worker D/);
assert.match(h,/Computer 1<\/td><td class="num">3 in progress[\s\S]*Computer 2<\/td><td class="num">2 in progress[\s\S]*Computer not reported<\/td><td class="num">1 in progress/);
assert.doesNotMatch(h,/not updated/);
assert.match(summary(snap,fabric,{now,failed:true}),/not updated recently/);
assert.match(summary(snap,{...fabric,lanes:[{agent:"agent-zulu",active:1}]},{now}),/per worker are not available/);
assert.match(summary(snap,null,{now}),/unknown[\s\S]*Computer information is not available/);
assert.doesNotMatch(summary({...snap,private_details_withheld:true},fabric,{now}),/Jobs done|Worker|Computer/);
assert.doesNotMatch(summary(null,fabric,{now}),/Jobs done/);
