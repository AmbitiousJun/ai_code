const {test}=require('node:test'),assert=require('node:assert/strict');
const http=require('node:http'),fs=require('node:fs'),os=require('node:os'),path=require('node:path');
const {BrowserSession}=require('../src/browser-session'),{closeBrowser}=require('../src/browser-lifecycle');
const {Cache}=require('./session-cache'),{defaults}=require('./reference/config');
const never=()=>new Promise(()=>{});

test('real WebKit session recovers when OS browser exited but evaluate, kill and close never settle',{timeout:35000},async t=>{
  const {webkit}=process.platform==='win32'?require('webkit-win'):require('playwright');
  const launch=webkit.launchServer.bind(webkit),servers=[];
  t.mock.method(webkit,'launchServer',async opts=>{
    const server=await launch(opts);servers.push({server,kill:server.kill.bind(server)});return server;
  });
  let entries=0;
  const site=http.createServer((req,res)=>{
    if(req.url!=='/')return res.end();entries++;
    res.writeHead(200,{'content-type':'text/html'});res.end('<button id="go">Go</button>');
  });
  await new Promise(resolve=>site.listen(0,'127.0.0.1',resolve));
  const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-stalled-cleanup-')),cache=new Cache(dir);
  let session;
  t.after(async()=>{
    session?.cancel();
    for(const {server,kill} of servers) await closeBrowser(server,null,null,()=>kill().catch(()=>{}),true,100);
    site.closeAllConnections();site.close();cache.db.close();fs.rmSync(dir,{recursive:true,force:true});
  });
  const row={url:'http://127.0.0.1:'+site.address().port,device:{id:'ios',name:'ios',engine:'webkit',viewport:{width:390,height:664}},vars:{},phase:'replay'};
  const events=[];
  session=new BrowserSession(row,{...defaults,explore:true,exploreMode:'manual',waitSeconds:2,quietSeconds:0.1},cache,e=>events.push(e),path.join(dir,'shot.png'),undefined,{probeMs:3000,stallMs:30000,recover:async()=>({retry:true})});
  await session.open();
  const {server,kill}=servers[0];
  t.mock.method(server,'kill',never);t.mock.method(server,'close',never);
  t.mock.method(session.page.mainFrame(),'evaluate',never);
  const replay=invoke(session);
  await new Promise(resolve=>setImmediate(resolve));
  await kill();
  assert.notEqual(server.process().exitCode,null);
  await replay;
  assert.equal(session.generation,2);assert.equal(entries,2);
  assert.ok(events.some(e=>e.kind==='engineRestart'));
  await session.call('close');await session.running;
  assert.equal(session.reopenWaiters.length,0);
});

async function invoke(session){
 while(true){try{const {generation}=await session.call('replay-begin');const result=await session.call('replay-invoke',{generation,step:{kind:'DOMAction',selector:'#go',name:'Go',route:[]},timeout:500});assert.equal(result.ok,true);return;}catch(error){if(!error.message.startsWith('ENGINE_RESTART:'))throw error;}}
}
