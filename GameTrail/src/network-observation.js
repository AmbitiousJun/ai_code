const {randomUUID} = require('node:crypto');
const {performance} = require('node:perf_hooks');

function safely(read) {
  try { return read(); } catch { return undefined; }
}

// New diagnostic text must not expose URL credentials or query strings.
function sanitizeDiagnostic(value, limit = 8192, preserveLocation = false) {
  if (typeof value !== 'string') return undefined;
  const text = value.replace(/\b(?:https?|wss?):\/\/[^\s<>"']+/gi, raw => {
    try {
      // Stack URLs commonly end in :line:column), including after a query/hash.
      // Two numeric suffixes are required, so a normal URL port is never a location.
      const location = preserveLocation ? raw.match(/(:\d+:\d+)(\)*)$/) : null;
      const suffix = location ? location[0] : '';
      const url = new URL(suffix ? raw.slice(0, -suffix.length) : raw);
      if (url.protocol === 'ws:' || url.protocol === 'wss:') return '[WebSocket URL]';
      return url.protocol + '//' + url.host + url.pathname + suffix;
    } catch { return '[URL]'; }
  });
  return Buffer.from(text).subarray(0, limit).toString('utf8').replace(/\uFFFD$/, '');
}

function webErrorDetails(event) {
  const error = safely(() => event.error());
  const stack = sanitizeDiagnostic(safely(() => error.stack), 8192, true);
  const source = sanitizeDiagnostic(safely(() => error.fileName || error.sourceURL));
  const lineNumber = safely(() => error.lineNumber);
  const columnNumber = safely(() => error.columnNumber);
  return {
    ...(stack ? {stack} : {}),
    ...(source ? {source} : {}),
    ...(Number.isFinite(lineNumber) ? {lineNumber} : {}),
    ...(Number.isFinite(columnNumber) ? {columnNumber} : {}),
  };
}

function transportErrorCode(message) {
  if (typeof message !== 'string') return undefined;
  return message.match(/\bCURL_[A-Z_]+\b/)?.[0]
    || (message.includes('Failed sending data to the peer') ? 'CURL_SEND_ERROR'
      : message.includes('Send failed since rewinding of the data stream failed') ? 'CURL_SEND_FAIL_REWIND' : undefined);
}

function createNetworkObservation({emit, onRequest = () => {}, onFinished = () => {}, onFailed = () => {}, now = () => performance.now()} = {}) {
  const attemptId = randomUUID();
  const requests = new WeakMap();
  let sequence = 0;
  function details(request) {
    let record = requests.get(request);
    if (!record) {
      record = {requestId: attemptId + ':' + (++sequence), started: now()};
      requests.set(request, record);
    }
    const elapsed = now() - record.started;
    return {
      attemptId, requestId: record.requestId,
      resourceType: safely(() => request.resourceType()),
      isNavigationRequest: safely(() => request.isNavigationRequest()),
      durationMs: Number.isFinite(elapsed) ? Math.max(0, elapsed) : 0,
    };
  }
  function base(request) {
    return {...details(request), method: request.method(), url: request.url()};
  }
  function response(response) {
    return {...details(response.request()), completed: false, responsePhase: 'headers'};
  }
  function install(context) {
    context.on('request', request => {
      onRequest(request);
      emit({...base(request), kind: 'request', message: '请求中', completed: false});
    });
    context.on('requestfailed', request => {
      const message = safely(() => request.failure()?.errorText);
      const errorCode = transportErrorCode(message);
      onFinished(request);
      const failure = {...base(request), kind: 'failed', message, errorText: message, completed: false,
        ...(errorCode ? {errorCode} : {})};
      emit(failure);
      onFailed(request, failure);
    });
    context.on('requestfinished', request => {
      onFinished(request);
      emit({...base(request), kind: 'requestFinished', message: '响应正文接收完成', completed: true, responsePhase: 'finished'});
    });
  }
  return {attemptId, details, response, install};
}

module.exports = {createNetworkObservation, webErrorDetails, sanitizeDiagnostic, transportErrorCode};
