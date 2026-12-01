const test=require('node:test');
const assert=require('node:assert/strict');
const vm=require('node:vm');
const {installManualActions}=require('../src/manual-actions');
const {pixelTargetBounds,insideBounds}=require('../src/browser-session');
test('Cocos pixel geometry is pure, unique and active',()=>{
 const canvas={width:100,height:100};
 const node={name:'gear',activeInHierarchy:true,getBoundingBoxToWorld:()=>({x:40,y:60,width:20,height:10})};
 const scene={children:[node]};
 const window={addEventListener(){},cc:{director:{getScene:()=>scene},game:{canvas},view:{getViewportRect:()=>({x:0,y:0}),getScaleX:()=>1,getScaleY:()=>1},v2:(x,y)=>({x,y})}};
 const document={querySelector:()=>canvas,querySelectorAll:()=>[canvas]};
 class EventTarget{addEventListener(){}}
 vm.runInNewContext('('+installManualActions.toString()+')()', {window,document,EventTarget});
 const step={kind:'CocosTouch',pixels:{},path:['gear']};
 const got=window.__gtManual.pixelTarget(step);assert.equal(got.index,0);for(const [key,value] of Object.entries({x:.4,y:.3,width:.2,height:.1})) assert.ok(Math.abs(got[key]-value)<1e-12);
 node.activeInHierarchy=false;assert.equal(window.__gtManual.pixelTarget(step),undefined);
 node.activeInHierarchy=true;scene.children.push({...node});assert.equal(window.__gtManual.pixelTarget(step),undefined);
 assert.equal(window.__gtManual.pixelTarget({kind:'PixelButton',pixels:{}}),undefined);
});
test('child canvas geometry becomes page CSS bounds and moving target rejects old center',async()=>{
 let target={index:0,x:.4,y:.2,width:.1,height:.1};
 const canvas={boundingBox:async()=>({x:200,y:300,width:500,height:400}),evaluate:async()=>undefined};
 const child={name:()=> 'game',evaluate:async()=>target,locator:()=>({nth:()=>canvas})};
 const page={mainFrame:()=>({childFrames:()=>[child]})};
 const step={kind:'CocosTouch',pixels:{},route:[{name:'game'}]};
 const bounds=await pixelTargetBounds(page,step);
 assert.deepEqual(bounds,{x:400,y:380,width:50,height:40});
 assert.equal(insideBounds({x:425,y:400},bounds),true);
 target={...target,y:.6};
 assert.equal(insideBounds({x:425,y:400},await pixelTargetBounds(page,step)),false);
 assert.equal(await pixelTargetBounds(page,{kind:'PixelButton',pixels:{}}),undefined);
 target={...target,x:0,y:0,width:1,height:1};assert.equal(await pixelTargetBounds(page,step),undefined);
});

const {BrowserSession,pixelTargetMoved}=require('../src/browser-session');
function fixture(sequence){
 let queries=0,inputs=0;
 const canvas={boundingBox:async()=>({x:200,y:300,width:500,height:400}),evaluate:async()=>undefined};
 const frame={evaluate:async()=>sequence[Math.min(queries++,sequence.length-1)],locator:()=>({nth:()=>canvas})};
 return {page:{mainFrame:()=>frame,mouse:{click:async()=>{inputs++}}},get queries(){return queries},get inputs(){return inputs}};
}
const base={index:0,x:.4,y:.2,width:.1,height:.1};
const step={kind:'CocosTouch',pixels:true,path:['gear'],route:[]};
test('guard blocks moving, missing and stale targets before input, accepts stable and unavailable geometry',{skip:process.platform!=='win32'},async()=>{
 for(const [sequence,want] of [[[base,{...base,y:.3}],true],[[base,undefined],true],[[{...base,y:.5}],true],[[base,base],false],[[undefined],false]]){
 const f=fixture(sequence);const controller=new AbortController();
 const session={row:{device:{engine:'webkit'},vars:{}}};
 const result=await BrowserSession.prototype.replayPrimitive.call(session,'replay-click',{step,template:{},point:{x:425,y:400},remaining:1000},{page:f.page,observed:{hasTouch:false},signal:controller.signal,replay:{}});
 assert.equal(!!result.targetMoved,want);assert.equal(f.inputs,want?0:1);
 }
});
test('guard skips all other actions and platforms; deadline and cancellation never produce input',async()=>{
 const controller=new AbortController();
 for(const [action,device,platform] of [[{...step,kind:'CocosBinding'},{engine:'webkit'},'win32'],[{kind:'PixelButton',pixels:true},{engine:'webkit'},'win32'],[step,{engine:'chromium'},'win32'],[step,{engine:'webkit'},'darwin']]){
 const f=fixture([base]);assert.equal(await pixelTargetMoved(f.page,action,{x:425,y:400},device,controller.signal,1000,undefined,platform),false);assert.equal(f.queries,0);
 }
 const f=fixture([base]);assert.equal(await pixelTargetMoved(f.page,step,{x:425,y:400},{engine:'webkit'},controller.signal,20,undefined,'win32'),true);
 const c=new AbortController();setTimeout(()=>c.abort(Error('stop')),10);
 await assert.rejects(pixelTargetMoved(f.page,step,{x:425,y:400},{engine:'webkit'},c.signal,1000,undefined,'win32'),/stop/);
});
