const $ = (id) => document.getElementById(id);
const create = (tag, text) => {
  const el = document.createElement(tag);
  if (text !== undefined) el.textContent = text;
  return el;
};
function resourceLink(url) {
  if (!/^https?:\/\//i.test(url)) return document.createTextNode(url || "");
  const link = create("a", url);
  link.href = url;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  return link;
}
async function api(route, data) {
  const r = await fetch(
    route,
    data === undefined
      ? {}
      : {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(data),
        },
  );
  const j = await r.json();
  if (!r.ok) throw Error(j.error);
  return j;
}
let presets,
  seq = 0,
  currentId = "",
  recent = [],
  lastStatus = "",
  estimateId = 0;
let latestJob = null;
let stoppingId = "";
let concurrencyBusy = false;
let concurrencyDirty = false;
let concurrencyRevision = 0;
let startBusy = false;
let startRevision = 0;
let pendingStartId = "";
function positiveInteger(value) {
  const n = Number(value);
  return String(value).trim() !== "" && Number.isSafeInteger(n) && n > 0;
}
function isStopping(job = latestJob) {
  return job?.status === "running" && (job.stopping || stoppingId === job.id);
}
function renderStop(job) {
  const stopping = isStopping(job);
  $("start").hidden = job?.status === "running";
  $("stop").hidden = !$("start").hidden;
  $("stop").disabled = job?.status !== "running" || stopping;
  $("stop").setAttribute("aria-busy", String(!!stopping));
  $("stop").querySelector(".button-spinner").hidden = !stopping;
  $("stopLabel").textContent = stopping ? "正在停止…" : "停止";
  $("start").disabled = startBusy || !!pendingStartId || cacheBusy || job?.status === "running";
}
async function stopJob() {
  const job = latestJob;
  if (!job || job.status !== "running" || isStopping(job)) return;
  stoppingId = job.id;
  renderStop(job);
  renderConcurrency(job);
  try {
    await api("/api/stop", {});
  } catch (e) {
    if (latestJob?.id !== job.id) return;
    stoppingId = "";
    renderStop(latestJob);
    renderConcurrency(latestJob);
    show(e);
  }
}
function renderConcurrency(job, syncTarget = true) {
  const input = $("liveConcurrency");
  const target = job?.replayConcurrency;
  const active = job?.activeInstances ?? job?.instances?.length ?? 0;
  $("concurrencyState").textContent = "运行 " + active + " / 目标 " + (target ?? "—");
  $("concurrencyHint").textContent = active > target
    ? "正在降低并发，等待当前环境结束后生效。"
    : "任务运行时可调整；减少后等待当前环境结束。";
  if (syncTarget && !concurrencyBusy && !concurrencyDirty && document.activeElement !== input)
    input.value = target ?? "";
  const enabled = job?.status === "running" && !isStopping(job) && !concurrencyBusy;
  input.disabled = !enabled;
  $("concurrencyMinus").disabled = !enabled || !positiveInteger(input.value) || Number(input.value) <= 1;
  $("concurrencyPlus").disabled = !enabled || !positiveInteger(input.value) || Number(input.value) >= Number.MAX_SAFE_INTEGER;
  $("concurrencyApply").disabled = !enabled;
  $("concurrencyApply").setAttribute("aria-busy", String(concurrencyBusy));
  $("concurrencyApply").textContent = concurrencyBusy ? "应用中…" : "应用";
}
async function applyConcurrency(event) {
  event?.preventDefault();
  const job = latestJob;
  if (!job || job.status !== "running" || isStopping(job) || concurrencyBusy) return;
  const input = $("liveConcurrency");
  if (!positiveInteger(input.value) || !input.validity.valid) {
    $("concurrencyError").hidden = false;
    $("concurrencyError").textContent = "并发实例数必须为安全范围内的正整数";
    input.setAttribute("aria-invalid", "true");
    input.focus();
    return;
  }
  const revision = ++concurrencyRevision;
  const value = Number(input.value);
  concurrencyBusy = true;
  $("concurrencyError").hidden = true;
  input.removeAttribute("aria-invalid");
  renderConcurrency(job);
  try {
    const result = await api("/api/concurrency", { jobId: job.id, replayConcurrency: value });
    if (latestJob?.id !== job.id || revision !== concurrencyRevision) return;
    latestJob.replayConcurrency = result.replayConcurrency;
    concurrencyDirty = false;
    input.value = result.replayConcurrency;
  } catch (e) {
    if (latestJob?.id !== job.id || revision !== concurrencyRevision) return;
    $("concurrencyError").hidden = false;
    $("concurrencyError").textContent = e.message;
  } finally {
    if (revision === concurrencyRevision) {
      concurrencyBusy = false;
      // Invalidate state requests started before the acknowledged adjustment.
      concurrencyRevision++;
      renderConcurrency(latestJob);
    }
  }
}
function renderJobControls(job, syncTarget = true, syncStart = true) {
  if (syncStart && pendingStartId && job?.id === pendingStartId) pendingStartId = "";
  const changed = latestJob?.id !== job?.id;
  if (changed) {
    stoppingId = "";
    concurrencyRevision++;
    concurrencyBusy = concurrencyDirty = false;
    $("concurrencyError").hidden = true;
    $("liveConcurrency").removeAttribute("aria-invalid");
    $("liveConcurrency").value = job?.replayConcurrency ?? "";
  }
  if (job?.status !== "running") stoppingId = "";
  if (job?.stopping && job.status === "running") stoppingId = job.id;
  // A poll already in flight must not overwrite a just-applied target.
  if (!changed && !syncTarget && latestJob && job)
    job.replayConcurrency = latestJob.replayConcurrency;
  latestJob = job;
  renderStop(job);
  renderConcurrency(job, syncTarget || changed);
}
function devices(selected) {
  $("devices").replaceChildren();
  for (const d of [...presets, ...JSON.parse($("custom").value || "[]")]) {
    const l = create("label"),
      box = create("input");
    box.type = "checkbox";
    box.value = d.id;
    box.checked = selected.includes(d.id);
    l.append(box, d.name);
    $("devices").append(l);
  }
}
function selected() {
  return [...$("devices").querySelectorAll(":checked")].map((x) => x.value);
}
function replayConcurrency() {
  const input = $("replayConcurrency");
  if (!input.validity.valid || (input.value !== "" && !positiveInteger(input.value)))
    throw Error("并发实例数必须为安全范围内的正整数");
  return input.value === "" ? null : input.valueAsNumber;
}
function config() {
  const variables = Object.create(null);
  const variableOrder = [];
  for (const line of $("variables")
    .value.split("\n")
    .filter((x) => x.trim())) {
    const eq = line.indexOf("=");
    if (eq < 1) throw Error("变量格式示例：gameId=demo-a,demo-b");
    const key = line.slice(0, eq).trim();
    if (!Object.hasOwn(variables, key)) variableOrder.push(key);
    variables[key] = line
      .slice(eq + 1)
      .split(/[,，]/)
      .map((x) => x.trim())
      .filter(Boolean);
  }
  return {
    template: $("template").value.trim(),
    variables,
    variableOrder,
    primaryVariable: $("primaryVariable").value.trim(),
    selected: selected(),
    replayConcurrency: replayConcurrency(),
    custom: JSON.parse($("custom").value || "[]"),
    explore: $("explore").checked,
    exploreMode: $("exploreMode").value,
    ...Object.fromEntries(
      [
        "waitSeconds",
        "quietSeconds",
        "pixelTimeout",
        "pixelSimilarity",
        "actions",
      ].map((k) => [k, Number($(k).value)]),
    ),
  };
}
let startConfig = null;
function openStartDialog(event) {
  event?.preventDefault();
  if (startBusy || pendingStartId || cacheBusy || latestJob?.status === "running" || $("startDialog").open) return;
  try {
    startConfig = config();
    $("err").textContent = "";
    $("startError").hidden = true;
    renderStartDialog();
    $("startDialog").showModal();
    $("startCancel").focus();
  } catch (e) { show(e); }
}
function renderStartDialog(activeButton, label) {
  for (const id of ["startClose", "startCancel", "startDirect", "startClear"]) {
    const button = $(id);
    button.disabled = startBusy || (["startDirect", "startClear"].includes(id) && (cacheBusy || !!pendingStartId || latestJob?.status === "running"));
    button.removeAttribute("aria-busy");
  }
  $("startDirect").textContent = "直接运行";
  $("startClear").textContent = "清除缓存并运行";
  if (activeButton) {
    activeButton.textContent = label;
    activeButton.setAttribute("aria-busy", "true");
  }
}
async function confirmStart(clearCache) {
  if (startBusy || pendingStartId || cacheBusy || !startConfig || latestJob?.status === "running") return;
  const snapshot = startConfig;
  const button = $(clearCache ? "startClear" : "startDirect");
  startBusy = true;
  renderStop(latestJob);
  renderCacheControls();
  renderStartDialog(button, "正在校验…");
  $("startError").hidden = true;
  let started = false;
  try {
    await api("/api/plan", snapshot);
    if (clearCache) {
      renderStartDialog(button, "正在清除缓存…");
      await mutateCache({ clear: true }, true);
    }
    renderStartDialog(button, "正在启动…");
    const result = await api("/api/start", snapshot);
    pendingStartId = result.id;
    startRevision++;
    seq = 0;
    recent = [];
    lastStatus = "";
    started = true;
  } catch (e) {
    $("startError").textContent = e.message;
    $("startError").hidden = false;
  } finally {
    startBusy = false;
    renderStartDialog();
    renderStop(latestJob);
    renderCacheControls();
    if (started) $("startDialog").close();
    else button.focus();
  }
}
function setupStartDialog() {
  const dialog = $("startDialog");
  const cancel = () => { if (!startBusy) dialog.close(); };
  $("startCancel").onclick = $("startClose").onclick = cancel;
  $("startDirect").onclick = () => confirmStart(false);
  $("startClear").onclick = () => confirmStart(true);
  dialog.addEventListener("cancel", event => { event.preventDefault(); cancel(); });
  const outside = event => {
    const r = dialog.getBoundingClientRect();
    return event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom;
  };
  let backdropDown = false;
  dialog.addEventListener("pointerdown", event => { backdropDown = event.target === dialog && outside(event); });
  dialog.addEventListener("click", event => {
    if (backdropDown && event.target === dialog && outside(event)) cancel();
    backdropDown = false;
  });
  dialog.addEventListener("keydown", event => {
    if (event.key !== "Tab") return;
    const buttons = [...dialog.querySelectorAll("button:not(:disabled)")];
    if (!buttons.length) { event.preventDefault(); return; }
    if (event.shiftKey && document.activeElement === buttons[0]) { event.preventDefault(); buttons.at(-1).focus(); }
    if (!event.shiftKey && document.activeElement === buttons.at(-1)) { event.preventDefault(); buttons[0].focus(); }
  });
  dialog.addEventListener("close", () => {
    startConfig = null;
    if (!$("start").disabled) $("start").focus({ preventScroll: true });
    else document.querySelector(".view:not([hidden]) h1")?.focus({ preventScroll: true });
  });
}
async function estimate() {
  const n = ++estimateId;
  refreshConfigFields();
  try {
    const settings = config();
    const plan = await api("/api/plan", settings);
    if (n === estimateId) renderPlan(settings, plan);
  } catch (e) {
    if (n === estimateId) renderPlan(null, null, e.message);
  }
}
function color(e) {
  if (e.kind === "failed" || e.status >= 400) return "bad";
  if (e.kind === "warning" || e.status >= 300) return "warn";
  return e.status === 200 ? "good" : "info";
}
const beijingTime = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  hourCycle: "h23",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
});
function render() {
  const f = $("filter").value,
    fragment = document.createDocumentFragment();
  for (const e of recent
    .filter(
      (e) =>
        !f ||
        e.kind === f ||
        e.source === f ||
        (f === "bad" && ["warn", "bad"].includes(color(e))),
    )
    .slice(-250)
    .reverse()) {
    const tr = create("tr"),
      s = create(
        "td",
        e.status ||
          {
            action: "探索",
            warning: "提示",
            frame: "iframe",
            run: "环境",
            failed: "失败",
            request: "发送",
            requestFinished: "完成",
            cacheDecision: "缓存",
          }[e.kind] ||
          e.kind,
      );
    s.className = color(e);
    tr.append(
      create("td", beijingTime.format(new Date(e.time))),
      s,
      create("td", (e.run != null ? "#" + e.run + " " : "") + (e.method || "") + " "),
    );
    tr.lastElementChild.append(resourceLink(e.url), " " + (e.message || ""));
    if (e.diagnostic) {
      const a = create("a", " 查看诊断图");
      a.href = "/reports/" + currentId + "/" + e.diagnostic;
      a.target = "_blank";
      tr.lastElementChild.append(a);
    }
    fragment.append(tr);
  }
  const empty = $("eventsEmpty");
  empty.hidden = fragment.childNodes.length > 0;
  empty.querySelector("p").textContent = recent.length
    ? "当前筛选下没有事件，可切换筛选查看。"
    : "启动任务后，请求与探索事件会显示在这里。";
  $("events").replaceChildren(fragment);
}
let viewedReport = "";
async function report(id) {
  await reportBrowser.open(id);
}
function reportBoxes() {
  return [...$("history").querySelectorAll("input:checked")];
}
function updateSelection() {
  const count = reportBoxes().length;
  const total = $("history").querySelectorAll("input").length;
  $("selectAll").checked = count > 0 && count === total;
  $("selectAll").indeterminate = count > 0 && count < total;
  $("deleteReports").disabled = !count;
  $("deleteReports").textContent =
    "删除所选报告" + (count ? "（" + count + "）" : "");
}
async function removeSelected() {
  const ids = reportBoxes().map((box) => box.value);
  if (!ids.length) return;
  openDeleteDialog("报告", ids.length, "将永久删除所选任务的报告、逐请求日志和截图。此操作无法撤销。", async () => {
    await api("/api/history/delete", { ids });
    await history().catch(show);
  });
}
let deleteAction = null;
let deleteBusy = false;
let deleteReturnFocus = null;
function openDeleteDialog(kind, count, scope, action) {
  const dialog = $("deleteDialog");
  if (dialog.open) return;
  deleteAction = action;
  deleteReturnFocus = document.activeElement;
  $("deleteTitle").textContent = "删除所选" + kind + "？";
  $("deleteDescription").textContent = "已选择 " + count + " " + (kind === "报告" ? "份报告" : "个重放任务") + "。";
  $("deleteScope").textContent = scope;
  $("deleteError").hidden = true;
  dialog.showModal();
  $("deleteCancel").focus();
}
function setupDeleteDialog() {
  const dialog = $("deleteDialog");
  const cancel = () => { if (!deleteBusy) dialog.close(); };
  $("deleteCancel").onclick = $("deleteClose").onclick = cancel;
  dialog.addEventListener("cancel", (event) => { event.preventDefault(); cancel(); });
  let backdropDown = false;
  dialog.addEventListener("pointerdown", (event) => { backdropDown = event.target === dialog && outside(event); });
  function outside(event) {
    const r = dialog.getBoundingClientRect();
    return event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom;
  }
  dialog.addEventListener("click", (event) => {
    if (backdropDown && event.target === dialog && outside(event)) cancel();
    backdropDown = false;
  });
  dialog.addEventListener("keydown", (event) => {
    if (event.key !== "Tab") return;
    const items = [...dialog.querySelectorAll("button:not(:disabled)")];
    if (!items.length) { event.preventDefault(); return; }
    const first = items[0], last = items.at(-1);
    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
    if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
  });
  dialog.addEventListener("close", () => {
    deleteAction = null;
    if (deleteReturnFocus?.isConnected && !deleteReturnFocus.disabled) deleteReturnFocus.focus({ preventScroll: true });
    else document.querySelector(".view:not([hidden]) h1")?.focus({ preventScroll: true });
    deleteReturnFocus = null;
  });
  $("deleteConfirm").onclick = async () => {
    if (deleteBusy || !deleteAction) return;
    deleteBusy = true;
    const confirm = $("deleteConfirm");
    for (const button of dialog.querySelectorAll("button")) button.disabled = true;
    confirm.textContent = "正在删除…";
    confirm.setAttribute("aria-busy", "true");
    $("deleteError").hidden = true;
    let removed = false;
    try {
      await deleteAction();
      removed = true;
    } catch (e) {
      $("deleteError").hidden = false;
      $("deleteError").textContent = e.message;
    } finally {
      deleteBusy = false;
      for (const button of dialog.querySelectorAll("button")) button.disabled = false;
      confirm.textContent = "确认删除";
      confirm.removeAttribute("aria-busy");
      if (removed) dialog.close();
      else confirm.focus();
    }
  };
}
async function history() {
  const rows = await api("/api/history/summary").catch(async () =>
    (await api("/api/history")).map((id) => ({ id })),
  );
  reportBrowser.list(rows);
  renderRecentReports(rows);
  return rows.map((r) => r.id);
}
let lastShownError = "";
let connectionError = "";
function show(e) {
  if ($("err")) $("err").textContent = e.message;
  if (lastShownError === e.message) return;
  lastShownError = e.message;
  const alert = $("appError");
  if (alert) {
    alert.querySelector("span").textContent = e.message;
    alert.querySelector("p").textContent = e.message;
    alert.querySelector("details").open = false;
    alert.hidden = false;
    alert.querySelector("button").onclick = () => {
      alert.hidden = true;
    };
  }
}
const previewCards = new Map();
async function refreshFrame(card, key) {
  card.busy = true;
  let url;
  try {
    const response = await fetch(key, { signal: card.controller.signal });
    if (response.status !== 200) return;
    url = URL.createObjectURL(await response.blob());
    const img = new Image();
    img.alt = card.caption.textContent;
    img.src = url;
    await img.decode();
    if (card.controller.signal.aborted) return;
    card.time = Number(response.headers.get("X-Frame-Time")) || Date.now();
    card.frame.replaceChildren(img);
    if (zoomCard === card) $("zoomPreview").querySelector("img").src = url;
    if (card.url) URL.revokeObjectURL(card.url);
    card.url = url;
    url = null;
  } catch {
    // The next poll retries while the environment is active.
  } finally {
    if (url) URL.revokeObjectURL(url);
    card.next = Date.now() + 1000;
    card.busy = false;
  }
}
function updatePreview(job) {
  const running = job?.status === "running";
  $("preview").hidden = !running;
  const live = new Set();
  if (
    running &&
    $("preview").open &&
    !document.hidden &&
    !$("workspaceView").hidden
  ) {
    for (const instance of job.instances || []) {
      const key = "/api/preview?job=" + job.id + "&run=" + instance.run;
      live.add(key);
      let card = previewCards.get(key);
      if (!card) {
        const el = create("figure"),
          caption = create(
            "figcaption",
            "#" + instance.run + " · " + instance.title,
          );
        const frame = create("div", "等待窗口画面…");
        caption.title = caption.textContent;
        el.append(caption, frame);
        $("screens").append(el);
        card = {
          el,
          caption,
          frame,
          controller: new AbortController(),
          next: 0,
        };
        previewCards.set(key, card);
        enableZoom(card);
      }
      describeInstance(card, instance);
      if (!card.busy && Date.now() >= card.next) refreshFrame(card, key);
    }
  }
  for (const [key, card] of previewCards) {
    if (live.has(key)) continue;
    if (zoomCard === card) $("zoomPreview").close();
    card.controller.abort();
    if (card.url) URL.revokeObjectURL(card.url);
    card.el.remove();
    previewCards.delete(key);
  }
}
const manualCards = new Map();
function renderManual(job) {
  const manuals = Array.isArray(job?.manuals) ? job.manuals : job?.manual ? [job.manual] : [];
  const host = $("manual");
  host.hidden = !manuals.length;
  const live = new Set();
  for (const m of manuals) {
    const key = String(m.run ?? m.session ?? m.token);
    live.add(key);
    let card = manualCards.get(key);
    if (!card) {
      const el = create("section");
      el.className = "manual-card";
      el.dataset.run = m.run ?? "";
      const title = create("h2"), note = create("p"), controls = create("div");
      note.className = "manual-note";
      note.setAttribute("role", "status");
      controls.className = "manual-controls";
      el.append(title, note, controls);
      host.append(el);
      card = {el, title, note, controls};
      manualCards.set(key, card);
    }
    const device = typeof m.device === "string" ? m.device : m.device?.name || m.device?.id || "";
    card.title.textContent = [m.groupLabel || job?.paths?.groupLabel, device, "手动录入"].filter(Boolean).join(" · ");
    card.note.textContent = m.note || "可先在下方实时预览中观察游戏。点击“录入当前画面”接管当前游戏，也可跳过此游戏。";
    const signature = JSON.stringify([m.token, m.session, m.allowed, m.paths]);
    if (card.signature === signature) continue;
    card.signature = signature;
    const controls = card.controls;
    controls.replaceChildren();
    function button(label, action, index) {
      const b = create("button", label);
      b.onclick = async () => {
        if (action === "record" || action === "reopen") {
          await window.gameTrailDesktopReady;
          if (window.GameTrailDesktop) {
            try {
              await window.GameTrailDesktop.open(
                "/record.html#" + (m.session || m.token),
              );
            } catch (error) {
              show(error);
              return;
            }
          } else {
            const windowRef = window.open(
              "/record.html#" + (m.session || m.token),
              "GameTrailRecorder-" + (m.session || m.token),
              "popup,width=1060,height=760",
            );
            if (!windowRef) {
              show(Error("请允许本站打开录制窗口"));
              return;
            }
            windowRef.focus();
          }
          if (action === "reopen") return;
        }
        for (const el of controls.children) el.disabled = true;
        try {
          await api("/api/manual", { token: m.token, action, index });
        } catch (e) {
          card.signature = null;
          for (const el of controls.children) el.disabled = false;
          show(e);
        }
      };
      controls.append(b);
    }
    if ((m.allowed || []).includes("record")) button("录入当前画面", "record");
    if (m.session) button("打开录制窗口", "reopen");
    if ((m.allowed || []).includes("rerecord")) button("从入口重新录制", "rerecord");
    if ((m.allowed || []).includes("reset")) button("重新预览入口", "reset");
    if ((m.allowed || []).includes("trial"))
      (m.paths || []).forEach((name, i) => button("从入口试播 · " + name, "trial", i));
    if ((m.allowed || []).includes("finish")) button("结束录制并验证", "finish");
    if ((m.allowed || []).includes("discard")) button("放弃这条路径", "discard");
    if ((m.allowed || []).includes("done"))
      button((m.paths || []).length ? "录入完毕，继续" : "跳过此游戏", "done");
  }
  for (const [key, card] of manualCards) {
    if (!live.has(key)) { card.el.remove(); manualCards.delete(key); }
  }
}
let concurrencyEdited = false;
function applyReplaySettings(s) {
  concurrencyEdited = false;
  for (const k of [
    "template",
    "waitSeconds",
    "quietSeconds",
    "pixelTimeout",
    "pixelSimilarity",
    "actions",
  ])
    $(k).value = s[k] ?? (k === "quietSeconds" ? 1 : "");
  $("variables").value = [
    ...new Set([...(s.variableOrder ?? []), ...Object.keys(s.variables)]),
  ]
    .filter((k) => Object.hasOwn(s.variables, k))
    .map((k) => k + "=" + s.variables[k].join(","))
    .join("\n");
  $("primaryVariable").value =
    s.primaryVariable ?? (s.template.includes("{gameId}") ? "gameId" : "");
  $("custom").value = JSON.stringify(s.custom, null, 2);
  $("explore").checked = s.explore;
  $("exploreMode").value = s.exploreMode || "manual";
  $("replayConcurrency").value = s.replayConcurrency ?? "";
  $("exploreMode").dispatchEvent(new Event("change"));
  devices(s.selected);
}

async function importReplay(file) {
  if (file && (!/\.gt$/i.test(file.name) || file.size > 128 * 1024 * 1024))
    throw Error("请选择 128 MiB 以内的 .gt 文件");
  const button = $("importReplay");
  button.disabled = true;
  $("importStatus").hidden = true;
  try {
    const response = await fetch(file ? "/api/replays/import" : "/api/desktop/import-replay", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: file,
    });
    if (response.status === 204) return;
    if (!response.ok && !response.headers.get("Content-Type")?.includes("application/json"))
      throw Error(await response.text());
    const result = await response.json();
    if (!response.ok) throw Error(result.error);
    applyReplaySettings(result.settings);
    await estimate();
    $("replaySearch").value = "";
    $("replayFilter").value = "all";
    $("replayFilter").dispatchEvent(new Event("change"));
    await refreshReplays(latestJob);
    $("importStatus").textContent = "已导入「" + result.name + "」，运行配置已载入工作台。";
    $("importStatus").hidden = false;
  } finally {
    button.disabled = false;
  }
}

async function exportReplay(task) {
  const response = await fetch("/api/replays/export?id=" + encodeURIComponent(task.id));
  if (!response.ok) throw Error((await response.json()).error);
  const blob = await response.blob();
  const name = Array.from(task.name.replace(/[\\/:*?"<>|]/g, "_")).slice(0, 60).join("") + ".gt";
  if (window.GameTrailDesktop) {
    const save = await fetch("/api/desktop/save?name=" + encodeURIComponent(name), {
      method: "POST", body: blob,
    });
    if (!save.ok) throw Error(await save.text());
    return;
  }
  const link = create("a");
  link.href = URL.createObjectURL(blob);
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 30000);
}

function replaySettings(saved) {
  return { ...saved, replayConcurrency: concurrencyEdited ? replayConcurrency() : saved.replayConcurrency };
}

let replayViewKey = "";
async function editRerun(task) {
  const saved = await api(
    "/api/replays/config?id=" + encodeURIComponent(task.id),
  );
  const dialog = $("rerunDialog"),
    fields = $("rerunFields");
  fields.replaceChildren();
  $("rerunName").textContent = task.name;
  $("rerunHint").textContent = saved.explore === false
    ? "仅加载资源。开始后将重置此任务的进度，按下方配置重新加载所有环境。"
    : (saved.primaryVariable
        ? "按 " + saved.primaryVariable + " 复用已录路径。"
        : "按原变量组合和机型复用已录路径。") +
      "没有对应路径的环境只加载入口。开始后将重置此任务的进度。";
  $("rerunError").textContent = "";
  $("rerecord").hidden = !(saved.manual && saved.primaryVariable);
  const choices = $("rerecordChoices");
  choices.replaceChildren();
  function renderGroups(input) {
    const selected = new Set(
      [...choices.querySelectorAll(":checked")].map((box) => box.value),
    );
    choices.replaceChildren();
    for (const value of new Set(
      input.value
        .split("\n")
        .map((s) => s.trim())
        .filter(Boolean),
    )) {
      const label = create("label"),
        box = create("input");
      box.type = "checkbox";
      box.value = value;
      box.checked = selected.has(value);
      label.append(box, " " + value);
      choices.append(label);
    }
  }
  const keys = new Set(
    [...saved.template.matchAll(/\{([\w-]+)\}/g)].map((match) => match[1]),
  );
  for (const key of new Set([
    ...(saved.variableOrder ?? Object.keys(saved.variables)),
    ...keys,
  ])) {
    if (!keys.has(key)) continue;
    const label = create("label", key),
      input = create("textarea");
    input.name = key;
    input.rows = 3;
    input.required = true;
    input.value = saved.variables[key].join("\n");
    label.append(create("small", "每行一个值"), input);
    fields.append(label);
    if (saved.manual && key === saved.primaryVariable) {
      renderGroups(input);
      input.oninput = () => renderGroups(input);
    }
  }
  $("rerunCancel").onclick = () => dialog.close();
  $("rerunForm").onsubmit = async (event) => {
    event.preventDefault();
    const variables = { ...saved.variables };
    for (const field of fields.querySelectorAll("textarea")) {
      if (field.value !== saved.variables[field.name].join("\n"))
        variables[field.name] = field.value
          .split("\n")
          .map((value) => value.trim())
          .filter(Boolean);
    }
    $("rerunStart").disabled = true;
    try {
      const settings = replaySettings(saved);
      await api("/api/replays/start", {
        id: task.id,
        mode: "all",
        variables,
        rerecord: [...choices.querySelectorAll(":checked")].map(
          (box) => box.value,
        ),
        replayConcurrency: settings.replayConcurrency,
      });
      applyReplaySettings({ ...settings, variables });
      void estimate();
      replayViewKey = "";
      window.gameTrailShowView("workspace");
      dialog.close();
    } catch (e) {
      $("rerunError").textContent = e.message;
    } finally {
      $("rerunStart").disabled = false;
    }
  };
  dialog.showModal();
}
const replayBoxes = () => [...$("replays").querySelectorAll("input:enabled")];
let recentReplays = [];
let replayRequest = 0;
function replaySelection() {
  const boxes = replayBoxes(),
    count = boxes.filter((box) => box.checked).length;
  $("allReplays").disabled = !boxes.length;
  $("allReplays").checked = count > 0 && count === boxes.length;
  $("allReplays").indeterminate = count > 0 && count < boxes.length;
  $("deleteReplays").disabled = $("deleteReplays").hidden = !count;
  $("deleteReplays").textContent = "删除所选任务（" + count + "）";
}

async function continueReplay(task) {
  const settings = replaySettings(await api("/api/replays/config?id=" + encodeURIComponent(task.id)));
  await api("/api/replays/start", {
    id: task.id,
    mode: "continue",
    replayConcurrency: settings.replayConcurrency,
  });
  applyReplaySettings(settings);
  void estimate();
  replayViewKey = "";
  window.gameTrailShowView("workspace");
}

function renameReplay(task) {
  const dialog = $("renameReplayDialog"), input = $("renameReplayName"),
    save = $("renameReplaySave"), cancel = $("renameReplayCancel"),
    error = $("renameReplayError");
  input.value = task.name;
  error.hidden = true;
  cancel.onclick = () => dialog.close();
  dialog.oncancel = event => { if (save.disabled) event.preventDefault(); };
  $("renameReplayForm").onsubmit = async event => {
    event.preventDefault();
    if (save.disabled) return;
    save.disabled = cancel.disabled = input.disabled = true;
    error.hidden = true;
    try {
      await api("/api/replays/rename", { id: task.id, name: input.value.trim() });
      dialog.close();
      replayViewKey = "";
      await refreshReplays(latestJob).catch(show);
    } catch (e) {
      error.textContent = e.message;
      error.hidden = false;
    } finally {
      save.disabled = cancel.disabled = input.disabled = false;
      if (dialog.open) input.focus();
    }
  };
  dialog.showModal();
  input.select();
}

let replayAnchor;
function closeReplayMenu() {
  if (!replayAnchor) return;
  replayAnchor.setAttribute("aria-expanded", "false");
  replayAnchor = null;
  $("replayMenu").hidden = true;
}

function toggleReplayMenu(anchor, task, running, locked) {
  const menu = $("replayMenu"), wasOpen = replayAnchor === anchor;
  closeReplayMenu();
  if (wasOpen) return;
  replayAnchor = anchor;
  anchor.setAttribute("aria-expanded", "true");
  menu.replaceChildren();
  function action(label, disabled, handler) {
    const button = create("button", label);
    button.className = "secondary";
    button.disabled = disabled;
    button.onclick = async () => {
      closeReplayMenu();
      anchor.focus({preventScroll: true});
      try { await handler(); } catch (e) { show(e); }
    };
    menu.append(button);
    return button;
  }
  action("载入配置", running, async () => {
    applyReplaySettings(await api("/api/replays/config?id=" + encodeURIComponent(task.id)));
    if ($("workspaceView").classList.contains("config-collapsed")) $("toggleConfig").click();
    window.gameTrailShowView("workspace");
    await estimate();
  });
  if (task.rowIndex < task.total) action("全量重跑", running, () => editRerun(task));
  action("导出 .gt", locked, () => exportReplay(task));
  action("重命名", false, () => renameReplay(task));
  action("删除任务", locked, () => {
    openDeleteDialog("重放任务", 1, "将删除「" + task.name + "」的路径和重放进度。历史报告会保留。此操作无法撤销。", async () => {
      await api("/api/replays/delete", { ids: [task.id] });
      replayViewKey = "";
      await refreshReplays(latestJob).catch(show);
    });
  }).classList.add("replayDelete");
  const rect = anchor.getBoundingClientRect();
  menu.hidden = false;
  menu.style.left = Math.max(8, rect.right - menu.offsetWidth) + "px";
  menu.style.top = (rect.bottom + menu.offsetHeight + 12 < innerHeight
    ? rect.bottom + 4 : Math.max(8, rect.top - menu.offsetHeight - 4)) + "px";
  menu.querySelector("button:enabled").focus({preventScroll: true});
}

for (const type of ["pointerdown", "focusin"]) {
  document.addEventListener(type, event => {
    if (replayAnchor && !replayAnchor.contains(event.target) && !$("replayMenu").contains(event.target))
      closeReplayMenu();
  });
}
$("replayMenu").onkeydown = event => {
  if (event.key === "Escape") {
    replayAnchor?.focus();
    closeReplayMenu();
  }
};
window.addEventListener("resize", closeReplayMenu);
$("replaysView").addEventListener("scroll", closeReplayMenu);

async function refreshReplays(job) {
  const request = ++replayRequest;
  const tasks = await api("/api/replays");
  if (request !== replayRequest) return;
  recentReplays = tasks;
  renderRecentTasks();
  renderReplays(job);
}

function renderReplays(job) {
  closeReplayMenu();
  const checked = new Set(replayBoxes().filter(box => box.checked).map(box => box.value));
  const query = $("replaySearch").value.trim().toLowerCase();
  const state = $("replayFilter").value;
  const tasks = recentReplays.filter(task =>
    task.name.toLowerCase().includes(query) &&
    (state === "all" || (state === "done") === (task.rowIndex === task.total))
  );
  const list = $("replays");
  list.replaceChildren();
  $("replayTools").hidden = !recentReplays.length;
  $("replayCount").textContent = tasks.length === recentReplays.length
    ? tasks.length : tasks.length + " / " + recentReplays.length;
  $("replayEmpty").hidden = recentReplays.length > 0;
  $("replayNoMatch").hidden = !recentReplays.length || tasks.length > 0;
  const running = job?.status === "running";
  for (const task of tasks) {
    const row = create("div"), box = create("input");
    row.className = "historyRow replayRow";
    box.type = "checkbox";
    box.value = task.id;
    box.setAttribute("aria-label", "选择 " + task.name);
    box.disabled = running && job.replayId === task.id;
    box.checked = !box.disabled && checked.has(task.id);

    const done = task.rowIndex === task.total;
    const summary = create("span", task.name);
    const details = task.loadOnly
      ? "仅加载资源 · " + (done ? "已全部执行" : "下次从环境 " + (task.rowIndex + 1) + " / " + task.total + " 开始")
      : done ? "已全部重放" :
        "下次从环境 " + (task.rowIndex + 1) + " / " + task.total + " 的路径 " + (task.pathIndex + 1) + " 开始";
    const time = task.createdAt ? new Date(task.createdAt).toLocaleString("zh-CN", {
      timeZone: "Asia/Shanghai", hour12: false,
    }) + " · " : "";
    summary.append(create("small", time + details));
    const progress = create("progress");
    progress.max = task.total;
    progress.value = task.rowIndex;
    progress.title = "连续完成 " + task.rowIndex + " / " + task.total + " 个环境";
    progress.setAttribute("aria-label", progress.title);
    const primary = create("button", done ? "全量重跑" : "继续重放");
    primary.className = "secondary";
    primary.disabled = running;
    primary.onclick = () => (done ? editRerun(task) : continueReplay(task)).catch(show);
    const more = create("button", "⋯");
    more.className = "secondary replayMore";
    more.setAttribute("aria-label", "更多操作，" + task.name);
    more.setAttribute("aria-expanded", "false");
    more.setAttribute("aria-controls", "replayMenu");
    more.onclick = () => toggleReplayMenu(more, task, running, box.disabled);
    row.append(box, summary, progress, primary, more);
    list.append(row);
  }
  replaySelection();
}
$("replaySearch").oninput = $("replayFilter").onchange = () => renderReplays(latestJob);
$("resetReplayFilter").onclick = () => {
  $("replaySearch").value = "";
  $("replayFilter").value = "all";
  $("replayFilter").dispatchEvent(new Event("change"));
  $("replaySearch").focus();
};
let cacheReady = false;
let cacheBusy = false;
let cacheRevision = 0;
function renderCacheControls() {
  const disabled = !cacheReady || cacheBusy || startBusy;
  $("cap").disabled = $("save").disabled = $("clear").disabled = disabled;
}
function renderCache(c) {
  const usage =
    (c.bytes / 1048576).toFixed(1) +
    " MiB / " +
    (c.cap / 1073741824).toFixed(2) +
    " GiB · " +
    c.entries +
    " 个文件";
  $("cacheMeter").max = c.cap || 1;
  $("cacheMeter").value = c.bytes;
  if ($("usage").textContent !== usage) $("usage").textContent = usage;
  if (!cacheReady) {
    $("cap").value = c.cap / 1073741824;
    cacheReady = true;
  }
  renderCacheControls();
}
async function mutateCache(data, fromStart = false) {
  if (cacheBusy || (startBusy && !fromStart)) throw Error("缓存正在更新，请稍后重试");
  cacheBusy = true;
  cacheRevision++;
  renderCacheControls();
  renderStop(latestJob);
  try {
    const summary = await api("/api/cache", data);
    renderCache(summary);
  } finally {
    cacheRevision++;
    cacheBusy = false;
    renderCacheControls();
    renderStop(latestJob);
  }
}
async function updateCache(button, label, data) {
  if (!cacheReady || cacheBusy || startBusy) return;
  const previous = button.textContent;
  button.textContent = label;
  button.setAttribute("aria-busy", "true");
  const error = $("cacheError");
  error.hidden = true;
  error.textContent = "";
  try {
    await mutateCache(data);
    feedback(data.clear ? "缓存已清空" : "缓存容量已保存");
  } catch (e) {
    error.hidden = false;
    error.textContent = e.message;
  } finally {
    button.textContent = previous;
    button.removeAttribute("aria-busy");
  }
}
async function poll() {
  try {
    const revision = cacheRevision;
    const controlRevision = concurrencyRevision;
    const startupRevision = startRevision;
    const {
      job: j,
      cache: c,
      replayRevision,
    } = await api("/api/state?compact=1&after=" + seq);
    if (!$("status")) return;
    if (document.documentElement.dataset.connection === "offline") {
      if (lastShownError === connectionError) {
        $("appError").hidden = true;
        lastShownError = "";
        if ($("err").textContent === connectionError) $("err").textContent = "";
      }
      connectionError = "";
    }
    $("connectionStatus").textContent = "本地服务已连接";
    document.querySelector(".connection-dot").title = "本地服务已连接";
    document.documentElement.dataset.connection = "online";
    if (!cacheBusy && revision === cacheRevision) renderCache(c);
    const key = replayRevision + "/" + (j?.status ?? "");
    if (key !== replayViewKey) {
      await refreshReplays(j);
      replayViewKey = key;
    }
    updatePreview(j);
    renderManual(j);
    renderJobControls(j, controlRevision === concurrencyRevision, startupRevision === startRevision);
    if (j) {
      if (currentId !== j.id) {
        currentId = j.id;
        showPlan = false;
        seq = 0;
        recent = [];
        lastStatus = "";
        $("filter").value = "";
        $("filter").dispatchEvent(new Event("change"));
        $("openResult").hidden = true;
        document.querySelector(".monitor").scrollTop = 0;
      }
      if (j.events.length) {
        seq = j.events.at(-1).seq;
        recent.push(...j.events);
        recent = recent.slice(-1500);
        render();
      }
      renderRunSummary(j);
      $("active").textContent = j.error || ({ releasing: "内存保护：正在释放浏览器资源", waiting: "内存保护：等待系统内存恢复，将自动继续", warming: "内存已恢复：正在重新预热浏览器" })[j.resourcePause] || j.active || (j.status === "running" ? "任务运行中" : "本次运行已结束");
      $("paths").textContent = j.paths?.count
        ? "已记录 " +
          j.paths.count +
          " 条路径" +
          (j.paths.activity ? " · " + j.paths.activity : "")
        : "";
      $("status").textContent = {
        running: "运行中",
        complete: "已完成",
        cancelled: "已取消",
        partial: "完成 · 有异常",
        failed: "失败",
      }[j.status];
      if (isStopping(j)) $("status").textContent = "正在停止…";
      if (!$("readyPanel").hidden) $("status").textContent = "待启动";
      $("progress").max = j.total;
      $("progress").value = j.done;
      const track = $("progress").parentElement;
      track.style.setProperty(
        "--done",
        Math.min(100, (100 * j.done) / Math.max(1, j.total)) + "%",
      );
      track.classList.toggle("running", j.status === "running");
      if (j.status !== lastStatus && j.status !== "running") {
        await history();
      }
      lastStatus = j.status;
    }
  } catch (e) {
    $("connectionStatus").textContent = "本地服务连接中断";
    document.querySelector(".connection-dot").title = "本地服务连接中断";
    document.documentElement.dataset.connection = "offline";
    connectionError = e.message;
    show(e);
  } finally {
    if ($("status")) setTimeout(poll, 600);
  }
}
function themedSelect(select) {
  const wrap = document.createElement("div");
  wrap.className = "picker";
  select.after(wrap);
  select.hidden = true;
  const trigger = document.createElement("button");
  trigger.type = "button";
  trigger.id = select.id + "-trigger";
  trigger.setAttribute("aria-haspopup", "listbox");
  trigger.setAttribute("aria-expanded", "false");
  const label = select.getAttribute("aria-label") || "探索方式";
  const menu = document.createElement("div");
  menu.id = select.id + "-menu";
  menu.setAttribute("role", "listbox");
  menu.setAttribute("aria-label", label);
  trigger.setAttribute("aria-controls", menu.id);
  menu.hidden = true;
  wrap.append(trigger, menu);
  function close() {
    menu.hidden = true;
    trigger.setAttribute("aria-expanded", "false");
  }
  let anchor;
  function position() {
    const rect = trigger.getBoundingClientRect();
    anchor = rect;
    menu.style.width =
      Math.min(Math.max(rect.width, 180), innerWidth - 16) + "px";
    const below = innerHeight - rect.bottom - 8;
    const above = rect.top - 8;
    const useAbove = below < Math.min(menu.scrollHeight, 150) && above > below;
    menu.style.maxHeight =
      Math.max(40, Math.min(300, useAbove ? above - 4 : below - 4)) + "px";
    menu.style.left =
      Math.max(8, Math.min(rect.left, innerWidth - menu.offsetWidth - 8)) +
      "px";
    menu.style.top =
      (useAbove
        ? Math.max(8, rect.top - menu.offsetHeight - 4)
        : rect.bottom + 4) + "px";
  }
  function open() {
    menu.hidden = false;
    position();
    trigger.setAttribute("aria-expanded", "true");
    menu.children[select.selectedIndex].focus();
  }
  function sync() {
    trigger.textContent = select.selectedOptions[0].text;
    trigger.setAttribute("aria-label", label + "，" + trigger.textContent);
    Array.from(menu.children).forEach((item, index) =>
      item.setAttribute(
        "aria-selected",
        String(index === select.selectedIndex),
      ),
    );
  }
  for (const option of select.options) {
    const item = document.createElement("button");
    item.type = "button";
    item.tabIndex = -1;
    item.setAttribute("role", "option");
    item.textContent = option.text;
    // WKWebView can blur the focused option without focusing the clicked
    // button. Keep focus inside the menu until click commits the selection.
    item.onmousedown = event => {
      if (event.button === 0) event.preventDefault();
    };
    item.onclick = () => {
      select.value = option.value;
      select.dispatchEvent(new Event("input", { bubbles: true }));
      select.dispatchEvent(new Event("change", { bubbles: true }));
      close();
      trigger.focus();
    };
    menu.append(item);
  }
  select.addEventListener("change", sync);
  select.addEventListener("input", sync);
  sync();
  trigger.onclick = () => (menu.hidden ? open() : close());
  window.addEventListener("resize", close);
  document.addEventListener(
    "scroll",
    (event) => {
      // A scroll queued before open() may arrive after the menu is visible.
      if (menu.hidden || menu.contains(event.target)) return;
      const rect = trigger.getBoundingClientRect();
      if (rect.top !== anchor.top || rect.left !== anchor.left) close();
    },
    true,
  );
  document.addEventListener("gametrail:viewchange", close);
  wrap.onkeydown = (e) => {
    if (e.key === "Escape" && !menu.hidden) {
      e.preventDefault();
      close();
      trigger.focus();
    } else if (["ArrowDown", "ArrowUp", "Home", "End"].includes(e.key)) {
      e.preventDefault();
      if (menu.hidden) {
        open();
        if (e.key === "Home") menu.firstElementChild.focus();
        if (e.key === "End") menu.lastElementChild.focus();
        return;
      }
      const items = Array.from(menu.children),
        current = items.indexOf(document.activeElement);
      const index =
        e.key === "Home"
          ? 0
          : e.key === "End"
            ? items.length - 1
            : (current + (e.key === "ArrowUp" ? -1 : 1) + items.length) %
              items.length;
      items[index].focus();
    }
  };
  wrap.onfocusout = (e) => {
    if (!wrap.contains(e.relatedTarget)) close();
  };
  document.addEventListener("pointerdown", (e) => {
    if (!wrap.contains(e.target)) close();
  });
}

async function init() {
  setupWorkspace();
  setupDeleteDialog();
  setupStartDialog();
  $("concurrencyForm").onsubmit = applyConcurrency;
  $("liveConcurrency").oninput = () => {
    concurrencyDirty = true;
    $("liveConcurrency").removeAttribute("aria-invalid");
    $("concurrencyError").hidden = true;
    renderConcurrency(latestJob);
  };
  for (const [id, amount] of [["concurrencyMinus", -1], ["concurrencyPlus", 1]])
    $(id).onclick = () => {
      const input = $("liveConcurrency");
      const value = Number(input.value) + amount;
      if (!positiveInteger(value)) return;
      input.value = value;
      input.dispatchEvent(new Event("input", { bubbles: true }));
    };
  const data = await api("/api/config");
  applyTheme(data.theme);
  const badgeMode = $("badgeMode");
  let savedChoice = badgeMode.querySelector(data.badgeMode === "percent" ? "[value=percent]" : "[value=fraction]");
  savedChoice.checked = true;
  badgeMode.disabled = false;
  badgeMode.onchange = async (event) => {
    const choice = event.target;
    const focused = document.activeElement === choice;
    badgeMode.disabled = true;
    try {
      await api("/api/badge", { mode: choice.value });
      savedChoice = choice;
      feedback("角标格式已保存");
    } catch (error) {
      savedChoice.checked = true;
      show(error);
    } finally {
      badgeMode.disabled = false;
      if (focused && document.activeElement === document.body) savedChoice.focus();
    }
  };
  $("theme").value = data.theme;
  $("theme").onchange = async () => {
    const theme = $("theme").value;
    applyTheme(theme);
    try {
      localStorage.setItem("gametrail-theme", theme);
    } catch {
      // Cross-window notifications are optional. Still persist via the API.
    }
    try {
      await api("/api/theme", { theme });
      feedback("主题已保存");
    } catch (error) {
      show(error);
    }
  };
  $("version").textContent = "v" + data.version;
  $("history").onchange = updateSelection;
  $("selectAll").onchange = () => {
    for (const box of $("history").querySelectorAll("input"))
      box.checked = $("selectAll").checked;
    updateSelection();
  };
  $("deleteReports").onclick = () => removeSelected().catch(show);
  $("replays").onchange = replaySelection;
  $("allReplays").onchange = () => {
    for (const box of replayBoxes()) box.checked = $("allReplays").checked;
    replaySelection();
  };
  $("deleteReplays").onclick = async () => {
    const ids = replayBoxes()
      .filter((box) => box.checked)
      .map((box) => box.value);
    if (ids.length)
      openDeleteDialog("重放任务", ids.length, "将删除所选任务保存的路径和重放进度。历史报告会保留。此操作无法撤销。", async () => {
        await api("/api/replays/delete", { ids });
        replayViewKey = "";
        await refreshReplays(latestJob).catch(show);
      });
  };
  presets = data.presets;
  applyReplaySettings(data.settings);
  for (const select of document.querySelectorAll("select"))
    themedSelect(select);
  $("importReplay").onclick = () => {
    if (window.GameTrailDesktop) importReplay().catch(show);
    else $("replayFile").click();
  };
  $("replayFile").onchange = (event) => {
    const file = event.target.files[0];
    event.target.value = "";
    if (file) importReplay(file).catch(show);
  };
  $("custom").onchange = () => {
    try {
      devices(selected());
      estimate();
    } catch (e) {
      show(e);
    }
  };
  $("replayConcurrency").oninput = () => { concurrencyEdited = true; };
  $("form").oninput = estimate;
  $("form").onsubmit = openStartDialog;
  $("stop").onclick = stopJob;
  $("save").onclick = () =>
    updateCache($("save"), "保存中…", {
      cap: Math.round($("cap").valueAsNumber * 1073741824),
    });
  $("clear").onclick = () =>
    updateCache($("clear"), "清空中…", { clear: true });
  $("filter").onchange = render;
  await estimate();
  await history();
  await poll();
}
init().catch(show);
