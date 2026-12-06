const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

function harness() {
  const host = element('div'), calls = [], windows = [], errors = [];
  function element(tag, textContent = '') {
    return {tag, textContent, children: [], dataset: {}, disabled: false,
      append(...children) { for (const child of children) {child.parent=this; this.children.push(child);} },
      replaceChildren() { this.children=[]; }, setAttribute() {},
      remove() { this.parent.children=this.parent.children.filter(child=>child!==this); }};
  }
  const context = vm.createContext({$:()=>host, create:element, show:e=>errors.push(e),
    api:async(route,data)=>calls.push({route,...data}), window:{gameTrailDesktopReady:Promise.resolve(),open:(url,name)=>{windows.push({url,name});return {focus(){}};}}});
  const source=fs.readFileSync(require.resolve('../ui/app.js'),'utf8');
  vm.runInContext(source.slice(source.indexOf('const manualCards'),source.indexOf('let replayViewKey')), context);
  return {host,calls,windows,errors,render:context.renderManual};
}
const prompt = (run, token) => ({run,token,groupLabel:'游戏 '+run,device:{name:'机型 '+run},allowed:['record','done'],paths:[]});

test('manual cards retain independent controls across polling and target their own tokens',async()=>{
  const h=harness(), first=prompt(1,'first'), second=prompt(2,'second');
  h.render({manuals:[first,second],paths:null});
  assert.equal(h.host.children.length,2);
  const a=h.host.children[0],b=h.host.children[1], aControls=a.children[2], bButton=b.children[2].children[0];
  assert.match(a.children[0].textContent,/游戏 1 · 机型 1/);
  await aControls.children[0].onclick();
  assert.equal(h.calls[0].token,'first');
  assert.equal(aControls.children[0].disabled,true);
  assert.equal(bButton.disabled,false);
  h.render({manuals:[{...first,note:'刷新提示'},second],paths:null});
  assert.equal(h.host.children[0],a);
  assert.equal(a.children[2].children[0].disabled,true);
  assert.equal(b.children[2].children[0],bButton);
  await bButton.onclick();
  assert.equal(h.calls[1].token,'second');
  assert.notEqual(h.windows[0].name,h.windows[1].name);
  assert.equal(h.windows[0].url,'/record.html#first');
  h.render({manuals:[{...second,session:'stable-session',token:'next',allowed:['finish']}],paths:null});
  assert.equal(h.host.children.length,1);
  assert.equal(h.host.children[0],b);
  await b.children[2].children[0].onclick();
  assert.equal(h.windows[2].url,'/record.html#stable-session');
  assert.equal(h.calls.length,2,'reopen must not send a decision');
  h.render({manuals:[],manual:first});
  assert.equal(h.host.hidden,true,'empty modern list must override legacy first item');
  assert.equal(h.errors.length,0);
});

test('desktop close transmits exact recording identity from hash or explicit argument',async()=>{
 const requests=[];
 const context=vm.createContext({window:{}, location:{hash:'#first'}, document:{documentElement:{dataset:{}},querySelector:()=>null,addEventListener(){}}, fetch:async(route,options)=>{requests.push({route,options});return {status:204,ok:true};}});
 vm.runInContext(fs.readFileSync(require.resolve('../ui/desktop.js'),'utf8'),context);
 await context.window.gameTrailDesktopReady;
 await context.window.GameTrailDesktop.close();
 await context.window.GameTrailDesktop.close('second / session');
 assert.equal(requests[1].route,'/api/desktop/close-record?session=first');
 assert.equal(requests[2].route,'/api/desktop/close-record?session=second%20%2F%20session');
});
