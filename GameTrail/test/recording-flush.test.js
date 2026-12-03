const {test}=require('node:test');
const assert=require('node:assert/strict');
const vm=require('node:vm');
const {installManualActions}=require('../src/manual-actions');
const turn=()=>new Promise(resolve=>setImmediate(resolve));
const deferred=()=>{let resolve;const promise=new Promise(done=>{resolve=done;});return {promise,resolve};};

// Deliberately independent page timers: advancing Node's capture window does
// not guarantee that the game's pointer-up timer or binding has run.
function frameFixture(deliver=()=>Promise.resolve()) {
  const listeners=new Map(),timers=new Map();let serial=0;
  class EventTarget {addEventListener(){}}
  class Element extends EventTarget {}
  class HTMLElement extends Element {}
  class HTMLCanvasElement extends HTMLElement {}
  class Node {dispatchEvent(){}}
  const canvas=Object.assign(new HTMLCanvasElement(),{
    width:100,height:100,getBoundingClientRect:()=>({left:0,top:0,width:100,height:100})
  });
  const target=Object.assign(new Node(),{name:'Img_Level',activeInHierarchy:true,
    getBoundingBoxToWorld:()=>({x:20,y:50,width:30,height:30}),_components:[]});
  const root={children:[target]};target.parent=root;
  const window={__gtReport:deliver,addEventListener(type,fn){listeners.set(type,fn);},
    cc:{Node,game:{canvas},director:{getScene:()=>root},v2:(x,y)=>({x,y}),
      view:{getScaleX:()=>1,getScaleY:()=>1,getViewportRect:()=>({x:0,y:0})}}};
  const document={querySelector:()=>canvas,querySelectorAll:()=>[canvas],body:null};
  vm.runInNewContext('('+installManualActions.toString()+')()',{
    window,document,EventTarget,Element,HTMLElement,HTMLCanvasElement,
    setTimeout(fn){const id=++serial;timers.set(id,fn);return id;},clearTimeout(id){timers.delete(id);}
  });
  const event={isTrusted:true,target:canvas,clientX:30,clientY:30,pointerType:'touch'};
  return {window,target,timers,
    start(){listeners.get('pointerdown')(event);target.dispatchEvent({type:'touch-start'});},
    end(){target.dispatchEvent({type:'touch-end'});listeners.get('pointerup')(event);},
    flush:()=>window.__gtManual.flushRecordingGesture(),
    runTimers(){for(const [id,fn] of [...timers]){timers.delete(id);fn();}}};
}

test('flush closes a delayed Cocos gesture, drains its report, and leaves the next gesture recordable',async()=>{
  const reports=[],ack=deferred();
  const frame=frameFixture(action=>{reports.push(action);return reports.length===1?ack.promise:Promise.resolve();});
  const original=frame.window.cc.Node.prototype.dispatchEvent;
  frame.start();frame.end();
  assert.equal(reports.length,0);assert.equal(frame.timers.size,1);
  let finished=false;const flushing=frame.flush().then(()=>{finished=true;});
  assert.equal(reports.length,1);assert.equal(reports[0].kind,'CocosTouch');
  assert.equal(frame.timers.size,0);assert.equal(frame.window.cc.Node.prototype.dispatchEvent,original);
  await turn();assert.equal(finished,false,'flush must wait for Node acknowledgement');
  ack.resolve();await flushing;frame.runTimers();assert.equal(reports.length,1);
  frame.start();frame.end();await frame.flush();assert.equal(reports.length,2);
});

test('flush includes reports already sent by bindings and preserves the existing multiple-binding policy',async()=>{
  const reports=[],ack=deferred();const frame=frameFixture(action=>{reports.push(action);return ack.promise;});
  const binding={handler:'open',component:'Controller',target:frame.target,emit(){}};
  frame.target._components=[{clickEvents:[binding]}];
  frame.start();binding.emit([]);binding.emit([]);frame.end();
  assert.equal(reports.length,2);
  let finished=false;const flushing=frame.flush().then(()=>{finished=true;});
  await turn();assert.equal(finished,false);ack.resolve();await flushing;
  assert.ok(reports.every(action=>action.kind==='CocosBinding'));assert.equal(reports.length,2);
});

test('incomplete gestures clean up and fail; rejected reports are handled and do not block flush',async()=>{
  const frame=frameFixture(()=>Promise.reject(Error('binding disconnected')));
  const original=frame.window.cc.Node.prototype.dispatchEvent;
  frame.start();await assert.rejects(frame.flush(),/手势尚未完成/);
  assert.equal(frame.window.cc.Node.prototype.dispatchEvent,original);
  frame.start();frame.end();await frame.flush();assert.equal(frame.timers.size,0);
});

// These tests execute the production pixels branch with only image matching
// and input replaced; frame evaluate/report ordering remains under control.
function sessionFixture(t,frames) {
  const pixels=require('../src/pixel-button'),manual=require('../src/manual');
  t.mock.method(pixels,'locatePixels',async()=>({x:30,y:30}));
  t.mock.method(manual,'clickPoint',async()=>{});
  const file=require.resolve('../src/browser-session');delete require.cache[file];
  const {BrowserSession}=require(file);t.after(()=>{delete require.cache[file];});
  // Complete the pre-capture boundary by default; each supplied frame controls
  // its post-input flush. A separate test below exercises the first boundary.
  const wrapped=frames.map(frame=>{let calls=0;return {evaluate:fn=>++calls===1?Promise.resolve():frame.evaluate(fn)};});
  const events=[],controller=new AbortController(),page={frames:()=>wrapped};
  const session=new BrowserSession({device:{},vars:{}},{pixelSimilarity:94},null,event=>events.push(event));
  session.page=page;session.paused=true;
  const state={page,signal:controller.signal,emit:event=>events.push(event)};
  return {session,events,controller,run:()=>session.callCurrent('pixels',{template:{}},state)};
}

test('pixels waits for all frames, including reports pending in a child frame, then emits one step',async t=>{
  const main=deferred(),child=deferred();let h;
  h=sessionFixture(t,[{evaluate:()=>main.promise},{evaluate:async()=>{
    await child.promise;h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'Img_Level',route:[{name:'game'}]});
  }}]);
  let done=false;const operation=h.run().then(result=>{done=true;return result;});
  await turn();main.resolve();await turn();assert.equal(done,false);assert.ok(h.session.pixelCapture);
  child.resolve();const result=await operation;
  assert.equal(result.step.kind,'CocosTouch');assert.ok(result.step.pixels);
  assert.equal(h.events.length,1);assert.equal(h.session.pixelCapture,null);assert.equal(h.session.paused,false);
});

test('frame failure waits for other reports before clearing capture and restores pause without committing',async t=>{
  const child=deferred();const h=sessionFixture(t,[{evaluate:async()=>{throw Error('context destroyed');}},{evaluate:()=>child.promise}]);
  const operation=h.run(),rejected=assert.rejects(operation,/context destroyed/);
  await turn();assert.ok(h.session.pixelCapture);assert.equal(h.events.length,0);
  child.resolve();await rejected;
  assert.equal(h.session.pixelCapture,null);assert.equal(h.session.paused,true);assert.equal(h.events.length,0);
});

test('cancellation clears capture and restores pause while a frame flush remains pending',async t=>{
  const child=deferred();const h=sessionFixture(t,[{evaluate:()=>child.promise}]);
  const operation=h.run(),rejected=assert.rejects(operation,/stopped/);
  await turn();h.controller.abort(Error('stopped'));await rejected;
  assert.equal(h.session.pixelCapture,null);assert.equal(h.session.paused,true);assert.equal(h.events.length,0);
  child.resolve();await turn();assert.equal(h.events.length,0);
});

test('unrelated frames without a recorder do not make pixel capture fail',async t=>{
  const h=sessionFixture(t,[{evaluate:fn=>vm.runInNewContext('('+fn.toString()+')()',{window:{}})}]);
  const result=await h.run();assert.equal(result.step.kind,'PixelButton');assert.equal(h.events.length,1);
});

test('the preceding ordinary report drains before pixel capture is enabled',async t=>{
  const pending=deferred(),h=sessionFixture(t,[]);let calls=0;
  h.session.page.frames=()=>[{evaluate:async()=>{
    if (++calls===1) {
      assert.equal(h.session.pixelCapture,undefined);await pending.promise;
      h.events.push({kind:'recordStep',step:{kind:'CocosTouch',name:'previous'}});
    } else h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'selected'});
  }}];
  const operation=h.run();await turn();assert.equal(h.session.pixelCapture,undefined);
  pending.resolve();await operation;
  assert.deepEqual(h.events.map(event=>event.step.name),['previous','selected']);
  assert.ok(h.events[1].step.pixels);
});
