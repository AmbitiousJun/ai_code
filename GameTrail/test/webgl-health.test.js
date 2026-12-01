const test=require('node:test'),assert=require('node:assert/strict'),vm=require('node:vm');
const {installWebGLHealth,probeWebGLHealth}=require('../src/webgl-health');
function environment(extra={}){
 const document={};let calls=0,receiver,args;const failure=Error('original failure');
 class Canvas {
  constructor(){this.isConnected=true;this.ownerDocument=document;this.width=100;this.height=100;this.listeners={};this.context={lost:false,isContextLost(){return this.lost}}}
  getContext(...values){calls++;receiver=this;args=values;if(values[0]==='throw')throw failure;if(values[0]==='webgl2')return null;return this.context}
  addEventListener(name,fn){this.listeners[name]=fn}
  getBoundingClientRect(){return {width:this.width,height:this.height}}
 }
 const window={};const scope={window,document,HTMLCanvasElement:Canvas,...extra};
 vm.runInNewContext('('+installWebGLHealth.toString()+')()',scope);
 return {window,document,Canvas,scope,failure,get calls(){return calls},get receiver(){return receiver},get args(){return args},healthy:()=>vm.runInNewContext('('+probeWebGLHealth.toString()+')()',scope)};
}
test('getContext preserves receiver, args, returned identity and thrown exception; null fallback ignored',()=>{
 const e=environment(),c=new e.Canvas(),options={alpha:false};
 assert.equal(c.getContext('webgl2',options),null);assert.equal(e.healthy(),true);
 assert.equal(c.getContext('webgl',options),c.context);assert.equal(e.receiver,c);assert.equal(e.args[1],options);
 assert.throws(()=>c.getContext('throw'),error=>error===e.failure);
 const before=e.calls;e.healthy();assert.equal(e.calls,before);
});
test('only connected sized actual WebGL contexts report loss; 2d and test canvases ignored',()=>{
 const e=environment(),canvas=new e.Canvas();canvas.getContext('2d');canvas.context.lost=true;assert.equal(e.healthy(),true);
 const gl=new e.Canvas();gl.getContext('experimental-webgl');gl.context.lost=true;assert.equal(e.healthy(),false);
 gl.isConnected=false;assert.equal(e.healthy(),true);gl.isConnected=true;gl.width=0;assert.equal(e.healthy(),true);
 gl.width=100;gl.ownerDocument={};assert.equal(e.healthy(),true);
});
test('historical loss poisons unfinished Cocos initialization, but completed or non-game canvas recovers',()=>{
 const e=environment(),c=new e.Canvas();c.getContext('webgl');
 let prevented=0;c.listeners.webglcontextlost({preventDefault(){prevented++}});assert.equal(prevented,0);
 e.window.cc={game:{canvas:c,_engineInited:false,_inited:false}};assert.equal(e.healthy(),false);
 e.window.cc.game._engineInited=true;assert.equal(e.healthy(),false);
 e.window.cc.game._inited=true;assert.equal(e.healthy(),true);
 e.window.cc.game={canvas:{},_engineInited:false,_inited:false};assert.equal(e.healthy(),true);
});

const fs=require('node:fs'),path=require('node:path'),{EventEmitter}=require('node:events');
test('runner installs GPU observation only on Windows WebKit and recovers on unhealthy probe',async()=>{
 for(const [platform,engine,expected] of [['win32','webkit',true],['darwin','webkit',false],['win32','chromium',false]]){
  const installed=[];let monitor,interacting,release,recovered;
  const page=new EventEmitter();page.screenshot=async()=>Buffer.from('image');page.frames=()=>[{evaluate:async()=>false}];page.isClosed=()=>false;
  const ctx=new EventEmitter();ctx.addInitScript=async fn=>installed.push(fn.name);ctx.newPage=async()=>page;ctx.pages=()=>[page];ctx.route=async()=>{};ctx.close=async()=>{};
  const browser=new EventEmitter();browser.newContext=async()=>ctx;browser.close=async()=>{};
  const server=new EventEmitter();server.wsEndpoint=()=> 'private';server.process=()=>({exitCode:0});server.close=async()=>{};server.kill=async()=>{};
  const browserType={connect:async()=>browser,launchServer:async()=>server,executablePath:()=>__filename};
  const module={exports:{}};const requireMock=name=>name==='playwright'?{webkit:browserType,chromium:browserType}:name==='webkit-win'?{webkit:browserType}:name==='./explore'?{sleep:async()=>{},loadEntry:async()=>{}}:name.startsWith('./')?require(path.resolve(__dirname,'../src',name)):require(name);
  vm.runInNewContext(fs.readFileSync(path.resolve(__dirname,'../src/runner.js'),'utf8'),{module,exports:module.exports,require:requireMock,process:{platform,env:{}},__dirname:path.resolve(__dirname,'../src'),AbortController,AbortSignal,Buffer,Date,Error,Promise,Set,WeakSet,setInterval:fn=>{monitor=fn;return 1},clearInterval(){}});
  const controller=new AbortController();
  const work=module.exports.runOne({device:{engine},vars:{},phase:'replay'},{explore:false,waitSeconds:1},{},controller.signal,()=>{},[],'unused',undefined,{interact:()=>{interacting=true;return new Promise(r=>release=r)}},{sharedWebKit:true,probeMs:3000,stallMs:10000,acquireBrowser:async()=>({endpoint:'private'}),recover:async info=>{recovered=info;return {closed:true}}});
  while(!interacting)await new Promise(r=>setImmediate(r));assert.equal(installed.includes('installWebGLHealth'),expected);
  await monitor();if(expected){await work;assert.match(recovered.reason,/WebGL/);assert.equal(recovered.code,'ENGINE_RESTART')}else{assert.equal(recovered,undefined);release();await work}
 }
});

test('initially lost context remains damaged after recovery without a loss event',()=>{
 const e=environment(),c=new e.Canvas();c.context.lost=true;c.getContext('webgl');c.context.lost=false;
 e.window.cc={game:{canvas:c,_engineInited:false,_inited:false}};assert.equal(e.healthy(),false);
 e.window.cc.game._engineInited=true;e.window.cc.game._inited=true;assert.equal(e.healthy(),true);
});
test('dead weak canvas references are discarded without retaining their context',()=>{
 const refs=[],sets=[];
 class Ref{constructor(value){this.value=value;refs.push(this)}deref(){return this.value}}
 class Index extends Set{constructor(){super();sets.push(this)}}
 const e=environment({WeakRef:Ref,Set:Index}),c=new e.Canvas();c.getContext('webgl');assert.equal(sets[0].size,1);
 refs[0].value=undefined;assert.equal(e.healthy(),true);assert.equal(sets[0].size,0);
});
test('observation errors preserve return value and do not hide another unhealthy canvas',()=>{
 const e=environment(),c=new e.Canvas();c.context.isContextLost=()=>{throw Error('inaccessible')};
 assert.equal(c.getContext('webgl'),c.context);assert.equal(e.healthy(),true);
 const second=new e.Canvas();second.context.lost=true;second.getContext('webgl');assert.equal(e.healthy(),false);
});
test('without WeakRef observer skips installation and liveness stays healthy',()=>{
 const e=environment({WeakRef:undefined}),c=new e.Canvas();c.context.lost=true;c.getContext('webgl');assert.equal(e.window.__gtWebGLHealthy,undefined);assert.equal(e.healthy(),true);
});
