const endpoint = 'http://127.0.0.1:19307/mcp';
const protocolVersion = '2025-06-18';
const headers = {'content-type':'application/json', accept:'application/json, text/event-stream'};
if (process.env.WAILS_MCP_TOKEN) headers.authorization = 'Bearer ' + process.env.WAILS_MCP_TOKEN;
let id = 0;

async function request(method, params, notify = false) {
  const body = JSON.stringify({jsonrpc:'2.0', method, params, ...(!notify && {id:++id})});
  const response = await fetch(endpoint, {method:'POST', headers, body, signal:AbortSignal.timeout(10000)});
  if (!response.ok) throw Error(method + ' HTTP ' + response.status);
  const session = response.headers.get('mcp-session-id');
  if (session) headers['mcp-session-id'] = session;
  if (notify) return;
  const reply = await response.json();
  if (reply.id !== id || reply.error || reply.result?.isError) throw Error(method + ' 调用失败');
  return reply.result;
}

try {
  await request('initialize', {protocolVersion, capabilities:{}, clientInfo:{name:'gametrail-check',version:'1'}});
  headers['mcp-protocol-version'] = protocolVersion;
  await request('notifications/initialized', {}, true);
  const {tools} = await request('tools/list', {});
  if (!tools.some(t => t.name === 'js_eval')) throw Error('缺少 js_eval');
  const js = 'return document.querySelector("#theme-trigger") && document.querySelector("#version").textContent';
  const result = await request('tools/call', {name:'js_eval', arguments:{window:'main', js}});
  const version = result.content[0].text;
  if (!/^"?v\d+\.\d+\.\d+"?$/.test(version)) throw Error('主窗口尚未就绪');
  console.log('GameTrail', version, '主窗口 MCP 检查通过');
} catch (error) {
  console.error('请确认 npm run dev:mcp 已启动。', error.message);
  process.exitCode = 1;
}
