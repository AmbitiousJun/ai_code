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
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const out = path.resolve('.runtime/acceptance-0.7.10');

test('双实例录入：独立窗口、真实动作、补位与重放屏障', { timeout: 180000 }, async t => {
  fs.mkdirSync(out, { recursive: true });
  const seen = [];
  const site = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname === '/event') { seen.push(url.searchParams.get('group')); res.end('ok'); return; }
    const group = url.pathname.slice(1);
    res.setHeader('content-type', 'text/html; charset=utf-8');
    res.end(`<body style="margin:0;background:${group === 'A' ? '#dfb0b0' : group === 'B' ? '#b0dfb0' : '#b0b0df'}"><button id="go" style="position:fixed;inset:0;width:100%;height:100%">${group}</button><script>document.querySelector('#go').onclick=()=>fetch('/event?group=${group}')</script></body>`);
  });
  site.listen(0, '127.0.0.1'); await once(site, 'listening');
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gt-parallel-manual-'));
  const host = spawnHost({ env: { ...process.env, GAMETRAIL_DATA: dir, GAMETRAIL_NO_OPEN: '1', PORT: '0' } });
  let browser;
  t.after(async () => { if (browser) await browser.close(); await stopHost(host); site.closeAllConnections(); await new Promise(resolve => site.close(resolve)); fs.rmSync(dir, { recursive: true, force: true }); });
  const base = await hostReady(host);
  browser = await chromium.launch();
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  async function state() { return (await (await fetch(base + '/api/state')).json()).job; }
  async function until(predicate, label, timeout = 45000) {
    const end = Date.now() + timeout; let job;
    while (Date.now() < end) { job = await state(); if (predicate(job)) return job; await sleep(100); }
    throw Error(`等待 ${label} 超时: ${JSON.stringify(job)}`);
  }
  async function command(manual, action) {
    const response = await fetch(base + '/api/manual', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ token: manual.token, action }) });
    assert.equal(response.status, 200, await response.text());
  }
  await page.goto(base);
  await page.locator('#devices input[value=win]').waitFor();
  await page.locator('#devices input').evaluateAll(inputs => inputs.forEach(i => { if (i.value !== 'win' && i.checked) i.click(); }));
  await page.locator('#template').fill(`http://127.0.0.1:${site.address().port}/{gameId}`);
  await page.locator('#variables').fill('gameId=A,B,C');
  await page.locator('#primaryVariable').fill('gameId');
  await page.locator('#replayConcurrency').fill('4');
  await page.locator('#explore').check();
  await page.locator('#start').click();await page.locator("#startDirect").click();
  const initial = await until(j => j?.manuals?.length === 2 && j.manuals.every(m => m.allowed.includes('record')), '两个录入组');
  assert.equal(initial.activeInstances, 2);
  assert.equal(new Set(initial.manuals.map(m => m.token)).size, 2);
  await page.getByRole('button', { name: '录入当前画面' }).nth(1).waitFor();
  await page.screenshot({ path: path.join(out, 'two-manual-cards.png'), animations: 'disabled' });
  const popups = [];
  for (let n = 0; n < 2; n++) {
    const event = page.waitForEvent('popup');
    await page.getByRole('button', { name: '录入当前画面' }).first().click();
    popups.push(await event);
    await sleep(500);
  }
  assert.notEqual(popups[0], popups[1]);
  const rec = [];
  for (const popup of popups) {
    await popup.waitForFunction(() => document.querySelector('#game').naturalWidth > 0 && !document.querySelector('#finish').disabled, null, { timeout: 30000 });
    const session = new URL(popup.url()).hash.slice(1);
    const info = await (await fetch(base + '/api/record-state?session=' + encodeURIComponent(session))).json();
    assert.ok(info?.token && info.run);
    rec.push({ popup, info });
  }
  assert.notEqual(rec[0].info.token, rec[1].info.token);
  assert.notEqual(rec[0].info.run, rec[1].info.run);
  await rec[0].popup.screenshot({ path: path.join(out, 'record-first.png') });
  await rec[1].popup.screenshot({ path: path.join(out, 'record-second.png') });
  for (const { popup } of rec) await popup.locator('#game').click();
  for (let i = 0; i < 100 && seen.length < 2; i++) await sleep(100);
  assert.equal(new Set(seen).size, 2, JSON.stringify(seen));
  await rec[0].popup.locator('#finish').click();
  const validated = await until(j => j.manuals?.some(m => m.run === rec[1].info.run && m.session) && j.manuals?.some(m => m.allowed.includes('done')), '第一组验证且第二组仍录制');
  assert.equal(validated.manuals.length, 2);
  assert.ok(![...(validated.runs || []), ...(validated.instances || [])].some(r => r.phase === '重放路径' || r.paths?.phaseLabel === '重放路径'));
  const done = validated.manuals.find(m => m.allowed.includes('done'));
  assert.match(done.note, /试播通过/);
  await command(done, 'done');
  const filled = await until(j => j.manuals?.length === 2 && j.manuals.some(m => m.run === rec[1].info.run) && j.manuals.some(m => !initial.manuals.some(a => a.run === m.run) && m.allowed.includes('record')), '第三组补位');
  assert.ok(filled.manuals.some(m => m.run === rec[1].info.run && m.session));
  await rec[1].popup.locator('#finish').click();
  const second = await until(j => j.manuals?.some(m => m.run === rec[1].info.run && m.allowed.includes('done')), '第二组验证');
  assert.match(second.manuals.find(m => m.run === rec[1].info.run).note, /试播通过/);
  await command(second.manuals.find(m => m.run === rec[1].info.run), 'done');
  const third = await until(j => j.manuals?.length === 1 && j.manuals[0].allowed.includes('record'), '第三组等待录入');
  assert.ok(![...(third.runs || []), ...(third.instances || [])].some(r => r.phase === '重放路径' || r.paths?.phaseLabel === '重放路径'));
  await command(third.manuals[0], 'done');
  const complete = await until(j => j.status !== 'running', '全部完成', 60000);
  assert.equal(complete.status, 'complete', JSON.stringify(complete));
  const report = JSON.parse(fs.readFileSync(path.join(dir, 'reports', complete.id, 'report.json'), 'utf8'));
  for (const group of ['A', 'B']) {
    const entry = report.pathGroups.find(g => g.value === group);
    assert.ok(entry?.paths?.some(p => p.steps?.length > 0), JSON.stringify(report.pathGroups));
  }
  fs.writeFileSync(path.join(out, 'parallel-manual-result.json'), JSON.stringify({ initial: initial.manuals, sessions: rec.map(r => r.info), seen, finalStatus: complete.status }, null, 2));
});
