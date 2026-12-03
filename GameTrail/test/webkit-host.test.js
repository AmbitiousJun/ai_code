const test=require('node:test'),assert=require('node:assert/strict'),{EventEmitter}=require('node:events');
const {runHost:realRunHost}=require('../src/webkit-host');
const runHost=options=>realRunHost({warmup:async()=>({}),...options});const {closeBorrowedBrowser}=require('../src/browser-lifecycle');
function server(){const s=new EventEmitter();s.process=()=>({exitCode:0});s.wsEndpoint=()=> 'ws://127.0.0.1/secret';s.close=async()=>{};s.kill=async()=>{s.killed=true};return s}
test('host close during startup cleans late server and never publishes endpoint',async()=>{
 let release,close,finished;const s=server(),ready=[];
 const work=runHost({browserType:{launchServer:()=>new Promise(r=>release=r)},spawnAudio:async()=>{throw Error('must not spawn')},ready:m=>ready.push(m),waitClose:cb=>{close=cb},finish:c=>finished=c});
 close();release(s);await work;assert.equal(ready.length,0);assert.equal(finished,0);
});
test('host publishes loopback server and owns audio cleanup',async()=>{
 let close,finished,killed=false;const s=server();const ready=[];
 await runHost({browserType:{launchServer:async opts=>{assert.equal(opts.host,'127.0.0.1');return s},executablePath:()=>'/browser'},spawnAudio:async()=>({kill:()=>killed=true}),ready:m=>ready.push(m),waitClose:cb=>{close=cb},finish:c=>finished=c});
 assert.equal(ready.length,1);await close();await new Promise(r=>setImmediate(r));assert.equal(killed,true);assert.equal(finished,0);
});
test('borrowed cleanup disconnects only its context and transport',async()=>{
 let contexts=0,connections=0;await closeBorrowedBrowser({close:async()=>connections++},{close:async()=>contexts++});assert.equal(contexts,1);assert.ok(connections>=1);
});

test('owner cleanup failure exits nonzero and still stops audio',async()=>{
 let close,finished,killed=false;const s=server();let processes=0;s.process=()=>{if(processes++===0)return {pid:123};throw Error('cleanup failure')};
 await runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>({kill:()=>killed=true}),ready:()=>{},waitClose:cb=>{close=cb},finish:c=>finished=c});
 await close();await new Promise(r=>setImmediate(r));assert.equal(finished,2);assert.equal(killed,true);
});
test('unexpected audio loss closes owner with failure so workers can reacquire',async()=>{
 let finished;const audio=new EventEmitter();audio.kill=()=>{};const s=server();
 await runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>audio,ready:()=>{},waitClose:()=>{},finish:c=>finished=c});
 audio.emit('exit',1);await new Promise(r=>setImmediate(r));assert.equal(finished,1);
});

test('host readiness waits for warmup and keeps its context alive',async()=>{
 let release,entered,close;const output=[],s=server();const retained={page:{},context:{closed:false}};
 const work=runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>({kill(){}}),warmup:async()=>{entered=true;return new Promise(resolve=>release=()=>resolve(retained))},ready:m=>output.push(m),waitClose:cb=>close=cb,finish:()=>{}});
 while(!entered)await new Promise(r=>setImmediate(r));assert.equal(output.length,0);release();await work;assert.equal(output.length,1);assert.equal(retained.context.closed,false);await close();
});
test('warmup failure closes owner without advertising a bad endpoint',async()=>{
 let finished,closed=0;const output=[],s=server();s.close=async()=>closed++;
 await runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>({kill(){}}),warmup:async()=>{throw Error('bad GPU')},ready:m=>output.push(m),waitClose:()=>{},finish:code=>finished=code});
 assert.equal(output.length,0);assert.equal(closed,1);assert.equal(finished,1);
});
test('close cancels warmup and never publishes a late ready',async()=>{
 let close,entered,finished;const output=[],failures=[],s=server();
 const work=runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>({kill(){}}),warmup:async(_type,_server,signal)=>{entered=true;await new Promise((resolve,reject)=>signal.addEventListener('abort',()=>reject(signal.reason),{once:true}))},ready:m=>output.push(m),failure:m=>failures.push(m),waitClose:cb=>close=cb,finish:code=>finished=code});
 while(!entered)await new Promise(r=>setImmediate(r));close();await work;assert.equal(output.length,0);assert.equal(finished,0);assert.deepEqual(failures,[]);
});

test('startup failures expose only fixed stage/code fields and never the original capability',async t=>{
 const {warmupWebKit}=require('../src/webkit-warmup');
 const stderr=[];t.mock.method(process.stderr,'write',chunk=>{stderr.push(String(chunk));return true;});
 for(const stage of ['launch','audio','connect','newContext','newPage','goto','validate']){
  let finished;const failures=[],ready=[],s=server();
  const fail=async()=>{throw Error('private ws://127.0.0.1:1234/secret-capability');};
  const page={goto:async()=>{},evaluate:async()=>{}};
  const context={newPage:async()=>page};const browser={newContext:async()=>context};
  const type={launchServer:async()=>s,executablePath:()=>'/browser',connect:async()=>browser};
  let spawnAudio=async()=>({kill(){}});
  if(stage==='audio')spawnAudio=fail;
  else ({launch:type,connect:type,newContext:browser,newPage:context,goto:page,validate:page}[stage])[{launch:'launchServer',validate:'evaluate'}[stage]||stage]=fail;
  await runHost({browserType:type,spawnAudio,warmup:warmupWebKit,ready:value=>ready.push(value),failure:value=>failures.push(value),waitClose:()=>{},finish:code=>finished=code});
  assert.equal(finished,1);assert.deepEqual(ready,[]);
  assert.deepEqual(failures,[{type:'startup-error',stage,code:'unknown'}]);
 }
 assert.ok(!JSON.stringify(stderr).includes('secret-capability'));
});

test('startup timeout/disconnect and GL failures retain only their fixed category',async()=>{
 for(const [error,stage,code] of [[Object.assign(Error('private'),{name:'TimeoutError'}),'launch','timeout'],[Error('Connection closed ws://127.0.0.1/private'),'launch','disconnect'],[Object.assign(Error('private'),{startupStage:'validate',startupCode:'readback'}),'validate','readback']]){
  const failures=[];let finished;
  await runHost({browserType:{launchServer:async()=>{throw error;}},spawnAudio:async()=>{},ready:()=>assert.fail('late ready'),failure:value=>failures.push(value),waitClose:()=>{},finish:code=>finished=code});
  assert.deepEqual(failures,[{type:'startup-error',stage,code}]);assert.equal(finished,1);
 }
});

test('cancelled pending launch emits no startup error, even if launch later rejects',async()=>{
 let close,reject,finished;const failures=[];
 const work=runHost({browserType:{launchServer:()=>new Promise((_yes,no)=>reject=no)},spawnAudio:async()=>{},ready:()=>assert.fail('late ready'),failure:value=>failures.push(value),waitClose:cb=>close=cb,finish:code=>finished=code});
 close();reject(Error('private ws://127.0.0.1/private'));await work;
 assert.deepEqual(failures,[]);assert.equal(finished,0);
});

test('startup failure preserves exit 2 if owner cleanup fails',async()=>{
 const s=server(),failures=[];let finished,killed=false;
 s.process=()=>{throw Error('cleanup failure');};
 await runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>({kill(){killed=true;}}),warmup:async()=>{throw Object.assign(Error('private'),{startupStage:'validate',startupCode:'context-lost'});},ready:()=>assert.fail('late ready'),failure:value=>failures.push(value),waitClose:()=>{},finish:code=>finished=code});
 assert.deepEqual(failures,[{type:'startup-error',stage:'validate',code:'context-lost'}]);assert.equal(finished,2);assert.equal(killed,true);
});

test('unexpected server or audio exit before readiness preserves its source and never emits ready',async()=>{
 for(const target of ['server','audio-before-warmup','audio']){
  const s=server(),audio=new EventEmitter(),failures=[];let finished,entered;
  audio.kill=()=>{};
  if(target==='audio-before-warmup')audio.once=function(type,listener){EventEmitter.prototype.once.call(this,type,listener);if(type==='exit')this.emit('exit',1);return this;};
  const work=runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},
   spawnAudio:async()=>{if(target==='server')s.emit('close');return audio;},
   warmup:async(_type,_host,signal)=>{entered=true;await new Promise((_yes,no)=>signal.addEventListener('abort',()=>no(signal.reason),{once:true}));},
   ready:()=>assert.fail('late ready'),failure:value=>failures.push(value),waitClose:()=>{},finish:code=>finished=code});
  if(target==='audio'){while(!entered)await new Promise(resolve=>setImmediate(resolve));audio.emit('exit',1);}
  await work;
  assert.deepEqual(failures,[{type:'startup-error',stage:'audio',code:target==='server'?'browser-exit':'audio-exit'}]);assert.equal(finished,1);
 }
});

test('close while the audio helper is starting emits no startup error and cleans the late helper',async()=>{
 let close,entered,resolveAudio,finished,killed=false;const failures=[],s=server();
 const work=runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:()=>{entered=true;return new Promise(resolve=>resolveAudio=resolve);},ready:()=>assert.fail('late ready'),failure:value=>failures.push(value),waitClose:cb=>close=cb,finish:code=>finished=code});
 while(!entered)await new Promise(resolve=>setImmediate(resolve));close();resolveAudio({kill(){killed=true;}});await work;
 assert.deepEqual(failures,[]);assert.equal(finished,0);assert.equal(killed,true);
});
