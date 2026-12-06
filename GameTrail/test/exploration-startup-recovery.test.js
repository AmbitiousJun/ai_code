const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const {EventEmitter} = require('node:events');

function fixture() {
  let enabled = true;
  const order = [], page = new EventEmitter();
  const frame = {page: () => page, evaluate: async fn => {
    if (fn.toString().includes('.scan()')) {order.push('scan'); return ['open'];}
    assert.equal(enabled, false); order.push('invoke');
  }};
  page.frames = () => [frame]; page.context = () => ({pages: () => [page]});
  const candidate = {frame, name: 'open', kind: 'DOMAction'};
  const module = {exports: {}};
  vm.runInNewContext(fs.readFileSync(require.resolve('../src/exploration-operations'), 'utf8'), {
    module, Map, WeakMap, Promise,
    require: name => name === './explore' ? {
      scan: async () => {order.push('scan'); return [candidate];},
      click: async value => {assert.equal(value, candidate); assert.equal(enabled, false); order.push('click');},
      stepOf: c => ({kind: c.kind, name: c.name}), frameRoute: () => [],
      loadEntry: async () => {order.push('reset');},
    } : {scanCanvas: async () => []},
  });
  const state = {page, signal: new AbortController().signal, cfg: {}, emit() {},
    observed: {paths: new Set(), active: new Set(), startupRecovery: {disable() {enabled = false; order.push('disable');}}}};
  return {call: (method, args) => module.exports.call(state, method, args), state, order, get enabled() {return enabled;}};
}

for (const [scan, action, dispatch] of [['explore-scan', 'explore-click', 'click'], ['source-scan', 'source-invoke', 'invoke']]) {
  test(`${action} closes recovery before dispatch while scanning and invalid candidates retain it`, async () => {
    const h = fixture();
    const candidates = await h.call(scan);
    assert.equal(h.enabled, true);
    await assert.rejects(h.call(action, {id: 'missing'}), /目标已失效/);
    assert.equal(h.enabled, true);
    await h.call(action, {id: candidates[0].id});
    assert.deepEqual(h.order, ['scan', 'disable', dispatch]);
  });
}

test('reset retains startup recovery and cancellation prevents action dispatch', async () => {
  const h = fixture();
  await h.call('explore-reset'); assert.equal(h.enabled, true);
  const [candidate] = await h.call('explore-scan');
  const controller = new AbortController(); controller.abort(Error('stop')); h.state.signal = controller.signal;
  await assert.rejects(h.call('explore-click', {id: candidate.id}), /stop/);
  assert.equal(h.enabled, true); assert.deepEqual(h.order, ['reset', 'scan']);
});
