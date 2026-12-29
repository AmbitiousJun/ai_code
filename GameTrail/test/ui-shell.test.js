const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawnHost, hostReady, stopHost } = require("./service-host");
process.env.PLAYWRIGHT_BROWSERS_PATH ||= "0";
const { chromium } = require("playwright");

test("桌面界面导航、布局、主题和键盘操作", { timeout: 90000 }, async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-ui-shell-"));
  const child = spawnHost({ env: { ...process.env, GAMETRAIL_DATA: dir, GAMETRAIL_NO_OPEN: "1", PORT: "0" } });
  t.after(async () => { await stopHost(child); fs.rmSync(dir, { recursive: true, force: true }); });
  const base = await hostReady(child);
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 1440, height: 960 } });
  await page.goto(base);
  await page.locator("#devices input[value=win]").waitFor();
  const nav = view => page.locator(`nav[aria-label="主导航"] button[data-view="${view}"]`);
  const viewIds = { workspace: "workspaceView", replays: "replaysView", reports: "reportsView", settings: "settingsView" };
  await page.locator("#variables").fill("gameId=demo\nlang=en-US");
  for (const [view, id] of Object.entries(viewIds)) {
    await nav(view).click();
    assert.equal(await nav(view).getAttribute("aria-current"), "page");
    for (const other of Object.values(viewIds)) assert.equal(await page.locator(`#${other}`).isVisible(), other === id);
  }
  await nav("workspace").click();
  assert.equal(await page.locator("#variables").inputValue(), "gameId=demo\nlang=en-US");
  const out = path.resolve(".runtime/ui-refresh-acceptance");
  fs.mkdirSync(out, { recursive: true });
  async function snapshot(name) { await page.screenshot({ path: path.join(out, name), animations: "disabled" }); }
  await snapshot("workspace-1440-light.png");
  for (const [width, height, name] of [[960,650,"workspace-960.png"],[800,650,"workspace-800.png"]]) {
    await page.setViewportSize({ width, height });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `horizontal overflow at ${width}`);
    assert.ok(await page.locator("#start").isVisible());
    await snapshot(name);
  }
  await page.setViewportSize({ width: 960, height: 650 });
  const fields = page.locator('.config-fields');
  await page.locator('#exploreMode-trigger').scrollIntoViewIfNeeded();
  const beforeScroll = await page.evaluate(() => document.scrollingElement.scrollTop);
  const startBox = await page.locator('#start').boundingBox();
  await fields.evaluate(el => { el.scrollTop = 0; });
  await fields.evaluate(el => { el.scrollTop = el.scrollHeight; });
  assert.equal(await page.evaluate(() => document.scrollingElement.scrollTop), beforeScroll);
  assert.equal((await page.locator('#start').boundingBox()).y, startBox.y);
  await page.locator('#exploreMode-trigger').focus();
  await page.keyboard.press('Enter');
  const bounds = await page.locator('#exploreMode-menu').boundingBox();
  assert.ok(bounds && bounds.x >= 0 && bounds.y >= 0 && bounds.x + bounds.width <= 960 && bounds.y + bounds.height <= 650, JSON.stringify(bounds));
  await page.keyboard.press('End');
  await page.keyboard.press('Enter');
  assert.equal(await page.locator('#exploreMode').inputValue(), 'buttons');
  assert.ok(await page.locator('#exploreMode-trigger').evaluate(el => document.activeElement === el));
  await nav('reports').click();
  await page.evaluate(() => show(new Error('验收错误信息')));
  assert.equal(await page.locator('#appError').isVisible(), true);
  assert.match(await page.locator('#appError').innerText(), /验收错误信息/);
  await nav('settings').click();
  assert.equal(await page.locator('#appError').isVisible(), true);
  await page.getByRole('button', { name: '关闭错误提示' }).click();
  assert.equal(await page.locator('#appError').isVisible(), false);
  await page.setViewportSize({ width: 1440, height: 960 });
  await nav("settings").click();
  assert.ok(await page.locator('#badgeMode input[value=fraction]').isChecked());
  const saved = page.waitForResponse(r => r.url() === base + "/api/badge" && r.ok());
  await page.getByRole("radio", { name: "百分比" }).check();
  await saved;
  await page.locator("#theme-trigger").click();
  await page.getByRole("option", { name: "深色" }).click();
  await page.waitForFunction(() => document.documentElement.dataset.theme === "dark");
  await nav("workspace").click();
  await snapshot("workspace-1440-dark.png");
  await page.reload();
  await page.waitForFunction(() => document.documentElement.dataset.theme === "dark");
  await nav("settings").click();
  assert.ok(await page.locator('#badgeMode input[value=percent]').isChecked());
  const trigger = page.locator("#theme-trigger");
  await trigger.focus();
  await page.keyboard.press("Enter");
  await page.keyboard.press("Escape");
  assert.equal(await trigger.getAttribute("aria-expanded"), "false");
  assert.ok(await trigger.evaluate(el => document.activeElement === el));
  await trigger.press("Enter");
  await page.keyboard.press("End");
  assert.equal(await page.evaluate(() => document.activeElement.textContent), "适应系统");
  await page.keyboard.press("Enter");
  assert.ok(await trigger.evaluate(el => document.activeElement === el));
  await page.emulateMedia({ colorScheme: "light" });
  await page.waitForFunction(() => document.documentElement.dataset.theme === "light");
  await page.reload();
  await page.emulateMedia({ colorScheme: "dark" });
  await page.waitForFunction(() => document.documentElement.dataset.theme === "dark");
  const record = await browser.newPage({ viewport: { width: 960, height: 650 } });
  await record.goto(base + "/record.html");
  await record.screenshot({ path: path.join(out, "record-960.png"), animations: "disabled" });
});

test('受控站点录入、保存路径与报告', {timeout:120000}, async t => {
  const http=require('node:http');
  const site=http.createServer((req,res)=>{res.setHeader('Content-Type','text/html; charset=utf-8');res.end('<body style="margin:0;background:#dceee5;display:grid;place-items:center;height:100vh"><button id="go" style="font-size:30px;padding:30px">开始游戏</button></body>');});
  await new Promise(resolve=>site.listen(0,'127.0.0.1',resolve)); t.after(()=>site.close());
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-record-ui-'));
  const host=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:'1',PORT:'0'}});
  t.after(async()=>{await stopHost(host);fs.rmSync(dir,{recursive:true,force:true});});
  const base=await hostReady(host), browser=await chromium.launch(); t.after(()=>browser.close());
  const page=await browser.newPage({viewport:{width:960,height:650}}); await page.goto(base);
  await page.locator('#devices input[value=win]').waitFor();
  await page.locator('#devices input').evaluateAll(inputs=>inputs.forEach(input=>{if(input.value!=='win' && input.checked) input.click();}));
  await page.locator('#template').fill(`http://127.0.0.1:${site.address().port}/{gameId}`);
  await page.locator('#variables').fill('gameId=demo');
  await page.locator('#explore').check();
  await page.locator('#start').click();await page.locator("#startDirect").click();
  const record=page.getByRole('button',{name:'录入当前画面'}); await record.waitFor({timeout:30000});
  const popupPromise=page.waitForEvent('popup'); await record.click(); const popup=await popupPromise;
  await popup.locator('#game').waitFor();
  await popup.waitForFunction(()=>document.querySelector('#game').naturalWidth>0,{timeout:30000});
  await popup.locator('#pause').click(); await popup.getByRole('button',{name:'继续录入'}).waitFor();
  await popup.locator('#pause').click(); await popup.getByRole('button',{name:'暂停录入'}).waitFor();
  await popup.locator('#pick').click(); await popup.waitForFunction(()=>document.querySelector('#status').textContent.includes('拖框'));
  await popup.keyboard.press('Escape');
  await popup.getByRole('button',{name:'框选按钮 (F)'}).waitFor();
  await popup.screenshot({path:path.resolve('.runtime/ui-refresh-acceptance/record-960.png'),animations:'disabled'});
  await popup.locator('#game').click();
  await popup.locator('#finish').click();
  const done=page.getByRole('button',{name:'录入完毕，继续'}); await done.waitFor({timeout:45000}); await done.click();
  await page.waitForFunction(()=>document.querySelector('#status').textContent==='已完成',{timeout:45000});
  await page.locator('nav button[data-view="replays"]').click();
  await page.getByRole('button',{name:'全量重跑'}).first().click();
  await page.locator('#rerunDialog').waitFor({state:'visible'});
  assert.equal(await page.locator('#rerunDialog').isVisible(),true);
  await page.locator('#rerunCancel').click();
  await page.locator('nav button[data-view="reports"]').click();
  assert.ok(await page.locator('#history').innerText());
});

test("WebKit 鼠标切换主题并在刷新后保留", { timeout: 60000 }, async t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-theme-"));
  const child = spawnHost({ env: { ...process.env, GAMETRAIL_DATA: dir, PORT: "0" } });
  t.after(async () => { await stopHost(child); fs.rmSync(dir, { recursive: true, force: true }); });
  const base = await hostReady(child);
  const browser = await require(process.platform === "win32" ? "webkit-win" : "playwright").webkit.launch();
  t.after(() => browser.close());
  const page = await browser.newPage({ colorScheme: "dark" });
  await page.addInitScript(() => {
    // Model WKWebView hosts where clicking an option moves focus to the body.
    document.addEventListener("mousedown", event => {
      if (!event.defaultPrevented && event.target.closest("#theme-menu button"))
        document.activeElement.blur();
    });
    Storage.prototype.setItem = () => { throw new DOMException("Storage unavailable"); };
  });
  await page.goto(base);
  await page.locator('nav button[data-view="settings"]').click();
  for (const [label, value] of [["深色", "dark"], ["浅色", "light"], ["适应系统", "system"]]) {
    await page.locator("#theme-trigger").click();
    const [saved] = await Promise.all([
      page.waitForResponse(r => r.url().endsWith("/api/theme"), { timeout: 4000 }),
      page.getByRole("option", { name: label }).click(),
    ]);
    assert.equal(await page.locator("#theme").inputValue(), value);
    assert.ok(saved.ok());
    assert.equal(await page.locator("html").getAttribute("data-theme"), value === "light" ? "light" : "dark");
  }
  await page.reload();
  await page.locator("#theme-trigger").waitFor({ state: "attached" });
  assert.equal(await page.locator("#theme").inputValue(), "system");
});
