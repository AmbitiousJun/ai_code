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
 let close,entered,finished;const output=[],s=server();
 const work=runHost({browserType:{launchServer:async()=>s,executablePath:()=>'/browser'},spawnAudio:async()=>({kill(){}}),warmup:async(_type,_server,signal)=>{entered=true;await new Promise((resolve,reject)=>signal.addEventListener('abort',()=>reject(signal.reason),{once:true}))},ready:m=>output.push(m),waitClose:cb=>close=cb,finish:code=>finished=code});
 while(!entered)await new Promise(r=>setImmediate(r));close();await work;assert.equal(output.length,0);assert.equal(finished,0);
});
