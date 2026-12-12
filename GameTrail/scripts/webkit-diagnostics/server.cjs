const http = require('node:http');
const { readFile } = require('node:fs/promises');
const { isIP } = require('node:net');
const path = require('node:path');

const assets = new Map([
  ['/', ['index.html', 'text/html; charset=utf-8']],
  ['/index.html', ['index.html', 'text/html; charset=utf-8']],
  ['/style.css', ['style.css', 'text/css; charset=utf-8']],
  ['/app.js', ['app.js', 'text/javascript; charset=utf-8']],
  ['/probe.js', ['probe.js', 'text/javascript; charset=utf-8']],
  ['/report.js', ['report.js', 'text/javascript; charset=utf-8']],
]);

const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src data:; " +
  "base-uri 'none'; form-action 'none'; frame-ancestors 'none'";

function send(response, status, contentType, body, head = false) {
  response.writeHead(status, {
    'Content-Type': contentType,
    'Content-Length': Buffer.byteLength(body),
    'Content-Security-Policy': policy,
    'Cache-Control': 'no-store',
    'Referrer-Policy': 'no-referrer',
    'X-Content-Type-Options': 'nosniff',
  });
  response.end(head ? undefined : body);
}

async function startDiagnosticsServer({ host = '127.0.0.1', port = 8765 } = {}) {
  if (host === 'localhost') host = '127.0.0.1';
  if (!isIP(host)) throw new Error('--host 需要 IPv4、IPv6 地址或 localhost');
  if (!Number.isInteger(port) || port < 0 || port > 65535) {
    throw new Error('--port 需要 0 到 65535 之间的整数');
  }

  const server = http.createServer(async (request, response) => {
    const head = request.method === 'HEAD';
    const plain = 'text/plain; charset=utf-8';
    if (request.method !== 'GET' && !head) {
      response.setHeader('Allow', 'GET, HEAD');
      return send(response, 405, plain, 'Method not allowed\n');
    }
    const asset = assets.get(request.url.split('?', 1)[0]);
    if (!asset) return send(response, 404, plain, 'Not found\n', head);

    let body;
    try {
      body = await readFile(path.join(__dirname, asset[0]));
    } catch {
      return send(response, 500, plain, 'Diagnostics asset unavailable\n', head);
    }
    send(response, 200, asset[1], body, head);
  });

  await new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(port, host, () => {
      server.removeListener('error', reject);
      resolve();
    });
  });
  const address = server.address();
  const urlHost = address.family === 'IPv6' ? `[${address.address}]` : address.address;
  return {
    url: `http://${urlHost}:${address.port}/`,
    close() {
      return new Promise((resolve, reject) => {
        server.close(error => error ? reject(error) : resolve());
        server.closeAllConnections();
      });
    },
  };
}

module.exports = { startDiagnosticsServer };
