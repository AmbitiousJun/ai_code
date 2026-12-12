const { randomUUID } = require('node:crypto');
const { mkdir, readFile, rename, rm, writeFile } = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { parseArgs } = require('node:util');
const { abortable, closeBorrowedBrowser, closeBrowser } = require('../../src/browser-lifecycle');
const presets = require('../../internal/service/presets.json');
const { formatDiff, makeReport } = require('./report.js');
const { startDiagnosticsServer } = require('./server.cjs');

const deviceIds = ['mac', 'ios', 'ios-wide'];
const timeout = 30_000;
const defaultDirectory = path.resolve(__dirname, '../../.runtime/webkit-diagnostics');
const loopback = '127.0.0.1';
const usage = `用法
  node scripts/webkit-diagnostics/cli.cjs capture [--out DIR] [--device mac|ios|ios-wide|all]
  node scripts/webkit-diagnostics/cli.cjs serve [--host 127.0.0.1] [--port 8765]
  node scripts/webkit-diagnostics/cli.cjs diff BASE.json CANDIDATE.json`;

function loadDriver() {
  process.env.PLAYWRIGHT_BROWSERS_PATH ||= '0';
  const name = process.platform === 'win32' ? 'webkit-win' : 'playwright';
  try {
    return { name, version: require(`${name}/package.json`).version, browserType: require(name).webkit };
  } catch (error) {
    throw new Error(`无法加载 ${name}，请在项目根目录运行 npm ci · ${describeError(error)}`);
  }
}

function describeError(error) {
  return String(error?.message || error).replace(/wss?:\/\/\S+/g, '[WebKit 连接地址]');
}

async function releaseServer(server) {
  await closeBrowser(server, undefined, undefined, () => server.kill().catch(() => {}), false);
}

async function launchBrowser(browserType, windows) {
  const open = () => browserType.launchServer({ headless: true, host: loopback, timeout });
  let server;
  try {
    server = await open();
  } catch (error) {
    throw new Error(`启动无头 WebKit 失败 · ${describeError(error)}`);
  }
  if (!windows) return { server };

  const { warmupWebKit } = require('../../src/webkit-warmup');
  try {
    // Playwright keeps the warmup connection and its canvas alive until the server closes.
    await warmupWebKit(browserType, server, AbortSignal.timeout(10_000));
    return { server, graphicsWarmup: { status: 'passed' } };
  } catch (error) {
    await releaseServer(server);
    const { startupStage: stage, startupCode: code } = error;
    if (stage !== 'validate' || !['unavailable', 'context-lost', 'texture-units', 'readback', 'timeout'].includes(code)) {
      throw new Error(`Windows WebKit 预热失败 · ${stage || 'unknown'}/${code || 'unknown'} · ${describeError(error)}`);
    }
    process.stderr.write(`Windows WebKit 图形预热未通过（${code}），将启动新浏览器采集能力。\n`);
    try {
      return { server: await open(), graphicsWarmup: { status: 'failed', stage, code } };
    } catch (restartError) {
      throw new Error(`Windows WebKit 预热后重新启动失败 · ${describeError(restartError)}`);
    }
  }
}

async function collectPreset(device, diagnostic, driver, session) {
  const { id, name, engine, defaultBrowserType, locale = 'en-US', ...options } = device;
  const serviceWorkers = 'block';
  let browser;
  let context;
  let stage = 'connect';
  try {
    browser = await driver.browserType.connect(session.server.wsEndpoint(), { timeout });
    const budget = AbortSignal.timeout(timeout);
    const wait = work => abortable(work, budget);
    stage = 'context';
    context = await wait(() => browser.newContext({ ...options, locale, serviceWorkers }));
    const version = browser.version();
    const origin = new URL(diagnostic.url).origin;
    await wait(() => context.route('**/*', route => {
      return new URL(route.request().url()).origin === origin ? route.continue() : route.abort();
    }));
    stage = 'page';
    const page = await wait(() => context.newPage());
    stage = 'navigate';
    const response = await wait(() => page.goto(diagnostic.url, { waitUntil: 'domcontentloaded', timeout }));
    if (!response?.ok()) throw new Error(`诊断页面返回 HTTP ${response?.status() ?? '无响应'}`);
    stage = 'probe';
    const capabilities = await wait(() => page.evaluate(() => {
      const capture = globalThis.webkitDiagnosticsCapture;
      if (!capture) throw new Error('诊断页面未能加载采集脚本');
      return capture;
    }));
    return makeReport(`${process.platform}-${id}`, capabilities, {
      mode: 'playwright',
      host: { platform: process.platform, arch: process.arch, release: os.release(), version: os.version() },
      engine: { name: engine, version },
      driver: { name: driver.name, version: driver.version, nodeVersion: process.versions.node },
      preset: device,
      headless: true,
      locale,
      serviceWorkers,
      ...(session.graphicsWarmup && { graphicsWarmup: session.graphicsWarmup }),
    });
  } catch (error) {
    throw new Error(`${name} (${id}) · ${stage} · ${describeError(error)}`);
  } finally {
    if (browser) await closeBorrowedBrowser(browser, context);
  }
}

async function saveReport(directory, report) {
  const destination = path.join(directory, `${report.label}.json`);
  const temporary = `${destination}.${randomUUID()}.tmp`;
  try {
    await writeFile(temporary, `${JSON.stringify(report, null, 2)}\n`, { flag: 'wx' });
    await rename(temporary, destination);
  } finally {
    await rm(temporary, { force: true });
  }
  return destination;
}

async function capture(directory, device) {
  if (device !== 'all' && !deviceIds.includes(device)) {
    throw new Error('--device 需要 mac、ios、ios-wide 或 all');
  }
  const driver = loadDriver();
  const windows = process.platform === 'win32';
  const selected = device === 'all' ? deviceIds : [device];
  await mkdir(directory, { recursive: true });
  const diagnostic = await startDiagnosticsServer({ port: 0 });
  const errors = [];
  let shared;
  try {
    if (windows) shared = await launchBrowser(driver.browserType, windows);
    for (const id of selected) {
      let session = shared;
      try {
        session ||= await launchBrowser(driver.browserType, windows);
        const preset = presets.find(item => item.id === id && item.engine === 'webkit');
        if (!preset) throw new Error(`缺少 WebKit 预设 ${id}`);
        const report = await collectPreset(preset, diagnostic, driver, session);
        process.stdout.write(`${await saveReport(directory, report)}\n`);
      } catch (error) {
        errors.push(describeError(error));
      } finally {
        if (session && !shared) await releaseServer(session.server);
      }
    }
  } finally {
    try {
      if (shared) await releaseServer(shared.server);
    } finally {
      await diagnostic.close();
    }
  }
  if (errors.length) throw new Error(errors.join('\n'));
}

async function serve(host, portValue) {
  if (!/^\d+$/.test(portValue)) throw new Error('--port 需要 0 到 65535 之间的整数');
  const diagnostic = await startDiagnosticsServer({ host, port: Number(portValue) });
  process.stdout.write(`WebKit 诊断页面 · ${diagnostic.url}\n`);
  if (host === '0.0.0.0' || host === '::') {
    process.stdout.write('手机可以使用此电脑的局域网 IP 和相同端口访问。\n');
  }
  let stop;
  try {
    await new Promise(resolve => {
      stop = resolve;
      process.on('SIGINT', stop);
      process.on('SIGTERM', stop);
    });
  } finally {
    process.removeListener('SIGINT', stop);
    process.removeListener('SIGTERM', stop);
    await diagnostic.close();
  }
}

async function readReport(file) {
  try {
    return JSON.parse(await readFile(file, 'utf8'));
  } catch (error) {
    throw new Error(`无法读取报告 ${file} · ${error.message}`);
  }
}

async function main([command, ...args]) {
  if ([undefined, '--help', '-h', 'help'].includes(command)) {
    process.stdout.write(`${usage}\n`);
    return;
  }
  if (command === 'capture') {
    const { values } = parseArgs({ args, options: { out: { type: 'string' }, device: { type: 'string' } } });
    if (values.out === '') throw new Error('--out 需要非空目录路径');
    await capture(values.out === undefined ? defaultDirectory : path.resolve(values.out), values.device ?? 'all');
  } else if (command === 'serve') {
    const { values } = parseArgs({ args, options: { host: { type: 'string' }, port: { type: 'string' } } });
    await serve(values.host ?? loopback, values.port ?? '8765');
  } else if (command === 'diff' && args.length === 2) {
    const [baseline, candidate] = await Promise.all(args.map(readReport));
    process.stdout.write(`${formatDiff(baseline, candidate).trimEnd()}\n`);
  } else {
    throw new Error(usage);
  }
}

main(process.argv.slice(2)).catch(error => {
  process.stderr.write(`${error.message}\n`);
  process.exitCode = 1;
});
