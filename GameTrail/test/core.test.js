const test = require("node:test"),
  assert = require("node:assert/strict"),
  fs = require("node:fs"),
  os = require("node:os"),
  path = require("node:path");
const { Cache } = require("./reference/cache"),
  { plan, defaults } = require("./reference/config");
test("多变量与机型组合、转义和输入验证", () => {
  assert.equal(plan(defaults).length, 9);
  assert.equal(plan({...defaults, quietSeconds:0.3}).length, 9);
  assert.equal(plan({...defaults, waitSeconds:86400}).length, 9);
  for (const waitSeconds of [0, -1, 1.5, Infinity]) assert.throws(() => plan({...defaults, waitSeconds}));
  for (const quietSeconds of [0,31,NaN]) assert.throws(() => plan({...defaults,quietSeconds}));
  assert.equal(
    plan({ ...defaults, selected: ["mac", "ios", "android"] }).length,
    21,
  );
  const [r] = plan({
    ...defaults,
    variables: { gameId: ["a&b"], lang: ["zh-CN"] },
  });
  assert.match(r.url, /a%26b/);
  assert.throws(() => plan({ ...defaults, selected: [] }));
});
test("按配置行序回放，按游戏录入并兼容旧进度", () => {
  const cfg = { ...defaults, variables: {gameId:["a","b"], lang:["fr","en"]}, variableOrder:["lang","gameId"] };
  const rows = plan(cfg);
  const labels = rows => rows.map(r => [r.group,r.vars.lang]);
  assert.deepEqual(labels(rows.filter(r => r.phase === "record")), [["a","fr"],["b","fr"]]);
  const replay = rows.filter(r => r.phase === "replay");
  assert.deepEqual(labels(replay), [["a","fr"],["b","fr"],["a","en"],["b","en"]]);
  assert.deepEqual(replay.map(r => r.batch), ["fr","fr","en","en"]);
  assert.deepEqual(labels(plan(cfg, true).filter(r => r.phase === "replay")), [["a","fr"],["a","en"],["b","fr"],["b","en"]]);
});
test("超过 2000 个模板组合或设备运行时生成完整计划", () => {
  for (const [count, selected] of [[2001, ["win"]], [1001, ["win", "mac"]]]) {
    const gameId = Array.from({ length: count }, (_, i) => String(i + 1));
    const runs = plan({ variables: { gameId, lang: ["en-US"] }, selected, explore: false });
    assert.equal(runs.length, count * selected.length);
    assert.equal(runs.at(-1).vars.gameId, String(count));
    assert.equal(runs.at(-1).device.id, selected.at(-1));
  }
});
test("LFU、持久命中数、容量下调、手动清空和隐私约束", async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-cache-"));
  const c = new Cache(dir);
  t.after(() => {
    c.db.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  const h = { "cache-control": "public,max-age=120" },
    buf = Buffer.alloc(4);
  c.resize(8);
  const key = (i) => c.key("http://test/" + i);
  for (const k of ["a", "b"]) c.put(key(k), h, buf);
  c.get(key("a"));
  c.put(key("c"), h, buf);
  assert.ok(!c.get(key("b")));
  assert.ok(c.get(key("a")));
  const again = new Cache(dir);
  assert.equal(again.stats().hits, 2);
  again.db.close();
  assert.equal(c.key("https://cdn.test/a.png?v=1#img"), c.key("https://cdn.test/a.png?v=2"));
  assert.notEqual(c.key("https://cdn.test/a.png"), c.key("https://other.test/a.png"));
  assert.notEqual(c.key("https://cdn.test/a.png"), c.key("https://cdn.test:8080/a.png"));
  assert.equal(c.policy({ "cache-control": "no-store" }), 0);
  const versioned = "https://cdn.test/main.4dab3.zip";
  assert.equal(c.policy({}, versioned), 3600000);
  for (const headers of [
    {"cache-control":"max-age=0"}, {"cache-control":"private"}, {"set-cookie":"session=x"},
    {vary:"*"}, {expires:"Thu, 01 Jan 1970 00:00:00 GMT"}, {age:"3601"}
  ]) assert.equal(c.policy(headers, versioned), 0);
  assert.equal(c.policy({}, "https://cdn.test/main.zip?hash=.4dab3.zip"), 0);
  assert.ok(c.bypassReason(versioned, {pragma:"no-cache"}));
  assert.equal(c.resize(4).bytes, 8);
  await c.clear();
  assert.equal(c.stats().entries, 0);
  c.resize(128 * 1024 ** 3);
  assert.ok(c.put(key("large"), h, Buffer.alloc(17 * 1024 ** 2)));
});

test("缓存容量仅在写入时淘汰，手动清空分批让出事件循环", async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-cache-"));
  const c = new Cache(dir);
  t.after(() => {
    c.db.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  const keys = Array.from({ length: 160 }, (_, i) => c.key("http://test/" + i));
  const body = Buffer.alloc(4);
  const setUsed = c.db.prepare("UPDATE items SET used=? WHERE k=?");
  c.db.exec("BEGIN");
  for (const [i, key] of keys.entries()) {
    assert.ok(c.put(key, {}, body, 60000));
    setUsed.run(i, key);
  }
  c.db.exec("COMMIT");
  assert.ok(c.get(keys[0]));

  assert.equal(c.resize(0).entries, keys.length);
  assert.equal(c.get(keys[0]), undefined);
  assert.equal(c.put(c.key("http://test/disabled"), {}, body, 60000), false);
  assert.equal(c.stats().bytes, keys.length * body.length);
  assert.equal(fs.existsSync(path.join(dir, keys[0])), true);
  assert.equal(c.resize(260).entries, keys.length);
  const reopened = new Cache(dir);
  assert.deepEqual(reopened.stats(), c.stats());
  reopened.db.close();

  const next = c.key("http://test/next");
  assert.ok(c.put(next, {}, body, 60000));
  assert.equal(c.stats().entries, 65);
  assert.ok(c.get(keys[0]));
  assert.ok(c.get(keys[97]));
  assert.equal(c.get(keys[96]), undefined);
  assert.ok(c.get(next));

  const clearing = c.clear();
  await assert.rejects(c.clear(), { code: "CACHE_BUSY" });
  assert.throws(() => c.resize(0), { code: "CACHE_BUSY" });
  assert.equal(c.put(keys[1], {}, body, 60000), false);
  await new Promise(resolve => setImmediate(resolve));
  assert.ok(c.stats().entries > 0 && c.stats().entries < 65);
  assert.deepEqual(await clearing, { entries: 0, bytes: 0, hits: 0, cap: 260 });
  assert.equal(fs.readdirSync(dir).some(name => /^[a-f0-9]{64}$/.test(name)), false);
  assert.ok(c.put(keys[1], {}, body, 60000));
});

test("缓存淘汰遇到文件错误时保留已完成的删除并可重试", async (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "gt-cache-"));
  const c = new Cache(dir);
  t.after(() => {
    c.db.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  const [first, blocked] = ["first", "blocked"].map(name => c.key("http://test/" + name));
  const setUsed = c.db.prepare("UPDATE items SET used=? WHERE k=?");
  assert.ok(c.put(first, {}, Buffer.alloc(4), 60000));
  assert.ok(c.put(blocked, {}, Buffer.alloc(4), 60000));
  setUsed.run(1, first);
  setUsed.run(2, blocked);
  const blockedPath = path.join(dir, blocked);
  fs.unlinkSync(blockedPath);
  fs.mkdirSync(blockedPath);

  c.resize(4);
  assert.throws(() => c.put(c.key("http://test/new"), {}, Buffer.alloc(4), 60000));
  assert.equal(fs.existsSync(path.join(dir, first)), false);
  assert.deepEqual(c.stats(), { entries: 1, bytes: 4, hits: 0, cap: 4 });
  fs.rmdirSync(blockedPath);
  assert.deepEqual(await c.clear(), { entries: 0, bytes: 0, hits: 0, cap: 4 });
});
