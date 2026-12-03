const {abortable}=require('./browser-lifecycle');
function startupCode(error) {
  const message=String(error?.message || '');
  for(const [text,code] of [
    ['WebKit warmup WebGL unavailable','unavailable'],
    ['WebKit warmup context lost','context-lost'],
    ['WebKit warmup texture units unavailable','texture-units'],
    ['WebKit warmup readback failed','readback']
  ]) if(message.includes(text)) return code;
  if(error?.name==='TimeoutError') return 'timeout';
  if(error?.name==='TargetClosedError' || /Target page, context or browser has been closed|Browser closed|Connection closed/i.test(message)) return 'disconnect';
  return 'unknown';
}
// Self-contained browser-side validation. Keep this canvas and its context alive.
async function validateWarmCanvas() {
  const canvas=document.createElement('canvas');
  canvas.width=canvas.height=2;
  document.body.appendChild(canvas);
  const gl=canvas.getContext('webgl2') || canvas.getContext('webgl');
  if(!gl) throw Error('WebKit warmup WebGL unavailable');
  window.__gtWebKitWarmup={canvas,gl};
  const check=()=>{
    if(gl.isContextLost()) throw Error('WebKit warmup context lost');
    const units=gl.getParameter(gl.MAX_TEXTURE_IMAGE_UNITS);
    if(!(units>0)) throw Error('WebKit warmup texture units unavailable');
    gl.viewport(0,0,2,2);gl.clearColor(0,1,0,1);gl.clear(gl.COLOR_BUFFER_BIT);
    const rgba=new Uint8Array(4);
    gl.readPixels(0,0,1,1,gl.RGBA,gl.UNSIGNED_BYTE,rgba);
    if(gl.isContextLost()) throw Error('WebKit warmup context lost');
    if(rgba[0]!==0 || rgba[1]!==255 || rgba[2]!==0 || rgba[3]!==255)
      throw Error('WebKit warmup readback failed');
  };
  check();
  for(let frame=0;frame<2;frame++) await new Promise(resolve=>requestAnimationFrame(resolve));
  check();
}
async function warmupWebKit(browserType,server,signal) {
  const budget=AbortSignal.any([signal,AbortSignal.timeout(8000)]);
  const wait=work=>abortable(work,budget);
  let stage='connect';
  try {
    const browser=await wait(async()=>{
      const connected=await browserType.connect(server.wsEndpoint(),{timeout:8000});
      if(budget.aborted){await connected.close().catch(()=>{});budget.throwIfAborted()}
      return connected;
    });
    stage='newContext';
    const context=await wait(()=>browser.newContext({viewport:{width:2,height:2}}));
    stage='newPage';
    const page=await wait(()=>context.newPage());
    stage='goto';
    await wait(()=>page.goto('about:blank',{waitUntil:'domcontentloaded',timeout:8000}));
    stage='validate';
    await wait(()=>page.evaluate(validateWarmCanvas));
    budget.throwIfAborted();
    return {browser,context,page};
  } catch(error) {
    // Metadata stays internal; the host emits only its fixed stage/code enums.
    const failure=new Error(error?.message || 'WebKit warmup failed',{cause:error});
    failure.startupStage=stage;
    failure.startupCode=startupCode(error);
    throw failure;
  }
}
module.exports={validateWarmCanvas,warmupWebKit,startupCode};
