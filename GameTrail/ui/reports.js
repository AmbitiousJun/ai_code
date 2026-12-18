const reportBrowser = (() => {
  const states = { all: "全部", complete: "成功", partial: "存在异常", cancelled: "已停止", failed: "失败", unknown: "旧报告" };
  const stateOf = (r) => r.status === "complete" && r.errors > 0
    ? "partial" : Object.hasOwn(states, r.status) ? r.status : "unknown";
  const dateLabel = (id) => {
    const date = new Date(id.replace(/T(\d\d)-(\d\d)-(\d\d)-(\d{3})Z$/, "T$1:$2:$3.$4Z"));
    return isNaN(date) ? id : date.toLocaleString("zh-CN", { timeZone: "Asia/Shanghai", hour12: false });
  };
  function button(label, handler) {
    const b = create("button", label);
    b.type = "button";
    b.className = "secondary";
    b.onclick = handler;
    return b;
  }
  function block(name) {
    const el = create("div");
    el.className = "report-" + name;
    return el;
  }
  function tabs(container, labels, current, change) {
    container.replaceChildren();
    for (const [key, label] of Object.entries(labels)) {
      const b = button(label, () => {
        for (const item of container.children) item.setAttribute("aria-pressed", String(item === b));
        change(key);
      });
      b.setAttribute("aria-pressed", String(key === current));
      container.append(b);
    }
  }

  let state = "all", rows = [], session, scroll = 0;
  function drawList() {
    const checked = new Set(reportBoxes().map((box) => box.value));
    const q = $("reportSearch").value.trim().toLowerCase();
    const fragment = document.createDocumentFragment();
    for (const r of rows) {
      if (state !== "all" && stateOf(r) !== state) continue;
      if (q && !(r.id + " " + r.label).toLowerCase().includes(q)) continue;
      const box = create("input");
      box.type = "checkbox";
      box.setAttribute("aria-label", "选择 " + r.label);
      box.value = r.id;
      box.checked = checked.has(r.id);
      const row = create("div");
      row.className = "historyRow";
      const b = button("", () => report(r.id).catch(show));
      b.title = r.id;
      const status = create("strong", states[stateOf(r)]);
      status.dataset.state = stateOf(r);
      const elapsed = r.ended && r.started && r.ended >= r.started
        ? Math.round((r.ended - r.started) / 1000) + " 秒" : "—";
      b.append(create("span", r.label), status,
        create("span", r.total == null ? "—" : r.done + " / " + r.total + " 环境"),
        create("span", r.errors == null ? "—" : r.errors + " 次异常"), create("span", elapsed));
      row.append(box, b);
      fragment.append(row);
    }
    $("reportTools").hidden = !fragment.childElementCount;
    if (!fragment.childElementCount && rows.length) fragment.append(create("p", "没有符合条件的报告"));
    $("history").replaceChildren(fragment);
    updateSelection();
  }
  function list(data) {
    rows = data.map((r) => ({ ...r, label: r.host ? r.host + " · " + dateLabel(r.id) : dateLabel(r.id) }));
    if (viewedReport && !rows.some((r) => r.id === viewedReport)) close();
    $("reportCount").textContent = rows.length;
    $("reportFilters").hidden = !rows.length;
    $("reportEmpty").hidden = !!rows.length;
    $("reportSearch").oninput = drawList;
    const counts = {all: rows.length};
    for (const r of rows) counts[stateOf(r)] = (counts[stateOf(r)] || 0) + 1;
    const labels = {};
    for (const [key, label] of Object.entries(states)) {
      if (counts[key]) labels[key] = label + " " + counts[key];
    }
    if (!labels[state]) state = "all";
    tabs($("reportStates"), labels, state, (key) => { state = key; drawList(); });
    drawList();
  }
  function close() {
    session?.abort();
    const row = Array.from($("history").children).find((r) => r.firstElementChild?.value === viewedReport);
    viewedReport = "";
    $("report").replaceChildren();
    $("reportLibrary").hidden = false;
    $("reportsView").scrollTop = scroll;
    row?.querySelector("button")?.focus({preventScroll:true});
  }
  function picture(label, url, title) {
    const showImage = button(label, () => {
      const modal = $("reportImage");
      modal.querySelector("a").href = url;
      modal.querySelector("img").src = url;
      modal.querySelector("button").onclick = () => modal.close();
      modal.onclose = () => modal.querySelector("img").removeAttribute("src");
      modal.showModal();
    });
    showImage.title = title || label;
    return showImage;
  }
  function copyButton(url) {
    const b = button("复制 URL", async () => {
      try {
        await navigator.clipboard.writeText(url);
        b.textContent = "已复制";
      } catch {
        b.textContent = "复制失败，请手动选择";
      }
      setTimeout(() => b.textContent = "复制 URL", 2000);
    });
    return b;
  }
  function overview(j, box) {
    box.append(create("p", [states[stateOf(j)], "已完成 " + j.done + " / " + j.total,
      "GET 200 去重资源 " + j.resources.length + " 个", "异常请求 " + j.errors + " 次"].join(" · ")));
    const failed = j.runs.filter(r => r.status === "失败" || r.status === "failed").length;
    if (failed) box.append(create("p", "失败环境 " + failed + " 个，可在环境明细中勾选「只看失败」。"));
    if (j.error) box.append(create("p", j.error));
    for (const group of j.pathGroups || []) {
      const detail = create("details");
      detail.append(create("summary", (j.primaryVariable || "环境") + "=" + group.value + " · " + group.paths.length + " 条探索记录"));
      for (const p of group.paths) {
        const legacy = p.status ? p.status === "valid" ? "有效 · " : "无效 · " : "";
        detail.append(create("div", legacy + p.steps.map((s) => s.name).join(" → ")));
      }
      box.append(detail);
    }
  }
  // Parse only when the user opens the error tab. Keep the scheduler's count semantics.
  async function issues(root, signal) {
    const response = await fetch(root + "events.ndjson", {signal});
    if (!response.ok) throw Error("无法读取逐请求日志");
    const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
    const errors = [];
    let partial = "";
    for (;;) {
      const { done, value } = await reader.read();
      const lines = (partial + (value || "")).split("\n");
      if (!done) partial = lines.pop();
      for (const line of lines) {
        if (!line.trim()) continue;
        const event = JSON.parse(line);
        if (event.kind === "failed" || event.status >= 400) errors.push(event);
      }
      if (done) return errors;
    }
  }
  function environment(r, root) {
    const el = block("item");
    const result = r.error || (r.replayedPaths == null ? "探索点击 " + (r.clicks || 0)
      : "成功试播或重放 " + r.replayedPaths + " 条") + " / 子页面导航 " + (r.frames || 0);
    el.append(create("strong", ["#" + r.run, r.phase, r.label, r.status].filter(Boolean).join(" · ")),
      create("div", result));
    if (r.screenshot) el.append(picture("截图", root + r.screenshot));
    for (const d of r.diagnostics || []) el.append(picture("匹配诊断图", root + d.file, d.message));
    return el;
  }
  function requestItem(entry, runs, isError, locate) {
    const el = block("item");
    if (isError) {
      el.append(create("strong", [entry.method, entry.status || "失败", entry.message || entry.error].filter(Boolean).join(" · ")));
      const run = runs.get(String(entry.run));
      if (run) el.append(button("#" + run.run + " · " + run.label, () => locate(run.run)));
      else if (entry.run != null) el.append(" #" + entry.run);
    } else {
      el.append(create("strong", (entry.sources || []).join(", ")), " 环境 " + (entry.runs || []).join(", "));
    }
    if (entry.url) {
      el.append(copyButton(entry.url));
      const address = create("div");
      address.append(resourceLink(entry.url));
      el.append(address);
    }
    return el;
  }
  function results(panel, data, mode, render, target) {
    const bar = block("bar"), items = block("items");
    const input = create("input");
    input.type = "search";
    input.placeholder = mode === "runs" ? "游戏 ID、语言、设备或 URL" : "搜索 URL";
    input.setAttribute("aria-label", input.placeholder);
    bar.append(input);
    const criteria = [];
    const failed = create("input");
    if (mode === "runs") {
      for (const [name, get] of [["语言", (r) => r.vars?.lang], ["设备", (r) => r.device]]) {
        const options = new Set(data.map(get).filter(Boolean));
        if (!options.size) continue;
        const select = create("select");
        select.setAttribute("aria-label", name);
        select.add(new Option("全部" + name, ""));
        for (const value of options) select.add(new Option(value, value));
        bar.append(select);
        criteria.push((r) => !select.value || select.value === get(r));
      }
      const label = create("label");
      label.className = "check";
      failed.type = "checkbox";
      label.append(failed, "只看失败");
      bar.append(label);
      criteria.push((r) => !failed.checked || r.status === "失败" || r.status === "failed");
    }
    const count = create("small");
    bar.append(count);
    panel.replaceChildren(bar, items);
    function refresh() {
      const q = input.value.trim().toLowerCase();
      const matches = data.filter((r) => {
        if (target != null) return r.run === target;
        if (!criteria.every((test) => test(r))) return false;
        if (!q) return true;
        const text = mode === "runs" ? [r.label, r.device, r.url, ...Object.values(r.vars || {})].join(" ") : r.url || "";
        return text.toLowerCase().includes(q);
      });
      count.textContent = matches.length + " 条";
      items.replaceChildren();
      if (!matches.length) items.append(create("p", data.length ? "没有符合条件的记录" : "暂无记录"));
      let cursor = 0;
      const more = button("显示更多", append);
      function append() {
        more.remove();
        const end = Math.min(matches.length, cursor + 80);
        while (cursor < end) items.append(render(matches[cursor++]));
        if (cursor < matches.length) items.append(more);
      }
      append();
    }
    const clear = button("显示全部环境", () => { target = null; clear.remove(); refresh(); });
    if (target != null) bar.append(clear);
    bar.oninput = () => { target = null; clear.remove(); refresh(); };
    refresh();
  }
  async function open(id) {
    const box = $("report"), root = "/reports/" + encodeURIComponent(id) + "/";
    session?.abort();
    session = new AbortController();
    const {signal} = session;
    if (!viewedReport) scroll = $("reportsView").scrollTop;
    viewedReport = id;
    $("reportLibrary").hidden = true;
    const bar = block("bar"), back = button("← 返回列表", close);
    bar.append(back, create("strong", dateLabel(id) + " 北京时间"));
    for (const [label, file] of [["完整 JSON", "report.json"], ["逐请求日志", "events.ndjson"]]) {
      const a = create("a", label);
      a.href = root + file;
      a.download = file;
      bar.append(a);
    }
    const menu = block("tabs"), panel = block("panel");
    box.replaceChildren(bar, menu, panel);
    $("reportsView").scrollTop = 0;
    back.focus();
    panel.textContent = "正在读取报告…";
    let j;
    try {
      j = await api(root + "report.json");
    } catch (error) {
      panel.textContent = "报告读取失败，请返回列表后重试。";
      return;
    }
    if (signal.aborted) return;
    j.runs ||= [];
    j.resources ||= [];
    const runs = new Map(j.runs.map((r) => [String(r.run), r]));
    const labels = {summary: "运行概览", runs: "环境明细 " + j.runs.length, errors: "异常请求 " + j.errors, resources: "资源清单 " + j.resources.length};
    let loading, current;
    async function display(mode, target) {
      current = mode;
      panel.replaceChildren();
      if (mode === "summary") return overview(j, panel);
      if (mode === "runs") return results(panel, j.runs, mode, (r) => environment(r, root), target);
      let data = j.resources;
      if (mode === "errors") {
        panel.textContent = "正在扫描逐请求日志…";
        try {
          loading ||= issues(root, signal);
          data = await loading;
        } catch {
          loading = null;
          if (!signal.aborted && current === mode) panel.textContent = "日志缺失或格式错误，请下载逐请求日志检查。";
          return;
        }
        if (signal.aborted || current !== mode) return;
      }
      results(panel, data, mode, (entry) => requestItem(entry, runs, mode === "errors", (run) => {
        tabs(menu, labels, "runs", display);
        display("runs", run);
        $("reportsView").scrollTop = 0;
      }));
    }
    tabs(menu, labels, "summary", display);
    await display("summary");
  }
  return {list, open};
})();
