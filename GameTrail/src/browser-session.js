// Persistent page-level primitives for the Go browser state machine.
const {runOne} = require('./runner');
const {routeOf, resolveFrame, watchFrames, rememberCanvas, clickPoint, pixelFailure} = require('./manual');
const {installManualActions} = require('./manual-actions');
const {locatePixels,scanPixels,gameArea} = require('./pixel-button');
const {captureMatchFrame} = require('./preview');
const {abortable} = require('./browser-lifecycle');
async function flushRecordingGestures(page,signal) {
  const main=page.mainFrame(),revisions=new Map();
  const timeout=AbortSignal.timeout(3000),lifecycle=new AbortController();
  const bounded=AbortSignal.any([signal,timeout,lifecycle.signal]),deadline=Date.now()+3000;
  let changed=0,mainChanged=false,wake,lastNavigationError;
  const attached=frame=>{changed++;revisions.set(frame,(revisions.get(frame)||0)+1);wake?.();};
  const navigated=frame=>{
    if(frame===main){mainChanged=true;lifecycle.abort(Error('录制主页面已导航，请重新框选'));}
    attached(frame);
  };
  const closed=()=>lifecycle.abort(Error('录制页面已关闭'));
  const check=()=>{
    signal.throwIfAborted();
    bounded.throwIfAborted();
    if(page.isClosed())throw Error('录制页面已关闭');
    if(mainChanged)throw Error('录制主页面已导航，请重新框选');
  };
  // Recorder exceptions cross the evaluation boundary as data, so even a
  // recorder error mentioning navigation cannot be mistaken for a lost context.
  const flush=async()=>{
    try {await window.__gtManual?.flushRecordingGesture();}
    catch(error){return {error:{message:String(error?.message||error),name:error?.name}};}
  };
  const navigationError=error=>/^(?:frame|page)\.evaluate: (?:Execution context was destroyed, most likely because of a navigation\.?|Frame was detached)$/.test(error?.message);
  page.on('frameattached',attached);page.on('framenavigated',navigated);page.on('framedetached',attached);
  page.on('close',closed);
  try {
    let navigationFailures=0;
    while(true) {
      check();
      const epoch=changed,frames=page.frames(),versions=frames.map(frame=>revisions.get(frame)||0);
      const results=await abortable(()=>Promise.allSettled(frames.map(frame=>frame.evaluate(flush))),bounded);
      // Deliver already queued frame lifecycle events before classifying errors
      // or declaring this snapshot complete (including newly attached frames).
      await abortable(()=>new Promise(setImmediate),bounded);check();
      for(const result of results) {
        if(result.status==='fulfilled'&&result.value?.error)
          throw Object.assign(Error(result.value.error.message),{name:result.value.error.name||'Error'});
      }
      const failures=results.flatMap((result,index)=>result.status==='rejected'?[{frame:frames[index],version:versions[index],error:result.reason}]:[]);
      const fatal=failures.find(({frame,error})=>frame===main||!navigationError(error));
      if(fatal)throw fatal.error;
      const hasEvidence=({frame,version})=>frame.isDetached()||(revisions.get(frame)||0)>version;
      if(failures.length) {
        // A context rejection can arrive before its navigation event. Wait only
        // for that evidence, under a fixed deadline and the generation signal.
        const evidenceDeadline=Math.min(Date.now()+250,deadline);
        while(!failures.every(hasEvidence)&&Date.now()<evidenceDeadline) {
          let timer;
          try {await abortable(()=>new Promise(resolve=>{wake=resolve;timer=setTimeout(resolve,Math.max(1,evidenceDeadline-Date.now()));}),bounded);}
          finally {clearTimeout(timer);wake=undefined;}
          check();
        }
        const unexplained=failures.find(failure=>!hasEvidence(failure));
        if(unexplained)throw unexplained.error;
        lastNavigationError=failures[0].error;
        if(++navigationFailures>=3)throw lastNavigationError;
      } else if(changed===epoch&&frames.length===page.frames().length&&frames.every(frame=>page.frames().includes(frame)))return;
      // Re-flush every current document: successful peers may have navigated,
      // and replacement/new child frames were absent from the first snapshot.
    }
  } catch(error) {
    signal.throwIfAborted();
    if(timeout.aborted&&error===timeout.reason)
      throw Error('子页面在时限内未稳定，请重新框选');
    throw error;
  } finally {
    page.off('frameattached',attached);page.off('framenavigated',navigated);page.off('framedetached',attached);
    page.off('close',closed);
  }
}
async function pixelTargetBounds(page, step, lang) {
  if (step?.kind !== 'CocosTouch' || !step.pixels) return;
  try {
    const frame = resolveFrame(page,step.route || [],lang);
    if (!frame) return;
    const target = await frame.evaluate(step=>window.__gtManual?.pixelTarget(step),step);
    if (!target) return;
    const canvas = frame.locator('canvas').nth(target.index);
    const box = await canvas.boundingBox({timeout:500});
    const area = await gameArea(canvas);
    if (!box || !area) return;
    const x = Math.max(area.x,box.x+target.x*box.width);
    const y = Math.max(area.y,box.y+target.y*box.height);
    const width = Math.min(area.x+area.width,box.x+(target.x+target.width)*box.width)-x;
    const height = Math.min(area.y+area.height,box.y+(target.y+target.height)*box.height)-y;
    if (![x,y,width,height].every(Number.isFinite) || !(width>0 && height>0) ||
        width*height >= .8*area.width*area.height) return;
    return {x,y,width,height};
  } catch { return; }
}
function insideBounds(point, bounds) {
  return !bounds || Number.isFinite(point?.x) && Number.isFinite(point?.y) &&
    point.x>=bounds.x && point.x<=bounds.x+bounds.width && point.y>=bounds.y && point.y<=bounds.y+bounds.height;
}
async function pixelTargetMoved(page,step,point,device,signal,remaining,lang,platform=process.platform) {
  if (platform!=='win32' || device?.engine!=='webkit' || step?.kind!=='CocosTouch' || !step.pixels) return false;
  const deadline=Date.now()+Math.max(0,Number(remaining ?? 3000)||0);
  const budget=AbortSignal.any([signal,AbortSignal.timeout(Math.max(1,Math.ceil(deadline-Date.now())))]);
  try {
    const first=await abortable(()=>pixelTargetBounds(page,step,lang),budget);
    budget.throwIfAborted();
    if (!first) return false;
    if (!insideBounds(point,first) || deadline-Date.now()<=50) return true;
    await require('node:timers/promises').setTimeout(50,undefined,{signal:budget});
    const second=await abortable(()=>pixelTargetBounds(page,step,lang),budget);
    budget.throwIfAborted();
    return !second || !insideBounds(point,second) || ['x','y','width','height'].some(key=>Math.abs(first[key]-second[key])>1);
  } catch(error) {
    signal.throwIfAborted();
    if (budget.aborted) return true;
    throw error;
  }
}
class BrowserSession {
  constructor(row, cfg, cache, emit, shot, preview, control) {
    Object.assign(this,{row,cfg,cache,emit,shot,preview,control});
    this.controller = new AbortController();
    this.closeController = new AbortController();
    this.initialCloseController = new AbortController();
    this.control={...control,closeSignal:this.closeController.signal};
    this.recording = false;
    this.generation = 0; this.reopenWaiters = [];
    this.closed = false; this.ended = false;
  }
  async open() {
    let ready, failed;
    const opened = new Promise((resolve,reject) => {ready=resolve;failed=reject;});
    const hooks = {
      retryEntry:true, previewMain:true,
      isClosed: () => this.closed,
      install: async (ctx,page,signal) => {
        if (this.cfg.exploreMode === 'manual') await ctx.addInitScript(installManualActions);
        if (this.cfg.explore && this.cfg.exploreMode !== 'manual' && this.cfg.exploreMode !== 'source') await ctx.addInitScript(() => {
          const targets = new WeakSet();
          Object.defineProperty(window, '__gameTrailTargets', {value:targets});
          const register = EventTarget.prototype.addEventListener;
          EventTarget.prototype.addEventListener = function(type, listener, options) {
            if (listener && this instanceof Element && ['click','pointerup','touchend'].includes(type)) targets.add(this);
            return register.call(this,type,listener,options);
          };
        });
        await ctx.exposeBinding('__gtReport', ({frame,page:source},step) => {
          if (signal.aborted || this.page !== page || this.closed) return;
          if (!this.recording || this.paused) return;
          if (this.pixelCapture && step.error) return;
          try {
            if (source !== page) throw Error('暂不支持新标签页中的操作');
            if (step.error) throw Error(step.error);
            if (!['CocosBinding','CocosTouch','DOMAction'].includes(step.kind) || typeof step.name !== 'string') throw Error('无法识别的动作');
            const value = {...step,route:routeOf(frame,this.row.vars.lang)};
            if (this.pixelCapture) {
              this.pixelCapture.bindings.push(value);
              return '已录入 · ' + step.name + '（按截图重放）';
            }
            this.emit({kind:'recordStep',step:value});
            return '已录入 · ' + step.name;
          } catch (error) {
            this.emit({kind:'recordSkipped',message:error.message});
            return '已跳过此步 · ' + error.message;
          }
        });
      },
      interact: async (page,observed,signal) => {
        signal.throwIfAborted();
        if (this.closed) return;
        Object.assign(this,{page,observed,signal});
        if (this.generation) {
          this.recording=false; this.paused=false; this.pixelCapture=null;
          this.emit({kind:"engineRestart",message:"浏览器已重建，可以重新录入当前路径。已验证的路径已保留。"});
        }
        this.generation++;
        this.state = {page,observed,signal,row:this.row,cfg:this.cfg,
          generation:this.generation, control:this.control,
          emit:event => { if (!signal.aborted && this.page === page && !this.closed) this.emit(event); }};
        for (const waiter of this.reopenWaiters.splice(0)) waiter.resolve();
        const stopFrames = watchFrames(page,this.row.vars.lang,url => {
          if (!signal.aborted && this.page === page && !this.closed && this.recording && !this.paused)
            this.emit({kind:'recordFrame',url});
        });
        let release;
        const released = new Promise(resolve => { release=resolve; });
        this.release=release;
        signal.addEventListener('abort',release,{once:true});
        try { ready(); await released; }
        finally {
          signal.removeEventListener('abort',release);
          stopFrames();
          this.state?.replay?.stop();
          if (this.release === release) this.release=null;
        }
      }
    };
    const runSignal=AbortSignal.any([this.controller.signal,this.initialCloseController.signal]);
    this.running = runOne(this.row,this.cfg,this.cache,runSignal,this.emit,[],this.shot,this.preview,hooks,this.control).catch(error => {
      if (this.closed && error === this.closeController.signal.reason && !this.controller.signal.aborted)
        return {clicks:0,frames:0,uniqueGET:0};
      throw error;
    });
    this.running.then(() => this.finish(),error => { this.finish(error); failed(error); });
    await Promise.race([opened,this.running.then(() => { throw Error('浏览器会话在打开前已结束'); })]);
  }
  finish(error) {
    this.ended=true; this.failure=error;
    this.rejectWaiters(error || Error('浏览器会话已结束'));
  }
  rejectWaiters(error) { for (const waiter of this.reopenWaiters.splice(0)) waiter.reject(error); }
  waitForReopen(generation) {
    if (this.closed || this.ended || this.controller.signal.aborted)
      return Promise.reject(this.failure || this.controller.signal.reason || Error('浏览器会话已关闭'));
    if (this.generation !== generation) return Promise.resolve();
    return new Promise((resolve,reject) => this.reopenWaiters.push({resolve,reject}));
  }
  async call(method,args={}) {
    if (method === 'close') {
      this.closed=true; this.recording=false;
      this.closeController.abort(Error('浏览器会话已关闭'));
      if (!this.state) this.initialCloseController.abort(this.closeController.signal.reason);
      this.release?.();
      this.rejectWaiters(Error('浏览器会话已关闭'));
      return {};
    }
    if (this.closed || this.ended) throw this.failure || Error('浏览器会话已关闭');
    const generation=this.generation, state=this.state;
    if (!state) throw Error('浏览器会话尚未打开');
    const restarted=()=>Error('ENGINE_RESTART: 浏览器已重建');
    if (args.generation != null && args.generation !== generation) throw restarted();
    try {
      const result=await abortable(() => this.callCurrent(method,args,state),state.signal);
      if (state !== this.state || state.signal.aborted) throw restarted();
      return method.startsWith('replay-') ? {...result,generation} : result;
    } catch (error) {
      if (!state.signal.aborted || this.controller.signal.aborted || this.closed || this.ended) throw error;
      await this.waitForReopen(generation);
      throw restarted();
    }
  }
  async callCurrent(method,args,state) {
    const {page,observed,signal,emit}=state;
    if (!this.page) throw Error('浏览器会话尚未打开');
    if (method === 'record-start') {this.recording=true;this.paused=false;return {};}
    if (method === 'record-stop') {this.recording=false;return {};}
    if (method === 'record-pause') {this.paused=!!args.paused;return {};}
    if (method.startsWith('replay-')) return this.replayPrimitive(method,args,state);
    if (method === 'freeze') return {bytes:(await captureMatchFrame(page,3000)).toString('base64')};
    if (method === 'input') {
      const size=page.viewportSize();
      if (!size || ![args.x,args.y].every(n=>Number.isFinite(n) && n>=0 && n<1)) throw Error('操作位置无效');
      await clickPoint(page,{x:args.x*size.width,y:args.y*size.height},!!this.row.device.hasTouch);return {};
    }
    if (method === 'pixels') {
      const template=args.template;
      if (!template || typeof template !== 'object') throw Error('截图样本无效，请重新框选');
      // A checkpoint has no gesture of its own. Drain the preceding gesture
      // under its original pause state before matching or appending this step.
      // In particular, never absorb its delayed report into a pixel capture.
      if (args.checkpoint === true) {
        await flushRecordingGestures(page,signal);
        if (template.side === 32) await rememberCanvas(page,template,this.row.vars.lang);
        signal.throwIfAborted();
        const point=await locatePixels(page,template,this.cfg.pixelSimilarity,3000,signal);
        signal.throwIfAborted();
        if (!point) throw Error('检查点无法唯一匹配选区，请框入更有辨识度的完整图案');
        const step={kind:'PixelButton',name:args.name || '截图检查点',route:[],pixels:template,checkpoint:true};
        emit({kind:'recordStep',step});
        this.paused=false;
        return {step};
      }
      if (template.side === 32) await rememberCanvas(page,template,this.row.vars.lang);
      signal.throwIfAborted();
      const point=await locatePixels(page,template,this.cfg.pixelSimilarity,3000,signal);
      signal.throwIfAborted();
      if (!point) throw Error('无法唯一匹配选区，请框入更有辨识度的完整图案');
      // Reports from the preceding ordinary input belong outside this capture.
      await flushRecordingGestures(page,signal);
      const previousPause=this.paused; this.paused=false;
      const capture=this.pixelCapture={bindings:[]};
      try {
        await clickPoint(page,point,!!this.row.device.hasTouch);
        // Finish the page's delayed gesture and wait for its binding reports
        // before releasing capture. Wall-clock delays cannot order the two
        // processes when the game's event loop is busy.
        await flushRecordingGestures(page,signal);
        const step=capture.bindings.length === 1 ? {...capture.bindings[0],pixels:template} : {kind:'PixelButton',name:args.name || '框选按钮',route:[],pixels:template};
        emit({kind:'recordStep',step}); return {step};
      } catch (error) { if (this.page === page) this.paused=previousPause; throw error; }
      finally { if (this.pixelCapture === capture) this.pixelCapture=null; }
    }
    if (method.startsWith('explore-') || method.startsWith('source-')) {
      // Exploration state belongs to this generation, including late callbacks.
      return require('./exploration-operations').call(state,method,args);
    }
    throw Error('未知浏览器原语 '+method);
  }
  async replayPrimitive(method,args,s) {
    const {page,observed,signal}=s;
    if (method === 'replay-begin') {
      s.replay?.stop();
      const replay=s.replay={seen:new Set()};
      replay.stop=watchFrames(page,this.row.vars.lang,url=>replay.seen.add(url));
      return Number.isFinite(observed.entryStartedAt) && Number.isFinite(this.cfg.waitSeconds*1000) ?
        {entryRemainingMs:Math.max(0,this.cfg.waitSeconds*1000-(Date.now()-observed.entryStartedAt))} : {};
    }
    const replay=s.replay;
    if (method === 'replay-end') {replay?.stop();delete s.replay;return {};}
    if (!replay) throw Error('回放尚未开始');
    if (method === 'replay-state') return {now:Date.now(),active:observed.active.size,lastGET:observed.lastGET,frames:[...replay.seen]};
    if (method === 'replay-prepare') {observed.paths.clear();delete replay.scan;return {};}
    if (method === 'replay-diagnostic') {
      pixelFailure(args.message,replay.scan,args.template,this.shot,s.emit);return {};
    }
    if (method === 'replay-scan') {
      const game=args.template.game,frame=game&&resolveFrame(page,game.route,this.row.vars.lang);
      const box=frame&&await gameArea(frame.locator('canvas').nth(game.index)).catch(()=>null);
      const scale=box?[box.width/game.width,box.height/game.height]:[];
      const scanSignal=AbortSignal.any([signal,AbortSignal.timeout(Math.max(1,Math.ceil(args.remaining)))]);
      const scan=await scanPixels(page,args.template,args.minimum,args.timeout,scale,scanSignal)
        .catch(error=>{if(error.name!=='TimeoutError')throw error;});
      signal.throwIfAborted();
      if (scan) replay.scan=scan;
      return scan?{hits:scan.hits,best:scan.best,interrupted:scan.interrupted}:{};
    }
    if (method === 'replay-click') {
      const deadline=Date.now()+Math.max(0,Number(args.remaining ?? 3000)||0);
      if (await pixelTargetMoved(page,args.step,args.point,this.row.device,signal,args.remaining,this.row.vars.lang)) return {targetMoved:true};
      signal.throwIfAborted();
      const game=args.template.game,frame=game&&resolveFrame(page,game.route,this.row.vars.lang);
      const watch=observed.hasTouch&&frame&&await frame.evaluate(index=>window.__gtManual?.watchPixelTouch(index),game.index).catch(()=>false);
      let receipt;
      try {signal.throwIfAborted();if (args.remaining != null && Date.now()>=deadline) return {targetMoved:true};observed.startupRecovery?.disable();await clickPoint(page,args.point,observed.hasTouch);}
      finally {if(watch)receipt=await frame.evaluate(()=>window.__gtManual?.finishPixelTouch()).catch(()=>null);}
      return {maskOnly:!!receipt?.maskOnly,summary:receipt?.summary,hasTouch:observed.hasTouch};
    }
    if (method === 'replay-invoke') {
      const step=args.step,frame=resolveFrame(page,step.route||[],this.row.vars.lang);
      if (!frame) return {ok:false};
      if (observed.startupRecovery?.enabled) {
        const ready = await frame.evaluate(step=>window.__gtManual?.invoke(step,true,true),step);
        signal.throwIfAborted();
        if (!ready) return {ok:false};
        observed.startupRecovery.disable();
      }
      const result=await frame.evaluate(step=>window.__gtManual?.invoke(step,true),step);
      if (!result || step.kind!=='CocosTouch') return {ok:!!result};
      const canvas=frame.locator('canvas').nth(result.index),options={position:{x:result.x,y:result.y},timeout:args.timeout};
      let timedOut=false,receipt;
      try {if(observed.hasTouch)await canvas.tap(options);else await canvas.click(options);}
      catch(error){if(error.name!=='TimeoutError')throw error;timedOut=true;}
      finally{receipt=await frame.evaluate(()=>window.__gtManual?.finishTouchReplay()).catch(()=>null);}
      return {touch:true,timedOut,receipt};
    }
    throw Error('未知回放原语 '+method);
  }
  cancel() {
    this.controller.abort(); this.release?.();
    this.rejectWaiters(this.controller.signal.reason);
  }
}
module.exports = {BrowserSession,pixelTargetBounds,insideBounds,pixelTargetMoved};
