// Explicit same-origin capabilities work in Wails HTTP windows and leave
// normal browser development unchanged.
window.gameTrailDesktopReady = (async () => {
  const response = await fetch('/api/desktop/status').catch(() => null);
  if (response?.status !== 204 || window.__gameTrailDesktop) return;
  window.__gameTrailDesktop = true;
  const request = async (route, options) => {
    const result = await fetch(route, options);
    if (!result.ok) throw Error(await result.text() || '桌面窗口操作失败');
  };
  const open = url => request('/api/desktop/open?url=' + encodeURIComponent(url), {method:'POST'});
  window.GameTrailDesktop = {open, close:() => request('/api/desktop/close-record', {method:'POST'})};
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
