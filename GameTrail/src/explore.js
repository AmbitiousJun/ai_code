const { scanCanvas } = require("./ocr");

// Compare 8 CSS-pixel tiles in the visible canvas, including feedback away from the label.
async function observeCanvas(c, signal) {
  const page = c.frame.page();
  const canvas = c.frame.locator("canvas:visible").nth(Number(c.anchor));
  const box = await canvas.boundingBox({ timeout: 2000 });
  if (!box) throw Error("画布已移出画面");
  const viewport = page.viewportSize();
  const x = Math.max(0, Math.floor(box.x)), y = Math.max(0, Math.floor(box.y));
  const width = Math.min(viewport.width, Math.ceil(box.x + box.width)) - x;
  const height = Math.min(viewport.height, Math.ceil(box.y + box.height)) - y;
  if (width <= 0 || height <= 0) throw Error("画布已移出画面");
  const clip = { x, y, width, height };
  const columns = Math.ceil(width / 8), rows = Math.ceil(height / 8);
  async function capture() {
    signal.throwIfAborted();
    const bytes = await page.screenshot({ clip, scale: "css", timeout: 3000 });
    if (process.env.GAMETRAIL_PIXELS_URL) {
      const response = await fetch(process.env.GAMETRAIL_PIXELS_URL, {method:'POST',headers:{'content-type':'application/json'},signal,
        body:JSON.stringify({operation:'tiles',bytes:bytes.toString('base64'),width,height})});
      if (!response.ok) throw Error(await response.text());
      return Uint8Array.from(await response.json());
    }
    if (!process.env.NODE_TEST_CONTEXT && process.env.GAMETRAIL_REFERENCE_PIXELS !== "1") throw Error("缺少 Go 截图处理服务");
    return require('../test/reference/canvas-tiles').tiles(bytes,width,height);
  }
  const baseline = await capture();
  const moving = new Uint8Array(columns * rows);
  function differs(a, b, k, tolerance) {
    return Math.abs(a[k] - b[k]) > tolerance || Math.abs(a[k+1] - b[k+1]) > tolerance ||
      Math.abs(a[k+2] - b[k+2]) > tolerance;
  }
  function learn(sample) {
    for (let k = 0; k < sample.length; k += 3) {
      if (differs(baseline, sample, k, 10)) moving[k / 3] = 1;
    }
  }
  // A shared no-input window lets slower slides advance before evaluating siblings.
  for (const delay of [350, 650, 1000, 1400, 1800]) {
    await page.waitForTimeout(delay);
    learn(await capture());
  }
  return {
    async beforeClick() {
      const before = await capture();
      learn(before);
      return async () => {
        const first = await capture();
        await page.waitForTimeout(300);
        const last = await capture();
        const adjacent = new Uint8Array(moving.length);
        for (let i = 0; i < moving.length; i++) {
          const k = i * 3;
          if (moving[i] || !differs(before, first, k, 18) || !differs(before, last, k, 18) ||
              differs(first, last, k, 12)) continue;
          adjacent[i] = 1;
          if ((i % columns && adjacent[i - 1]) || adjacent[i - columns]) return true;
        }
        // New motion seen on a rejected trial is noise for subsequent siblings too.
        learn(first); learn(last);
        return false;
      };
    }
  };
}

// Runs inside each frame. Keep a structural address for translated and unnamed buttons.
function candidates() {
  function address(el) {
    if (el.id) return "#" + CSS.escape(el.id);
    const parent = el.parentElement;
    if (!parent) return el.localName;
    return address(parent) + ">" + el.localName + ":nth-child(" +
      (Array.prototype.indexOf.call(parent.children, el) + 1) + ")";
  }
  const ids = window.__gameTrailControlIds ||= { nodes: new WeakMap(), next: 0 };
  function nodeId(node) {
    if (!ids.nodes.has(node)) ids.nodes.set(node, ++ids.next);
    return ids.nodes.get(node);
  }
  const result = [];
  for (const el of document.querySelectorAll("*")) {
    if (el.matches(":disabled,[aria-disabled=true],canvas,iframe")) continue;
    const semantic = el.matches("button,a[href],[role=button],[role=link],[role=menuitem],[role=tab],summary,input:is([type=button],[type=submit],[type=image],[type=checkbox],[type=radio]),[onclick]") || typeof el.onclick === "function" || window.__gameTrailTargets?.has(el);
    if (!semantic && !(getComputedStyle(el).cursor === "pointer" &&
        (!el.parentElement || getComputedStyle(el.parentElement).cursor !== "pointer"))) continue;
    const r = el.getBoundingClientRect(), x = r.x + r.width / 2, y = r.y + r.height / 2;
    if (!r.width || !r.height || !el.contains(document.elementFromPoint(x, y))) continue;
    const anchor = address(el);
    const name = el.getAttribute("aria-label") || el.innerText || el.title || el.value || el.id || anchor;
    result.push({ name: String(name).trim().slice(0, 120), kind: "DOM", nodeId: nodeId(el), anchor, x, y });
  }
  const cc = window.cc,
    canvas = document.querySelector("#GameCanvas,canvas");
  const scene = cc?.director?.getScene?.();
  if (scene && canvas && cc.view && !cc.view._isRotated) {
    const r = canvas.getBoundingClientRect(),
      vp = cc.view.getViewportRect?.();
    const stack = [scene];
    let count = 0;
    while (stack.length && count++ < 15000) {
      const n = stack.pop();
      if (!n.activeInHierarchy || n.opacity === 0) continue;
      for (const child of n.children || []) stack.push(child);
      const b = n.getComponent?.(cc.Button || "cc.Button");
      if (!b?.interactable || b.enabled === false) continue;
      const name = [
        n.name,
        ...(n.children || []).map((c) => c.getComponent?.("cc.Label")?.string),
      ].find(Boolean) || "Button";
      if (!name || !vp || !canvas.width || !canvas.height) continue;
      const box = n.getBoundingBoxToWorld?.();
      if (!box) continue;
      let p = cc.v2(box.x + box.width / 2, box.y + box.height / 2);
      const camera = cc.Camera?.findCamera?.(n);
      if (camera?.getWorldToScreenPoint) p = camera.getWorldToScreenPoint(p);
      const x =
        r.x + ((p.x * cc.view.getScaleX() + vp.x) * r.width) / canvas.width;
      const y =
        r.bottom -
        ((p.y * cc.view.getScaleY() + vp.y) * r.height) / canvas.height;
      if (document.elementFromPoint(x, y) === canvas) {
          let node = n;
          const route = [];
          while (node.parent) {
            route.unshift(node.parent.children.indexOf(node));
            node = node.parent;
          }
          result.push({ name, kind: "Cocos", nodeId: nodeId(n), anchor: route.join("/"), x, y });
        }
    }
  }
  return { controls: result, documentId: performance.timeOrigin };
}
const sleep = (ms) => new Promise((res) => setTimeout(res, ms));
function frameRoute(frame) {
  const route = [];
  while (frame.parentFrame()) {
    const parent = frame.parentFrame();
    route.unshift(parent.childFrames().indexOf(frame));
    frame = parent;
  }
  return route.join("/");
}
async function scan(ctx, signal) {
  const all = [];
  for (const [tab, page] of ctx.pages().entries()) {
    for (const frame of page.frames()) {
      signal.throwIfAborted();
      const { controls, documentId } = await frame.evaluate(candidates).catch(() => ({ controls: [] }));
      const words = await scanCanvas(frame, signal).catch(() => []);
      for (const c of [...controls, ...words]) {
        if (c.kind === "Icon" && controls.some(item => Math.hypot(item.x-c.x,item.y-c.y) < 10)) continue;
        if (c.kind === "OCR" && all.some(item => item.frame === frame &&
          Math.hypot(item.x - c.x, item.y - c.y) < 4)) continue;
        all.push({ ...c, frame, documentId, route: frameRoute(frame), tab });
      }
    }
  }
  return all;
}
function stepOf({ frame, documentId, nodeId, ...step }) { return step; }
function matchesIcon(a, b, radius) {
  if (Math.hypot(a.rx-b.rx, a.ry-b.ry) > radius) return false;
  let differences = 0;
  for (let i = 0; i < a.shape.length; i++) if (a.shape[i] !== b.shape[i]) differences++;
  return differences <= 5;
}
async function click(c) {
  const handle = await c.frame.evaluateHandle(({ x, y }) => document.elementFromPoint(x, y), { x: c.x, y: c.y });
  try {
    const el = handle.asElement();
    if (!el) throw Error("入口已移出画面");
    const position = await el.evaluate((node, { x, y }) => {
      const rect = node.getBoundingClientRect();
      return { x: x - rect.left - node.clientLeft, y: y - rect.top - node.clientTop };
    }, { x: c.x, y: c.y });
    await el.click({ position, timeout: 2500 });
  } finally { await handle.dispose(); }
}

// A slow parser-blocking script can postpone DOMContentLoaded indefinitely.
async function loadEntry(page, observed, seconds, signal) {
  signal.throwIfAborted();
  while (true) {
    try {
      await loadOnce(page, observed, seconds, signal);
      return;
    } catch (error) {
      signal.throwIfAborted();
      if (error.code === 'PAGE_WAIT_TIMEOUT' || !observed.entryRetry || page.isClosed()) throw error;
      await observed.entryRetry(error);
    }
  }
}
async function loadOnce(page, observed, seconds, signal) {
  const start = Date.now();
  const budget = seconds * 1000;
  const deadline = start + budget;
  observed.paths.clear();
  observed.active.clear();
  observed.entryStartedAt = start;
  const timeout = () => Object.assign(Error(`页面等待超时（上限 ${seconds} 秒）`), {code:'PAGE_WAIT_TIMEOUT'});
  let response;
  try { response = await page.goto(observed.entry, {waitUntil:"commit", timeout:Math.min(45000, budget)}); }
  catch (error) { if (error.name === 'TimeoutError') throw timeout(); throw error; }
  if (!response || !response.ok())
    throw Error("入口 HTTP " + (response?.status() || "无响应"));
  while (true) {
    signal.throwIfAborted();
    const now = Date.now();
    const quietAt = Math.max(start, observed.lastGET) + observed.quietMs;
    if (!observed.active.size && now >= quietAt) return;
    if (now >= deadline) throw timeout();
    await page.waitForTimeout(Math.min(100, deadline - now));
  }
}
module.exports = { sleep, loadEntry, scan, click, observeCanvas, frameRoute, stepOf, matchesIcon };
