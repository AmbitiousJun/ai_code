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
