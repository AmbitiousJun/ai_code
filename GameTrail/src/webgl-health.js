// Runs inside each document; observe only contexts the page actually requested.
function installWebGLHealth() {
  if (window.__gtWebGLHealthy || typeof HTMLCanvasElement==='undefined' || typeof WeakRef==='undefined') return;
  const records=new WeakMap(),canvases=new Set();
  const original=HTMLCanvasElement.prototype.getContext;
  HTMLCanvasElement.prototype.getContext=function(...args) {
    const context=original.apply(this,args);
    try {
      if (context && ['webgl','webgl2','experimental-webgl'].includes(args[0]) && !records.has(this)) {
        let lost=false;
        try {lost=context.isContextLost()} catch {}
        const record={context,lost};
        records.set(this,record);
        canvases.add(new WeakRef(this));
        this.addEventListener('webglcontextlost',()=>{record.lost=true});
      }
    } catch { /* Observation must not change getContext's result or exception. */ }
    return context;
  };
  Object.defineProperty(window,'__gtWebGLHealthy',{value:()=>{
    for (const ref of canvases) {
      const canvas=ref.deref();
      if (!canvas) {canvases.delete(ref);continue}
      const record=records.get(canvas);
      if (!record) continue;
      try {
        if (!canvas.isConnected || canvas.ownerDocument!==document || !(canvas.width>0 && canvas.height>0)) continue;
        const box=canvas.getBoundingClientRect();
        if (!(box.width>0 && box.height>0)) continue;
        if (record.context.isContextLost()) return false;
        const game=window.cc?.game;
        if (record.lost && game?.canvas===canvas && (!game._engineInited || !game._inited)) return false;
      } catch { /* A stale or inaccessible frame must not break the liveness probe. */ }
    }
    return true;
  }});
}
function probeWebGLHealth() { return window.__gtWebGLHealthy?.()!==false; }
module.exports={installWebGLHealth,probeWebGLHealth};
