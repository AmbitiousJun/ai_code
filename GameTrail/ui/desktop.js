// Explicit same-origin capabilities work in Wails HTTP windows and leave
// normal browser development unchanged.
window.gameTrailDesktopReady = (async () => {
  const response = await fetch('/api/desktop/status').catch(() => null);
  if (response?.status !== 204 || window.__gameTrailDesktop) return;
  window.__gameTrailDesktop = true;
  // Our loopback pages do not load Wails' asset-server runtime. Release
  // queued ExecJS calls (including MCP) once the desktop bridge is ready.
  const bridge = window.webkit?.messageHandlers?.external ?? window.chrome?.webview;
  bridge?.postMessage('wails:runtime:ready');
  const request = async (route, options) => {
    const result = await fetch(route, options);
    if (!result.ok) throw Error(await result.text() || '桌面窗口操作失败');
  };
  const open = url => request('/api/desktop/open?url=' + encodeURIComponent(url), {method:'POST'});
  window.GameTrailDesktop = {open, close:(session = location.hash.slice(1)) => request('/api/desktop/close-record?session=' + encodeURIComponent(session), {method:'POST'})};
  document.documentElement.dataset.desktop = 'true';
  const titlebar = document.querySelector('.app-titlebar');
  if (titlebar) {
    const controls = titlebar.querySelector('.window-controls');
    const windowAction = (action, edge) => request('/api/desktop/window?action=' + action + (edge ? '&edge=' + edge : ''), {method:'POST'});
    let canDrag = false, maximized = false, nativeControls = false, syncing = false;
    const syncState = async () => {
      if (syncing) return;
      syncing = true;
      try {
        const result = await fetch('/api/desktop/window?action=state', {method:'POST'});
        if (!result.ok) return;
        const state = await result.json();
        document.documentElement.dataset.platform = state.platform;
        nativeControls = state.platform === 'windows' && state.frameless;
        canDrag = nativeControls || state.platform === 'darwin';
        maximized = state.maximized;
        document.documentElement.dataset.maximized = String(maximized);
        if (controls) controls.hidden = !nativeControls;
        const maximize = controls?.querySelector('[data-window-action="toggle-maximize"]');
        if (maximize) {
          maximize.setAttribute('aria-label', maximized ? '还原窗口' : '最大化窗口');
          maximize.title = maximized ? '还原窗口' : '最大化窗口';
          maximize.dataset.maximized = String(maximized);
        }
      } catch (error) { console.error('GameTrail window state:', error); }
      finally { syncing = false; }
    };
    const act = async (action, edge) => {
      try { await windowAction(action, edge); await syncState(); }
      catch (error) { console.error('GameTrail window:', error); }
    };
    controls?.addEventListener('click', event => {
      const button = event.target.closest('[data-window-action]');
      if (button && nativeControls) void act(button.dataset.windowAction);
    });
    const draggable = target => target instanceof Element && target.closest('[data-window-drag]') &&
      !target.closest('button,select,input,textarea,a,[contenteditable]:not([contenteditable="false"]),[data-window-action]');
    let pendingDrag = null;
    const resizeEdge = event => {
      if (!nativeControls || maximized) return '';
      const width = document.documentElement.clientWidth, height = document.documentElement.clientHeight;
      // Avoid the scrollbar gutter, while preserving native-sized edge targets.
      if (event.clientX >= width || event.clientY >= height) return '';
      const x = event.clientX < 5 ? 'w' : width - event.clientX < 5 ? 'e' : '';
      const y = event.clientY < 5 ? 'n' : height - event.clientY < 5 ? 's' : '';
      return x || y ? y + x + '-resize' : '';
    };
    document.addEventListener('mousedown', event => {
      if (!canDrag || event.button !== 0) return;
      const edge = resizeEdge(event);
      if (edge) { event.preventDefault(); void act('resize', edge); return; }
      if (draggable(event.target) && event.detail === 1) pendingDrag = {x:event.clientX, y:event.clientY};
    }, true);
    document.addEventListener('mousemove', event => {
      if (!canDrag) return;
      const edge = resizeEdge(event);
      if (nativeControls) document.documentElement.style.cursor = edge;
      if (pendingDrag && event.buttons === 1 && Math.hypot(event.clientX-pendingDrag.x, event.clientY-pendingDrag.y) >= 3) {
        pendingDrag = null;
        event.preventDefault();
        void act('drag');
      }
    }, true);
    window.addEventListener('mouseup', () => { pendingDrag = null; }, true);
    window.addEventListener('blur', () => { pendingDrag = null; document.documentElement.style.cursor = ''; });
    titlebar.addEventListener('dblclick', event => {
      if (nativeControls && draggable(event.target)) { event.preventDefault(); void act('toggle-maximize'); }
    });
    window.addEventListener('resize', syncState);
    window.addEventListener('focus', syncState);
    await syncState();
  }
  document.addEventListener('click', async event => {
    const anchor = event.target.closest('a');
    if (!anchor) return;
    if (anchor.download) {
      event.preventDefault();
      const blob = await (await fetch(anchor.href)).blob();
      await request('/api/desktop/save?name=' + encodeURIComponent(anchor.download), {method:'POST', body:blob});
      return;
    }
    const target = new URL(anchor.href, location.href);
    if (target.origin !== location.origin || anchor.target === '_blank') {
      event.preventDefault();
      await open(target.href);
    }
  }, true);
})();
