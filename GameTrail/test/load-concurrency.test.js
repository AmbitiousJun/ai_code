const {spawnHost, hostReady, stopHost} = require("./service-host");
const test = require("node:test");
const assert = require("node:assert/strict");
const { once } = require("node:events");
const fs = require("node:fs");
const http = require("node:http");
const os = require("node:os");
const path = require("node:path");

process.env.PLAYWRIGHT_BROWSERS_PATH ||= "0";
const { chromium } = require("playwright");

test("关闭探索时，工作台按默认和自定义并发数加载资源并显示各实例画面", { timeout: 90000 }, async t => {
  let released = true;
  const held = new Set();
  const release = () => {
    released = true;
    for (const response of held) if (!response.writableEnded) response.end("ready");
    held.clear();
  };
  const site = http.createServer((req, res) => {
    if (req.url === "/hold") {
      if (released) return res.end("ready");
      held.add(res);
      res.once("close", () => held.delete(res));
      return;
    }
    res.setHeader("Content-Type", "text/html");
    res.end("<body style='background:teal'>GameTrail<script>fetch('/hold')</script></body>");
  });
  site.listen(0, "127.0.0.1");
  await once(site, "listening");
  t.after(() => { release(); site.close(); });

  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-load-"));
  const child = spawnHost({
    env: { ...process.env, GAMETRAIL_DATA: dir, GAMETRAIL_NO_OPEN: "1", PORT: "0" },
    stdio: ["ignore", "pipe", "inherit"],
  });
  t.after(async () => {
    await stopHost(child);
    fs.rmSync(dir, { recursive: true, force: true });
  });
  const base = await hostReady(child);
  const browser = await chromium.launch();
  t.after(() => browser.close());
  const page = await browser.newPage();
  await page.goto(base);
  await page.locator("#devices input[value=win]").waitFor();
  await page.locator('nav button[data-view="settings"]').click();
  await page.locator("#theme-trigger").click();
  await page.getByRole("option",{name:"适应系统"}).click();
  await page.emulateMedia({colorScheme:"dark"});
  await page.waitForFunction(() => document.documentElement.dataset.theme === "dark");
  await page.reload();
  await page.waitForFunction(() => document.documentElement.dataset.theme === "dark");
  await page.emulateMedia({colorScheme:"light"});
  await page.waitForFunction(() => document.documentElement.dataset.theme === "light");
  await page.locator('nav button[data-view="workspace"]').click();
  await page.locator("#explore").uncheck();
  await page.locator("#template").fill("http://127.0.0.1:" + site.address().port + "/{gameId}");
  await page.locator("#variables").fill("gameId=a,b,c");
  await page.locator(".configuration summary").filter({hasText:"高级参数"}).click();
  await page.locator("#quietSeconds").fill("3");
  for (const [limit, twoDevices, expected] of [["", true, 2], ["2", false, 2], ["1", false, 1]]) {
    release();
    released = false;
    await page.locator("#devices input[value=ios]").setChecked(twoDevices);
    await page.locator("#replayConcurrency").fill(limit);
    const observed = [];
    const sample = async response => {
      if (response.url().startsWith(base + "/api/state")) {
        const {job} = await response.json();
        if (job?.status === "running") observed.push(job.instances.length);
      }
    };
    page.on("response", sample);
    await page.locator("#start").click();await page.locator("#startDirect").click();
    try {
      await page.waitForFunction(n => document.querySelectorAll("#screens img").length === n, expected);
      const eventsBefore = await page.locator('#events tr').count();
      await page.locator('nav button[data-view="settings"]').click();
      await page.locator('nav button[data-view="workspace"]').click();
      assert.equal(await page.locator('#screens img').count(), expected);
      assert.ok(await page.locator('#events tr').count() >= eventsBefore);
    } catch (err) {
      const {job} = await (await fetch(base + "/api/state")).json();
      throw Error(JSON.stringify({limit, status:job?.status, runs:job?.runs, screenImages:await page.locator("#screens img").count(), screenCards:await page.locator("#screens figure").count(), events:job?.events?.slice(-12), err:await page.locator("#err").innerText()}), {cause:err});
    } finally {
      release();
    }
    await page.waitForFunction(() => document.querySelector("#status").textContent === "已完成");
    const { job } = await (await fetch(base + "/api/state")).json();
    assert.equal(job.done, twoDevices ? 6 : 3);
    assert.ok(job.runs.every(row => row.phase === "加载资源" && row.status === "完成"));
    const link = page.locator("#events a").first();
    assert.equal(await link.getAttribute("target"), "_blank");
    assert.ok((await link.getAttribute("href")).startsWith("http://127.0.0.1:"));
    page.off("response", sample);
    assert.equal(Math.max(...observed), expected);
  }
});

test("探索深度为零时按钮与源码模式仍正常加载入口", {timeout:60000}, async t => {
  const site=http.createServer((req,res)=>{res.setHeader("Content-Type","text/html");res.end("<body>zero depth</body>")});
  site.listen(0,"127.0.0.1");await once(site,"listening");t.after(()=>site.close());
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),"gt-zero-depth-"));
  const child=spawnHost({env:{...process.env,GAMETRAIL_DATA:dir,GAMETRAIL_NO_OPEN:"1",PORT:"0"},stdio:["ignore","pipe","inherit"]});
  t.after(async()=>{await stopHost(child);fs.rmSync(dir,{recursive:true,force:true})});
  const base=await hostReady(child);
  for(const exploreMode of ["buttons","source"]) {
    const start=await fetch(base+"/api/start",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({template:`http://127.0.0.1:${site.address().port}/{gameId}`,variables:{gameId:["zero"]},selected:["win"],explore:true,exploreMode,actions:0,quietSeconds:0.1,waitSeconds:5})});
    assert.equal(start.status,200);const deadline=Date.now()+20000;let job;
    while(Date.now()<deadline){job=(await(await fetch(base+"/api/state")).json()).job;if(job.status!=="running")break;await new Promise(resolve=>setTimeout(resolve,100));}
    assert.equal(job.status,"complete",JSON.stringify(job));assert.equal(job.runs.length,1);assert.equal(job.runs[0].phase,"加载资源");assert.equal(job.runs[0].status,"完成");
  }
});
