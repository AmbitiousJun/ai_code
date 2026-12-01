const {test}=require('node:test');
const assert=require('node:assert/strict');
const {getEventListeners,once}=require('node:events');
const {spawn,execFile}=require('node:child_process');
const {abortable,closeBrowser}=require('../src/browser-lifecycle');
const never=()=>new Promise(()=>{});

test('generation cancellation interrupts an operation that never settles and removes its listener',async()=>{
  const controller=new AbortController(),reason=Error('restart');
  let rejectLate;
  const operation=abortable(()=>new Promise((resolve,reject)=>{rejectLate=reject;}),controller.signal);
  await Promise.resolve();
  controller.abort(reason);
  await assert.rejects(operation,error=>error===reason);
  assert.equal(getEventListeners(controller.signal,'abort').length,0);
  rejectLate(Error('late protocol failure'));
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(await abortable(()=>42,new AbortController().signal),42);
});

test('cleanup has one total budget even when close and kill never settle after process exit',{timeout:2000},async()=>{
  let kills=0,browserCloses=0;
  const server={process:()=>({pid:1,exitCode:0}),close:never};
  const browser={close:()=>{browserCloses++;return never();}};
  const stop=()=>{kills++;return never();};
  const started=Date.now();
  await closeBrowser(server,browser,{close:never},stop,false,20);
  assert.equal(kills,1);
  assert.equal(browserCloses,0);
  assert.ok(Date.now()-started<1000);
  await closeBrowser(server,browser,null,stop,true,20);
  assert.ok(kills>=2);
});

test('cleanup independently terminates the current browser OS process tree when Playwright kill stalls',{timeout:7000},async t=>{
  let descendant;
  const child=spawn(process.execPath,['-e',`const {spawn}=require('node:child_process');const child=spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:'ignore',windowsHide:true});console.log(child.pid);setInterval(()=>{},1000);`],
    {stdio:['ignore','pipe','ignore'],windowsHide:true,detached:process.platform!=='win32'});
  t.after(async()=>{
    // The parent can die before an assertion, so independently clean the known
    // descendant PID as well as the test's original process tree.
    for(const pid of [child.pid,descendant].filter(Boolean)) {
      if(process.platform==='win32') await new Promise(resolve=>execFile('taskkill',['/PID',String(pid),'/T','/F'],{windowsHide:true,timeout:2000},resolve));
      else {try{process.kill(pid===child.pid?-pid:pid,'SIGKILL');}catch{}}
    }
  });
  const [bytes]=await once(child.stdout,'data');descendant=Number(bytes.toString().trim());
  assert.ok(descendant>0);
  const server={process:()=>child,close:never};
  await closeBrowser(server,null,{close:never},never,false,20);
  assert.throws(()=>process.kill(child.pid,0),error=>error.code==='ESRCH');
  assert.throws(()=>process.kill(descendant,0),error=>error.code==='ESRCH');
});

test('a cleanup failure remains a failure when cancellation is already in progress',{timeout:2000},async t=>{
  const lifecycle=require('../src/browser-lifecycle'),{chromium}=require('playwright'),{EventEmitter}=require('node:events');
  const failure=Object.assign(Error('process still alive'),{code:'ENGINE_CLEANUP_FAILED'});
  t.mock.method(lifecycle,'closeBrowser',async()=>{throw failure;});
  const server=new EventEmitter();Object.assign(server,{kill:never,wsEndpoint:()=>''});
  let connected;const connecting=new Promise(resolve=>{connected=resolve;});
  t.mock.method(chromium,'launchServer',async()=>server);
  t.mock.method(chromium,'connect',()=>{connected();return never();});
  const file=require.resolve('../src/runner');delete require.cache[file];
  t.after(()=>{delete require.cache[file];});
  const {runOne}=require(file),controller=new AbortController();
  const running=runOne({device:{engine:'chromium'},phase:'load'},{},null,controller.signal,()=>{},[],undefined,undefined,undefined,{probeMs:3000,stallMs:30000});
  await connecting;controller.abort(Error('close requested'));
  await assert.rejects(running,error=>error===failure);
});
