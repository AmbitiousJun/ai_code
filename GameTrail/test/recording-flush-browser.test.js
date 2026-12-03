const {test}=require('node:test');
const assert=require('node:assert/strict');
const http=require('node:http');
const fs=require('node:fs');
const os=require('node:os');
const path=require('node:path');
const {BrowserSession}=require('../src/browser-session');
const {Cache}=require('./session-cache');
const {defaults}=require('./reference/config');
const {jpegjs}=require('playwright-core/lib/utilsBundle');
const sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms));
async function waitForSteps(h,count) {
  for(let attempt=0;attempt<60&&h.steps().length<count;attempt++)await sleep(50);
  assert.equal(h.steps().length,count);
}

const game=`<style>*{margin:0}</style><canvas width="160" height="160"></canvas><script>
  const canvas=document.querySelector('canvas'),ctx=canvas.getContext('2d');
  ctx.fillStyle='#173754';ctx.fillRect(0,0,160,160);
  for(let y=0;y<32;y++)for(let x=0;x<32;x++){
    ctx.fillStyle='rgb('+(x<12?230:25)+','+(y<19?45:200)+','+((Math.floor(x/8)+Math.floor(y/8))%4*60)+')';
    ctx.fillRect(40+x,40+y,1,1);
  }
  class Node {dispatchEvent(event){if(event.type==='touch-end'){window.taps++;window.onButton?.();}}}
  const target=Object.assign(new Node(),{name:'Img_Level',activeInHierarchy:true,_components:[],
    getBoundingBoxToWorld:()=>({x:40,y:88,width:32,height:32})});
  const root={children:[target]};target.parent=root;
  window.cc={Node,game:{canvas},director:{getScene:()=>root},v2:(x,y)=>({x,y}),
    view:{getScaleX:()=>1,getScaleY:()=>1,getViewportRect:()=>({x:0,y:0,width:160,height:160})}};
  window.taps=0;window.mode='touch';window.bindingCalls=0;
  const binding={handler:'open',component:'Controller',target,emit(){window.bindingCalls++;}};
  window.setBindingMode=()=>{target._components=[{clickEvents:[binding]}];window.mode='binding';};
  for(const phase of ['start','end'])canvas.addEventListener('touch'+phase,()=>{
    target.dispatchEvent({type:'touch-'+phase});
    if(phase==='end'&&window.mode==='binding')binding.emit([]);
  });

</script>`;

async function fixture(t,engine) {
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-record-flush-'));
  const cache=new Cache(dir),events=[];let session;
  const site=http.createServer((req,res)=>{
    res.writeHead(200,{'content-type':'text/html'});
    res.end(req.url.startsWith('/popup')?'<p>Instructions</p>':req.url==='/game'?game:`<style>*{margin:0}button{position:absolute;left:5px;width:80px;height:32px}iframe{position:absolute;left:120px;top:10px;border:0;width:180px;height:180px}</style>
      <button id="first" style="top:10px">First</button><button id="second" style="top:60px">Second</button><iframe name="game" src="/game"></iframe>`);
  });
  await new Promise(resolve=>site.listen(0,'127.0.0.1',resolve));
  t.after(async()=>{
    try {if(session){await session.call('close').catch(()=>{});await session.running;}}
    finally {site.closeAllConnections();await new Promise(resolve=>site.close(resolve));cache.db.close();fs.rmSync(dir,{recursive:true,force:true});}
  });
  const row={url:'http://127.0.0.1:'+site.address().port,phase:'record',vars:{},
    device:{id:engine,name:engine,engine,viewport:{width:400,height:260},hasTouch:true}};
  session=new BrowserSession(row,{...defaults,explore:true,exploreMode:'manual',waitSeconds:3,quietSeconds:0.1,pixelSimilarity:94},cache,
    event=>events.push(event),path.join(dir,'end.png'),undefined,{probeMs:3000,stallMs:30000,recover:async()=>({retry:true})});
  await session.open();await session.call('record-start');
  return {session,events,steps:()=>events.filter(event=>event.kind==='recordStep').map(event=>event.step)};
}

async function templateFor(session,box) {
  const {bytes}=await session.call('freeze'),image=jpegjs.decode(Buffer.from(bytes,'base64'));
  const rgb=Buffer.alloc(32*32*3);
  for(let y=0;y<32;y++)for(let x=0;x<32;x++){
    const px=Math.floor(box.x+(x+.5)*box.width/32),py=Math.floor(box.y+(y+.5)*box.height/32);
    for(let color=0;color<3;color++)rgb[(y*32+x)*3+color]=image.data[(py*image.width+px)*4+color];
  }
  const template={side:32,left:box.x,top:box.y,width:box.width,height:box.height,rgb:rgb.toString('base64'),viewWidth:image.width,viewHeight:image.height};
  const scan=require('./reference/visual-match').scan(image,template,94);
  assert.equal(scan.hits.length,1,JSON.stringify({image:[image.width,image.height],scan}));
  return template;
}

for(const engine of ['chromium','webkit'])test('production '+engine+' records two ordinary inputs and one pixel gesture without a late fourth step',{timeout:30000},async t=>{
  const h=await fixture(t,engine),{session}=h;
  await session.call('input',{x:40/400,y:25/260});
  await session.call('input',{x:40/400,y:75/260});
  await waitForSteps(h,2);
  const frame=session.page.frame({name:'game'});
  // Both delays exceed the former 250 ms cutoff. They independently model a
  // busy page's timer and a late exposed-binding message to the Node process.
  await frame.evaluate(()=>{
    const timer=window.setTimeout.bind(window),report=window.__gtReport;
    window.restoreRecordingDelays=()=>{window.setTimeout=timer;window.__gtReport=report;};
    window.setTimeout=(fn,ms,...args)=>timer(fn,ms===160?600:ms,...args);
    window.__gtReport=action=>new Promise(resolve=>timer(()=>resolve(report(action)),350));
  });
  const template=await templateFor(session,{x:160,y:50,width:32,height:32});
  await session.call('record-pause',{paused:true});
  await session.call('pixels',{template});
  await sleep(1100);
  assert.equal(h.steps().length,3,'one selected input must never append a delayed fourth step');
  assert.equal(h.steps()[2].kind,'CocosTouch');assert.equal(h.steps()[2].name,'Img_Level');
  assert.deepEqual(h.steps()[2].route,[{name:'game'}]);assert.ok(h.steps()[2].pixels);
  assert.equal(await frame.evaluate(()=>window.taps),1);
  const recorded=h.steps().slice();
  await frame.evaluate(()=>{window.restoreRecordingDelays();document.getElementById('__gameTrailRecordingStatus')?.remove();});
  await session.call('input',{x:40/400,y:25/260});
  await waitForSteps(h,4);
  assert.equal(h.steps().length,4);assert.equal(h.steps()[3].kind,'DOMAction');assert.equal(h.steps()[3].name,'First');
  await frame.evaluate(()=>window.setBindingMode());
  await session.call('record-pause',{paused:true});
  await session.call('pixels',{template});
  assert.equal(h.steps().length,5);assert.equal(h.steps()[4].kind,'CocosBinding');assert.ok(h.steps()[4].pixels);
  assert.equal(await frame.evaluate(()=>window.bindingCalls),1);
  // Replay all three recorded actions in a completely new browser context.
  const fresh=await fixture(t,engine),replay=fresh.session;
  await replay.call('record-stop');await replay.call('replay-begin');
  for(const step of recorded) {
    await replay.call('replay-prepare');
    if (step.pixels) {
      const scan=await replay.call('replay-scan',{template:step.pixels,minimum:94,timeout:3000,remaining:3000});
      assert.equal(scan.hits.length,1);
      await replay.call('replay-click',{step,template:step.pixels,point:scan.hits[0],remaining:3000});
    } else assert.equal((await replay.call('replay-invoke',{step,timeout:1000})).ok,true);
  }
  assert.equal(await replay.page.frame({name:'game'}).evaluate(()=>window.taps),1);
  assert.equal(fresh.steps().length,0);
  await replay.call('replay-end');
});

// Hold a real evaluation open in the child document, then perform the same
// iframe navigation/replacement initiated by a game's instructions button.
// This makes the cross-process race deterministic without faking its error.
async function navigationButton(session,mode,race=true) {
  const frame=session.page.frame({name:'game'});
  await frame.evaluate(async({mode,race})=>{
    function create() {
      const popup=document.createElement('iframe');popup.name='instructions';
      popup.style='position:absolute;left:0;top:180px;width:160px;height:50px';
      document.body.append(popup);return popup;
    }
    let popup;
    if(mode!=='create') {
      popup=create();
      await new Promise(resolve=>{popup.onload=resolve;popup.src='/popup?old';});
    }
    function navigate() {
      if(mode==='replace') {popup.remove();popup=create();}
      popup.src='/popup?opened';
    }
    function holdFlush() {
      const child=popup.contentWindow,original=child.__gtManual?.flushRecordingGesture;
      child.__gtManual.flushRecordingGesture=async()=>{
        await original?.();
        setTimeout(navigate,20);
        await new Promise(()=>{});
      };
    }
    window.onButton=()=>{
      if(mode==='create')popup=create();
      if(race)holdFlush();else navigate();
    };
  },{mode,race});
}

for(const engine of ['chromium','webkit'])for(const mode of ['create','navigate','replace'])
  test('production '+engine+' preserves one pixel step when a click starts child-frame '+mode,{timeout:30000},async t=>{
    const h=await fixture(t,engine),{session}=h;
    await navigationButton(session,mode);
    const template=await templateFor(session,{x:160,y:50,width:32,height:32});
    await session.call('record-pause',{paused:true});
    const {step}=await session.call('pixels',{template});
    assert.equal(step.kind,'CocosTouch');assert.ok(step.pixels);
    await sleep(400);
    assert.equal(h.steps().length,1);assert.equal(await session.page.frame({name:'game'}).evaluate(()=>window.taps),1);
    assert.match(session.page.frame({name:'instructions'}).url(),/\/popup\?opened$/);
    await session.call('input',{x:40/400,y:25/260});await waitForSteps(h,2);
    assert.equal(h.steps()[1].name,'First');
    const fresh=await fixture(t,engine),replay=fresh.session;
    await navigationButton(replay,mode,false);
    await replay.call('record-stop');await replay.call('replay-begin');
    const scan=await replay.call('replay-scan',{template:step.pixels,minimum:94,timeout:3000,remaining:3000});
    assert.equal(scan.hits.length,1);
    await replay.call('replay-click',{step,template:step.pixels,point:scan.hits[0],remaining:3000});
    await replay.page.frame({name:'instructions'}).waitForURL(/\/popup\?opened$/);
    assert.equal(await replay.page.frame({name:'game'}).evaluate(()=>window.taps),1);
    assert.equal(fresh.steps().length,0);await replay.call('replay-end');
  });

for(const engine of ['chromium','webkit'])test('production '+engine+' falls back to one pixel step when the clicked child document disappears',{timeout:30000},async t=>{
  async function prepare(session,race) {
    let taps=0;
    await session.page.context().exposeBinding('__gtTestTouch',()=>{taps++;});
    const frame=session.page.frame({name:'game'});
    await frame.evaluate(race=>{
      window.onButton=()=>{
        window.__gtTestTouch();
        if(!race){location.href='/popup?opened';return;}
        // Lose the document before its delayed Cocos report is dispatched.
        window.__gtManual.flushRecordingGesture=async()=>{
          setTimeout(()=>{location.href='/popup?opened';},20);
          await new Promise(()=>{});
        };
      };
    },race);
    return {frame,taps:()=>taps};
  }
  const h=await fixture(t,engine),{session}=h,recording=await prepare(session,true);
  const template=await templateFor(session,{x:160,y:50,width:32,height:32});
  await session.call('record-pause',{paused:true});
  const {step}=await session.call('pixels',{template});
  assert.equal(step.kind,'PixelButton');assert.ok(step.pixels);
  await recording.frame.waitForURL(/\/popup\?opened$/);await sleep(400);
  assert.equal(h.steps().length,1);assert.equal(recording.taps(),1);
  await session.call('input',{x:40/400,y:25/260});await waitForSteps(h,2);
  const fresh=await fixture(t,engine),replay=fresh.session,playing=await prepare(replay,false);
  await replay.call('record-stop');await replay.call('replay-begin');
  const scan=await replay.call('replay-scan',{template:step.pixels,minimum:94,timeout:3000,remaining:3000});
  assert.equal(scan.hits.length,1);
  await replay.call('replay-click',{step,template:step.pixels,point:scan.hits[0],remaining:3000});
  await playing.frame.waitForURL(/\/popup\?opened$/);
  assert.equal(playing.taps(),1);assert.equal(fresh.steps().length,0);
  await replay.call('replay-end');
});
