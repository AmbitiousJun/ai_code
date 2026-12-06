const {spawnHost, hostReady, stopHost} = require('./service-host');
const test = require('node:test');
const assert = require('node:assert/strict');
const {once} = require('node:events');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {setTimeout: delay} = require('node:timers/promises');
const {ReplayStore} = require('./reference/replay-store');
const {defaults} = require('./reference/config');

async function fixture(t, device, mode) {
  const entries = [], actions = [];
  let blockB = mode === 'stop';
  const held = new Set();
  const site = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://localhost');
    if (u.pathname === '/action') {
      actions.push(u.searchParams.get('name'));
      return res.end('ok');
    }
    if (u.pathname === '/hold') {
      held.add(res); res.once('close', () => held.delete(res));
      res.writeHead(200, {'Content-Type':'text/plain', 'Cache-Control':'no-store'}); res.write('pending'); return;
    }
    if (u.pathname !== '/entry') return res.writeHead(404).end();
    const group = u.searchParams.get('group');
    entries.push(group);
    const count = entries.filter(x => x === group).length;
    const visible = group === 'a' && (mode !== 'exhaust' && count >= 3);
    res.writeHead(200, {'Content-Type':'text/html', 'Cache-Control':'no-store'});
    res.end(`<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1"><style>body{margin:0;background:#fff}#target{position:absolute;left:40px;top:70px;width:60px;height:60px;border:0;padding:0;background:linear-gradient(to bottom,#57b 0 20%,transparent 20% 80%,#ca6 80%),linear-gradient(90deg,#e31 50%,#254 50%)}</style><button id="first" onclick="fetch('/action?name=${group}-first')">First</button>${visible ? '<button id="target" onclick="fetch(\'/action?name=a-target\')"></button>' : ''}${group === 'b' && blockB ? '<script>fetch("/hold")</script>' : ''}`);
  });
  site.listen(0, '127.0.0.1'); await once(site, 'listening');
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gt-target-retry-'));
  const template = `http://127.0.0.1:${site.address().port}/entry?group={group}`;
  const cfg = {...defaults, template, variables:{group:['a','b']}, variableOrder:['group'], primaryVariable:'group', selected:[device], explore:true, exploreMode:'manual', replayConcurrency:1, waitSeconds:2, quietSeconds:0.1, pixelTimeout:1, pixelSimilarity:94};
  const rgb = Buffer.alloc(1200);
  for (let i=0;i<400;i++) rgb.set(i<80?[85,119,187]:i>=320?[204,170,102]:i%20<10?[238,51,17]:[34,85,68],i*3);
  const viewport = device === 'ios' ? {width:390,height:664} : {width:1280,height:720};
  const pixels = {rgb:rgb.toString('base64'),width:60,height:60,viewWidth:viewport.width,viewHeight:viewport.height};
  const first = {steps:[{kind:'DOMAction',selector:'#first',name:'first',route:[]}],frames:[]};
  const target = {steps:[{kind:'DOMAction',selector:'#target',name:'target',route:[],...(mode === 'dom' ? {} : {pixels})}],frames:[]};
  const store = new ReplayStore(path.join(dir,'replays.sqlite'));
  const saved = store.create(cfg,new Map([['a',[first,target]],['b',[first]]]),2,template);
  store.db.close();
  const env = {...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'};
  if (process.env.GAMETRAIL_TEST_PACKAGED === '1') {
    assert.ok(process.env.GAMETRAIL_TEST_EXE); assert.ok(!process.env.GAMETRAIL_TEST_HOST);
    delete env.GAMETRAIL_RESOURCE_DIR;
  }
  const child = spawnHost({env,...(process.env.GAMETRAIL_TEST_PACKAGED === '1' ? {cwd:dir} : {})});
  t.after(async () => {
    for (const response of held) response.destroy();
    site.closeAllConnections(); site.close();
    await stopHost(child); fs.rmSync(dir,{recursive:true,force:true});
  });
  const base = await hostReady(child);
  async function api(route, data) {
    const response = await fetch(base+'/api/'+route,data === undefined ? {} : {method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(data)});
    const value = await response.json(); assert.ok(response.ok,JSON.stringify(value)); return value;
  }
  if (process.env.GAMETRAIL_TEST_PACKAGED === '1') assert.equal((await api('config')).version,require('../package.json').version);
  async function until(predicate, timeout=100000) {
    const end=Date.now()+timeout; let job;
    while (Date.now()<end) { job=(await api('state')).job; if (job && predicate(job)) return job; await delay(80); }
    throw Error('等待任务超时: '+JSON.stringify({entries,actions,job}));
  }
  return {entries,actions,saved,base,api,until,release:()=>{blockB=false; for (const response of held) response.end();},report:id=>JSON.parse(fs.readFileSync(path.join(dir,'reports',id,'report.json'),'utf8'))};
}

for (const device of ['win','ios']) test(`${device} 目标缺失后队尾重试并从当前路径入口成功`,{timeout:150000,skip:device==='ios' && process.platform!=='win32'},async t=>{
  const f=await fixture(t,device,'recover');
  const {id}=await f.api('replays/start',{id:f.saved,mode:'continue'});
  const job=await f.until(j=>j.id===id && j.status!=='running',140000);
  assert.deepEqual(f.entries,['a','a','b','a']);
  assert.deepEqual(f.actions,['a-first','b-first','a-target']);
  assert.equal(job.status,'complete'); assert.equal(job.done,2);
  assert.equal(job.runs.find(r=>r.vars.group==='a').replayedPaths,2);
  assert.ok(f.report(id).runs.every(r=>r.status==='完成'));
});

test('DOM 按钮缺失后队尾重试成功',{timeout:150000},async t=>{
  const f=await fixture(t,'win','dom');
  const {id}=await f.api('replays/start',{id:f.saved,mode:'continue'});
  const job=await f.until(j=>j.id===id && j.status!=='running',140000);
  assert.deepEqual(f.entries,['a','a','b','a']);
  assert.deepEqual(f.actions,['a-first','b-first','a-target']);
  assert.equal(job.status,'complete'); assert.equal(job.done,2);
  assert.equal(job.runs.find(r=>r.vars.group==='a').replayedPaths,2);
});

test('目标始终缺失最多尝试四次并保存失败终态',{timeout:150000},async t=>{
  const f=await fixture(t,'win','exhaust');
  const {id}=await f.api('replays/start',{id:f.saved,mode:'continue'});
  const job=await f.until(j=>j.id===id && j.status!=='running',140000);
  assert.deepEqual(f.entries,['a','a','b','a','a','a']);
  assert.deepEqual(f.actions,['a-first','b-first']);
  assert.equal(job.status,'partial'); assert.equal(job.done,2);
  assert.equal(job.runs.find(r=>r.vars.group==='b').status,'完成');
  assert.notEqual(f.report(id).runs.find(r=>r.vars.group==='a').status,'完成');
  const saved=(await f.api('replays')).find(x=>x.id===f.saved);
  assert.equal(saved.rowIndex,saved.total);
  const res=await fetch(f.base+'/api/replays/start',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id:f.saved,mode:'continue'})});
  assert.equal(res.ok,false);
});

test('目标待重试时停止并继续，保留当前路径断点',{timeout:150000},async t=>{
  const f=await fixture(t,'win','stop');
  const first=await f.api('replays/start',{id:f.saved,mode:'continue'});
  await f.until(j=>j.id===first.id && f.entries.includes('b'));
  await f.api('stop',{}); await f.until(j=>j.id===first.id && j.status==='cancelled');
  const saved=(await f.api('replays')).find(x=>x.id===f.saved);
  assert.equal(saved.rowIndex,0); assert.equal(saved.pathIndex,1);
  assert.deepEqual(f.actions,['a-first']);
  f.release();
  const resumed=await f.api('replays/start',{id:f.saved,mode:'continue'});
  const job=await f.until(j=>j.id===resumed.id && j.status!=='running',140000);
  assert.deepEqual(f.entries,['a','a','b','a','b']);
  assert.deepEqual(f.actions,['a-first','a-target','b-first']);
  assert.equal(job.status,'complete'); assert.equal(job.done,2);
});
