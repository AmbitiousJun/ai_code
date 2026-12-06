const test = require('node:test');
const assert = require('node:assert/strict');
const {EventEmitter} = require('node:events');
const http = require('node:http');
const fs = require('node:fs');
process.env.PLAYWRIGHT_BROWSERS_PATH ||= '0';
const {createNetworkObservation, webErrorDetails} = require('../src/network-observation');

function request(url = 'https://example.invalid/api', method = 'GET') {
  return {
    url: () => url, method: () => method, resourceType: () => 'fetch',
    isNavigationRequest: () => false, failure: () => ({errorText: 'Failed sending data to the peer'}),
    body: () => { throw Error('must not read body'); },
    postData: () => { throw Error('must not read post data'); },
    allHeaders: () => { throw Error('must not read headers'); },
    sizes: () => { throw Error('must not read sizes'); },
  };
}
function harness() {
  const context = new EventEmitter(), events = [], active = new Set();
  let clock = 10;
  const observation = createNetworkObservation({emit: e => events.push(e),
    onRequest: r => active.add(r), onFinished: r => active.delete(r), now: () => clock});
  observation.install(context);
  return {context, events, active, observation, tick: value => {clock = value;}};
}
function headers(h, req, source = 'network') {
  const response = {request: () => req};
  h.events.push({...h.observation.response(response), kind: 'response', status: 200, source});
}
test('headers 200 followed by body failure stays failed and removes active request', () => {
  const h = harness(), req = request(undefined, 'POST');
  h.context.emit('request', req); headers(h, req); h.tick(24);
  h.context.emit('requestfailed', req);
  assert.deepEqual(h.events.map(e => e.completed), [false, false, false]);
  assert.equal(h.events[1].responsePhase, 'headers');
  assert.equal(h.events[2].kind, 'failed');
  assert.equal(h.events[2].errorCode, 'CURL_SEND_ERROR');
  assert.equal(h.events[2].message, 'Failed sending data to the peer');
  assert.equal(h.events[2].durationMs, 14);
  assert.equal(h.active.size, 0);
  assert.equal(new Set(h.events.map(e => e.requestId)).size, 1);
});
test('real libcurl rewind wording maps to 65 while unknown failures remain unclassified', () => {
  for (const [message, code] of [
    ['Send failed since rewinding of the data stream failed', 'CURL_SEND_FAIL_REWIND'],
    ['CURL_SEND_ERROR (55)', 'CURL_SEND_ERROR'],
    ['Unknown transport failure', undefined],
  ]) {
    const h = harness(), req = request();
    req.failure = () => ({errorText: message});
    h.context.emit('request', req); h.context.emit('requestfailed', req);
    assert.equal(h.events[1].errorCode, code);
    assert.equal(h.events[1].message, message);
  }
});
test('only requestfinished marks completed; cache response count remains one', () => {
  const h = harness(), req = request();
  h.context.emit('request', req); headers(h, req, 'cache'); h.context.emit('requestfinished', req);
  assert.equal(h.events[2].completed, true);
  assert.equal(h.events[2].kind, 'requestFinished');
  assert.equal(h.events.filter(e => e.kind === 'response' && e.status === 200 && e.source === 'cache').length, 1);
  assert.equal(h.events[2].status, undefined);
  assert.equal(h.events[2].source, undefined);
  assert.equal(h.active.size, 0);
});
test('sanitized stacks keep query/hash line and column suffixes and parentheses without treating ports as locations', () => {
  const details = webErrorDetails({error: () => ({stack:
    'Error\n at run (https://user:pass@example.invalid/app.js?token=secret:12:34)\n'
    + ' at https://example.invalid/app.js#secret:56:78\n'
    + ' at http://localhost:8080\n'
    + ' at run (https://example.invalid/app.js#secret:9:10)',
  })});
  assert.match(details.stack, /\(https:\/\/example\.invalid\/app\.js:12:34\)/);
  assert.match(details.stack, /https:\/\/example\.invalid\/app\.js:56:78/);
  assert.match(details.stack, /http:\/\/localhost:8080\//);
  assert.match(details.stack, /\(https:\/\/example\.invalid\/app\.js:9:10\)/);
  assert.doesNotMatch(details.stack, /token|secret|user:pass/);
});
test('concurrent same URL requests and separate attempts have unique opaque IDs', () => {
  const a = harness(), b = harness(), first = request(), second = request();
  a.context.emit('request', first); a.context.emit('request', second); b.context.emit('request', first);
  assert.equal(new Set([...a.events, ...b.events].map(e => e.requestId)).size, 3);
  assert.match(a.observation.attemptId, /^[0-9a-f-]{36}$/);
  assert.equal(a.events[0].resourceType, 'fetch');
  assert.equal(a.events[0].isNavigationRequest, false);
  a.tick(-5); assert.equal(a.observation.details(first).durationMs, 0);
  a.tick(NaN); assert.equal(a.observation.details(first).durationMs, 0);
});
test('web error stack and source strip URL secrets, hide websocket endpoints and limit bytes', () => {
  const details = webErrorDetails({error: () => ({
    stack: 'Error\n at https://user:password@example.invalid/app.js?token=secret#fragment:5:2\n ws://127.0.0.1/private-endpoint\n' + '中'.repeat(9000),
    fileName: 'https://user:password@example.invalid/app.js?token=secret#fragment',
    lineNumber: 5, columnNumber: 2,
  })});
  assert.ok(Buffer.byteLength(details.stack) <= 8192);
  assert.doesNotMatch(details.stack, /password|token|secret|fragment|private-endpoint|127\.0\.0\.1/);
  assert.equal(details.source, 'https://example.invalid/app.js');
  assert.equal(details.lineNumber, 5);
  assert.deepEqual(webErrorDetails({error: () => ({message: 'plain'})}), {});
  assert.deepEqual(webErrorDetails({error: () => {throw Error('cross origin');}}), {});
  assert.deepEqual(webErrorDetails({error: () => Object.defineProperty({}, 'stack', {get() {throw Error('cross origin');}})}), {});
});
test('runner preserves GET path deduplication and terminal active removal without counting finished as response', async () => {
  const vm = require('node:vm'), path = require('node:path');
  const context = new EventEmitter(), page = new EventEmitter(), browser = new EventEmitter();
  const events = [];
  context.addInitScript = async () => {};
  context.newPage = async () => page; context.pages = () => [page]; context.route = async () => {};
  context.close = async () => {}; browser.newContext = async () => context; browser.close = async () => {};
  page.frames = () => []; page.screenshot = async () => Buffer.from('');
  const first = request('http://example.invalid/resource?q=1');
  first.failure = () => ({errorText: 'unrelated network failure'});
  const duplicate = request('http://example.invalid/resource?q=2');
  const cache = {lookup: async () => undefined};
  const module = {exports: {}};
  const realRequire = require;
  const browserType = {connect: async () => browser};
  const loadEntry = async (target, observed) => {
    context.emit('request', first); context.emit('request', duplicate);
    assert.equal(observed.active.size, 1); assert.ok(observed.active.has(first));
    assert.equal(observed.paths.size, 1);
    const response = {request: () => first, url: first.url, status: () => 200};
    context.emit('response', response); // /resource is not a reusable asset: no cache body/headers calls.
    context.emit('requestfailed', first);
    assert.equal(observed.active.size, 0);
    context.emit('requestfinished', duplicate);
    assert.equal(observed.active.size, 0);
    context.emit('weberror', {error: () => {throw Error('cross-origin error accessor');}});
  };
  const sourceDir = path.resolve(__dirname, '../src');
  const requireMock = name => name === 'playwright' ? {} : name === 'webkit-win' ? {webkit: browserType}
    : name === './explore' ? {loadEntry, sleep: async () => {}}
    : name.startsWith('./') ? realRequire(path.resolve(sourceDir, name)) : realRequire(name);
  vm.runInNewContext(fs.readFileSync(path.join(sourceDir, 'runner.js'), 'utf8'), {
    module, exports: module.exports, require: requireMock, process: {platform: 'win32', env: {}},
    __dirname: sourceDir, AbortSignal, AbortController, Buffer, Date, Error, Promise, Set, WeakSet,
    URL, setInterval, clearInterval,
  });
  const result = await module.exports.runOne({device: {engine: 'webkit'}, vars: {}, phase: 'replay'},
    {explore: false, waitSeconds: 1}, cache, new AbortController().signal, e => events.push(e), [], 'unused',
    undefined, {interact: async () => {}}, {sharedWebKit: true, probeMs: 1000, stallMs: 5000,
      acquireBrowser: async () => ({endpoint: 'ws://127.0.0.1/private-endpoint'})});
  assert.equal(result.uniqueGET, 2);
  assert.equal(events.filter(e => e.kind === 'response' && e.status === 200).length, 1);
  assert.equal(events.filter(e => e.kind === 'requestFinished').length, 1);
  assert.ok(events.some(e => e.kind === 'warning'));
  assert.doesNotMatch(JSON.stringify(events), /private-endpoint/);
});
for (const engine of ['chromium', 'webkit']) test(`local ${engine} distinguishes headers 200 from interrupted response body`, async t => {
  const browserType = engine === 'webkit' && process.platform === 'win32'
    ? require('webkit-win').webkit : require('playwright')[engine];
  if (!fs.existsSync(browserType.executablePath())) return t.skip(`project ${engine} unavailable`);
  const sockets = new Set();
  const server = http.createServer((req, res) => {
    if (req.url === '/') return res.end('<html>local diagnostic test</html>');
    res.writeHead(200, {'Content-Type': 'text/plain', 'Content-Length': '100000'});
    res.write('partial');
    setTimeout(() => res.destroy(), 75);
  });
  server.on('connection', socket => {sockets.add(socket); socket.once('close', () => sockets.delete(socket));});
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => {for (const socket of sockets) socket.destroy(); server.close();});
  const browser = await browserType.launch({headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext(), events = [];
  const observation = createNetworkObservation({emit: e => events.push(e)});
  observation.install(context);
  context.on('response', r => events.push({...observation.response(r), kind: 'response', url: r.url(), status: r.status()}));
  const page = await context.newPage();
  await page.goto('http://127.0.0.1:' + server.address().port);
  await page.evaluate(() => fetch('/broken').then(r => r.text()).catch(() => {}));
  const broken = events.filter(e => e.url?.endsWith('/broken'));
  assert.ok(broken.some(e => e.kind === 'response' && e.status === 200 && e.completed === false));
  assert.ok(broken.some(e => e.kind === 'failed' && e.completed === false));
  assert.ok(!broken.some(e => e.completed));
  assert.equal(new Set(broken.map(e => e.requestId)).size, 1);
});
