const test=require('node:test'),assert=require('node:assert/strict'),fs=require('node:fs'),os=require('node:os'),path=require('node:path'),http=require('node:http');
const {once}=require('node:events');const {DatabaseSync}=require('node:sqlite');
const {spawnHost,hostReady,stopHost}=require('./service-host');
process.env.PLAYWRIGHT_BROWSERS_PATH||='0';const {chromium}=require('playwright');
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
test('真实录制：普通动作、C 检查点、F 点击，保存并重启', {timeout:150000},async t=>{
 const seen=[];
 const site=http.createServer((req,res)=>{
  if(req.url.startsWith('/event/')){seen.push(req.url);res.end('ok');return;}
  res.setHeader('content-type','text/html');res.end(`<style>body{margin:0;background:#c7e4ef}#first{position:absolute;left:30px;top:25px;width:100px;height:50px}canvas{position:absolute;left:180px;top:100px}</style><button id="first">First</button><canvas width="80" height="80"></canvas><script>const c=document.querySelector('canvas'),x=c.getContext('2d');for(let j=0;j<8;j++)for(let i=0;i<8;i++){x.fillStyle='rgb('+((i*67+j*13)%256)+','+((i*17+j*91)%256)+','+((i*31+j*47)%256)+')';x.fillRect(i*10,j*10,10,10)}document.querySelector('#first').onclick=()=>fetch('/event/first');c.onclick=()=>fetch('/event/canvas');</script>`);
 });site.listen(0,'127.0.0.1');await once(site,'listening');t.after(()=>{site.closeAllConnections();site.close();});
 const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-checkpoint-ui-'));let host=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'}});
 t.after(async()=>{await stopHost(host);fs.rmSync(dir,{recursive:true,force:true});});
 let base=await hostReady(host);const browser=await chromium.launch();t.after(()=>browser.close());const page=await browser.newPage({viewport:{width:1100,height:850}});await page.goto(base);
 await page.locator('#devices input[value=win]').waitFor();await page.locator('#devices input').evaluateAll(inputs=>inputs.forEach(i=>{if(i.value!=='win'&&i.checked)i.click()}));
 await page.locator('#template').fill(`http://127.0.0.1:${site.address().port}/{gameId}`);await page.locator('#variables').fill('gameId=demo');await page.locator('#explore').check();await page.locator('#start').click();await page.locator("#startDirect").click();
 const start=page.getByRole('button',{name:'录入当前画面'});await start.waitFor({timeout:30000});const popupPromise=page.waitForEvent('popup');await start.click();const popup=await popupPromise;
 await popup.waitForFunction(()=>document.querySelector('#game').naturalWidth>0 && !document.querySelector('#checkpoint').disabled,null,{timeout:30000});
 async function point(x,y){const rect=await popup.locator('#game').boundingBox(),size=await popup.locator('#game').evaluate(el=>({w:el.naturalWidth,h:el.naturalHeight}));return {x:rect.x+x/size.w*rect.width,y:rect.y+y/size.h*rect.height};}
 const first=await point(70,50);await popup.mouse.click(first.x,first.y);for(let i=0;i<50&&!seen.includes('/event/first');i++)await sleep(100);assert.ok(seen.includes('/event/first'));
 async function select(key){await popup.waitForFunction(id=>!document.querySelector(id).disabled,key==='c'?'#checkpoint':'#pick',{timeout:15000});await popup.keyboard.press(key);await popup.waitForFunction(()=>document.querySelector('#status').textContent.includes('拖框'),null,{timeout:10000});const a=await point(182,102),b=await point(258,178);await popup.mouse.move(a.x,a.y);await popup.mouse.down();await popup.mouse.move(b.x,b.y,{steps:5});await popup.mouse.up();await popup.waitForFunction(()=>!document.querySelector('#checkpoint').disabled,null,{timeout:15000});await sleep(500);}
 await select('c');assert.equal(seen.filter(x=>x==='/event/canvas').length,0,'检查点不得点击');
 await select('f');for(let i=0;i<50&&!seen.includes('/event/canvas');i++)await sleep(100);assert.equal(seen.filter(x=>x==='/event/canvas').length,1,'F 必须点击一次');
 await popup.locator('#finish').click();const done=page.getByRole('button',{name:'录入完毕，继续'});await done.waitFor({timeout:45000});await done.click();await page.waitForFunction(()=>document.querySelector('#status').textContent==='已完成',null,{timeout:45000});
 assert.equal(seen.filter(x=>x==='/event/first').length,3,'录制、试播、批量各一次普通动作');assert.equal(seen.filter(x=>x==='/event/canvas').length,3,'检查点不能产生额外点击');
 await page.locator('nav button[data-view=reports]').click();await page.locator('#history input').first().waitFor();await page.locator('#history input').first().check();await page.locator('#deleteReports').click();await page.locator('#deleteCancel').click();await sleep(100);assert.ok(await page.locator('#history input').count());await page.locator('#deleteReports').click();await page.locator('#deleteConfirm').click();await page.locator('#deleteDialog').waitFor({state:'hidden'});assert.equal(await page.locator('#history input').count(),0);
 await stopHost(host);const db=new DatabaseSync(path.join(dir,'replays.sqlite'));const row=db.prepare('SELECT groups FROM tasks').get();db.close();assert.ok(row);const groups=JSON.parse(row.groups);const serialized=JSON.stringify(groups);assert.match(serialized,/"checkpoint":true/);assert.match(serialized,/"pixels"/);
 host=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'}});base=await hostReady(host);const tasks=await (await fetch(base+'/api/replays')).json();assert.ok(tasks.length>0);
});
