const readline = require("node:readline");
const {runOne} = require("./runner");
const {cachedPreview} = require("./preview");
const send = message => process.stdout.write(JSON.stringify(message) + "\n");
const controller = new AbortController(), pending = new Map();
let serial = 0, started = false, preview, session;
function rpc(method, ...args) {
  const id = ++serial;
  return new Promise((resolve, reject) => { pending.set(id, {resolve,reject}); send({type:"rpc",id,method,args}); });
}
async function command(method, data = {}) {
  if (method === "stop" || method === "cancel") { controller.abort(); session?.cancel(); return {ok:true}; }
  if (session && method !== "preview") return session.call(method,data);
  if (method === "preview") {
    preview?.(data.interval);
    return {ok:true};
  }
  throw Error("未知命令");
}
function bindPreview(capture) {
  preview = cachedPreview(async () => {
    const bytes = await capture();
    if (bytes) send({type:"preview",bytes:bytes.toString("base64"),time:Date.now()});
    return bytes;
  });
}
async function start(m) {
  const library = m.library || [];
  const stats = await rpc("stats");
  const cache = {
    cap: stats.cap, limit: async () => (await rpc("stats")).cap,
    bypassReason: (...args) => rpc("bypassReason", ...args), key: (...args) => rpc("key", ...args),
    policy: (...args) => rpc("policy", ...args), responseRestricted: (...args) => rpc("responseRestricted", ...args),
    get: async key => {
      const item = await rpc("get",key);
      if (!item) return item;
      if (!item.bodyFile) return {...item,body:Buffer.from(item.body,"base64")};
      try { return {...item,body:await require("node:fs/promises").readFile(item.bodyFile)}; }
      finally { await require("node:fs/promises").unlink(item.bodyFile).catch(()=>{}); }
    },
    put: async (key,headers,body,ttl) => {
      if (!m.transferDir) return rpc("put",key,headers,body.toString("base64"),ttl);
      const file = require("node:path").join(m.transferDir,require("node:crypto").randomUUID());
      await require("node:fs/promises").writeFile(file,body,{flag:"wx"});
      try { return await rpc("put",key,headers,{file},ttl); }
      finally { await require("node:fs/promises").unlink(file).catch(()=>{}); }
    }
  };
  if (m.session) {
    const {BrowserSession} = require("./browser-session");
    session = new BrowserSession(m.row,m.cfg,cache,event => send({type:"event",event}),m.shot,bindPreview);
    await session.open();
    send({type:"ready"});
    const result = await session.running;
    return {type:"result",result,library};
  }
  if (m.cfg.explore && m.row.phase !== "load") throw Error("探索任务必须使用浏览器会话");
  const emit = event => send({type:"event",event});
  const onPreview = bindPreview;
  const result = await runOne(m.row,m.cfg,cache,controller.signal,emit,library,m.shot,onPreview);
  return {type:"result",result,library};
}
const lines = readline.createInterface({input:process.stdin, crlfDelay:Infinity});
lines.on("line", line => {
  let m; try { m=JSON.parse(line); } catch { return; }
  if (m.type === "rpcResult") { const p=pending.get(m.id); if (p) { pending.delete(m.id); m.error ? p.reject(Error(m.error)) : p.resolve(m.result); } return; }
  if (m.type === "start" && !started) {
    started = true;
    start(m).catch(error => ({type:"result",error:error.message,code:error.code})).then(result => {
      process.stdout.write(JSON.stringify(result) + "\n", () => process.exit(0));
    });
  } else if (m.type === "command") command(m.method,m.args).then(result=>send({type:"commandResult",id:m.id,result}),error=>send({type:"commandResult",id:m.id,error:error.message}));
});
lines.on("close", () => { controller.abort(); session?.cancel(); });
