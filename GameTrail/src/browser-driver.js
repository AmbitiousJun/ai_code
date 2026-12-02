const readline = require("node:readline");
const {runOne} = require("./runner");
const {cachedPreview} = require("./preview");
const controller = new AbortController(), pending = new Map();
const output=require('./driver-output').createOutput(process.stdout,{onError:error=>{controller.abort(error);session?.cancel();process.exitCode=1;}});
const send=message=>output.send(message);
let serial = 0, started = false, preview, session;
function rpc(method, ...args) {
  const id = ++serial;
  return new Promise((resolve, reject) => { pending.set(id, {resolve,reject}); send({type:"rpc",id,method,args}).catch(error=>{pending.delete(id);reject(error);}); });
}
function controlledRpc(method,args,signal){
  signal.throwIfAborted();const id=++serial;
  return new Promise((resolve,reject)=>{
    const finish=(done,value)=>{signal.removeEventListener('abort',aborted);pending.delete(id);done(value);};
    const aborted=()=>finish(reject,signal.reason);
    signal.addEventListener('abort',aborted,{once:true});
    pending.set(id,{resolve:value=>finish(resolve,value),reject:error=>finish(reject,error)});
    send({type:'rpc',id,method,args}).catch(error=>finish(reject,error));
  });
}
const recovery=(info,signal)=>controlledRpc('recovery',[info],signal);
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
    storePolicy:(...args)=>rpc('storePolicy',...args),
    lookup:async(...args)=>readItem(await rpc('lookup',...args)),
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
  const control={...m.control,recover:recovery,acquireBrowser:signal=>controlledRpc('browserEndpoint',[],signal)};
  if (m.session) {
    const {BrowserSession} = require("./browser-session");
    session = new BrowserSession(m.row,m.cfg,cache,event => send({type:"event",event}),m.shot,bindPreview,control);
    await session.open();
    send({type:"ready"});
    const result = await session.running;
    return {type:"result",result,library};
  }
  if (m.cfg.explore && m.row.phase !== "load") throw Error("探索任务必须使用浏览器会话");
  const emit = event => send({type:"event",event});
  const onPreview = bindPreview;
  const result = await runOne(m.row,m.cfg,cache,controller.signal,emit,library,m.shot,onPreview,undefined,control);
  return {type:"result",result,library};
}
const lines = readline.createInterface({input:process.stdin, crlfDelay:Infinity});
lines.on("line", line => {
  let m; try { m=JSON.parse(line); } catch { return; }
  if (m.type === "rpcResult") { const p=pending.get(m.id); if (p) { pending.delete(m.id); m.error ? p.reject(Error(m.error)) : p.resolve(m.result); } return; }
  if (m.type === "start" && !started) {
    started = true;
    start(m).catch(error => ({type:"result",error:error.message,code:error.code})).then(async result => {
      try{await send(result);process.exit(0);}catch(error){process.stderr.write(error.message+'\n');process.exit(1);}
    });
  } else if (m.type === "command") command(m.method,m.args).then(result=>send({type:"commandResult",id:m.id,result}),error=>send({type:"commandResult",id:m.id,error:error.message,code:error.code}));
});
lines.on("close", () => { controller.abort(); session?.cancel(); });
async function readItem(item){
  if(!item)return item;
  if(!item.bodyFile)return {...item,body:Buffer.from(item.body,'base64')};
  try{return {...item,body:await require('node:fs/promises').readFile(item.bodyFile)};}
  finally{await require('node:fs/promises').unlink(item.bodyFile).catch(()=>{});}
}
