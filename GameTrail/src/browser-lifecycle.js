// Private lifecycle boundaries: Playwright operations and process cleanup can
// remain pending after a browser has disappeared. Never depend on their promise
// settling in order to cancel a generation or finish an instance.
function abortable(work, signal) {
  signal.throwIfAborted();
  return new Promise((resolve, reject) => {
    const finish = (done, value) => {
      signal.removeEventListener('abort', aborted);
      done(value);
    };
    const aborted = () => finish(reject, signal.reason);
    signal.addEventListener('abort', aborted, {once:true});
    Promise.resolve().then(() => {
      signal.throwIfAborted();
      return work();
    }).then(value => finish(resolve, value), error => finish(reject, error));
  });
}

async function settlesWithin(work, milliseconds) {
  let timer;
  try {
    return await Promise.race([
      Promise.resolve().then(work).then(() => true, () => true),
      new Promise(resolve => { timer = setTimeout(() => resolve(false), milliseconds); }),
    ]);
  } finally { clearTimeout(timer); }
}

const exited = child => child && (child.exitCode != null || child.signalCode != null);
function alive(child) {
  if (!child?.pid || exited(child)) return false;
  try { process.kill(child.pid, 0); return true; }
  catch (error) { return error.code !== 'ESRCH'; }
}

async function closeBrowser(server, browser, context, stop, aborted, budget = 5000) {
  const child = server.process();
  if (aborted) stop();
  const clean = await settlesWithin(async () => {
    if (aborted) return stop();
    await context?.close().catch(() => {});
    await browser?.close().catch(() => {});
    await server.close().catch(() => {});
  }, budget);
  if (clean && !alive(child)) return;
  // kill() itself waits for Playwright's process-close and profile cleanup.
  // Trigger it, then independently enforce the OS process-tree boundary.
  stop();
  if (!alive(child)) return;
  await settlesWithin(async () => {
    if (process.platform === 'win32') {
      await new Promise(resolve => require('node:child_process').execFile('taskkill',
        ['/PID', String(child.pid), '/T', '/F'], {windowsHide:true, timeout:2000}, resolve));
    } else {
      try { process.kill(-child.pid, 'SIGKILL'); }
      catch { child.kill('SIGKILL'); }
    }
    if (alive(child)) await new Promise(resolve => child.once('exit', resolve));
  }, 2000);
  if (alive(child)) throw Object.assign(Error('无法在时限内终止浏览器进程'), {code:'ENGINE_CLEANUP_FAILED'});
}

// A connected client owns contexts and its transport, never the host process.
async function closeBorrowedBrowser(browser,context,budget=3000) {
  await settlesWithin(async()=>{
    await context?.close().catch(()=>{});
    await browser?.close().catch(()=>{});
  },budget);
  // Disconnect even when a stalled context did not close within the budget.
  await settlesWithin(()=>browser?.close().catch(()=>{}),500);
}
module.exports = {abortable, closeBrowser, closeBorrowedBrowser};
