(() => {
  const byId = id => document.getElementById(id);
  const baselineLabel = byId('baseline-label');
  const captureStatus = byId('capture-status');
  const collectButton = byId('capture-again');
  const downloadLink = byId('download-report');
  const baselineFile = byId('baseline-file');
  const candidateFile = byId('candidate-file');
  const compareButton = byId('compare-reports');
  const compareStatus = byId('compare-status');
  const diffOutput = byId('report-diff');
  const graphicsKeys = ['webgl1', 'webgl2'];
  const astcStates = new Map([
    ['pass', 'ASTC 渲染通过'],
    ['fail', 'ASTC 渲染未通过'],
    ['unsupported', 'ASTC 扩展不可用'],
    ['unavailable', 'WebGL 上下文不可用'],
    ['error', 'ASTC 检测出错'],
  ]);

  let capabilities;
  let capturedAt;
  let downloadUrl;
  let comparing = false;
  const userAgent = navigator.userAgent;
  const safariVersion = /Version\/([\d.]+).*Safari\//.exec(userAgent)?.[1];

  if (!safariVersion) baselineLabel.value = 'browser-manual';
  else if (/iPad/.test(userAgent) || (/Macintosh/.test(userAgent) && navigator.maxTouchPoints > 1)) {
    baselineLabel.value = 'safari-ipados';
  } else if (/iPhone|iPod/.test(userAgent)) {
    baselineLabel.value = 'safari-ios';
  }

  function showGraphics(key, webgl, pending) {
    const card = byId(key);
    const result = card.querySelector('[data-field="result"]');
    const detail = card.querySelector('[data-field="detail"]');
    const astc = webgl?.astc;
    const state = astc?.render;
    result.textContent = pending ? '正在检测 ASTC…' : astcStates.get(state) || '未获得检测结果';
    result.dataset.state = state || '';
    if (pending || !astc) {
      detail.textContent = '';
      return;
    }
    const parts = [];
    if (astc.supported === true) parts.push('扩展已公开');
    if (astc.profiles?.length) parts.push(astc.profiles.join(' / '));
    if (webgl.available) parts.push(`${webgl.extensions.length} 项 WebGL 扩展`);
    detail.textContent = parts.join(' · ');
  }

  function updateDownload() {
    if (downloadUrl) URL.revokeObjectURL(downloadUrl);
    downloadLink.hidden = true;
    if (!capabilities) return;
    const label = baselineLabel.value;
    const report = globalThis.WebKitReport.makeReport(label, capabilities, {
      mode: 'manual',
      engine: { name: safariVersion ? 'Safari' : 'browser', version: safariVersion || null },
      secureContext: globalThis.isSecureContext === true,
    });
    report.capturedAt = capturedAt;
    const file = new Blob([JSON.stringify(report, null, 2), '\n'], { type: 'application/json' });
    downloadUrl = URL.createObjectURL(file);
    downloadLink.href = downloadUrl;
    downloadLink.download = `${label}.json`;
    downloadLink.hidden = false;
  }

  function startCapture() {
    capabilities = undefined;
    collectButton.disabled = true;
    captureStatus.classList.remove('error');
    captureStatus.textContent = '正在采集能力…';
    updateDownload();
    graphicsKeys.forEach(key => showGraphics(key, undefined, true));
    const capture = Promise.resolve().then(() => globalThis.collectWebKitCapabilities());
    globalThis.webkitDiagnosticsCapture = capture;
    capture.then(result => {
      capabilities = result;
      capturedAt = new Date().toISOString();
      graphicsKeys.forEach(key => showGraphics(key, result[key], false));
      updateDownload();
      captureStatus.textContent = '采集完成，可下载报告。';
    }).catch(error => {
      captureStatus.classList.add('error');
      captureStatus.textContent = `采集失败 · ${error.message}`;
      graphicsKeys.forEach(key => showGraphics(key, undefined, false));
    }).finally(() => { collectButton.disabled = false; });
  }

  function updateCompareButton() {
    compareButton.disabled = comparing || !baselineFile.files[0] || !candidateFile.files[0];
  }

  async function compare() {
    const baseline = baselineFile.files[0];
    const candidate = candidateFile.files[0];
    if (!baseline || !candidate) return;
    comparing = true;
    updateCompareButton();
    baselineFile.disabled = candidateFile.disabled = true;
    compareStatus.classList.remove('error');
    compareStatus.textContent = '正在比较…';
    diffOutput.hidden = true;
    try {
      const [first, second] = await Promise.all([readReport(baseline), readReport(candidate)]);
      diffOutput.textContent = globalThis.WebKitReport.formatDiff(first, second);
      diffOutput.hidden = false;
      compareStatus.textContent = '比较完成。';
    } catch (error) {
      compareStatus.classList.add('error');
      compareStatus.textContent = `无法比较 · ${error.message}`;
    } finally {
      comparing = false;
      baselineFile.disabled = candidateFile.disabled = false;
      updateCompareButton();
    }
  }

  async function readReport(file) {
    try {
      return JSON.parse(await file.text());
    } catch {
      throw new Error(`${file.name} 需要是有效的 JSON 报告`);
    }
  }

  function clearComparison() {
    diffOutput.hidden = true;
    compareStatus.textContent = '';
    updateCompareButton();
  }

  baselineLabel.addEventListener('change', updateDownload);
  collectButton.addEventListener('click', startCapture);
  baselineFile.addEventListener('change', clearComparison);
  candidateFile.addEventListener('change', clearComparison);
  compareButton.addEventListener('click', compare);
  startCapture();
})();
