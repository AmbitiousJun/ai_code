const {test}=require('node:test');
const assert=require('node:assert/strict');
const {EventEmitter}=require('node:events');
const runner=require('../src/runner'),manual=require('../src/manual');
const {abortable}=require('../src/browser-lifecycle');
const turn=()=>new Promise(resolve=>setImmediate(resolve));
const deferred=()=>{let resolve,reject;const promise=new Promise((yes,no)=>{resolve=yes;reject=no;});return {promise,resolve,reject};};

async function harness(t,replay=()=>new Promise(()=>{})) {
  const finished=deferred();let hooks,runSignal;
  t.mock.method(runner,'runOne',async(row,cfg,cache,signal,emit,library,shot,preview,manualHooks,control)=>{
    hooks=manualHooks;runSignal=signal;
    return abortable(()=>finished.promise,AbortSignal.any([signal,control.closeSignal]));
  });
  const file=require.resolve('../src/browser-session');delete require.cache[file];
  const {BrowserSession}=require(file);
  t.after(()=>{delete require.cache[file];});
  const events=[],session=new BrowserSession({vars:{},device:{},phase:'replay'},{},null,e=>events.push(e));
  t.mock.method(session,'replayPrimitive',(method,args,state)=>replay(state.page,args,state.signal,state.emit));
  const opening=session.open(),first=new AbortController(),page=new EventEmitter();
  const interaction=hooks.interact(page,{paths:new Set()},first.signal);
  await opening;
  return {session,hooks,first,page,events,interaction,finished,runSignal};
}

test('pending replay waits for the next generation; late old replay cannot publish to it',{timeout:2000},async t=>{
  const old=deferred();let calls=0,oldEmit;
  const h=await harness(t,(page,path,signal,emit)=>{calls++;if(calls===1){oldEmit=emit;return old.promise;}return Promise.resolve();});
  const replay=h.session.call('replay-state',{path:{}});
  replay.catch(()=>{});
  await turn();h.first.abort(Error('restart'));await h.interaction;await turn();
  assert.equal(h.session.reopenWaiters.length,1);
  const second=new AbortController(),nextPage=new EventEmitter();
  const interaction=h.hooks.interact(nextPage,{paths:new Set()},second.signal);
  await assert.rejects(replay,/ENGINE_RESTART/);
  await h.session.call('replay-state');
  assert.equal(calls,2);assert.equal(h.session.page,nextPage);
  oldEmit({kind:'recordStep',name:'stale'});old.reject(Error('old renderer reply'));await turn();
  assert.ok(!h.events.some(e=>e.name==='stale'));
  await h.session.call('close');await interaction;h.finished.resolve({});await h.session.running;
  assert.equal(h.session.reopenWaiters.length,0);
});

test('close persists through the recovery gap and settles every reopen waiter',{timeout:2000},async t=>{
  const h=await harness(t);
  const replay=h.session.call('replay-state',{path:{}}),rejected=assert.rejects(replay,/已关闭/);
  await turn();h.first.abort(Error('restart'));await h.interaction;await turn();
  assert.equal(h.session.reopenWaiters.length,1);
  await h.session.call('close');await rejected;await h.session.running;
  assert.equal(h.session.closeController.signal.aborted,true);assert.equal(h.session.reopenWaiters.length,0);
  await h.hooks.interact(new EventEmitter(),{},new AbortController().signal);
  assert.equal(h.session.generation,1);assert.equal(h.session.page,h.page);
});

test('exhausted recovery and user cancellation reject pending operations without advancing work',{timeout:2000},async t=>{
  for (const cancel of [false,true]) {
    await t.test(cancel?'cancel':'exhaustion',async t=>{
      const h=await harness(t);
      const replay=h.session.call('replay-state',{path:{}}),error=Object.assign(Error('exhausted'),{code:'ENGINE_REPLAY_EXHAUSTED'});
      const rejected=assert.rejects(replay,error=>cancel?error.name==='AbortError':error.code==='ENGINE_REPLAY_EXHAUSTED');
      await turn();h.first.abort(Error('restart'));await h.interaction;await turn();
      const running=assert.rejects(h.session.running,error=>cancel?error.name==='AbortError':error.code==='ENGINE_REPLAY_EXHAUSTED');
      if(cancel)h.session.cancel();else h.finished.reject(error);
      await rejected;await running;
      assert.equal(h.session.reopenWaiters.length,0);assert.equal(h.session.generation,1);
    });
  }
});

test('close does not normalize an unrelated cleanup failure',{timeout:2000},async t=>{
  const h=await harness(t),failure=Object.assign(Error('process still alive'),{code:'ENGINE_CLEANUP_FAILED'});
  h.first.abort(Error('restart'));await h.interaction;
  // A real runner can reject from finally even after the close signal fired.
  const file=require.resolve('../src/browser-session');delete require.cache[file];
  t.mock.method(runner,'runOne',async(row,cfg,cache,signal)=>{
    await new Promise(resolve=>signal.addEventListener('abort',resolve,{once:true}));throw failure;
  });
  const {BrowserSession}=require(file),session=new BrowserSession({vars:{},device:{}},{},null,()=>{});
  const opening=assert.rejects(session.open(),error=>error===failure);
  await session.call('close');
  await opening;await assert.rejects(session.running,error=>error===failure);
  h.finished.resolve({});await h.session.running;
});
