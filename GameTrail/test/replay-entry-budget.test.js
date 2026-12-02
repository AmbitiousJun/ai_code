const test=require('node:test');const assert=require('node:assert/strict');
const {BrowserSession}=require('../src/browser-session');const {loadEntry}=require('../src/explore');
test('entry retry resets navigation start timestamp',async()=>{
 let time=1000,calls=0;const original=Date.now;Date.now=()=>time;
 try {
  const observed={entry:'https://example.invalid',paths:new Set(),active:new Set(),quietMs:0,lastGET:0,entryRetry:async()=>{time=2000}};
  const page={goto:async()=>{calls++;assert.equal(observed.entryStartedAt,time);return {ok:()=>calls>1,status:()=>520}},isClosed:()=>false};
  await loadEntry(page,observed,300,new AbortController().signal);assert.equal(observed.entryStartedAt,2000);assert.equal(calls,2);
 }finally{Date.now=original}
});
test('replay begin emits remaining entry budget only when known',async()=>{
 const session={row:{vars:{}},cfg:{waitSeconds:300}};const page={on(){},off(){}};
 const state={page,observed:{entryStartedAt:Date.now()-20000},signal:new AbortController().signal};
 const begin=await BrowserSession.prototype.replayPrimitive.call(session,'replay-begin',{},state);
 assert.ok(begin.entryRemainingMs<=280000 && begin.entryRemainingMs>279000);
 state.observed.entryStartedAt=Date.now()-400000;assert.equal((await BrowserSession.prototype.replayPrimitive.call(session,'replay-begin',{},state)).entryRemainingMs,0);
 delete state.observed.entryStartedAt;assert.deepEqual(await BrowserSession.prototype.replayPrimitive.call(session,'replay-begin',{},state),{});
});


test('page wait timeout bypasses entry retry and navigation timeouts carry code',async()=>{
 for(const navigation of [false,true]) {
  let retries=0,time=1000; const original=Date.now;Date.now=()=>time;
  try {
   const observed={entry:'https://example.invalid',paths:new Set(),active:new Set(),quietMs:100,lastGET:0,entryRetry:async()=>{retries++}};
   const page={isClosed:()=>false,goto:async()=>{if(navigation)throw Object.assign(Error('navigation'),{name:'TimeoutError'});observed.active.add('held');return {ok:()=>true}},waitForTimeout:async ms=>{time+=ms}};
   await assert.rejects(loadEntry(page,observed,1,new AbortController().signal),e=>e.code==='PAGE_WAIT_TIMEOUT');
   assert.equal(retries,0);
  }finally{Date.now=original}
 }
});

test('quiet completion wins at the wait deadline',async()=>{
 let time=1000;const original=Date.now;Date.now=()=>time;
 try {
  const observed={entry:'https://example.invalid',paths:new Set(),active:new Set(),quietMs:1000,lastGET:0};
  const page={goto:async()=>({ok:()=>true}),waitForTimeout:async ms=>{time+=ms}};
  await loadEntry(page,observed,1,new AbortController().signal);
  assert.equal(time,2000);
 }finally{Date.now=original}
});
