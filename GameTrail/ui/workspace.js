// The shell and app share the same classic-script scope.
let feedbackTimer, zoomCard, showPlan = false;
function feedback(message) {
  $("feedback").textContent = message;
  clearTimeout(feedbackTimer);
  feedbackTimer = setTimeout(() => $("feedback").textContent = "", 3000);
}
function refreshConfigFields() {
  const count = selected().length;
  $("deviceCount").textContent = "已选 " + count;
  $("replayConcurrency").placeholder = "自动（" + count + "）";
  document.querySelector(".modeField").hidden = !$("explore").checked;
  const names = new Set($("variables").value.split("\n")
    .filter(line => line.includes("=")).map(line => line.split("=")[0].trim()).filter(Boolean));
  $("variableNames").replaceChildren(...Array.from(names, key => new Option(key, key)));
}
function renderPlan(settings, plan, error) {
  $("estimate").textContent = error || "预计运行 " + plan.total + " 次";
  $("planMode").textContent = "";
  $("planSize").textContent = "";
  $("planBreakdown").textContent = "";
  $("planNote").textContent = error || "";
  if (!settings) return;
  const phases = plan.phases;
  const devices = settings.selected.length;
  const combinations = (phases.replay || phases.load || 0) / devices;
  $("planMode").textContent = settings.explore ? $("exploreMode").selectedOptions[0].text : "仅加载资源";
  $("planSize").textContent = combinations + " 组入口 × " + devices + " 种机型";
  const counts = Object.entries({record:"录入",discover:"发现",replay:"重放",load:"加载"})
    .filter(([key]) => phases[key]).map(([key,label]) => label + " " + phases[key] + " 次");
  counts.push("目标并发 " + (settings.replayConcurrency || devices));
  $("planBreakdown").textContent = counts.join("　·　");
  if (settings.template.includes("game.example.invalid"))
    $("planNote").textContent = "当前使用示例地址，请先在左侧填写实际入口。";
}
function recentRow(name, info, action, handler) {
  const row = create("div"), label = create("span", name), button = create("button", action);
  label.title = name;
  button.className = "secondary";
  button.onclick = async () => {
    button.disabled = true;
    try { await handler(); } catch (e) { show(e); } finally { button.disabled = false; }
  };
  row.append(label, create("small", info), button);
  return row;
}
function renderRecentTasks() {
  const list = $("recentTasks");
  list.replaceChildren();
  for (const task of recentReplays.slice(0,3)) {
    const done = task.rowIndex === task.total;
    const progress = task.loadOnly ? "仅加载资源 · " + task.rowIndex + " / " + task.total
      : done ? "已全部重放" : "断点 " + task.rowIndex + " / " + task.total;
    list.append(recentRow(task.name, progress,
      done ? "全量重跑" : "继续重放", () => done ? editRerun(task) : continueReplay(task)));
  }
  if (!list.childElementCount) list.textContent = "启动仅加载资源任务或手动录入后进入批量重放，任务会自动保存在这里。";
}
function openReport(id) {
  gameTrailShowView("reports");
  return report(id);
}
function renderRecentReports(rows) {
  $("openResult").hidden = !rows.some(r => r.id === currentId);
  const list = $("recentReports");
  list.replaceChildren();
  for (const row of rows.slice(0,3)) {
    const label = new Date(row.id.replace(/T(\d\d)-(\d\d)-(\d\d)-(\d{3})Z$/, "T$1:$2:$3.$4Z"))
      .toLocaleString("zh-CN", {timeZone:"Asia/Shanghai",hour12:false});
    const status = {complete:"已完成",partial:"有异常",failed:"失败",cancelled:"已停止"}[row.status];
    list.append(recentRow(row.host ? row.host + " · " + label : label, status ? status + " · " + row.errors + " 次异常" : "旧报告",
      "查看报告", () => openReport(row.id)));
  }
  if (!list.childElementCount) list.textContent = "任务结束后，可在这里查看运行结果、截图与异常请求。";
}
function renderRunSummary(j) {
  const running = j.status === "running";
  $("switchPanel").hidden = running;
  $("switchPanel").textContent = showPlan ? "上次结果" : "运行计划";
  $("readyPanel").hidden = running || !showPlan;
  $("runPanel").hidden = !$("readyPanel").hidden;
  $("livePanel").hidden = j.status !== "running";
  $("concurrencyHint").hidden = !(j.activeInstances > j.replayConcurrency);
  $("completed").textContent = j.done + " / " + j.total;
  $("percent").textContent = Math.floor(100 * j.done / Math.max(j.total,1)) + "%";
  const seconds = Math.max(0,Math.floor(((j.ended || Date.now()) - j.started)/1000));
  $("elapsed").textContent = j.started ? [Math.floor(seconds/3600),Math.floor(seconds/60)%60,seconds%60]
    .map(n => String(n).padStart(2,"0")).join(":") : "";
  $("done").textContent = j.attempted ?? j.done;
  const pending = (j.retryPending || 0) + (j.retrying || 0);
  $("retryPending").textContent = pending;
  $("retryPending").classList.toggle("warn", pending > 0);
  $("retrying").textContent = "正在重试 " + (j.retrying || 0);
  $("success").textContent = j.success.toLocaleString();
  $("hits").textContent = j.cacheHits.toLocaleString();
  $("errors").textContent = j.errors.toLocaleString();
  $("errors").classList.toggle("bad", j.errors > 0);
  $("status").dataset.state = showPlan ? "idle" : j.status;
}
function enableZoom(card) {
  const frame = card.frame, modal = $("zoomPreview");
  frame.tabIndex = 0;
  frame.setAttribute("role", "button");
  frame.setAttribute("aria-label", "放大 " + card.caption.title);
  frame.onclick = () => {
    if (!card.url) return;
    zoomCard = card;
    modal.querySelector("strong").textContent = card.caption.title;
    modal.querySelector("img").src = card.url;
    modal.showModal();
  };
  frame.onkeydown = e => {
    if (e.key === "Enter" || e.key === " ") { e.preventDefault(); frame.click(); }
  };
}
function describeInstance(card, instance) {
  const p = instance.paths || {};
  const warning = instance.hasErrors || instance.attempt > 1;
  card.el.style.order = $("priorityPreview").checked && warning ? "-1" : "";
  card.el.classList.toggle("attention", !!warning);
  const details = [instance.attempt > 1 ? "重试 " + (instance.attempt - 1) : "", instance.hasErrors ? "请求异常" : "",
    p.number ? "路径 " + p.number + "/" + p.count : "", p.step ? "步骤 " + p.step + "/" + p.steps : "",
    card.time ? Math.max(0,Math.floor((Date.now()-card.time)/1000)) + " 秒前" : "等待画面"];
  card.caption.replaceChildren(create("span",card.caption.title),create("small",details.filter(Boolean).join(" · ")));
}
function setupWorkspace() {
  $("switchPanel").onclick = () => {
    showPlan = !showPlan;
    renderRunSummary(latestJob);
    document.querySelector(".monitor").scrollTop = 0;
  };
  $("helpConfig").onclick = () => $("configHelp").showModal();
  $("openResult").onclick = () => openReport(currentId).catch(show);
  $("showErrors").onclick = () => {
    $("filter").value = "bad";
    $("filter").dispatchEvent(new Event("change"));
    $("timeline").scrollIntoView({block:"start"});
    $("filter-trigger").focus({preventScroll:true});
  };
  $("zoomPreview").onclose = () => {
    zoomCard = null;
    $("zoomPreview").querySelector("img").removeAttribute("src");
  };
  for (const button of document.querySelectorAll("[data-size]")) {
    button.onclick = () => {
      $("screens").dataset.size = button.dataset.size;
      for (const b of button.parentElement.children) b.setAttribute("aria-pressed", String(b === button));
    };
  }
  $("gridToggle").onclick = () => $("gridToggle").setAttribute("aria-pressed", String($("screens").classList.toggle("grid")));
  document.addEventListener("keydown", e => {
    if (e.defaultPrevented || e.isComposing || e.repeat || e.shiftKey || document.querySelector("dialog[open]")) return;
    const current = document.documentElement.dataset.view;
    if (e.altKey && !e.ctrlKey && !e.metaKey) {
      if (/^[1-4]$/.test(e.key)) gameTrailShowView(["workspace","replays","reports","settings"][Number(e.key)-1]);
      else if (e.code === "KeyB" && current === "workspace") $("toggleConfig").click();
      else return;
    } else if ((e.ctrlKey || e.metaKey) && !e.altKey) {
      if (e.key === "Enter" && current === "workspace" && !$("start").disabled) $("start").click();
      else if (e.code === "KeyF") {
        const input = document.querySelector(".view:not([hidden]) input[type=search]:not([hidden])");
        const target = input?.getClientRects().length ? input : document.querySelector("#reportsView:not([hidden]) #report input[type=search]");
        if (!target) return;
        target.focus();
        target.select();
      } else return;
    } else return;
    e.preventDefault();
  });
}
