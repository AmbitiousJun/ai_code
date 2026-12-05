(() => {
  const views = ["workspace", "replays", "reports", "settings"];
  function showView(name, focus = true) {
    if (!views.includes(name)) return;
    document.documentElement.dataset.view = name;
    for (const view of views)
      document.getElementById(view + "View").hidden = view !== name;
    for (const button of document.querySelectorAll("[data-view]")) {
      if (button.dataset.view === name)
        button.setAttribute("aria-current", "page");
      else button.removeAttribute("aria-current");
    }
    if (focus)
      document
        .querySelector("#" + name + "View h1")
        ?.focus({ preventScroll: true });
    document.dispatchEvent(new Event("gametrail:viewchange"));
  }
  window.gameTrailShowView = showView;
  for (const button of document.querySelectorAll("[data-view], [data-go]"))
    button.addEventListener("click", () =>
      showView(button.dataset.view || button.dataset.go),
    );
  document.getElementById("toggleConfig").addEventListener("click", (event) => {
    const collapsed = document
      .getElementById("workspaceView")
      .classList.toggle("config-collapsed");
    event.currentTarget.setAttribute("aria-expanded", String(!collapsed));
    event.currentTarget.querySelector("span").textContent = collapsed ? "显示配置" : "收起配置";
  });
  showView("workspace", false);
})();
