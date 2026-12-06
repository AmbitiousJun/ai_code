// Browser-only operations. The Go service owns traversal, candidate selection,
// replay ordering, retries, quiet-window policy and path recording.
const {scan,click,observeCanvas,frameRoute,stepOf,matchesIcon,loadEntry}=require('./explore');
const {scanCanvas}=require('./ocr');
function state(s) {
  if(!s.exploration) s.exploration={candidates:new Map(),frames:new WeakMap(),nextFrame:0,next:0,baselines:new Map(),checks:new Map()};
  return s.exploration;
}
function put(s,c) {const e=state(s);if(!e.frames.has(c.frame))e.frames.set(c.frame,++e.nextFrame);const id=String(++e.next);e.candidates.set(id,c);return {...stepOf(c),documentId:c.documentId,nodeId:c.nodeId,id,frameId:e.frames.get(c.frame)};}
function candidate(s,id) {const c=state(s).candidates.get(String(id));if(!c)throw Error('浏览器目标已失效');return c;}
async function call(s,method,args={}) {
 const e=state(s),ctx=s.page.context();s.signal.throwIfAborted();
 if(method==='explore-scan') return await Promise.all((await scan(ctx,s.signal)).map(c=>put(s,c)));
 if(method==='explore-state') return {active:s.observed.active.size,lastGET:s.observed.lastGET};
 if(method==='explore-click'){const target=candidate(s,args.id);s.observed.paths.clear();s.observed.startupRecovery?.disable();await click(target);return {};}
 if(method==='explore-reset'){for(const popup of ctx.pages().filter(p=>p!==s.page))await popup.close();e.baselines.clear();e.checks.clear();e.candidates.clear();await loadEntry(s.page,s.observed,s.cfg.waitSeconds,s.signal);return {};}
 if(method==='explore-canvas-before'){
  const target=candidate(s,args.id),key=[target.tab,target.route,target.anchor].join(':');
  if(!e.baselines.has(key))e.baselines.set(key,await observeCanvas(target,s.signal));
  const words=await scanCanvas(target.frame,s.signal);const word=words.find(w=>w.anchor===target.anchor&&w.kind===target.kind&&w.name===target.name&&(target.kind!=='Icon'||matchesIcon(target,w,.025))&&Math.hypot(w.rx-target.rx,w.ry-target.ry)<.025);
  if(!word)return {moved:true};
  const current={...target,...word},check=await e.baselines.get(key).beforeClick(),id=String(++e.next);
  e.checks.set(id,{check,target:current,pages:ctx.pages(),url:current.frame.url()});
  return {candidate:put(s,current),checkId:id};
 }
 if(method==='explore-canvas-after'){const item=e.checks.get(args.checkId);e.checks.delete(args.checkId);if(!item)throw Error('画布观察已失效');const navigated=item.target.frame.isDetached()||item.url!==item.target.frame.url()||ctx.pages().some(p=>!item.pages.includes(p));return {navigated,feedback:navigated||await item.check()};}
 if(method==='source-scan') {const result=[];for(const [tab,page]of ctx.pages().entries())for(const frame of page.frames()){s.signal.throwIfAborted();const names=await frame.evaluate(()=>window.__gameTrailFrameFunctions.scan()).catch(err=>{s.signal.throwIfAborted();s.emit({kind:'warning',message:'无法扫描 frame 函数 · '+err.message.split('\n')[0]});return []});for(const name of names)result.push(put(s,{frame,kind:'FrameFunction',name,tab,route:frameRoute(frame)}));}return result;}
 if(method==='source-invoke'){const target=candidate(s,args.id),page=target.frame.page();s.observed.paths.clear();if(e.source)e.source.page.off('framenavigated',e.source.listener);const source=e.source={page,url:undefined,listener(child){if(!/^https?:/.test(child.url()))return;for(let parent=child.parentFrame();parent;parent=parent.parentFrame())if(parent===target.frame){source.url||=child.url();break}}};page.on('framenavigated',source.listener);s.observed.startupRecovery?.disable();await target.frame.evaluate(name=>window.__gameTrailFrameFunctions.invoke(name),target.name);return {};}
 if(method==='source-state')return {url:e.source?.url};
 if(method==='source-end'){if(e.source)e.source.page.off('framenavigated',e.source.listener);delete e.source;return {};}
 throw Error('未知浏览器探索原语 '+method);
}
module.exports={call};
