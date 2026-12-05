const {test}=require('node:test');
const assert=require('node:assert/strict');
const {EventEmitter}=require('node:events');
const turn=()=>new Promise(resolve=>setImmediate(resolve));
const deferred=()=>{let resolve;const promise=new Promise(done=>{resolve=done;});return {promise,resolve};};

// Exercise the production recording branch without opening a browser. The
// existing frame flush boundary, sample and real input entry point are seams.
function fixture(t,{paused=true,touch=false,locate,flush}={}) {
  const pixels=require('../src/pixel-button'),manual=require('../src/manual');
  const order=[],events=[],inputs=[];
  t.mock.method(pixels,'locatePixels',async(...args)=>{order.push('match');return locate?locate(...args):{x:30,y:30};});
  t.mock.method(manual,'rememberCanvas',async(page,template)=>{template.game={route:[],index:0,width:400,height:200};});
  t.mock.method(manual,'clickPoint',async(...args)=>{inputs.push(args);});
  const file=require.resolve('../src/browser-session');delete require.cache[file];
  const {BrowserSession}=require(file);t.after(()=>{delete require.cache[file];});
  const frame={isDetached:()=>false,evaluate:async()=>{order.push('flush');await flush?.(events);}};
  const page=Object.assign(new EventEmitter(),{frames:()=>[frame],mainFrame:()=>frame,isClosed:()=>false});
  const controller=new AbortController();
  const session=new BrowserSession({device:{hasTouch:touch},vars:{}},{pixelSimilarity:94},null,event=>events.push(event));
  session.page=page;session.paused=paused;session.recording=true;
  const state={page,signal:controller.signal,emit:event=>{events.push(event);order.push(event.step.name);}};
  const template={side:32,left:10,top:10,width:20,height:20,viewWidth:400,viewHeight:200,rgb:'sample',detail:'png'};
  return {session,events,inputs,order,controller,template,run:(checkpoint=true)=>session.callCurrent('pixels',{template,checkpoint},state)};
}

for(const touch of [false,true])test('checkpoint records one unchanged sample without mouse or touch input ('+touch+')',async t=>{
  const h=fixture(t,{touch});const {step}=await h.run();
  assert.equal(h.inputs.length,0);assert.equal(h.events.length,1);
  assert.equal(step.checkpoint,true);assert.equal(step.kind,'PixelButton');
  assert.equal(step.pixels,h.template);assert.equal(step.pixels.detail,'png');
  assert.deepEqual(step.pixels.game,{route:[],index:0,width:400,height:200});
  assert.equal(h.session.paused,false);assert.deepEqual(h.order,['flush','match','截图检查点']);
});

test('checkpoint preserves the preceding pending report and appends only after its flush and matching finish',async t=>{
  const pending=deferred();const h=fixture(t,{paused:false,flush:async events=>{
    await pending.promise;events.push({kind:'recordStep',step:{kind:'DOMAction',name:'previous'}});
  }});
  const operation=h.run();await turn();
  assert.deepEqual(h.order,['flush']);assert.equal(h.events.length,0);assert.equal(h.session.pixelCapture,undefined);
  pending.resolve();await operation;
  assert.deepEqual(h.events.map(event=>event.step.name),['previous','截图检查点']);assert.equal(h.inputs.length,0);
});

for(const paused of [false,true])test('failed checkpoint matching appends nothing and preserves pause '+paused,async t=>{
  const h=fixture(t,{paused,locate:()=>null});
  await assert.rejects(h.run(),/检查点无法唯一匹配/);
  assert.equal(h.events.length,0);assert.equal(h.inputs.length,0);assert.equal(h.session.paused,paused);
});

test('checkpoint flush failure or cancellation cannot append a step',async t=>{
  const h=fixture(t,{flush:()=>{throw Error('unfinished gesture');}});
  await assert.rejects(h.run(),/unfinished gesture/);
  assert.deepEqual(h.order,['flush']);assert.equal(h.events.length,0);assert.equal(h.inputs.length,0);
  assert.equal(h.session.paused,true);
});

test('cancellation after checkpoint scan cannot append or resume recording',async t=>{
  let h;h=fixture(t,{locate:()=>{h.controller.abort(Error('stopped'));return {x:30,y:30};}});
  await assert.rejects(h.run(),/stopped/);assert.equal(h.events.length,0);assert.equal(h.inputs.length,0);
  assert.equal(h.session.paused,true);
});

test('ordinary screenshot input remains a click and does not get a checkpoint marker',async t=>{
  const h=fixture(t);const {step}=await h.run(false);
  assert.equal(h.inputs.length,1);assert.equal(h.events.length,1);assert.equal(step.checkpoint,undefined);
  assert.equal(h.session.paused,false);assert.deepEqual(h.order,['match','flush','flush','框选按钮']);
});
