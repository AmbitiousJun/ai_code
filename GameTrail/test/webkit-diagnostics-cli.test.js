const assert = require('node:assert/strict');
const { execFile } = require('node:child_process');
const { mkdtemp, readFile, readdir, rm, writeFile } = require('node:fs/promises');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');
const { pathToFileURL } = require('node:url');
const { promisify } = require('node:util');
const { makeReport } = require('../scripts/webkit-diagnostics/report.js');
const { startDiagnosticsServer } = require('../scripts/webkit-diagnostics/server.cjs');

const exec = promisify(execFile);
const cliFile = path.join(__dirname, '../scripts/webkit-diagnostics/cli.cjs');
const cli = (...args) => exec(process.execPath, [cliFile, ...args], { timeout: 60_000 });

async function temporaryDirectory(t) {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'webkit-diagnostics-'));
  t.after(() => rm(directory, { force: true, recursive: true }));
  return directory;
}

function get(server, route, method = 'GET') {
  const { hostname, port } = new URL(server.url);
  return new Promise((resolve, reject) => {
    const request = http.request({ hostname, port, path: route, method }, response => {
      let body = '';
      response.setEncoding('utf8');
      response.on('data', chunk => { body += chunk; });
      response.on('error', reject);
      response.on('end', () => resolve({ status: response.statusCode, headers: response.headers, body }));
    });
    request.on('error', reject);
    request.end();
  });
}

function capabilities(supported) {
  const context = {
    available: true,
    extensions: supported ? ['WEBGL_compressed_texture_astc'] : [],
    astc: { supported, profiles: supported ? ['ldr'] : [], render: supported ? 'pass' : 'unsupported' },
  };
  return { webgl1: context, webgl2: context };
}

test('diagnostics server is loopback-only by default and serves only read-only diagnostic files', async t => {
  const server = await startDiagnosticsServer({ port: 0 });
  t.after(() => server.close());
  assert.equal(new URL(server.url).hostname, '127.0.0.1');

  const routes = [
    ['/', 'text/html'],
    ['/index.html?view=diagnostics', 'text/html'],
    ['/style.css', 'text/css'],
    ['/app.js', 'text/javascript'],
    ['/probe.js', 'text/javascript'],
    ['/report.js', 'text/javascript'],
  ];
  const responses = await Promise.all(routes.map(([route]) => get(server, route)));
  for (const [index, response] of responses.entries()) {
    assert.equal(response.status, 200, routes[index][0]);
    assert.equal(response.headers['content-type'], `${routes[index][1]}; charset=utf-8`);
    assert.equal(response.headers['cache-control'], 'no-store');
    assert.match(response.headers['content-security-policy'], /default-src 'none'/);
    assert.ok(response.body.length > 0);
  }
  assert.match(responses[0].body, /WebKit 能力诊断/);
  const head = await get(server, '/', 'HEAD');
  assert.equal(head.status, 200);
  assert.equal(head.body, '');
  assert.equal(head.headers['content-length'], responses[0].headers['content-length']);

  for (const route of ['/cli.cjs', '/../package.json', '/%2e%2e%2fpackage.json', '/dist/capture.json']) {
    assert.equal((await get(server, route)).status, 404, route);
  }
  const post = await get(server, '/', 'POST');
  assert.equal(post.status, 405);
  assert.equal(post.headers.allow, 'GET, HEAD');
});

test('diagnostics CLI diffs local reports and reports usage or invalid input', async t => {
  const directory = await temporaryDirectory(t);
  const baseline = path.join(directory, 'base.json');
  const candidate = path.join(directory, 'candidate.json');
  await Promise.all([
    writeFile(baseline, JSON.stringify(makeReport('Safari baseline', capabilities(true)))),
    writeFile(candidate, JSON.stringify(makeReport('WebKit candidate', capabilities(false)))),
  ]);

  const { stdout, stderr } = await cli('diff', baseline, candidate);
  assert.equal(stderr, '');
  assert.match(stdout, /Safari baseline/);
  assert.match(stdout, /WebKit candidate/);
  assert.match(stdout, /webgl1\.astc\.supported[^\n]*true → false/);
  assert.match((await cli('--help')).stdout, /capture.*serve.*diff/s);
  await assert.rejects(cli('capture', '--device', 'android'), { code: 1, stderr: /--device/ });
  await assert.rejects(cli('serve', '--port', '65536'), { code: 1, stderr: /--port/ });
  await assert.rejects(cli('serve', '--host', 'example.invalid'), { code: 1, stderr: /--host/ });
  await assert.rejects(cli('diff', baseline, path.join(directory, 'missing.json')), { code: 1, stderr: /missing\.json/ });
  await writeFile(candidate, 'not JSON');
  await assert.rejects(cli('diff', baseline, candidate), { code: 1, stderr: /candidate\.json/ });
});

test('installed WebKit captures a preset and the diagnostic page downloads and compares reports', {
  skip: process.env.GAMETRAIL_WEBKIT_DIAGNOSTICS_BROWSER !== '1',
  timeout: 90_000,
}, async t => {
  const directory = await temporaryDirectory(t);
  const { stdout } = await cli('capture', '--out', directory, '--device', 'ios');
  const file = `${process.platform}-ios.json`;
  assert.deepEqual(await readdir(directory), [file]);
  assert.ok(stdout.includes(file));
  const output = JSON.parse(await readFile(path.join(directory, file), 'utf8'));
  assert.equal(output.label, `${process.platform}-ios`);
  assert.equal(output.meta.preset.id, 'ios');
  assert.equal(output.meta.headless, true);
  assert.equal(output.meta.serviceWorkers, 'block');
  assert.equal(output.meta.locale, 'en-US');
  assert.ok(output.meta.engine.version);
  assert.ok(output.meta.driver.version);
  assert.equal(typeof output.capabilities.webgl1.available, 'boolean');
  assert.equal(typeof output.capabilities.webgl2.available, 'boolean');

  process.env.PLAYWRIGHT_BROWSERS_PATH ||= '0';
  const { webkit } = require(process.platform === 'win32' ? 'webkit-win' : 'playwright');
  const server = await startDiagnosticsServer({ port: 0 });
  t.after(() => server.close());
  const browser = await webkit.launch();
  t.after(() => browser.close());
  const fileUrl = pathToFileURL(path.join(path.dirname(cliFile), 'index.html')).href;
  for (const url of [server.url, fileUrl]) {
    const page = await browser.newPage({ viewport: { width: 390, height: 664 } });
    await page.goto(url);
    await page.locator('#baseline-label').selectOption('safari-ios');
    const [download] = await Promise.all([
      page.waitForEvent('download'),
      page.getByRole('link', { name: '下载 JSON' }).click(),
    ]);
    assert.equal(download.suggestedFilename(), 'safari-ios.json');
    const manual = JSON.parse(await readFile(await download.path(), 'utf8'));
    assert.equal(manual.label, 'safari-ios');
    assert.equal(manual.meta.mode, 'manual');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390);

    await page.locator('#baseline-file').setInputFiles({
      name: 'manual.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(manual)),
    });
    await page.locator('#candidate-file').setInputFiles(path.join(directory, file));
    await page.getByRole('button', { name: '比较能力' }).click();
    await page.locator('#report-diff').waitFor();
    assert.match(await page.locator('#report-diff').textContent(), /safari-ios[\s\S]*webgl1 ASTC/);
    await page.close();
  }
});
