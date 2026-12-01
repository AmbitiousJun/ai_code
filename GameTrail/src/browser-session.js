// Persistent page-level primitives for the Go browser state machine.
const {runOne} = require('./runner');
const {replay, routeOf, watchFrames, rememberCanvas, clickPoint} = require('./manual');
const {installManualActions} = require('./manual-actions');
const {locatePixels} = require('./pixel-button');
const {captureMatchFrame} = require('./preview');
const {abortable} = require('./browser-lifecycle');
class BrowserSession {
  constructor(row, cfg, cache, emit, shot, preview) {
    Object.assign(this,{row,cfg,cache,emit,shot,preview});
    this.controller = new AbortController();
    this.closeController = new AbortController();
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
          if (this.release === release) this.release=null;
        }
      }
    };
    const runSignal=AbortSignal.any([this.controller.signal,this.closeController.signal]);
    this.running = runOne(this.row,this.cfg,this.cache,runSignal,this.emit,[],this.shot,this.preview,hooks).catch(error => {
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
      if (this.release && !this.signal.aborted) this.release();
      else this.closeController.abort(Error('浏览器会话已关闭'));
      this.rejectWaiters(Error('浏览器会话已关闭'));
      return {};
    }
    while (true) {
      if (this.closed || this.ended) throw this.failure || Error('浏览器会话已关闭');
      const generation=this.generation, state=this.state;
      if (!state) throw Error('浏览器会话尚未打开');
      try { return await abortable(() => this.callCurrent(method,args,state),state.signal); }
      catch (error) {
        if (!state.signal.aborted || this.controller.signal.aborted || this.closed || this.ended) throw error;
        await this.waitForReopen(generation);
        if (method !== 'replay') throw Error('ENGINE_RESTART: 浏览器已重建');
      }
    }
  }
  async callCurrent(method,args,state) {
    const {page,observed,signal,emit}=state;
    if (!this.page) throw Error('浏览器会话尚未打开');
    if (method === 'record-start') {this.recording=true;this.paused=false;return {};}
    if (method === 'record-stop') {this.recording=false;return {};}
    if (method === 'record-pause') {this.paused=!!args.paused;return {};}
    if (method === 'replay') {
      await replay(page,args.path,signal,emit,observed,this.row.vars.lang,this.cfg,this.shot); return {};
    }
    if (method === 'freeze') return {bytes:(await captureMatchFrame(page,3000)).toString('base64')};
    if (method === 'input') {
      const size=page.viewportSize();
      if (!size || ![args.x,args.y].every(n=>Number.isFinite(n) && n>=0 && n<1)) throw Error('操作位置无效');
      await clickPoint(page,{x:args.x*size.width,y:args.y*size.height},!!this.row.device.hasTouch);return {};
    }
    if (method === 'pixels') {
      const template=args.template;
      if (template.side === 32) await rememberCanvas(page,template,this.row.vars.lang);
      signal.throwIfAborted();
      const point=await locatePixels(page,template,this.cfg.pixelSimilarity,3000,signal);
      signal.throwIfAborted();
      if (!point) throw Error('无法唯一匹配选区，请框入更有辨识度的完整图案');
      const previousPause=this.paused; this.paused=false;
      const capture=this.pixelCapture={bindings:[]};
      try {
        await clickPoint(page,point,!!this.row.device.hasTouch);
        await require('node:timers/promises').setTimeout(250,undefined,{signal});
        const step=capture.bindings.length === 1 ? {...capture.bindings[0],pixels:template} : {kind:'PixelButton',name:args.name || '框选按钮',route:[],pixels:template};
        emit({kind:'recordStep',step}); return {step};
      } catch (error) { if (this.page === page && !signal.aborted) this.paused=previousPause; throw error; }
      finally { if (this.pixelCapture === capture) this.pixelCapture=null; }
    }
    if (method.startsWith('explore-') || method.startsWith('source-')) {
      // Exploration state belongs to this generation, including late callbacks.
      return require('./exploration-operations').call(state,method,args);
    }
    throw Error('未知浏览器原语 '+method);
  }
  cancel() {
    this.controller.abort(); this.release?.();
    this.rejectWaiters(this.controller.signal.reason);
  }
}
module.exports = {BrowserSession};
