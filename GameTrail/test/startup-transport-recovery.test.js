const test = require('node:test');
const assert = require('node:assert/strict');
const {EventEmitter} = require('node:events');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {createNetworkObservation} = require('../src/network-observation');

function failedRequest(message) {
  return {method: () => 'POST', url: () => 'https://user:secret@example.invalid/login?token=private',
    resourceType: () => 'fetch', isNavigationRequest: () => false, failure: () => ({errorText: message})};
}

function runnerHarness({platform = 'win32', engine = 'webkit', phase = 'replay', load, interact} = {}) {
  const contexts = [], recoveries = [], events = [];
  let currentObserved, currentSignal;
  const browserType = {
    executablePath: () => __filename,
    launchServer: async () => ({wsEndpoint: () => 'local', once() {}}),
    connect: async () => {
      const browser = new EventEmitter();
      browser.close = async () => {};
      browser.newContext = async () => {
        const context = new EventEmitter(), page = new EventEmitter();
        context.addInitScript = context.route = async () => {};
        context.newPage = async () => page; context.pages = () => [page];
        context.close = async () => {context.closed = true;};
        page.frames = () => []; page.screenshot = async () => Buffer.from(''); page.isClosed = () => false;
        contexts.push(context); return context;
      };
      return browser;
    },
  };
  const sourceDir = path.resolve(__dirname, '../src'), module = {exports: {}};
  const lifecycle = require('../src/browser-lifecycle');
  const requireMock = name => name === 'playwright' ? {webkit: browserType, chromium: browserType}
    : name === 'webkit-win' ? {webkit: browserType}
    : name === './explore' ? {loadEntry: async (page, observed, seconds, signal) => {
      currentObserved = observed; currentSignal = signal;
      return load?.({context: contexts.at(-1), observed, signal, attempt: contexts.length});
    }, sleep: async () => {}}
    : name === './browser-lifecycle' ? {...lifecycle, closeBrowser: async (_server, browser, context) => {await context.close(); await browser.close();}}
    : name.startsWith('./') ? require(path.resolve(sourceDir, name)) : require(name);
  vm.runInNewContext(fs.readFileSync(path.join(sourceDir, 'runner.js'), 'utf8'), {
    module, exports: module.exports, require: requireMock, process: {platform, env: {}}, __dirname: sourceDir,
    AbortSignal, AbortController, Buffer, Date, Error, Promise, Set, WeakSet, URL, setInterval, clearInterval,
  });
  const controller = new AbortController();
  const run = () => module.exports.runOne({device: {engine}, vars: {}, phase},
    {explore: false, waitSeconds: 1}, {lookup: async () => undefined}, controller.signal,
    e => events.push(e), [], 'unused', undefined,
    {interact: async () => interact?.(contexts.at(-1), currentObserved, currentSignal)},
    {sharedWebKit: true, probeMs: 1000, stallMs: 5000,
      acquireBrowser: async () => ({endpoint: 'local'}), recover: async info => {
        recoveries.push(info);
        return recoveries.length <= 2 ? {retry: true} : {retry: false, code: 'ENGINE_REPLAY_EXHAUSTED', message: 'exhausted'};
      }});
  return {run, contexts, recoveries, events, controller};
}

test('failed callback receives original request after terminal observation', () => {
  const context = new EventEmitter(), request = failedRequest('CURL_SEND_ERROR (55)'), order = [];
  createNetworkObservation({emit: () => order.push('emit'), onFinished: () => order.push('finish'),
    onFailed: (original, details) => {assert.equal(original, request); assert.equal(details.errorCode, 'CURL_SEND_ERROR'); order.push('callback');}}).install(context);
  context.emit('requestfailed', request);
  assert.deepEqual(order, ['finish', 'emit', 'callback']);
});

test('prepareOnly validates DOM, Cocos binding and touch without clicking, emitting or installing touch watchers', () => {
  const {installManualActions} = require('../src/manual-actions');
  let clicks = 0, emits = 0, listeners = 0;
  const canvas = {width: 100, height: 100, getBoundingClientRect: () => ({left: 0, top: 0, width: 100, height: 100})};
  const element = {getClientRects: () => [1], matches: () => false, click: () => clicks++};
  const receiver = {start() {}};
  const scene = {children: []};
  const node = {name: 'start', parent: scene, activeInHierarchy: true, children: [],
    getBoundingBoxToWorld: () => ({x: 40, y: 60, width: 20, height: 10}),
    getComponent: () => receiver};
  scene.children.push(node);
  const binding = {handler: 'start', component: 'Controller', target: node, emit: () => emits++};
  node._components = [{clickEvents: [binding]}];
  class CocosNode {dispatchEvent() {}}
  const originalDispatch = CocosNode.prototype.dispatchEvent;
  const window = {addEventListener() {listeners++;}, cc: {Node: CocosNode, director: {getScene: () => scene}, game: {canvas},
    view: {getViewportRect: () => ({x: 0, y: 0}), getScaleX: () => 1, getScaleY: () => 1}, v2: (x, y) => ({x, y})}};
  const document = {querySelector: () => canvas, querySelectorAll: selector => selector === 'canvas' ? [canvas] : [element], elementFromPoint: () => canvas};
  class EventTarget {addEventListener() {}}
  vm.runInNewContext('(' + installManualActions.toString() + ')()', {window, document, EventTarget});
  const initialListeners = listeners;
  const steps = [{kind: 'DOMAction', selector: '#start'},
    {kind: 'CocosBinding', path: ['start'], key: JSON.stringify(['start', 'Controller', ['start']]), args: []},
    {kind: 'CocosTouch', path: ['start'], x: .5, y: .5}];
  for (const step of steps) assert.ok(window.__gtManual.invoke(step, true, true));
  assert.equal(clicks, 0); assert.equal(emits, 0); assert.equal(listeners, initialListeners);
  assert.equal(window.__gtManual.finishTouchReplay(), undefined);
  assert.equal(CocosNode.prototype.dispatchEvent, originalDispatch);
  assert.equal(window.__gtManual.invoke(steps[0]), true); assert.equal(clicks, 1);
  assert.equal(window.__gtManual.invoke(steps[1]), true); assert.equal(emits, 1);
  node.activeInHierarchy = false;
  assert.equal(window.__gtManual.invoke(steps[1], true, true), false);
  assert.equal(window.__gtManual.invoke(steps[2], true, true), false);
});

for (const message of ['Failed sending data to the peer', 'Send failed since rewinding of the data stream failed']) {
  test(`startup POST transport failure rebuilds context and then succeeds: ${message}`, async () => {
    const h = runnerHarness({load: ({context, attempt}) => {
      if (attempt === 1) {context.emit('requestfailed', failedRequest(message)); context.emit('requestfailed', failedRequest(message));}
    }});
    await h.run();
    assert.equal(h.contexts.length, 2); assert.ok(h.contexts.every(c => c.closed));
    assert.equal(h.recoveries.length, 1); assert.equal(h.recoveries[0].kind, 'engine');
    assert.doesNotMatch(h.recoveries[0].reason, /secret|token|private|example/);
  });
}

test('navigation transport failure bypasses entry retry and uses bounded engine recovery', async () => {
  const h = runnerHarness({load: async ({observed}) => observed.entryRetry(Error('page.goto: CURL_SEND_ERROR (55) https://user:secret@example.invalid?token=private'))});
  await assert.rejects(h.run(), e => e.code === 'ENGINE_REPLAY_EXHAUSTED');
  assert.equal(h.contexts.length, 3); assert.equal(h.recoveries.length, 3);
  assert.ok(h.recoveries.every(info => info.kind === 'engine'));
});

for (const options of [
  {engine: 'chromium'}, {platform: 'darwin'}, {phase: 'record'},
  {message: 'CURL_ABORTED_BY_CALLBACK'}, {message: 'CURL_COULDNT_RESOLVE_HOST'},
  {message: 'CORS denied'}, {message: 'net::ERR_ABORTED'},
]) test(`unrelated failure or unsupported scope retains behavior: ${JSON.stringify(options)}`, async () => {
  const h = runnerHarness({...options, load: ({context}) => context.emit('requestfailed', failedRequest(options.message || 'CURL_SEND_ERROR (55)'))});
  await h.run(); assert.equal(h.contexts.length, 1); assert.equal(h.recoveries.length, 0);
});

test('failures after first dispatch do not rebuild and another context remains independent', async () => {
  const other = runnerHarness();
  const h = runnerHarness({interact: async (context, observed) => {
    observed.startupRecovery.disable();
    context.emit('requestfailed', failedRequest('CURL_SEND_ERROR (55)'));
    await other.run(); assert.equal(context.closed, undefined);
  }});
  await h.run(); assert.equal(h.recoveries.length, 0); assert.equal(other.recoveries.length, 0);
});

test('GET quiet completion and unsuccessful first-step polls retain startup recovery', async () => {
  const {BrowserSession} = require('../src/browser-session');
  let polls = 0, h;
  h = runnerHarness({interact: async (context, observed, signal) => {
    if (h.contexts.length !== 1) return;
    const frame = {evaluate: async () => {polls++; return false;}};
    const state = {page: {mainFrame: () => frame}, observed, signal, replay: {}};
    assert.equal((await BrowserSession.prototype.replayPrimitive.call({row: {vars: {}}}, 'replay-invoke', {step: {kind: 'DOMAction'}}, state)).ok, false);
    assert.equal(observed.startupRecovery.enabled, true);
    context.emit('requestfailed', failedRequest('CURL_SEND_ERROR (55)'));
  }});
  await h.run(); assert.equal(polls, 1); assert.equal(h.contexts.length, 2); assert.equal(h.recoveries.length, 1);
});

test('ready action closes startup recovery before dispatch; cancellation during prepare prevents dispatch', async () => {
  const {BrowserSession} = require('../src/browser-session');
  for (const stop of [false, true]) {
    let enabled = true, calls = 0;
    const controller = new AbortController();
    const observed = {startupRecovery: {get enabled() {return enabled;}, disable() {enabled = false;}}};
    const frame = {evaluate: async () => {
      calls++;
      if (calls === 1) {if (stop) controller.abort(Error('cancel during prepare')); return true;}
      assert.equal(enabled, false); return true;
    }};
    const run = () => BrowserSession.prototype.replayPrimitive.call({row: {vars: {}}}, 'replay-invoke', {step: {kind: 'DOMAction'}},
      {page: {mainFrame: () => frame}, observed, signal: controller.signal, replay: {}});
    if (stop) {await assert.rejects(run(), /cancel during prepare/); assert.equal(calls, 1);}
    else {assert.equal((await run()).ok, true); assert.equal(calls, 2);}
  }
});

test('pixel input closes startup recovery immediately before dispatch, while expired input retains it', async () => {
  const {BrowserSession} = require('../src/browser-session');
  for (const remaining of [0, 1000]) {
    let enabled = true, clicks = 0;
    const observed = {hasTouch: false, startupRecovery: {disable() {enabled = false;}}};
    const page = {mouse: {click: async () => {assert.equal(enabled, false); clicks++;}}};
    await BrowserSession.prototype.replayPrimitive.call({row: {device: {engine: 'webkit'}, vars: {}}}, 'replay-click',
      {step: {kind: 'PixelButton'}, template: {}, point: {x: 1, y: 2}, remaining},
      {page, observed, signal: new AbortController().signal, replay: {}});
    assert.equal(clicks, remaining ? 1 : 0); assert.equal(enabled, !remaining);
  }
});

test('navigation call log URL text cannot classify an unrelated first-line error', async () => {
  let tried = false;
  const h = runnerHarness({load: async ({observed}) => {
    if (!tried) {tried = true; await observed.entryRetry(Error('page.goto: unrelated error\nCall log:\nhttps://example.invalid/?q=CURL_SEND_ERROR'));}
  }});
  await h.run(); assert.equal(h.contexts.length, 1); assert.equal(h.recoveries[0].kind, 'entry');
});

test('stop wins over transport recovery and does not open another context', async () => {
  let h;
  h = runnerHarness({load: ({context}) => {h.controller.abort(); context.emit('requestfailed', failedRequest('CURL_SEND_ERROR (55)'));}});
  await assert.rejects(h.run()); assert.equal(h.contexts.length, 1); assert.equal(h.recoveries.length, 0);
});
