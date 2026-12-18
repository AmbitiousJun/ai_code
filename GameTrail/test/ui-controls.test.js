const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const source = fs.readFileSync(path.join(__dirname, "../ui/app.js"), "utf8");
const flush = () => new Promise(setImmediate);
const cacheSummary = { bytes: 0, cap: 1073741824, entries: 0 };
function harness() {
  const elements = new Map();
  const el = (id) => {
    if (!elements.has(id)) elements.set(id, {
      value: "", hidden: false, disabled: false, textContent: "", validity: { valid: true }, open: false, listeners: {},
      attributes: {}, isConnected: true,
      setAttribute(k, v) { this.attributes[k] = v; },
      removeAttribute(k) { delete this.attributes[k]; },
      querySelector() { return el(id + ":spinner"); },
      querySelectorAll(selector) {
        const buttons = (id === "startDialog" ? ["startClose", "startCancel", "startDirect", "startClear"] : ["deleteClose", "deleteCancel", "deleteConfirm"]).map(el);
        return selector.includes(":not(:disabled)") ? buttons.filter(button => !button.disabled) : buttons;
      },
      addEventListener(name, callback) { this.listeners[name] = callback; },
      showModal() { this.open = true; },
      close() { this.open = false; this.listeners.close?.(); },
      focus() { document.activeElement = this; },
      getBoundingClientRect() { return { left: 10, right: 500, top: 10, bottom: 300 }; },
    });
    return elements.get(id);
  };
  const document = { getElementById: el, activeElement: null, querySelector: () => el("heading") };
  const requests = [], errors = [];
  const context = vm.createContext({ document, feedback: message => { el("feedback").textContent = message; }, show: e => errors.push(e.message), fetch: (route, options) => new Promise((resolve, reject) => requests.push({ route, data: JSON.parse(options?.body || "null"), resolve: value => resolve({ ok: true, json: async () => value }), reject })) });
  vm.runInContext(source.slice(0, source.indexOf("function devices(")), context);
  vm.runInContext(source.slice(source.indexOf("let startConfig ="), source.indexOf("async function estimate()")), context);
  vm.runInContext(source.slice(source.indexOf("let cacheReady ="), source.indexOf("async function poll()")), context);
  vm.runInContext(source.slice(source.indexOf("let deleteAction ="), source.indexOf("async function history()")), context);
  const run = (code) => vm.runInContext(code, context);
  run('config = () => ({ template: "https://example.invalid/{gameId}", variables: { gameId: ["a"] }, selected: ["win"] }); cacheReady = true; setupStartDialog();');
  return { el, requests, errors, document, run };
}
test("停止立即进入 busy，重复点击和旧轮询不会解除停止，终态解除", async () => {
  const h = harness();
  h.run('renderJobControls({ id: "a", status: "running", replayConcurrency: 2 })');
  const pending = h.run("stopJob()");
  assert.equal(h.el("stop").disabled, true);
  assert.equal(h.el("stop").attributes["aria-busy"], "true");
  assert.equal(h.el("stopLabel").textContent, "正在停止…");
  h.run('renderJobControls({ id: "a", status: "running", stopping: false, replayConcurrency: 2 })');
  await h.run("stopJob()");
  assert.equal(h.requests.length, 1);
  h.requests[0].resolve({ ok: true });
  await pending;
  assert.equal(h.el("stop").disabled, true);
  h.run('renderJobControls({ id: "a", status: "cancelled", replayConcurrency: 2 })');
  assert.equal(h.el("stop").attributes["aria-busy"], "false");
  assert.equal(h.el("start").disabled, false);
});
test("停止失败允许重试，服务 stopping 状态可从轮询恢复", async () => {
  const h = harness();
  h.run('renderJobControls({ id: "a", status: "running", replayConcurrency: 2 })');
  const pending = h.run("stopJob()");
  h.requests[0].reject(new Error("停止请求失败"));
  await pending;
  assert.equal(h.el("stop").disabled, false);
  assert.deepEqual(h.errors, ["停止请求失败"]);
  h.run('renderJobControls({ id: "a", status: "running", stopping: true, replayConcurrency: 2 })');
  assert.equal(h.el("stop").disabled, true);
  assert.equal(h.el("liveConcurrency").disabled, true);
});
test("实时并发拒绝空值、非正整数和不安全整数，允许大于固定阈值的整数", async () => {
  const h = harness();
  h.run('renderJobControls({ id: "a", status: "running", replayConcurrency: 2 })');
  for (const value of ["", "0", "-1", "1.5", "NaN", "9007199254740992"]) {
    h.el("liveConcurrency").value = value;
    await h.run("applyConcurrency()");
    assert.equal(h.el("concurrencyError").hidden, false);
  }
  assert.equal(h.requests.length, 0);
  h.el("liveConcurrency").value = "1024";
  const pending = h.run("applyConcurrency()");
  assert.deepEqual(h.requests[0].data, { jobId: "a", replayConcurrency: 1024 });
  await h.run("applyConcurrency()");
  assert.equal(h.requests.length, 1);
  h.requests[0].resolve({ ok: true, replayConcurrency: 1024 });
  await pending;
  assert.equal(h.el("liveConcurrency").value, 1024);
  assert.equal(h.el("concurrencyApply").disabled, false);
});
test("并发编辑不被轮询覆盖，过期轮询和其他任务响应不改变新目标", async () => {
  const h = harness();
  h.run('renderJobControls({ id: "a", status: "running", replayConcurrency: 2 })');
  h.el("liveConcurrency").value = "4";
  h.run('concurrencyDirty = true; renderJobControls({ id: "a", status: "running", replayConcurrency: 2 })');
  assert.equal(h.el("liveConcurrency").value, "4");
  const pending = h.run("applyConcurrency()");
  h.requests[0].resolve({ ok: true, replayConcurrency: 4 });
  await pending;
  h.run('renderJobControls({ id: "a", status: "running", replayConcurrency: 2 }, false)');
  assert.match(h.el("concurrencyState").textContent, /目标 4/);
  h.el("liveConcurrency").value = "6";
  const old = h.run("applyConcurrency()");
  h.run('renderJobControls({ id: "b", status: "running", replayConcurrency: 3 })');
  h.requests[1].resolve({ ok: true, replayConcurrency: 6 });
  await old;
  assert.equal(h.el("liveConcurrency").value, 3);
  assert.match(h.el("concurrencyState").textContent, /目标 3/);
});
test("并发请求错误保留编辑值并允许重试；停止或无任务禁用", async () => {
  const h = harness();
  h.run('renderJobControls({ id: "a", status: "running", replayConcurrency: 4, activeInstances: 5 })');
  assert.match(h.el("concurrencyHint").textContent, /等待当前环境/);
  h.el("liveConcurrency").value = "2";
  h.run("concurrencyDirty = true");
  const pending = h.run("applyConcurrency()");
  h.requests[0].reject(new Error("调整失败"));
  await pending;
  assert.equal(h.el("liveConcurrency").value, "2");
  assert.equal(h.el("concurrencyApply").disabled, false);
  assert.equal(h.el("concurrencyError").textContent, "调整失败");
  h.run("renderJobControls(null)");
  assert.equal(h.el("concurrencyApply").disabled, true);
  assert.equal(h.el("liveConcurrency").disabled, true);
});
test("删除弹窗默认取消、限制焦点、取消恢复；失败保留且重试防重复", async () => {
  const h = harness();
  h.run("setupDeleteDialog()");
  h.el("opener").focus();
  const open = () => h.run('openDeleteDialog("报告", 3, "报告、日志和截图", async () => { await api("/delete", { ids: ["a"] }); })');
  open();
  assert.equal(h.el("deleteDialog").open, true);
  assert.equal(h.document.activeElement, h.el("deleteCancel"));
  assert.match(h.el("deleteDescription").textContent, /3 份报告/);
  h.el("deleteConfirm").focus();
  let prevented = false;
  h.el("deleteDialog").listeners.keydown({ key: "Tab", shiftKey: false, preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.equal(h.document.activeElement, h.el("deleteClose"));
  h.el("deleteDialog").listeners.cancel({ preventDefault() {} });
  assert.equal(h.el("deleteDialog").open, false);
  assert.equal(h.document.activeElement, h.el("opener"));
  open();
  const pending = h.el("deleteConfirm").onclick();
  await h.el("deleteConfirm").onclick();
  assert.equal(h.requests.length, 1);
  assert.equal(h.el("deleteConfirm").disabled, true);
  assert.equal(h.el("deleteConfirm").attributes["aria-busy"], "true");
  h.el("deleteCancel").onclick();
  assert.equal(h.el("deleteDialog").open, true);
  h.requests[0].reject(new Error("删除失败"));
  await pending;
  assert.equal(h.el("deleteDialog").open, true);
  assert.equal(h.el("deleteConfirm").disabled, false);
  assert.equal(h.el("deleteError").textContent, "删除失败");
  const retry = h.el("deleteConfirm").onclick();
  h.requests[1].resolve({ ok: true });
  await retry;
  assert.equal(h.el("deleteDialog").open, false);
  assert.equal(h.document.activeElement, h.el("opener"));
});

test("启动确认默认取消，关闭、Esc 与背景取消均不发请求", () => {
  const h = harness();
  for (const cancel of [
    () => h.el("startCancel").onclick(),
    () => h.el("startClose").onclick(),
    () => h.el("startDialog").listeners.cancel({ preventDefault() {} }),
    () => {
      const event = { target: h.el("startDialog"), clientX: 0, clientY: 0 };
      h.el("startDialog").listeners.pointerdown(event);
      h.el("startDialog").listeners.click(event);
    },
  ]) {
    h.run("openStartDialog()");
    assert.equal(h.document.activeElement, h.el("startCancel"));
    cancel();
    assert.equal(h.el("startDialog").open, false);
    assert.equal(h.document.activeElement, h.el("start"));
  }
  assert.equal(h.requests.length, 0);
});

test("清除启动按 snapshot 校验，等待真实清除完成后才启动且旧轮询不解锁", async () => {
  const h = harness();
  h.run('renderJobControls({ id: "old", status: "complete" }); openStartDialog(); config = () => ({ template: "changed" })');
  const pending = h.el("startClear").onclick();
  await h.el("startClear").onclick();
  assert.equal(h.requests.length, 1);
  assert.equal(h.requests[0].route, "/api/plan");
  assert.equal(h.el("start").disabled, true);
  h.requests[0].resolve({ total: 1 });
  await flush();
  assert.equal(h.requests.length, 2);
  assert.equal(h.requests[1].route, "/api/cache");
  assert.deepEqual(h.requests[1].data, { clear: true });
  assert.equal(h.el("startClear").textContent, "正在清除缓存…");
  assert.equal(h.el("startClear").attributes["aria-busy"], "true");
  assert.equal(h.el("save").disabled, true);
  h.el("startCancel").onclick();
  h.el("startDialog").listeners.cancel({ preventDefault() {} });
  assert.equal(h.el("startDialog").open, true);
  h.run('renderJobControls({ id: "old", status: "complete" })');
  assert.equal(h.el("start").disabled, true);
  await h.run('updateCache($("clear"), "清空中…", { clear: true })');
  assert.equal(h.requests.length, 2);
  h.requests[1].resolve(cacheSummary);
  await flush();
  assert.equal(h.requests.length, 3);
  assert.equal(h.requests[2].route, "/api/start");
  assert.deepEqual(h.requests[2].data, h.requests[0].data);
  assert.equal(h.el("startClear").textContent, "正在启动…");
  h.requests[2].resolve({ id: "new" });
  await pending;
  assert.equal(h.el("startDialog").open, false);
  h.run('renderJobControls({ id: "old", status: "complete" })');
  assert.equal(h.el("start").disabled, true);
  h.run('renderJobControls({ id: "new", status: "complete" }, true, false)');
  assert.equal(h.el("start").disabled, true);
  h.run('renderJobControls({ id: "new", status: "running" })');
  assert.equal(h.el("start").disabled, true);
  h.run('renderJobControls({ id: "new", status: "complete" })');
  assert.equal(h.el("start").disabled, false);
});

test("直接运行不清缓存；启动失败保留弹窗，重试仍防重复", async () => {
  const h = harness();
  h.run("openStartDialog()");
  let pending = h.el("startDirect").onclick();
  h.requests[0].resolve({ total: 1 });
  await flush();
  assert.equal(h.requests[1].route, "/api/start");
  h.requests[1].reject(Error("启动失败"));
  await pending;
  assert.equal(h.el("startDialog").open, true);
  assert.equal(h.el("startError").textContent, "启动失败");
  assert.equal(h.el("startDirect").disabled, false);
  pending = h.el("startDirect").onclick();
  await h.el("startClear").onclick();
  assert.equal(h.requests.length, 3);
  h.requests[2].resolve({ total: 1 });
  await flush();
  h.requests[3].resolve({ id: "retry" });
  await pending;
  assert.equal(h.el("startDialog").open, false);
  assert.equal(h.requests.some(r => r.route === "/api/cache"), false);
});

test("校验失败不清除；清除失败绝不启动，允许原地重试", async () => {
  const h = harness();
  h.run("openStartDialog()");
  let pending = h.el("startClear").onclick();
  h.requests[0].reject(Error("配置非法"));
  await pending;
  assert.equal(h.requests.length, 1);
  assert.equal(h.el("startError").textContent, "配置非法");
  pending = h.el("startClear").onclick();
  h.requests[1].resolve({ total: 1 });
  await flush();
  h.requests[2].reject(Error("清除失败"));
  await pending;
  assert.equal(h.requests.length, 3);
  assert.equal(h.el("startDialog").open, true);
  assert.equal(h.el("startError").textContent, "清除失败");
  assert.equal(h.el("startClear").disabled, false);
  assert.equal(h.el("clear").disabled, false);
  pending = h.el("startClear").onclick();
  h.requests[3].resolve({ total: 1 });
  await flush();
  h.requests[4].resolve(cacheSummary);
  await flush();
  h.requests[5].resolve({ id: "retry" });
  await pending;
  assert.equal(h.el("startDialog").open, false);
});

test("设置页缓存锁防止启动和并行缓存修改，更新后恢复", async () => {
  const h = harness();
  const pending = h.run('updateCache($("clear"), "清空中…", { clear: true })');
  h.run("openStartDialog()");
  assert.equal(h.el("startDialog").open, false);
  assert.equal(h.el("start").disabled, true);
  await h.run('updateCache($("save"), "保存中…", { cap: 1 })');
  assert.equal(h.requests.length, 1);
  h.requests[0].resolve(cacheSummary);
  await pending;
  assert.equal(h.el("start").disabled, false);
  assert.equal(h.el("cap").disabled, false);
});
