'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const { makeReport, compareReports, formatDiff } = require('../scripts/webkit-diagnostics/report.js');

const gl = () => ({ available: true, extensions: ['z', 'a', 'a'], astc: { supported: true, profiles: ['ldr', 'hdr'], render: 'pass' } });
const capabilities = () => ({ webgl1: gl(), webgl2: gl() });

test('报告规范化集合并隔离输入', () => {
  const caps = capabilities();
  const report = makeReport('mac', caps, { platform: 'darwin' });
  assert.deepEqual(report.capabilities.webgl1.extensions, ['a', 'z']);
  assert.deepEqual(report.capabilities.webgl1.astc.profiles, ['hdr', 'ldr']);
  caps.webgl1.astc.render = 'fail';
  assert.equal(report.capabilities.webgl1.astc.render, 'pass');
  assert.equal(report.schemaVersion, 1);
  assert.ok(Number.isFinite(Date.parse(report.capturedAt)));
});

test('只比较能力，区分未采集和 false，按路径稳定排序', () => {
  const a = makeReport('基准', capabilities(), { platform: 'a' });
  const b = makeReport('候选', capabilities(), { platform: 'b' });
  b.capabilities.webgl1.astc.render = 'fail';
  b.capabilities.webgl1.extra = false;
  b.capabilities.webgl2.extensions.reverse();
  assert.deepEqual(compareReports(a, b), [
    { path: 'webgl1.astc.render', before: 'pass', after: 'fail' },
    { path: 'webgl1.extra', before: undefined, after: false }
  ]);
  const output = formatDiff(a, b);
  assert.match(output, /基准 → 候选/);
  assert.match(output, /未采集 → false/);
  assert.match(output, /webgl1\.astc\.render/);
  assert.match(output, /基准 · a · 采集时间/);
  assert.doesNotMatch(output, /"platform"/);
});

test('拒绝不完整、非法和不支持版本的报告', () => {
  assert.throws(() => makeReport('', capabilities()));
  assert.throws(() => makeReport('x', {}));
  const caps = capabilities();
  caps.webgl1.astc.render = 'unknown';
  assert.throws(() => makeReport('x', caps));
  const report = makeReport('x', capabilities());
  report.schemaVersion = 2;
  assert.throws(() => compareReports(report, report));
});

test('浏览器全局提供相同 API', () => {
  const context = vm.createContext({});
  vm.runInContext(fs.readFileSync(require.resolve('../scripts/webkit-diagnostics/report.js'), 'utf8'), context);
  assert.equal(typeof context.WebKitReport.makeReport, 'function');
  assert.equal(typeof context.WebKitReport.compareReports, 'function');
  assert.equal(typeof context.WebKitReport.formatDiff, 'function');
});


test('摘要始终显示 ASTC 状态，列表变化仅展示增删', () => {
  const a = makeReport('a', capabilities());
  const b = makeReport('b', capabilities());
  for (const report of [a, b]) {
    report.capabilities.webgl1.astc = { supported: null, profiles: [], render: 'unavailable' };
  }
  a.capabilities.webgl1.compressedTextureFormats = [1, 2];
  b.capabilities.webgl1.compressedTextureFormats = [2, 3];
  b.capabilities.webgl1.extensions = ['z', 'new'];
  const output = formatDiff(a, b);
  assert.match(output, /webgl1 ASTC.*unavailable/);
  assert.match(output, /webgl2 ASTC.*pass/);
  assert.match(output, /compressedTextureFormats：减少 \[1\]；增加 \[3\]/);
  assert.match(output, /extensions：减少 \["a"\]；增加 \["new"\]/);
});


test('环境摘要简明展示采集环境', () => {
  const report = makeReport('darwin-mac', capabilities(), {
    host: { platform: 'darwin', arch: 'arm64', version: 'long kernel version' },
    driver: { name: 'playwright', version: '1.48.2' }, engine: { name: 'webkit', version: '18.0' },
    preset: { id: 'mac', viewport: { width: 1200, height: 800 } }
  });
  const text = formatDiff(report, report);
  assert.match(text, /darwin-mac · darwin arm64 · playwright 1\.48\.2 · webkit 18\.0 · mac · 采集时间/);
  assert.doesNotMatch(text, /long kernel version|viewport/);
});
