const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const { once } = require('node:events');
const { spawnHost, hostReady, stopHost } = require('./service-host');
process.env.PLAYWRIGHT_BROWSERS_PATH ||= '0';
const { chromium } = require('playwright');
const out = path.resolve('.runtime/acceptance-0.7.7');
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

test('真实工作台：折叠、并发增减和停止状态', { timeout: 120000 }, async t => {
  fs.mkdirSync(out, { recursive: true });
  const held = new Set();
  const site = http.createServer((req,res) => {
    if (req.url.startsWith('/hold')) { held.add(res); res.on('close',()=>held.delete(res)); return; }
    res.setHeader('content-type','text/html'); res.end('<body>controlled<script>fetch("/hold?"+location.pathname)</script></body>');
  });
  site.listen(0,'127.0.0.1'); await once(site,'listening');
  t.after(()=>{ for(const r of held) r.end('ok'); site.closeAllConnections(); site.close(); });
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-controls-'));
  const host=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'}});
  t.after(async()=>{await stopHost(host);fs.rmSync(dir,{recursive:true,force:true});});
  const base=await hostReady(host), browser=await chromium.launch(); t.after(()=>browser.close());
  const page=await browser.newPage({viewport:{width:1440,height:900}}); await page.goto(base);
  await page.locator('#devices input[value=win]').waitFor();
  await page.locator('#devices input').evaluateAll(inputs=>inputs.forEach(input=>{if(input.value!=='win' && input.checked) input.click();}));
  await page.locator('#explore').uncheck();
  await page.locator('#template').fill(`http://127.0.0.1:${site.address().port}/{gameId}`);
  await page.locator('#variables').fill('gameId=a,b,c,d,e');
  await page.locator('#replayConcurrency').fill('1');
  await page.locator('#start').click();await page.locator("#startDirect").click();
  await page.waitForFunction(()=>!document.querySelector('#liveConcurrency').disabled,{timeout:30000});
  await page.waitForFunction(()=>document.querySelector('#concurrencyState').textContent.includes('运行 1'),{timeout:30000});
  await page.locator('#toggleConfig span').click();
  for (const theme of ['浅色','深色']) {
    await page.locator('nav button[data-view="settings"]').click(); await page.locator('#theme-trigger').click(); await page.getByRole('option',{name:theme}).click();
    await page.locator('nav button[data-view="workspace"]').click();
    for(const width of [1440,960,800]) {
      await page.setViewportSize({width,height:650});
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth && document.body.scrollWidth<=innerWidth),`overflow ${width} ${theme}`);
      assert.ok(await page.locator('#liveConcurrency').isVisible());
      await page.screenshot({path:path.join(out,`collapsed-${width}-${theme==='浅色'?'light':'dark'}.png`),animations:'disabled'});
    }
  }
  await page.locator('#liveConcurrency').fill('3'); await page.locator('#concurrencyApply').click();
  await page.waitForFunction(()=>document.querySelector('#concurrencyState').textContent.includes('运行 3'),{timeout:30000});
  for(let i=0;i<100 && held.size<3;i++) await sleep(100);
  assert.equal(held.size,3);
  await page.locator('#liveConcurrency').fill('1'); await page.locator('#concurrencyApply').click();
  await page.waitForFunction(()=>document.querySelector('#concurrencyState').textContent.includes('目标 1'));
  await sleep(1000); assert.equal(held.size,3,'降低并发不能取消当前请求');
  const responses=[...held]; responses[0].end('ok'); responses[1].end('ok');
  await page.waitForFunction(()=>document.querySelector('#concurrencyState').textContent.includes('运行 1'),{timeout:20000});
  assert.equal(held.size,1);
  await page.locator('#toggleConfig svg').click();
  await page.route('**/api/stop',route=>route.fulfill({status:500,contentType:'application/json',body:JSON.stringify({error:'模拟停止失败'})}),{times:1});
  await page.locator('#stop').click();
  await page.waitForFunction(()=>!document.querySelector('#stop').disabled,{timeout:5000});
  assert.match(await page.locator('#appError').innerText(),/模拟停止失败/);
  await page.getByRole('button',{name:'关闭错误提示'}).click();
  let calls=0, releaseStop;
  const gate=new Promise(resolve=>releaseStop=resolve);
  await page.route('**/api/stop',async route=>{calls++;await gate;await route.continue();});
  await page.locator('#stop').click();
  assert.equal(await page.locator('#stop').getAttribute('aria-busy'),'true');
  await sleep(2500); assert.equal(await page.locator('#stop').isDisabled(),true);
  await page.locator('#stop').evaluate(el=>el.click()); assert.equal(calls,1);
  releaseStop();
  let terminal;for(let i=0;i<300;i++){terminal=(await(await fetch(base+'/api/state')).json()).job;if(terminal && terminal.status!=='running')break;await sleep(100);}assert.ok(terminal && terminal.status!=='running','停止应达到终态');
  await page.waitForFunction(()=>document.querySelector('#stop').getAttribute('aria-busy')==='false',null,{timeout:30000});
  const trace=[];for(let i=0;i<20;i++){const job=(await(await fetch(base+'/api/state')).json()).job;trace.push({status:job.status,stopping:job.stopping,busy:await page.locator('#stop').getAttribute('aria-busy')});await sleep(100);}fs.writeFileSync(path.join(out,'stop-terminal-trace.json'),JSON.stringify(trace,null,2));assert.ok(trace.every(x=>x.status!=='running'&&x.busy==='false'),JSON.stringify(trace));assert.equal(await page.locator('#stop .button-spinner').isHidden(),true);
});

test('删除确认对话框：焦点、取消、失败后重试与防重', { timeout: 60000 }, async t => {
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-dialog-'));
  const host=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'}});
  t.after(async()=>{await stopHost(host);fs.rmSync(dir,{recursive:true,force:true});});
  const base=await hostReady(host),browser=await chromium.launch();t.after(()=>browser.close());
  const page=await browser.newPage();await page.goto(base);await page.locator('#devices input[value=win]').waitFor();
  await page.evaluate(()=>{window.testCalls=0;window.testOpen=()=>openDeleteDialog('报告',1,'报告、日志和截图',async()=>{window.testCalls++;await new Promise(r=>setTimeout(r,2000));if(window.testCalls===1)throw Error('模拟删除失败');});});
  await page.evaluate(()=>testOpen());
  await page.screenshot({path:path.join(out,'delete-modal.png'),animations:'disabled'});
  assert.equal(await page.locator('#deleteCancel').evaluate(el=>el===document.activeElement),true);
  await page.keyboard.press('Escape');assert.equal(await page.locator('#deleteDialog').isVisible(),false); await sleep(100);
  await page.evaluate(()=>testOpen());await page.locator('#deleteCancel').click();assert.equal(await page.locator('#deleteDialog').isVisible(),false); await sleep(100);
  await page.evaluate(()=>testOpen());await page.locator('#deleteConfirm').click();
  assert.equal(await page.locator('#deleteConfirm').isDisabled(),true);
  await page.locator('#deleteConfirm').evaluate(el=>el.click());
  await page.locator('#deleteError').waitFor({state:'visible'});assert.equal(await page.evaluate(()=>testCalls),1);
  await page.locator('#deleteConfirm').click();await page.locator('#deleteDialog').waitFor({state:'hidden'});assert.equal(await page.evaluate(()=>testCalls),2);
});





test('已保存手动重放优先填充不同主变量且同组可继续并发', {timeout:90000}, async t=>{
 const {defaults}=require('./reference/config'),{ReplayStore}=require('./reference/replay-store');
 const held=new Map(),seen=[];
 const site=http.createServer((req,res)=>{
  const u=new URL(req.url,'http://localhost');
  if(u.pathname==='/hold'){const key=u.searchParams.get('key');held.set(key,res);seen.push(key);res.on('close',()=>held.delete(key));return;}
  res.setHeader('content-type','text/html');res.end('<body>replay<script>fetch("/hold?key="+encodeURIComponent(location.pathname+location.search))</script></body>');
 });site.listen(0,'127.0.0.1');await once(site,'listening');t.after(()=>{for(const r of held.values())r.end('ok');site.closeAllConnections();site.close();});
 const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-priority-'));
 const cfg={...defaults,template:`http://127.0.0.1:${site.address().port}/{gameId}?lang={lang}`,variables:{gameId:['A','B','C'],lang:['en-US','fr-FR']},variableOrder:['gameId','lang'],primaryVariable:'gameId',selected:['win','android'],explore:true,exploreMode:'manual',waitSeconds:30,quietSeconds:0.1,replayConcurrency:3};
 const groups=new Map(['A','B','C'].map(x=>[x,[{steps:[],frames:[]}]]));const store=new ReplayStore(path.join(dir,'replays.sqlite'));const id=store.create(cfg,groups,12,cfg.template);store.db.close();
 const host=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'}});t.after(async()=>{await stopHost(host);fs.rmSync(dir,{recursive:true,force:true});});
 const base=await hostReady(host);const response=await fetch(base+'/api/replays/start',{method:'POST',headers:{'content-type':'application/json'},body:JSON.stringify({id,mode:'all',replayConcurrency:3})});assert.equal(response.status,200,await response.text());
 for(let i=0;i<200&&seen.length<3;i++)await sleep(100);assert.equal(seen.length,3,JSON.stringify(seen));assert.deepEqual(new Set(seen.map(s=>s.split('?')[0])),new Set(['/A','/B','/C']));
 const key=[...held.keys()].find(x=>x.startsWith('/A?'));held.get(key).end('ok');
 for(let i=0;i<200&&seen.length<4;i++)await sleep(100);assert.equal(seen.length,4,JSON.stringify(seen));assert.equal(seen[3].split('?')[0],'/A');
});
