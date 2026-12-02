const {spawnHost, hostReady, stopHost} = require("./service-host");
const test = require("node:test");
const assert = require("node:assert/strict");
const {once} = require("node:events");
const fs = require("node:fs");
const http = require("node:http");
const os = require("node:os");
const path = require("node:path");
const {setTimeout: delay} = require("node:timers/promises");

async function fixture(t, shouldHold, seed) {
  const entries = [], actions = [], attempts = new Map(), held = new Set();
  const site = http.createServer((req, res) => {
    const url = new URL(req.url, "http://localhost");
    if (url.pathname === "/hold") {
      held.add(res);
      res.once("close", () => held.delete(res));
      res.writeHead(200, {"Content-Type":"text/plain", "Cache-Control":"no-store"});
      res.write("pending");
      return;
    }
    if (url.pathname === "/action") {
      actions.push(url.searchParams.get("name"));
      return res.end("ok");
    }
    if (url.pathname !== "/entry") return res.writeHead(404).end();
    const key = url.searchParams.get("group") + "/" + url.searchParams.get("item");
    const attempt = (attempts.get(key) || 0) + 1;
    attempts.set(key, attempt);
    entries.push(key);
    const send = () => {
      if (res.destroyed) return;
      res.writeHead(200, {"Content-Type":"text/html", "Cache-Control":"no-store"});
      res.end(`<body><button id="first" onclick="fetch('/action?name=first')">First</button><button id="second" onclick="fetch('/action?name=second')">Second</button>${shouldHold(key, attempt) ? '<script>fetch("/hold")</script>' : ''}</body>`);
    };
    if (key === "a/2") setTimeout(send, 300); else send();
  });
  site.listen(0, "127.0.0.1");
  await once(site, "listening");
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-page-timeout-"));
  const template = `http://127.0.0.1:${site.address().port}/entry?group={group}&item={item}`;
  const saved = seed?.(dir, template);
  const env = {...process.env, GAMETRAIL_DATA:dir, GAMETRAIL_NO_OPEN:"1", PORT:"0"};
  if (process.env.GAMETRAIL_TEST_PACKAGED === "1") {
    assert.ok(process.env.GAMETRAIL_TEST_EXE, "发行包验收必须指定 GAMETRAIL_TEST_EXE");
    assert.ok(!process.env.GAMETRAIL_TEST_HOST, "发行包验收不能同时指定 GAMETRAIL_TEST_HOST");
    delete env.GAMETRAIL_RESOURCE_DIR;
  }
  const child = spawnHost({env, ...(process.env.GAMETRAIL_TEST_PACKAGED === "1" ? {cwd:dir} : {})});
  t.after(async () => {
    for (const response of held) response.destroy();
    site.closeAllConnections();
    site.close();
    await stopHost(child);
    fs.rmSync(dir, {recursive:true, force:true});
  });
  const base = await hostReady(child);
  async function api(route, data) {
    const response = await fetch(base + "/api/" + route, data === undefined ? {} : {
      method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify(data),
    });
    const value = await response.json();
    assert.ok(response.ok, JSON.stringify(value));
    return value;
  }
  if (process.env.GAMETRAIL_TEST_PACKAGED === "1") {
    assert.equal((await api("config")).version, require("../package.json").version);
  }
  async function until(predicate, timeout = 60000) {
    const deadline = Date.now() + timeout;
    let job;
    while (Date.now() < deadline) {
      job = (await api("state")).job;
      if (job && predicate(job)) return job;
      await delay(50);
    }
    throw new Error("等待任务状态超时: " + JSON.stringify({entries, job}));
  }
  async function start(variables, selected = ["win"]) {
    return api("start", {
      template,
      variables, variableOrder:["group", "item"], selected, explore:false,
      replayConcurrency:1, waitSeconds:1, quietSeconds:0.1,
    });
  }
  function report(id) {
    return JSON.parse(fs.readFileSync(path.join(dir, "reports", id, "report.json"), "utf8"));
  }
  return {base, entries, actions, saved, api, until, start, report};
}

test("Windows WebKit 超时后共享浏览器继续处理队尾重试", {
  timeout:120000, skip:process.platform !== "win32",
}, async t => {
  const f = await fixture(t, (key, attempt) => key === "a/1" && attempt === 1);
  const {id} = await f.start({group:["a", "b"], item:["1"]}, ["ios"]);
  const job = await f.until(job => job.id === id && job.status !== "running", 100000);
  assert.deepEqual(f.entries, ["a/1", "b/1", "a/1"]);
  assert.equal(job.status, "complete");
  assert.equal(job.done, 2);
  assert.equal(job.total, 2);
  assert.equal(job.runs.length, 2);
  assert.equal(new Set(job.runs.map(row => row.run)).size, 2);
  assert.ok(job.runs.every(row => row.status === "完成"));
  assert.equal(f.report(id).runs.length, 2);
});

function seedManual(dir, template) {
  const {ReplayStore} = require("./reference/replay-store");
  const {defaults} = require("./reference/config");
  const cfg = {...defaults, template, variables:{group:["a", "b"], item:["1"]},
    variableOrder:["group", "item"], primaryVariable:"group", selected:["win"],
    explore:true, exploreMode:"manual", replayConcurrency:1, waitSeconds:1, quietSeconds:0.1};
  const paths = ["first", "second"].map(name => ({
    steps:[{kind:"DOMAction", selector:"#" + name, name, route:[]}], frames:[],
  }));
  const store = new ReplayStore(path.join(dir, "replays.sqlite"));
  try { return store.create(cfg, new Map([["a", paths]]), 2, template); }
  finally { store.db.close(); }
}

test("页面超时排到所有变量批次之后，成功时只完成一个环境", {timeout:90000}, async t => {
  const f = await fixture(t, (key, attempt) => key === "a/1" && attempt === 1);
  const {id} = await f.start({group:["a", "b"], item:["1", "2"]});
  const pending = await f.until(job => f.entries.includes("a/2"));
  assert.equal(pending.total, 4);
  assert.equal(pending.done, 0, "超时环境等待重试时不能计入完成");
  const job = await f.until(job => job.id === id && job.status !== "running");
  assert.deepEqual(f.entries, ["a/1", "a/2", "b/1", "b/2", "a/1"]);
  assert.equal(job.status, "complete");
  assert.equal(job.done, 4);
  assert.equal(job.total, 4);
  assert.equal(job.runs.length, 4);
  assert.equal(new Set(job.runs.map(row => row.run)).size, 4);
  assert.ok(job.runs.every(row => row.status === "完成"));
  const report = f.report(id);
  assert.equal(report.runs.length, 4);
  assert.ok(report.runs.every(row => row.status === "完成"));
});

test("手动重放从超时路径继续，已完成路径不重复执行", {timeout:90000}, async t => {
  const f = await fixture(t, (key, attempt) => key === "a/1" && attempt === 2, seedManual);
  const {id} = await f.api("replays/start", {id:f.saved, mode:"continue"});
  const job = await f.until(job => job.id === id && job.status !== "running");
  assert.deepEqual(f.entries, ["a/1", "a/1", "b/1", "a/1"]);
  assert.deepEqual(f.actions, ["first", "second"]);
  assert.equal(job.status, "complete");
  assert.equal(job.done, 2);
  assert.equal(job.total, 2);
  assert.equal(job.runs.length, 2);
  assert.equal(job.runs.find(row => row.vars.group === "a").replayedPaths, 2);
  const report = f.report(id);
  assert.equal(report.runs.length, 2);
});

test("等待重试时停止后续跑，保留超时路径断点", {timeout:90000}, async t => {
  let stopping = true;
  const f = await fixture(t, (key, attempt) => stopping &&
    ((key === "a/1" && attempt === 2) || key === "b/1"), seedManual);
  const first = await f.api("replays/start", {id:f.saved, mode:"continue"});
  await f.until(job => job.id === first.id && f.entries.includes("b/1"));
  await f.api("stop", {});
  await f.until(job => job.id === first.id && job.status === "cancelled");
  const saved = (await f.api("replays")).find(task => task.id === f.saved);
  assert.equal(saved.rowIndex, 0);
  assert.equal(saved.pathIndex, 1);
  assert.deepEqual(f.actions, ["first"]);
  stopping = false;
  const resumed = await f.api("replays/start", {id:f.saved, mode:"continue"});
  const job = await f.until(job => job.id === resumed.id && job.status !== "running");
  assert.deepEqual(f.entries, ["a/1", "a/1", "b/1", "a/1", "b/1"]);
  assert.deepEqual(f.actions, ["first", "second"]);
  assert.equal(job.status, "complete");
  assert.equal(job.done, 2);
  assert.equal(job.total, 2);
  assert.equal(job.runs.length, 2);
});

test("保存的重放耗尽重试后持久化终态，不能再次续跑", {timeout:90000}, async t => {
  const f = await fixture(t, key => key === "a/1", seedManual);
  const {id} = await f.api("replays/start", {id:f.saved, mode:"continue"});
  const job = await f.until(job => job.id === id && job.status !== "running");
  assert.deepEqual(f.entries, ["a/1", "b/1", "a/1", "a/1", "a/1"]);
  assert.equal(job.status, "partial");
  assert.equal(job.done, 2);
  assert.equal(job.total, 2);
  assert.equal(job.runs.length, 2);
  const saved = (await f.api("replays")).find(task => task.id === f.saved);
  assert.equal(saved.rowIndex, saved.total);
  const response = await fetch(f.base + "/api/replays/start", {
    method:"POST", headers:{"Content-Type":"application/json"},
    body:JSON.stringify({id:f.saved, mode:"continue"}),
  });
  assert.equal(response.ok, false);
  assert.match(JSON.stringify(await response.json()), /已完成全部重放/);
  assert.equal(f.entries.length, 5);
});

test("页面一直超时只尝试四次，最终作为失败环境完成", {timeout:90000}, async t => {
  const f = await fixture(t, key => key === "a/1");
  const {id} = await f.start({group:["a", "b"], item:["1"]});
  const job = await f.until(job => job.id === id && job.status !== "running");
  assert.deepEqual(f.entries, ["a/1", "b/1", "a/1", "a/1", "a/1"]);
  assert.equal(job.status, "partial");
  assert.equal(job.done, 2);
  assert.equal(job.total, 2);
  assert.equal(job.runs.length, 2);
  assert.equal(new Set(job.runs.map(row => row.run)).size, 2);
  assert.equal(job.runs.find(row => row.vars.group === "b").status, "完成");
  assert.notEqual(job.runs.find(row => row.vars.group === "a").status, "完成");
  const report = f.report(id);
  assert.equal(report.runs.length, 2);
  assert.notEqual(report.runs.find(row => row.vars.group === "a").status, "完成");
});
