(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) module.exports = api;
  if (root) root.WebKitReport = api;
})(typeof globalThis === 'object' ? globalThis : this, function () {
  'use strict';

  const renders = new Set(['pass', 'fail', 'unsupported', 'unavailable', 'error']);
  const object = value => value !== null && typeof value === 'object' && !Array.isArray(value);

  function jsonCopy(value, name) {
    function check(v) {
      if (v === null || typeof v === 'string' || typeof v === 'boolean') return;
      if (typeof v === 'number' && Number.isFinite(v)) return;
      if (Array.isArray(v)) { v.forEach(check); return; }
      if (object(v) && (Object.getPrototypeOf(v) === Object.prototype || Object.getPrototypeOf(v) === null)) {
        Object.keys(v).forEach(key => check(v[key])); return;
      }
      throw new TypeError(`${name} 必须是 JSON 数据`);
    }
    check(value);
    return JSON.parse(JSON.stringify(value));
  }

  function normalizeCapabilities(input) {
    if (!object(input)) throw new TypeError('capabilities 必须是对象');
    const caps = jsonCopy(input, 'capabilities');
    for (const name of ['webgl1', 'webgl2']) {
      const gl = caps[name];
      if (!object(gl) || typeof gl.available !== 'boolean' || !object(gl.astc)) {
        throw new TypeError(`${name} 缺少有效的 available 或 astc`);
      }
      if (!(typeof gl.astc.supported === 'boolean' || gl.astc.supported === null) || !renders.has(gl.astc.render)) {
        throw new TypeError(`${name}.astc 状态无效`);
      }
      for (const [owner, key] of [[gl, 'extensions'], [gl.astc, 'profiles']]) {
        if (!Array.isArray(owner[key]) || owner[key].some(item => typeof item !== 'string')) {
          throw new TypeError(`${name}.${key} 必须是字符串数组`);
        }
        owner[key] = [...new Set(owner[key])].sort();
      }
    }
    return caps;
  }

  function makeReport(label, capabilities, meta = {}) {
    if (typeof label !== 'string' || !label.trim()) throw new TypeError('label 必须是非空字符串');
    if (!object(meta)) throw new TypeError('meta 必须是对象');
    return { schemaVersion: 1, label, capturedAt: new Date().toISOString(), meta: jsonCopy(meta, 'meta'), capabilities: normalizeCapabilities(capabilities) };
  }

  function validateReport(report) {
    if (!object(report) || report.schemaVersion !== 1 || typeof report.label !== 'string' || !report.label.trim() || typeof report.capturedAt !== 'string' || !Number.isFinite(Date.parse(report.capturedAt)) || !object(report.meta)) {
      throw new TypeError('报告格式无效或版本不受支持');
    }
    jsonCopy(report.meta, 'meta');
    return normalizeCapabilities(report.capabilities);
  }

  function compareReports(baseline, candidate) {
    const before = validateReport(baseline);
    const after = validateReport(candidate);
    const changes = [];
    function visit(a, b, path) {
      if (object(a) && object(b)) {
        for (const key of [...new Set([...Object.keys(a), ...Object.keys(b)])].sort()) {
          visit(a[key], b[key], path ? `${path}.${key}` : key);
        }
      } else if (JSON.stringify(a) !== JSON.stringify(b)) {
        changes.push({ path, before: a, after: b });
      }
    }
    visit(before, after, '');
    return changes;
  }

  function formatDiff(baseline, candidate) {
    const changes = compareReports(baseline, candidate);
    const show = value => value === undefined ? '未采集' : JSON.stringify(value);
    const describe = report => {
      const { host = {}, driver = {}, engine = {}, preset = {} } = report.meta;
      const parts = [report.label, [host.platform || report.meta.platform, host.arch].filter(Boolean).join(' '), [driver.name, driver.version].filter(Boolean).join(' '), [engine.name, engine.version].filter(Boolean).join(' '), preset.id || '', `采集时间：${report.capturedAt}`];
      return parts.filter(Boolean).join(' · ');
    };
    const lines = [`比较方向：基准 → 候选`, `基准：${describe(baseline)}`, `候选：${describe(candidate)}`];
    for (const name of ['webgl1', 'webgl2']) {
      const a = baseline.capabilities[name];
      const b = candidate.capabilities[name];
      lines.push(`${name} ASTC（基准 → 候选）：WebGL 可用 ${show(a.available)} → ${show(b.available)}；ASTC 支持 ${show(a.astc.supported)} → ${show(b.astc.supported)}；profiles ${show([...new Set(a.astc.profiles)].sort())} → ${show([...new Set(b.astc.profiles)].sort())}；渲染 ${show(a.astc.render)} → ${show(b.astc.render)}`);
    }
    const astc = changes.filter(change => /(^|\.)astc(\.|$)/.test(change.path));
    const other = changes.filter(change => !/(^|\.)astc(\.|$)/.test(change.path));
    const section = (title, entries) => {
      lines.push(`${title}：${entries.length ? '' : '无变化'}`);
      for (const entry of entries) {
        if (/(^|\.)(extensions|compressedTextureFormats)$/.test(entry.path) && Array.isArray(entry.before) && Array.isArray(entry.after)) {
          const removed = entry.before.filter(item => !entry.after.includes(item));
          const added = entry.after.filter(item => !entry.before.includes(item));
          lines.push(`  ${entry.path}：减少 ${show(removed)}；增加 ${show(added)}`);
        } else lines.push(`  ${entry.path}：${show(entry.before)} → ${show(entry.after)}`);
      }
    };
    section('ASTC 变化', astc);
    section('其他能力变化', other);
    return lines.join('\n');
  }
  return { makeReport, compareReports, formatDiff };
});
