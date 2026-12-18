const test = require("node:test");
const assert = require("node:assert/strict");
const http = require("node:http");
const { once } = require("node:events");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawnHost, hostReady, stopHost } = require("./service-host");
process.env.PLAYWRIGHT_BROWSERS_PATH ||= "0";
const { chromium } = require("playwright");
const { ReplayStore } = require("./reference/replay-store");
const { defaults } = require("./reference/config");

test("跨数据目录传递 .gt、恢复工作台并保留并发断点", { timeout: 60000 }, async t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "gt-file-"));
  const hosts = [];
  t.after(async () => {
    await Promise.all(hosts.map(stopHost));
    fs.rmSync(root, { recursive: true, force: true });
  });
  const site = http.createServer((req, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end("<body>Replay test</body>");
  });
  site.listen(0, "127.0.0.1");
  await once(site, "listening");
  t.after(() => site.close());
  const cfg = {
    ...defaults, primaryVariable: "gameId", variableOrder: ["lang", "gameId"],
    template: "http://127.0.0.1:" + site.address().port + "/{gameId}?lang={lang}",
    selected: ["tablet"], replayConcurrency: 3, quietSeconds: 1.5,
    pixelSimilarity: 88, pixelTimeout: 25, waitSeconds: 77,
    custom: [{ id: "tablet", name: "平板", engine: "chromium", viewport: { width: 960, height: 600 } }],
  };
  const store = new ReplayStore(path.join(root, "replays.sqlite"));
  const groups = new Map(cfg.variables.gameId.map(id => [id, [{ steps: [], frames: [] }]]));
  const id = store.create(cfg, groups, 6, cfg.template);
  store.checkpoint(id, 0, 1);
  store.checkpoint(id, 2, -1);
  store.checkpoint(id, 4, 1);
  store.db.close();
  const browser = await chromium.launch();
  t.after(() => browser.close());
  async function open(dir) {
    const host = spawnHost({ env: { ...process.env, GAMETRAIL_DATA: dir, PORT: "0" } });
    hosts.push(host);
    const page = await browser.newPage({ viewport: { width: 960, height: 650 } });
    await page.goto(await hostReady(host));
    await page.locator('#devices input[value="win"]').waitFor();
    await page.locator('button[data-view="replays"]').click();
    return page;
  }
  async function download(page) {
    const file = page.waitForEvent("download");
    await page.locator(".replayMore").first().click();
    await page.getByText("导出 .gt", { exact: true }).first().click();
    const item = await file;
    assert.match(item.suggestedFilename(), /\.gt$/);
    return fs.readFileSync(await item.path());
  }
  const file = await download(await open(root));
  const page = await open(path.join(root, "destination"));
  const upload = buffer => page.locator("#replayFile").setInputFiles({ name: "task.gt", mimeType: "application/octet-stream", buffer });
  await upload(file);
  await page.locator("#importStatus").waitFor();
  assert.deepEqual(await download(page), file);
  assert.notEqual(await page.locator(".replayRow input").inputValue(), id);
  assert.equal(await page.locator("#variables").inputValue(), "lang=en-US,fr-FR\ngameId=demo-a,demo-b,demo-c");
  assert.equal(await page.locator("#devices input:checked").inputValue(), "tablet");
  for (const key of ["replayConcurrency", "quietSeconds", "pixelSimilarity", "pixelTimeout", "waitSeconds"])
    assert.equal(await page.locator("#" + key).inputValue(), String(cfg[key]));
  await upload(Buffer.from(file.toString().replace("平板", "修改")));
  await page.locator("#appError").waitFor();
  assert.equal(await page.locator(".replayRow").count(), 1);
  await upload(file);
  await page.locator(".replayRow").nth(1).waitFor();
  await page.reload();
  await page.locator('button[data-view="replays"]').click();
  const started = page.waitForResponse(res => res.url().endsWith("/api/replays/start"));
  await page.locator("#replays").getByText("继续重放", { exact: true }).first().click();
  const response = await started;
  assert.equal(response.status(), 200);
  assert.equal(response.request().postDataJSON().replayConcurrency, 3);
  await page.locator("#workspaceView").waitFor();
  assert.equal(await page.locator("#template").inputValue(), cfg.template);
  const state = new URL("/api/state", page.url()).href;
  let job;
  do {
    await new Promise(resolve => setTimeout(resolve, 200));
    ({ job } = await (await page.request.get(state)).json());
  } while (job.status === "running");
  assert.equal(job.runs.length, 5, JSON.stringify([job.status, job.total, job.error, job.runs, job.events.slice(-3)]));
  assert.equal(job.status, "complete");
});
