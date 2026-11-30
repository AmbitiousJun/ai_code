const { randomUUID } = require("node:crypto");
const { setTimeout: delay } = require("node:timers/promises");
const { locatePixels, scanPixels, gameArea } = require("./pixel-button");
const { defaults } = require("./browser-config");

function address(url, lang) {
  const u = new URL(url);
  const parts = u.pathname.split("/").map(p => lang && p === encodeURIComponent(lang) ? "{lang}" : p);
  return u.origin + parts.join("/");
}
function frameKey(frame, lang) {
  if (frame.name()) return { name: frame.name() };
  return { path: address(frame.url(), lang) };
}
function sameKey(frame, key, lang) {
  // A newly attached frame can have an empty URL until its first navigation commits.
  if (key.name) return frame.name() === key.name;
  return !frame.name() && !!frame.url() && address(frame.url(), lang) === key.path;
}
function routeOf(frame, lang) {
  const route = [];
  while (frame.parentFrame()) {
    const key = frameKey(frame, lang);
    const parent = frame.parentFrame();
    if (parent.childFrames().filter(f => sameKey(f, key, lang)).length !== 1)
      throw Error("子页面无法唯一定位");
    route.unshift(key);
    frame = parent;
  }
  return route;
}
function resolveFrame(page, route, lang) {
  let frame = page.mainFrame();
  for (const key of route) {
    const matches = frame.childFrames().filter(f => sameKey(f, key, lang));
    if (matches.length !== 1) return;
    frame = matches[0];
  }
  return frame;
}
function watchFrames(page, lang, callback) {
  const listener = f => {
    if (f.parentFrame() && /^https?:/.test(f.url())) {
      callback(address(f.url(), lang));
    }
  };
  page.on("framenavigated", listener);
  return () => page.off("framenavigated", listener);
}
function pixelFailure(message,scan,template,shot,emit) {
  if (scan?.best) {
    const p = scan.best;
    message += " · 最佳采样候选 " + (100*(1-p.score/255)).toFixed(1)+"%，倍率 "+(p.w/template.width).toFixed(2);
  }
  if (shot && scan) {
    const fs = require("node:fs"), path = require("node:path");
    const file = "match-"+randomUUID()+".svg";
    const {image,hits,best} = scan;
    const marks = (hits.length ? hits : best ? [best] : []).map(p => {
      const x = p.x-p.w/2, y = p.y-p.h/2;
      const label = (100*(1-p.score/255)).toFixed(1)+"% / "+(p.w/template.width).toFixed(2)+"x";
      return '<rect x="'+x+'" y="'+y+'" width="'+p.w+'" height="'+p.h+'" fill="none" stroke="#ffbf00" stroke-width="3"/><text x="'+Math.min(x,image.width-85)+'" y="'+Math.max(16,y-3)+'" fill="white" stroke="black" paint-order="stroke" stroke-width="3">'+label+'</text>';
    });
    const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="'+image.width+'" height="'+image.height+'"><image width="100%" height="100%" href="data:image/jpeg;base64,'+image.bytes.toString("base64")+'"/>'+marks.join("")+'</svg>';
    fs.writeFileSync(path.join(path.dirname(shot),file),svg);
    emit({kind:"action",message,diagnostic:file});
  }
  return Error(message);
}
async function rememberCanvas(page,template,lang) {
  for (const frame of page.frames()) {
    const canvases = frame.locator("canvas");
    for (let index=0; index<await canvases.count(); index++) {
      const box = await gameArea(canvases.nth(index)).catch(()=>null);
      if (!box || template.left < box.x || template.top < box.y ||
          template.left+template.width > box.x+box.width || template.top+template.height > box.y+box.height) continue;
      try { template.game = {route:routeOf(frame,lang),index,width:box.width,height:box.height}; } catch {}
      return;
    }
  }
}
function pixelThreshold(initial, elapsedMs) {
  const intervals = Math.floor(elapsedMs / 10000);
  let minimum = initial;
  for (let i = 0; i < intervals && minimum > 1; i++) {
    const drop = Math.min(3, 1 + Math.floor(i / 2));
    minimum = Math.max(1, minimum - drop);
  }
  return minimum;
}
async function replay(page, path, signal, emit, observed, lang, cfg = defaults, shot) {
  const seen = new Set();
  const stop = watchFrames(page, lang, url => seen.add(url));
  try {
    for (const [i, step] of path.steps.entries()) {
      const started = Date.now();
      const initialThreshold = cfg.pixelSimilarity ?? defaults.pixelSimilarity;
      let threshold = initialThreshold, previousCount;
      const until = started + (step.pixels ? cfg.pixelTimeout ?? defaults.pixelTimeout : 15) * 1000;
      const scanSignal = step.pixels && AbortSignal.any([signal, AbortSignal.timeout(until - started)]);
      let retriedMask = false, ok = false, lastScan, maxCount = 0;
      observed.paths.clear();
      while (!ok && Date.now() < until) {
        signal.throwIfAborted();
        if (step.pixels) {
          const timeout = Math.max(1, Math.min(3000, until - Date.now()));
          const minimum = pixelThreshold(initialThreshold, Date.now() - started);
          const game = step.pixels.game;
          const frame = game && resolveFrame(page,game.route,lang);
          const canvas = frame?.locator("canvas").nth(game.index);
          const box = canvas && await gameArea(canvas).catch(()=>null);
          const scale = box ? [box.width/game.width,box.height/game.height] : [];
          const scan = await scanPixels(page, step.pixels, minimum, timeout, scale, scanSignal)
            .catch(err => { if (err.name !== "TimeoutError") throw err; });
          signal.throwIfAborted();
          const hits = scan?.hits;
          if (scan?.interrupted) { lastScan ||= scan; break; }
          if (scan) { lastScan = scan; maxCount = Math.max(maxCount,hits.length); }
          if (Date.now() >= until) break;
          if (hits) {
            if (minimum < threshold) {
              emit({kind:"action", message:"第 " + (i+1) + " 步截图最低相似度降至 " + minimum + "%"});
              if (previousCount === 0 && hits.length > 2)
                throw pixelFailure("第 " + (i+1) + " 步降低相似度后从 0 个变为至少 3 个目标，跳过路径 · " + step.name,lastScan,step.pixels,shot,emit);
            }
            threshold = minimum;
            previousCount = hits.length;
          }
          if (hits?.length === 1) {
            const point = hits[0];
            const watch = observed.hasTouch && frame && await frame.evaluate(index =>
              window.__gtManual?.watchPixelTouch(index), game.index).catch(() => false);
            let received;
            try {
              await clickPoint(page, point, observed.hasTouch);
            } finally {
              if (watch) received = await frame.evaluate(() => window.__gtManual?.finishPixelTouch()).catch(() => null);
            }
            const similarity = (100 * (1 - point.score / 255)).toFixed(1);
            const detail = " · " + (observed.hasTouch ? "触摸" : "鼠标") + " (" + point.x + ", " + point.y +
              ") · 匹配框 " + point.w + "×" + point.h + (received?.summary ? " · " + received.summary : "");
            if (received?.maskOnly) {
              const reason = "第 " + (i+1) + " 步触摸被 ScrollForMask 遮罩接收" + detail;
              if (retriedMask) throw pixelFailure(reason + " · 重试后仍被拦截，跳过路径",scan,step.pixels,shot,emit);
              retriedMask = true;
              emit({kind:"action",message:reason + " · 重新匹配本步"});
            } else {
              ok = true;
              emit({kind:"action",message:"已匹配像素图并点击 · " + step.name + " · 相似度 " + similarity + "%" + detail});
            }
          }
        } else {
          const frame = resolveFrame(page, step.route, lang);
          if (frame) {
            const result = await frame.evaluate(s => window.__gtManual?.invoke(s,true), step);
            if (result && step.kind === "CocosTouch") {
              const canvas = frame.locator("canvas").nth(result.index);
              const options = {position:{x:result.x,y:result.y},timeout:Math.max(1,Math.min(500,until-Date.now()))};
              let timedOut = false, receipt;
              try {
                if (observed.hasTouch) await canvas.tap(options);
                else await canvas.click(options);
              } catch (err) {
                if (err.name !== "TimeoutError") throw err;
                timedOut = true;
              } finally {
                receipt = await frame.evaluate(() => window.__gtManual?.finishTouchReplay()).catch(()=>null);
              }
              ok = receipt?.ended || (!timedOut && (!receipt || receipt.started));
              if (timedOut && receipt?.started && !receipt.ended)
                throw Error("第 " + (i+1) + " 步目标节点仅收到按下事件 · " + step.name);
              if (ok && receipt?.ended)
                emit({kind:"action",message:"目标节点已收到释放事件 · " + step.name +
                  (timedOut ? " · 浏览器点击等待超时" : "")});
            } else ok = !!result;
          }
        }
        if (!ok) await delay(Math.max(0, Math.min(200, until - Date.now())), undefined, { signal });
      }
      if (!ok && step.pixels) throw pixelFailure("第 "+(i+1)+" 步等待唯一截图匹配超时 · "+step.name+" · "+(!lastScan ? "未取得截图" : lastScan.interrupted ? "取得截图，扫描未在时限内完成" : maxCount>=2 ? "曾出现多个候选，最多 "+maxCount+" 个" : maxCount===1 ? "到时才找到目标" : "始终未找到达标目标"),lastScan,step.pixels,shot,emit);
      if (!ok) throw Error("第 " + (i + 1) + (step.pixels ? " 步等待唯一截图匹配超时 · " : " 步无法定位 · ") + step.name);
      emit({ kind: "action", message: "已调用第 " + (i + 1) + " 步 · " + step.name });
      const next = path.steps[i + 1];
      if (next && (next.pixels || next.kind === "CocosBinding" || next.kind === "DOMAction")) continue;
      const start = Date.now();
      while (observed.active.size || Date.now() - Math.max(start, observed.lastGET) < observed.quietMs) {
        if (Date.now() - start > 45000) throw Error("第 " + (i + 1) + " 步等待 GET 超时");
        await delay(100, undefined, { signal });
      }
    }
    const until = Date.now() + 12000;
    for (const url of path.frames) {
      while (!seen.has(url) && Date.now() < until) await delay(150, undefined, { signal });
      if (!seen.has(url)) throw Error("未重现录制中的子页面 · " + url);
    }
  } finally { stop(); }
}

// Only the current prompt accepts commands. A reload or delayed second click
// cannot submit an old decision to a different game or recording.
async function clickPoint(page, point, touch) {
  if (touch) await page.touchscreen.tap(point.x, point.y);
  else await page.mouse.click(point.x, point.y);
}

module.exports = {replay,pixelThreshold,routeOf,watchFrames,rememberCanvas,clickPoint};
