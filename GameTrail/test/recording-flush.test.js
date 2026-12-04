const {test}=require('node:test');
const assert=require('node:assert/strict');
const vm=require('node:vm');
const {EventEmitter}=require('node:events');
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
  const wrapped=frames.map(frame=>{let calls=0;return {isDetached:()=>false,evaluate:fn=>++calls===1?Promise.resolve():frame.evaluate(fn)};});
  const events=[],controller=new AbortController(),page=Object.assign(new EventEmitter(),{frames:()=>wrapped,mainFrame:()=>wrapped[0],isClosed:()=>false});
  const session=new BrowserSession({device:{},vars:{}},{pixelSimilarity:94},null,event=>events.push(event));
  session.page=page;session.paused=true;
  const state={page,signal:controller.signal,emit:event=>events.push(event)};
  return {session,page,events,controller,run:()=>session.callCurrent('pixels',{template:{}},state)};
}
async function captureStarted(h) {for(let i=0;i<10&&!h.session.pixelCapture;i++)await turn();assert.ok(h.session.pixelCapture);}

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
  await captureStarted(h);assert.equal(h.events.length,0);
  child.resolve();await rejected;
  assert.equal(h.session.pixelCapture,null);assert.equal(h.session.paused,true);assert.equal(h.events.length,0);
});

test('cancellation clears capture and restores pause while a frame flush remains pending',async t=>{
  const child=deferred();const h=sessionFixture(t,[{evaluate:()=>child.promise}]);
  const operation=h.run(),rejected=assert.rejects(operation,/stopped/);
  await captureStarted(h);h.controller.abort(Error('stopped'));await rejected;
  assert.equal(h.session.pixelCapture,null);assert.equal(h.session.paused,true);assert.equal(h.events.length,0);
  child.resolve();await turn();assert.equal(h.events.length,0);
});

test('unrelated frames without a recorder do not make pixel capture fail',async t=>{
  const h=sessionFixture(t,[{evaluate:fn=>vm.runInNewContext('('+fn.toString()+')()',{window:{}})}]);
  const result=await h.run();assert.equal(result.step.kind,'PixelButton');assert.equal(h.events.length,1);
});

test('the preceding ordinary report drains before pixel capture is enabled',async t=>{
  const pending=deferred(),h=sessionFixture(t,[]);let calls=0;
  const frame={evaluate:async()=>{
    if (++calls===1) {
      assert.equal(h.session.pixelCapture,undefined);await pending.promise;
      h.events.push({kind:'recordStep',step:{kind:'CocosTouch',name:'previous'}});
    } else h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'selected'});
  }};
  h.session.page.frames=()=>[frame];
  const operation=h.run();await turn();assert.equal(h.session.pixelCapture,undefined);
  pending.resolve();await operation;
  assert.deepEqual(h.events.map(event=>event.step.name),['previous','selected']);
  assert.ok(h.events[1].step.pixels);
});

const lostContext=()=>Error('frame.evaluate: Execution context was destroyed, most likely because of a navigation');
function assertReleased(h) {
  assert.equal(h.session.pixelCapture,null);
  for(const event of ['frameattached','framenavigated','framedetached','close'])assert.equal(h.page.listenerCount(event),0,event);
}

test('a navigation rejection waits for its later lifecycle evidence and rechecks the new document',async t=>{
  let h,calls=0;
  h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{
    if(++calls===1){setTimeout(()=>h.page.emit('framenavigated',h.page.frames()[1]),20);throw lostContext();}
    h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'selected'});
  }}]);
  const result=await h.run();assert.equal(calls,2);assert.equal(result.step.name,'selected');assert.equal(h.events.length,1);assertReleased(h);
});

test('a detached child is replaced, and its new recorder report drains before committing',async t=>{
  let h,calls=0;const report=deferred();
  h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{
    calls++;const frames=h.page.frames(),old=frames.pop();old.isDetached=()=>true;
    h.page.emit('framedetached',old);
    const replacement={isDetached:()=>false,evaluate:async()=>{
      await report.promise;h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'replacement'});
    }};
    frames.push(replacement);h.page.emit('frameattached',replacement);
    throw Error('frame.evaluate: Frame was detached');
  }}]);
  const operation=h.run();await turn();await turn();assert.equal(h.events.length,0);assert.ok(h.session.pixelCapture);
  report.resolve();const result=await operation;
  assert.equal(calls,1);assert.equal(result.step.name,'replacement');assert.equal(h.events.length,1);assertReleased(h);
});

test('a navigation-shaped transport error without lifecycle evidence still fails',async t=>{
  const h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{throw lostContext();}}]);
  await assert.rejects(h.run(),/Execution context was destroyed/);
  assert.equal(h.events.length,0);assert.equal(h.session.paused,true);assertReleased(h);
});

for(const message of [lostContext().message,'录制手势尚未完成，请重新框选'])
  test('a recorder exception remains fatal during navigation: '+message,async t=>{
    let h;
    h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{
      h.page.emit('framenavigated',h.page.frames()[1]);return {error:{message,name:'Error'}};
    }}]);
    await assert.rejects(h.run(),error=>error.message===message);
    assert.equal(h.events.length,0);assert.equal(h.session.paused,true);assertReleased(h);
  });

test('continuous child navigation is bounded to three evidenced failure batches',async t=>{
  let h,calls=0;
  h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{
    calls++;h.page.emit('framenavigated',h.page.frames()[1]);throw lostContext();
  }}]);
  await assert.rejects(h.run(),/Execution context was destroyed/);assert.equal(calls,3);
  assert.equal(h.events.length,0);assertReleased(h);
});

test('detach, empty replacement gap, new document navigation and stable snapshot drain in four rounds',async t=>{
  let h,current,rounds=0,replacementCalls=0;
  const replacement={isDetached:()=>false,evaluate:async()=>{
    if(++replacementCalls===1){h.page.emit('framenavigated',replacement);throw lostContext();}
    h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'replacement'});
  }};
  h=sessionFixture(t,[{evaluate:async()=>{
    if(++rounds===2){current.push(replacement);h.page.emit('frameattached',replacement);}
  }},{evaluate:async()=>{}},{evaluate:async()=>{
    const old=current.pop();old.isDetached=()=>true;h.page.emit('framedetached',old);
    throw Error('frame.evaluate: Frame was detached');
  }}]);
  current=h.page.frames().slice();h.page.frames=()=>current.slice();
  const result=await h.run();
  assert.equal(rounds,4);assert.equal(replacementCalls,2);
  assert.equal(result.step.name,'replacement');assert.equal(h.events.length,1);assertReleased(h);
});

test('continuous successful membership changes are bounded by the total deadline',async t=>{
  let h,rounds=0;
  h=sessionFixture(t,[{evaluate:async()=>{rounds++;h.page.emit('frameattached',{});}}]);
  const start=Date.now();
  await assert.rejects(h.run(),/子页面在时限内未稳定/);
  assert.ok(Date.now()-start>=2800);assert.ok(Date.now()-start<5000);assert.ok(rounds>3);
  assert.equal(h.events.length,0);assertReleased(h);
});

test('a never-settling evaluate is bounded by the total deadline and cannot commit',async t=>{
  const h=sessionFixture(t,[{evaluate:()=>new Promise(()=>{})}]);
  // AbortSignal.timeout is unref'ed; real browser sessions have active handles.
  const keepAlive=setTimeout(()=>{},5000);t.after(()=>clearTimeout(keepAlive));
  const start=Date.now();await assert.rejects(h.run(),/子页面在时限内未稳定/);
  assert.ok(Date.now()-start>=2800);assert.ok(Date.now()-start<5000);
  assert.equal(h.events.length,0);assertReleased(h);
});

test('a recorder TimeoutError is preserved rather than normalized as the internal deadline',async t=>{
  const h=sessionFixture(t,[{evaluate:async()=>({error:{name:'TimeoutError',message:'recorder timeout'}})}]);
  await assert.rejects(h.run(),error=>error.name==='TimeoutError'&&error.message==='recorder timeout');
  assert.equal(h.events.length,0);assertReleased(h);
});

test('caller cancellation preserves the exact reason even when named TimeoutError',async t=>{
  const h=sessionFixture(t,[{evaluate:()=>new Promise(()=>{})}]);
  const reason=Object.assign(Error('caller deadline'),{name:'TimeoutError'});
  const operation=h.run(),rejected=assert.rejects(operation,error=>error===reason);
  await captureStarted(h);h.controller.abort(reason);await rejected;
  assert.equal(h.events.length,0);assertReleased(h);
});

for(const kind of ['navigation','close'])test('pending flush fails immediately on main '+kind,async t=>{
  const h=sessionFixture(t,[{evaluate:()=>new Promise(()=>{})}]);
  const operation=h.run();const rejected=assert.rejects(operation,kind==='navigation'?/主页面已导航/:/页面已关闭/);
  await captureStarted(h);
  if(kind==='navigation')h.page.emit('framenavigated',h.page.mainFrame());else h.page.emit('close');
  await rejected;assert.equal(h.events.length,0);assertReleased(h);
});

test('cancellation during navigation evidence wait releases all lifecycle listeners',async t=>{
  let h;
  h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{setTimeout(()=>h.controller.abort(Error('stopped')),20);throw lostContext();}}]);
  await assert.rejects(h.run(),/stopped/);assert.equal(h.events.length,0);assertReleased(h);
});

for(const closed of [false,true])test((closed?'page close':'driver failure')+' remains fatal during child navigation',async t=>{
  let h;
  h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:async()=>{
    h.page.emit('framenavigated',h.page.frames()[1]);
    if(closed)h.page.isClosed=()=>true;
    throw closed?lostContext():Error('frame.evaluate: Target page, context or browser has been closed');
  }}]);
  await assert.rejects(h.run(),closed?/页面已关闭/:/Target page, context or browser has been closed/);
  assert.equal(h.events.length,0);assertReleased(h);
});

test('main document navigation never commits the pixel input',async t=>{
  let h;
  h=sessionFixture(t,[{evaluate:async()=>{h.page.emit('framenavigated',h.page.mainFrame());}}]);
  await assert.rejects(h.run(),/主页面已导航/);assert.equal(h.events.length,0);assertReleased(h);
});

test('a child attached during an otherwise successful flush must drain its report too',async t=>{
  let h,attached=false;const report=deferred();
  h=sessionFixture(t,[{evaluate:async()=>{
    if(attached)return;attached=true;
    const child={isDetached:()=>false,evaluate:async()=>{
      await report.promise;h.session.pixelCapture.bindings.push({kind:'CocosTouch',name:'new child'});
    }};
    h.page.frames().push(child);h.page.emit('frameattached',child);
  }}]);
  const operation=h.run();await captureStarted(h);await turn();await turn();
  assert.equal(h.events.length,0);report.resolve();const result=await operation;
  assert.equal(result.step.name,'new child');assert.equal(h.events.length,1);assertReleased(h);
});

test('the production evaluation wrapper transports a recorder exception separately from lost contexts',async t=>{
  let h;
  const message=lostContext().message;
  h=sessionFixture(t,[{evaluate:async()=>{}},{evaluate:fn=>{
    h.page.emit('framenavigated',h.page.frames()[1]);
    return vm.runInNewContext('('+fn.toString()+')()',{window:{__gtManual:{flushRecordingGesture(){throw Error(message);}}}});
  }}]);
  await assert.rejects(h.run(),error=>error.message===message);
  assert.equal(h.events.length,0);assertReleased(h);
});
