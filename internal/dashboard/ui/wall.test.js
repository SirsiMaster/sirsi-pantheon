const assert=require("node:assert/strict");
const {wall}=require("./ledger.js");
const snap={lanes:{list:[
 {agent:"lane-a",verdict:"LIVE",host:"mac-one",on:"i1"},
 {agent:"lane-b",verdict:"HELD",detail:"held: backoff",open:2}]},
 items:[{id:"i1",from:"lane-b",to:"lane-a",title:"Fix <widget>",opened:"2026-01-01T00:00:00Z"},
  {id:"i2",from:"lane-a",to:"owner",title:"Pick a color",for_owner:true,opened:"2026-01-01T00:00:00Z"}]};
const section=(h,name)=>h.split("<section").find(s=>s.includes(name));
const h=wall(snap,null,{now:Date.parse("2026-01-01T01:00:00Z")});
assert.match(section(h,"Working or live"),/mac-one[\s\S]*Fix &lt;widget&gt;/);
assert.match(section(h,"Failed or stuck"),/r-danger[\s\S]*lane-b[\s\S]*held: backoff/);
assert.match(section(h,"Waits on the owner"),/Pick a color/);
assert.match(h,/Task data not available/);
assert.doesNotMatch(wall({private_details_withheld:true,...snap},null,{now:0}),/Pick a color/);
const many=Array.from({length:5},(_,i)=>({agent:"lane-b",status:"blocked",subject:"task "+i+" "+"x".repeat(200)+"\nsecond"}));
const long=section(wall(snap,{tasks:{rows:many}},{now:0}),"Failed or stuck");
assert.match(long,/task 0 x+…/);
assert.match(long,/and 2 more/);
assert.doesNotMatch(long,/task 3|second|x{90}/);
const wordy=wall({lanes:{list:[{agent:"lane-c",verdict:"HELD",detail:"y".repeat(200),open:1}]},attention:[{severity:"critical",title:"t".repeat(200),detail:"d".repeat(200)}]},null,{now:0});
assert.doesNotMatch(wordy,/y{90}|t{90}|d{90}/);
assert.match(wordy,/y+…[\s\S]*t+…[\s\S]*d+…/);
