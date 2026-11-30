// Persistent page-level primitives for the Go browser state machine.
const {runOne} = require('./runner');
const {replay, routeOf, watchFrames, rememberCanvas, clickPoint} = require('./manual');
const {installManualActions} = require('./manual-actions');
const {locatePixels} = require('./pixel-button');
const {captureMatchFrame} = require('./preview');
class BrowserSession {
  constructor(row, cfg, cache, emit, shot, preview) {
    Object.assign(this,{row,cfg,cache,emit,shot,preview});
    this.controller = new AbortController();
    this.recording = false;
    this.generation = 0; this.reopenWaiters = [];
  }
  async open() {
    let ready, failed;
    const opened = new Promise((resolve,reject) => {ready=resolve;failed=reject;});
    const hooks = {
      retryEntry:true, previewMain:true,
      install: async (ctx,page) => {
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
        Object.assign(this,{page,observed,signal});
        if (this.generation) {
          this.recording=false; this.paused=false; this.exploration=null;
          this.emit({kind:"engineRestart",message:"浏览器已重建，可以重新录入当前路径。已验证的路径已保留。"});
        }
        this.generation++;
        for (const resolve of this.reopenWaiters.splice(0)) resolve();
        this.stopFrames = watchFrames(page,this.row.vars.lang,url => {
          if (this.recording && !this.paused) this.emit({kind:'recordFrame',url});
        });
        ready();
        await new Promise(resolve => { this.release=resolve; signal.addEventListener('abort',resolve,{once:true}); });
        this.stopFrames();
      }
    };
    this.running = runOne(this.row,this.cfg,this.cache,this.controller.signal,this.emit,[],this.shot,this.preview,hooks);
    this.running.catch(failed);
    await opened;
  }
  async call(method,args={}) {
    if (!this.page) throw Error('浏览器会话尚未打开');
    if (method === 'record-start') {this.recording=true;this.paused=false;return {};}
    if (method === 'record-stop') {this.recording=false;return {};}
    if (method === 'record-pause') {this.paused=!!args.paused;return {};}
    if (method === 'replay') {
      while (true) {
        const generation=this.generation, signal=this.signal;
        try { await replay(this.page,args.path,signal,this.emit,this.observed,this.row.vars.lang,this.cfg,this.shot); return {}; }
        catch (error) {
          if (!signal.aborted || this.controller.signal.aborted) throw error;
          if (this.generation === generation) await Promise.race([
            new Promise(resolve => this.reopenWaiters.push(resolve)),
            this.running.then(() => { throw error; }, e => { throw e; })
          ]);
        }
      }
    }
    if (method === 'freeze') return {bytes:(await captureMatchFrame(this.page,3000)).toString('base64')};
    if (method === 'input') {
      const size=this.page.viewportSize();
      if (!size || ![args.x,args.y].every(n=>Number.isFinite(n) && n>=0 && n<1)) throw Error('操作位置无效');
      await clickPoint(this.page,{x:args.x*size.width,y:args.y*size.height},!!this.row.device.hasTouch);return {};
    }
    if (method === 'pixels') {
      const template=args.template;
      if (template.side === 32) await rememberCanvas(this.page,template,this.row.vars.lang);
      const point=await locatePixels(this.page,template,this.cfg.pixelSimilarity,3000,this.signal);
      if (!point) throw Error('无法唯一匹配选区，请框入更有辨识度的完整图案');
      const previousPause=this.paused; this.paused=false;
      const capture=this.pixelCapture={bindings:[]};
      try {
        await clickPoint(this.page,point,!!this.row.device.hasTouch);
        await require('node:timers/promises').setTimeout(250,undefined,{signal:this.signal});
        const step=capture.bindings.length === 1 ? {...capture.bindings[0],pixels:template} : {kind:'PixelButton',name:args.name || '框选按钮',route:[],pixels:template};
        this.emit({kind:'recordStep',step}); return {step};
      } catch (error) { this.paused=previousPause; throw error; }
      finally { this.pixelCapture=null; }
    }
    if (method === 'close') {this.release(); return {};}
    if (method.startsWith('explore-') || method.startsWith('source-')) {
      const signal=this.signal, generation=this.generation;
      try { return await require('./exploration-operations').call(this,method,args); }
      catch (error) {
        if (!signal.aborted || this.controller.signal.aborted) throw error;
        if (this.generation === generation) await Promise.race([
          new Promise(resolve => this.reopenWaiters.push(resolve)),
          this.running.then(() => { throw error; }, e => { throw e; })
        ]);
        throw Error('ENGINE_RESTART: 浏览器已重建');
      }
    }
    throw Error('未知浏览器原语 '+method);
  }
  cancel() {this.controller.abort();}
}
module.exports = {BrowserSession};
