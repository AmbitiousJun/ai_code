const {test}=require('node:test'), assert=require('node:assert/strict'), http=require('node:http'), fs=require('node:fs'), os=require('node:os'), path=require('node:path');
const {BrowserSession}=require('../src/browser-session'),{Cache}=require('./session-cache'),{defaults}=require('./reference/config');
test('session recovers a disconnected WebKit browser before opening', {timeout:30000},async t=>{
 const {webkit}=process.platform==='win32'?require('webkit-win'):require('playwright'); const launch=webkit.launchServer.bind(webkit);let browser,entries=0;
 t.mock.method(webkit,'launchServer',async opts=>(browser=await launch(opts)));
 const site=http.createServer((req,res)=>{ if(req.url!=='/')return res.end(); entries++; res.writeHead(200,{'content-type':'text/html'});res.end('<button id="go">Go</button>'); if(entries===1)void browser.kill(); });
 await new Promise(resolve=>site.listen(0,'127.0.0.1',resolve)); const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-session-'));const cache=new Cache(dir);
 t.after(()=>{site.close();cache.db.close();fs.rmSync(dir,{recursive:true,force:true})});
 const row={url:'http://127.0.0.1:'+site.address().port,device:{id:'ios',name:'ios',engine:'webkit',viewport:{width:390,height:664}},vars:{},phase:'replay'};
 const events=[],session=new BrowserSession(row,{...defaults,explore:true,exploreMode:'manual',waitSeconds:2,quietSeconds:0.1},cache,e=>events.push(e),path.join(dir,'shot.png'),undefined,{probeMs:3000,stallMs:30000,recover:async()=>({retry:true})});
 await session.open();await invoke(session);await session.call('close');await session.running;
 assert.equal(entries,2);assert.ok(entries>=2);
});
test('session retries a replay after browser disconnection', {timeout:30000},async t=>{
 const {webkit}=process.platform==='win32'?require('webkit-win'):require('playwright'); const launch=webkit.launchServer.bind(webkit);let browser,entries=0;
 t.mock.method(webkit,'launchServer',async opts=>(browser=await launch(opts)));
 const site=http.createServer((req,res)=>{ if(req.url!=='/')return res.end(); entries++; res.writeHead(200,{'content-type':'text/html'});res.end('<button id="go">Go</button>'); });
 await new Promise(resolve=>site.listen(0,'127.0.0.1',resolve)); const dir=fs.mkdtempSync(path.join(os.tmpdir(),'gt-session-'));const cache=new Cache(dir);
 t.after(()=>{site.close();cache.db.close();fs.rmSync(dir,{recursive:true,force:true})});
 const row={url:'http://127.0.0.1:'+site.address().port,device:{id:'ios',name:'ios',engine:'webkit',viewport:{width:390,height:664}},vars:{},phase:'replay'};
 const events=[],session=new BrowserSession(row,{...defaults,explore:true,exploreMode:'manual',waitSeconds:2,quietSeconds:0.1},cache,e=>events.push(e),path.join(dir,'shot.png'),undefined,{probeMs:3000,stallMs:30000,recover:async()=>({retry:true})});
 await session.open();await browser.kill();
 await invoke(session);await session.call('close');await session.running;
 assert.equal(entries,2);assert.ok(events.some(e=>e.kind==='engineRestart'));
});

async function invoke(session){
 while(true){try{const {generation}=await session.call('replay-begin');const result=await session.call('replay-invoke',{generation,step:{kind:'DOMAction',selector:'#go',name:'Go',route:[]},timeout:500});assert.equal(result.ok,true);return;}catch(error){if(!error.message.startsWith('ENGINE_RESTART:'))throw error;}}
}
