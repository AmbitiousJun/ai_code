const test=require('node:test'),assert=require('node:assert/strict'),vm=require('node:vm');
const {validateWarmCanvas,warmupWebKit,startupCode}=require('../src/webkit-warmup');
function fake({lost=false,units=16,rgba=[0,255,0,255],loseAfterRAF=false,loseDuringRead=false,webgl2=true,webgl1=true}={}){
 let raf=0,reads=0,attached=false;const gl={isContextLost:()=>lost || loseAfterRAF&&raf===2 || loseDuringRead&&reads>0,getParameter:()=>units,viewport(){},clearColor(r,g,b,a){assert.deepEqual([r,g,b,a],[0,1,0,1])},clear(){},readPixels(_x,_y,_w,_h,_format,_type,target){reads++;target.set(rgba)}};
 const canvas={getContext:type=>{assert.ok(['webgl2','webgl'].includes(type));return (type==='webgl2'?webgl2:webgl1)?gl:null}};
 const document={createElement:name=>{assert.equal(name,'canvas');return canvas},body:{appendChild:()=>attached=true}};
 return {scope:{window:{},document,Uint8Array,requestAnimationFrame:cb=>{raf++;cb()}},get raf(){return raf},get reads(){return reads},get attached(){return attached}};
}
test('warm canvas validates green pixels across two animation frames',async()=>{const f=fake();await vm.runInNewContext('('+validateWarmCanvas.toString()+')()',f.scope);assert.equal(f.attached,true);assert.equal(f.raf,2);assert.equal(f.reads,2);assert.equal(f.scope.window.__gtWebKitWarmup.canvas.width,2);assert.equal(typeof f.scope.window.__gtWebKitWarmup.gl.isContextLost,'function')});
test('warm canvas rejects wrong color, lost GL, zero units and loss after frame wait',async()=>{
 for(const options of [{rgba:[0,0,0,0]},{lost:true},{units:0},{loseAfterRAF:true}]){const f=fake(options);await assert.rejects(vm.runInNewContext('('+validateWarmCanvas.toString()+')()',f.scope),/WebKit warmup/)}
});
test('warmup returns live owned context without closing it and cancellation stops waits',async()=>{
 const controller=new AbortController();let closed=0,evaluated;
 const page={goto:async url=>assert.equal(url,'about:blank'),evaluate:async fn=>evaluated=fn};const context={newPage:async()=>page,close:async()=>closed++};const browser={newContext:async()=>context,close:async()=>closed++};
 const result=await warmupWebKit({connect:async()=>browser},{wsEndpoint:()=> 'private'},controller.signal);assert.equal(result.page,page);assert.equal(evaluated,validateWarmCanvas);assert.equal(closed,0);
 const pending=warmupWebKit({connect:()=>new Promise(()=>{})},{wsEndpoint:()=> 'private'},controller.signal);controller.abort(Error('close'));await assert.rejects(pending,/close/);
});

test('warmup falls back to a real WebGL1 only when WebGL2 is null',async()=>{
 const fallback=fake({webgl2:false});await vm.runInNewContext('('+validateWarmCanvas.toString()+')()',fallback.scope);assert.equal(fallback.reads,2);assert.equal(fallback.raf,2);
 const unavailable=fake({webgl2:false,webgl1:false});await assert.rejects(vm.runInNewContext('('+validateWarmCanvas.toString()+')()',unavailable.scope),/WebGL unavailable/);
});

test('WebGL failures have distinct fixed startup codes, including loss during readback',async()=>{
 for(const [options,code] of [[{webgl2:false,webgl1:false},'unavailable'],[{lost:true},'context-lost'],[{units:0},'texture-units'],[{rgba:[0,0,0,0]},'readback'],[{loseAfterRAF:true},'context-lost'],[{loseDuringRead:true},'context-lost']]){
  const f=fake(options);await assert.rejects(vm.runInNewContext('('+validateWarmCanvas.toString()+')()',f.scope),error=>{assert.equal(startupCode(error),code);return true;});
 }
});

test('warmup annotates each failed operation without changing its fixed timeout budget',async()=>{
 for(const stage of ['connect','newContext','newPage','goto','validate']){
  const fail=()=>{throw Error('private ws://127.0.0.1:1234/capability');};
  const page={goto:async()=>{},evaluate:async()=>{}};
  const context={newPage:async()=>page};const browser={newContext:async()=>context};
  const type={connect:async(_endpoint,options)=>{assert.equal(options.timeout,8000);return browser;}};
  ({connect:type,newContext:browser,newPage:context,goto:page,validate:page}[stage])[stage==='validate'?'evaluate':stage]=fail;
  await assert.rejects(warmupWebKit(type,{wsEndpoint:()=> 'private'},new AbortController().signal),error=>{
   assert.equal(error.startupStage,stage);assert.equal(error.startupCode,'unknown');return true;
  });
 }
 assert.equal(startupCode(Object.assign(Error('private'),{name:'TimeoutError'})),'timeout');
 assert.equal(startupCode(Error('browserType.connect: Connection closed ws://127.0.0.1/private')),'disconnect');
});
