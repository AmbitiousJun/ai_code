const test=require('node:test'),assert=require('node:assert/strict'),vm=require('node:vm'),fs=require('node:fs'),path=require('node:path'),{EventEmitter}=require('node:events');
function harness(failFirst=false){
 const clients=[];let connects=0,acquires=0,monitors=0;
 const browserType={connect:async endpoint=>{
  assert.equal(endpoint,'ws://127.0.0.1/private');if(failFirst && connects++===0)throw Error('owner replaced');
  const b=new EventEmitter();const ctx=new EventEmitter(),page=new EventEmitter();
  page.screenshot=async()=>Buffer.from('image');page.frames=()=>[];page.isClosed=()=>false;
  ctx.addInitScript=async()=>{};ctx.newPage=async()=>page;ctx.pages=()=>[page];ctx.route=async()=>{};ctx.close=async()=>{ctx.closed=true};
  b.newContext=async options=>{ctx.options=options;return ctx};b.close=async()=>{b.closed=true;b.emit('disconnected')};clients.push({b,ctx,page});return b;
 },launchServer:()=>{throw Error('worker cannot own server')}};
 const module={exports:{}};
 const req=name=>name==='playwright'?{}:name==='webkit-win'?{webkit:browserType}:name==='./explore'?{sleep:async()=>{},loadEntry:async()=>{}}:name.startsWith('./')?require(path.resolve(__dirname,'../src',name)):require(name);
 vm.runInNewContext(fs.readFileSync(path.resolve(__dirname,'../src/runner.js'),'utf8'),{module,exports:module.exports,require:req,process:{platform:'win32',env:{}},__dirname:path.resolve(__dirname,'../src'),AbortController,AbortSignal,Buffer,Date,Error,Promise,Set,WeakSet,setInterval:(...args)=>{monitors++;return setInterval(...args)},clearInterval});
 const control={sharedWebKit:true,probeMs:1000,stallMs:5000,acquireBrowser:async()=>{acquires++;return {endpoint:'ws://127.0.0.1/private',generation:acquires}},recover:async()=>({retry:true})};
 return {run:module.exports.runOne,clients,control,get acquires(){return acquires},get monitors(){return monitors}};
}
function run(h,device,signal,interact){return h.run({device:{engine:'webkit',...device},vars:{},phase:'replay'},{explore:false,waitSeconds:1},{},signal,()=>{},[],'unused',undefined,{interact},h.control)}
test('two borrowed workers own distinct contexts; cancelling one leaves other connected',async()=>{
 const h=harness(),a=new AbortController(),b=new AbortController();let finishA,finishB;
 const first=run(h,{viewport:{width:390,height:664}},a.signal,()=>new Promise(r=>finishA=r));
 const second=run(h,{viewport:{width:1280,height:720}},b.signal,()=>new Promise(r=>finishB=r));
 while(!finishA||!finishB)await new Promise(r=>setImmediate(r));
 assert.notEqual(h.clients[0].ctx,h.clients[1].ctx);assert.notDeepEqual(h.clients[0].ctx.options.viewport,h.clients[1].ctx.options.viewport);
 a.abort(Error('stop'));await assert.rejects(first,/stop/);assert.equal(h.clients[0].b.closed,true);assert.equal(h.clients[1].b.closed,undefined);
 finishB();await second;assert.equal(h.clients[1].b.closed,true);finishA();
});
test('stale shared endpoint reconnects through original recovery budget',async()=>{
 const h=harness(true);await run(h,{},new AbortController().signal,async()=>{});assert.equal(h.acquires,2);assert.equal(h.clients.length,1);
});

test('owner acquisition waits outside the renderer stall watchdog',async()=>{
 const h=harness();let release,requested=false;
 h.control.probeMs=1;h.control.stallMs=5;
 h.control.acquireBrowser=async()=>{requested=true;return new Promise(resolve=>release=()=>resolve({endpoint:'ws://127.0.0.1/private'}))};
 const work=run(h,{},new AbortController().signal,async()=>{});
 while(!requested)await new Promise(r=>setImmediate(r));
 await new Promise(r=>setTimeout(r,15));assert.equal(h.monitors,0);assert.equal(h.clients.length,0);
 release();await work;assert.equal(h.monitors,1);assert.equal(h.clients.length,1);
});
