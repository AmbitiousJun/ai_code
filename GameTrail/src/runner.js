process.env.PLAYWRIGHT_BROWSERS_PATH ||= "0";
// Playwright 1.48 defaults to old headless, which uses SwiftShader for WebGL on Windows.
if (process.platform === "win32") process.env.PLAYWRIGHT_CHROMIUM_USE_HEADLESS_NEW = "1";
const pw = require("playwright"),
  fs = require("node:fs"),
  path = require("node:path");
const { sleep, loadEntry } = require("./explore");
const {createNetworkObservation, webErrorDetails, transportErrorCode} = require("./network-observation");
const staticType = new Set(["script", "stylesheet", "image", "font", "media"]);
const assetExtension = /\.(?:js|mjs|css|json|wasm|bin|atlas|plist|zip|png|jpe?g|webp|avif|gif|svg|ktx2?|pvr|mp3|ogg|wav|m4a|mp4|webm|woff2?|ttf|otf)$/i;
const reusable = (req) =>
  staticType.has(req.resourceType()) || assetExtension.test(new URL(req.url()).pathname);
function frameUrl(req) {
  try {
    return req.frame().url();
  } catch {
    return undefined;
  }
}
// WebKit has no Playwright mute launch flag. Silence media playback and divert
// real-time Web Audio output while allowing the game's audio graph to keep running.
function muteWebKit() {
  const media = HTMLMediaElement.prototype;
  const muted = Object.getOwnPropertyDescriptor(media, "muted");
  Object.defineProperty(media, "muted", {
    ...muted,
    set() { muted.set.call(this, true); },
  });
  const play = media.play;
  media.play = function(...args) {
    muted.set.call(this, true);
    return play.apply(this, args);
  };
  function silenceMedia(event) {
    const element = event.target;
    if (element instanceof HTMLMediaElement && !muted.get.call(element))
      muted.set.call(element, true);
  }
  for (const event of ["loadstart", "play", "volumechange"])
    document.addEventListener(event, silenceMedia, true);

  if (typeof AudioNode === "undefined" || typeof AudioContext === "undefined") return;
  const originalConnect = AudioNode.prototype.connect;
  const sinks = new WeakMap();
  for (const method of ["connect", "disconnect"]) {
    const original = AudioNode.prototype[method];
    AudioNode.prototype[method] = function(...args) {
      const context = this.context;
      if (context instanceof AudioContext && args[0] === context.destination) {
        if (!sinks.has(context)) {
          const sink = context.createGain();
          sink.gain.value = 0;
          // Use the native connect to reach the actual audio output.
          originalConnect.call(sink, context.destination);
          sinks.set(context, sink);
        }
        const destination = args[0];
        args[0] = sinks.get(context);
        const result = original.apply(this, args);
        return result === args[0] ? destination : result;
      }
      return original.apply(this, args);
    };
  }
}
const {capturingMatchFrame} = require("./preview");
const {abortable, closeBrowser, closeBorrowedBrowser} = require("./browser-lifecycle");
const {installWebGLHealth,probeWebGLHealth}=require("./webgl-health");
async function runOne(row, cfg, cache, signal, emit, library, shot, onPreviewReady, manual, control) {
  const progress = {path:0};
  const initialPaths = library.length;
  let generation = 0;
  while (true) {
    signal.throwIfAborted();
    const recovery = new AbortController();
    const attempt = AbortSignal.any([signal, recovery.signal]);
    try {
      return await runAttempt(row, cfg, cache, attempt, emit, library, shot, onPreviewReady, manual, recovery, progress, control, ++generation);
    } catch (error) {
      // Cancellation must not hide a failure to stop the previous OS process.
      if (error.code === 'ENGINE_CLEANUP_FAILED') throw error;
      signal.throwIfAborted();
      if (!recovery.signal.aborted) throw error;
      if (manual?.isClosed?.()) return {clicks:0,frames:0,uniqueGET:0};
      const reason = recovery.signal.reason;
      if (!control?.recover) throw Error('缺少 Go 浏览器恢复控制器');
      const recoverySignal=control.closeSignal?AbortSignal.any([signal,control.closeSignal]):signal;
      const decision=await abortable(()=>control.recover({kind:'engine',reason:reason.message,code:reason.code,generation,phase:row.phase,engine:row.device.engine,closed:!!manual?.isClosed?.()},recoverySignal),recoverySignal);
      if (decision.closed || manual?.isClosed?.()) return {clicks:0,frames:0,uniqueGET:0};
      if (!decision.retry) throw Object.assign(Error(decision.message||reason.message),{code:decision.code||reason.code});
      if (row.phase === "discover") library.length = initialPaths;
    }
  }
}
async function runAttempt(row, cfg, cache, signal, emit, library, shot, onPreviewReady, manual, recovery, progress, control, generation) {
  const { device: d } = row;
  const observeGPU=process.platform==='win32' && d.engine==='webkit';
  const opts = { headless: true };
  if (d.engine === "chromium") {
    opts.args = ["--mute-audio"];
    if (!fs.existsSync(pw.chromium.executablePath())) opts.channel = "chrome";
  }
  const browserType = process.platform === "win32" && d.engine === "webkit"
    ? require("webkit-win").webkit : pw[d.engine];
  const borrowed=process.platform==='win32' && d.engine==='webkit' && control?.sharedWebKit;
  let server;
  if (!borrowed) server=await browserType.launchServer({...opts, host:"127.0.0.1", timeout:30000});
  let browser, monitor, closing = false;
  let killed;
  const stop = () => killed ??= Promise.resolve().then(() => borrowed ? closeBorrowedBrowser(browser,ctx) : server.kill()).catch(() => {});
  const wait = work => abortable(work, signal);
  const publish = emit;
  emit = event => { if (!closing && !signal.aborted) publish(event); };
  signal.addEventListener("abort", stop, { once: true });
  let audioGuard, ctx;
  let startupRecovery = process.platform === 'win32' && d.engine === 'webkit' && row.phase === 'replay';
  try {
    signal.throwIfAborted();
    let page, lastReply = Date.now(), probing = false;
    const recover = message => {
      if (!closing && !signal.aborted) recovery.abort(Object.assign(Error(message), {code:"ENGINE_RESTART"}));
    };
    const recoverStartupTransport = errorCode => {
      if (!startupRecovery
        || !['CURL_SEND_ERROR', 'CURL_SEND_FAIL_REWIND'].includes(errorCode) || closing || signal.aborted) return false;
      recover('WebKit 入口网络发送失败 · ' + errorCode);
      return true;
    };
    server?.once("close", () => recover("浏览器进程已退出"));
    if (!control?.probeMs || !control?.stallMs) throw Error("缺少 Go 浏览器观测参数");
    let endpoint;
    try {
      endpoint=borrowed ? (await control.acquireBrowser(signal)).endpoint : server.wsEndpoint();
      signal.throwIfAborted();
      lastReply=Date.now();
      monitor = setInterval(async () => {
        if (Date.now() - lastReply >= control.stallMs) return recover("浏览器连续 "+(control.stallMs/1000)+" 秒无响应");
        if (probing || !page || closing) return;
        probing = true;
        try {
          const healthy=await Promise.all(ctx.pages().flatMap(p => p.frames().map(f => f.evaluate(observeGPU?probeWebGLHealth:()=>true))));
          if (observeGPU && healthy.some(value=>value===false)) return recover("游戏 WebGL 图形上下文丢失或初始化已损坏");
          lastReply = Date.now();
        } catch { /* Navigation can replace a frame while probing. */ }
        finally { probing = false; }
      }, control.probeMs);

      browser = await wait(async()=>{
        const connected=await browserType.connect(endpoint,{timeout:30000});
        if(signal.aborted){await closeBorrowedBrowser(connected);signal.throwIfAborted();}
        return connected;
      });
    } catch(error) {
      signal.throwIfAborted();
      if(borrowed) recover('共享浏览器连接暂不可用');
      throw error;
    }
    browser.once("disconnected", () => recover("浏览器连接已断开"));
    signal.throwIfAborted();
    if (!borrowed && process.platform === "win32" && d.engine === "webkit") {
      const executable = path.resolve(__dirname, "../native/windows-webkit/audio-mute.exe");
      audioGuard = require("node:child_process").spawn(executable,
        [String(process.pid), path.dirname(browserType.executablePath())],
        { windowsHide: true, stdio: "ignore" });
      await wait(() => require("node:events").once(audioGuard, "spawn"));
      audioGuard.once("exit", (code) => {
        if (audioGuard && !signal.aborted)
          emit({ kind: "warning", message: "Windows 音频静音进程意外退出 · " + code });
      });
    }
    const { id, name, engine, defaultBrowserType, ...device } = d;
    const locale = row.vars.lang || d.locale || "en-US";
    ctx = await wait(() => browser.newContext({
      ...device,
      locale,
      serviceWorkers: "block",
    }));
    if (observeGPU) await wait(() => ctx.addInitScript(installWebGLHealth));
    if (engine === "webkit") await wait(() => ctx.addInitScript(muteWebKit));
    const observed = { quietMs: (cfg.quietSeconds ?? 1) * 1000, hasTouch: !!d.hasTouch, active: new Set(), paths: new Set(), lastGET: 0, frames: 0, entry: row.url },
      seen = new Set(),
      pending = new Set(),
      hits = new WeakSet();
    observed.startupRecovery = {
      get enabled() { return startupRecovery; },
      disable() { startupRecovery = false; },
    };
    if (cfg.explore && cfg.exploreMode === "source")
      await wait(() => ctx.addInitScript(require("./frame-functions").installFrameScanner));
    else if (cfg.explore && !manual) await wait(() => ctx.addInitScript(() => {
      const targets = new WeakSet();
      Object.defineProperty(window, "__gameTrailTargets", { value: targets });
      const register = EventTarget.prototype.addEventListener;
      EventTarget.prototype.addEventListener = function(type, listener, options) {
        if (listener && this instanceof Element && ["click", "pointerup", "touchend"].includes(type))
          targets.add(this);
        return register.call(this, type, listener, options);
      };
    }));
    page = await wait(() => ctx.newPage());
    observed.progress = progress;
    page.once("crash", () => recover("游戏页面崩溃"));
    page.once("close", () => recover("游戏页面意外关闭"));
    if (row.phase === "replay" || manual?.retryEntry)
      observed.entryRetry = async error => {
        if (recoverStartupTransport(transportErrorCode(error.message.split('\n')[0]))) signal.throwIfAborted();
        const recoverySignal=control.closeSignal?AbortSignal.any([signal,control.closeSignal]):signal;
        if (!control?.recover) throw Error('缺少 Go 浏览器恢复控制器');
        const decision=await abortable(()=>control.recover({kind:'entry',reason:'入口加载失败 · '+error.message.split('\n')[0],generation,phase:row.phase,engine,closed:!!manual?.isClosed?.()},recoverySignal),recoverySignal);
        if (decision.closed || manual?.isClosed?.()) throw control.closeSignal?.reason || Error('浏览器会话已关闭');
        if (!decision.retry) throw Object.assign(Error(decision.message||error.message),{code:decision.code||'ENGINE_RESTART'});
      };
    if (manual?.install) await wait(() => manual.install(ctx, page, signal));
    ctx.on("weberror", (e) => {
      let message = "无法读取脚本错误";
      try { message = e.error().message; } catch { /* Cross-origin diagnostics are best effort. */ }
      emit({ kind: "warning", message: "页面脚本 · " + message, ...webErrorDetails(e) });
    });
    const frames = (p) =>
      p.on("framenavigated", (f) => {
        if (f.parentFrame()) {
          observed.frames++;
          emit({ kind: "frame", url: f.url(), message: "子页面导航" });
        }
      });
    frames(page);
    ctx.on("page", frames);
    const track = (job) => {
      pending.add(job);
      job.catch(() => {}).finally(() => pending.delete(job));
    };
    await wait(() => ctx.route("**/*", async (route) => {
      try {
        const req = route.request();
        if (req.method() === "GET" && reusable(req)) {
          const url = req.url(), headers = await req.allHeaders();
          const cached = await cache.lookup(url, headers, engine);
          if (cached) {
            hits.add(req);
            await route.fulfill(cached);
            return;
          }
        }
        await route.continue();
      } catch (e) {
        hits.delete(route.request());
        emit({
          kind: "warning",
          message: "请求拦截回退 · " + e.message.split("\n")[0],
        });
        await route.continue().catch(() => {});
      }
    }));
    const network = createNetworkObservation({emit, onRequest: (r) => {
      if (r.method() === "GET") {
        seen.add(r.url());
        const url = new URL(r.url());
        const key = url.origin + url.pathname;
        if (!observed.paths.has(key)) {
          observed.paths.add(key);
          observed.active.add(r);
          observed.lastGET = Date.now();
        }
      }
    }, onFinished: (r) => {
      if (observed.active.delete(r)) observed.lastGET = Date.now();
    }, onFailed: (_request, details) => {
      recoverStartupTransport(details.errorCode);
    }});
    network.install(ctx);
    ctx.on("response", (r) => {
      const req = r.request(),
        url = r.url(),
        hit = hits.has(req),
        status = r.status();
      emit({
        ...network.response(r),
        kind: "response",
        method: req.method(),
        url,
        status,
        frame: frameUrl(req),
        source: hit ? "cache" : "network",
        message: hit ? "本地缓存" : "网络响应",
      });
      if (hit || req.method() !== "GET" || status !== 200 || !reusable(req)) return;
      const decision = (message) => emit({kind: "cacheDecision", method: "GET", url, message});
      track(
        (async () => {
          const requestHeaders = await req.allHeaders();
          const headers = await r.allHeaders();
          const {key,ttl,cap:limit,reason}=await cache.storePolicy(url,requestHeaders,engine,headers);
          if (reason) return decision('跳过缓存 · '+reason);
          let size = Number(headers["content-length"]);
          if (!Number.isFinite(size)) {
            if (await r.finished()) return decision("跳过缓存 · 下载未完成");
            size = (await req.sizes()).responseBodySize;
          }
          if (size > limit) return decision("跳过缓存 · 超出大小限制");
          const body = await r.body();
          if (!body.length || body.length > limit) return decision("跳过缓存 · 正文为空或超出大小限制");
          decision(await cache.put(key, headers, body, ttl) ? "已写入本地缓存" : "未写入 · 已有条目或容量已调整");
        })().catch(() => decision("未写入 · 读取响应正文或缓存操作失败")),
      );
    });
    if (onPreviewReady) {
      let pendingFrame;
      onPreviewReady(() => {
        const target = manual?.previewMain ? page : ctx.pages().at(-1);
        if (!target || target.isClosed() || signal.aborted || capturingMatchFrame(target)) return null;
        pendingFrame ||= target.screenshot({
          type: "jpeg", quality: 60, scale: "css", timeout: 1800,
        }).then(bytes => signal.aborted || closing ? null : bytes)
          .catch(() => null).finally(() => { pendingFrame = null; });
        return pendingFrame;
      });
    }
    await wait(() => loadEntry(page, observed, cfg.waitSeconds, signal));
    if (signal.aborted) throw Error("已取消");
    if (cfg.explore) {
      for (const frame of page.frames()) {
        // Reveal explicitly lazy frames while preserving the game's initial viewport.
        const lazy = frame.locator("iframe[loading=lazy]");
        for (const item of (await wait(() => lazy.all().catch(() => []))).slice(0, 8)) {
          await wait(() => item.scrollIntoViewIfNeeded({ timeout: 600 }).catch(() => {}));
        }
        if (await wait(() => lazy.count().catch(() => 0)))
          await wait(() => frame.evaluate(() => window.scrollTo(0, 0)).catch(() => {}));
      }
    }
    let clicks = 0;
    try {
      if (manual) await wait(() => manual.interact(page, observed, signal));

    } finally {
      // A step timeout can precede the watchdog. Verify renderer liveness before committing it.
      if (!signal.aborted) await wait(() => Promise.all(ctx.pages().flatMap(p =>
        p.frames().map(f => f.evaluate(() => 1).catch(() => {})))));
    }
    if (!signal.aborted)
      await wait(() => page.screenshot({ path: shot, timeout: 4000 }).catch(() => {}));
    await wait(() => Promise.race([Promise.allSettled([...pending]), sleep(1500)]));
    signal.throwIfAborted();
    return { clicks, frames: observed.frames, uniqueGET: seen.size };
  } finally {
    startupRecovery = false;
    closing = true;
    clearInterval(monitor);
    try {
      if (borrowed) await closeBorrowedBrowser(browser,ctx);
      else await closeBrowser(server, browser, ctx, stop, signal.aborted);
    } finally {
      signal.removeEventListener("abort", stop);
      audioGuard?.kill();
      audioGuard = null;
    }
  }
}
module.exports = { runOne };
