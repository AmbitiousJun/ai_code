// Go owns this process and its WebKit process tree. Workers only borrow transports.
process.env.PLAYWRIGHT_BROWSERS_PATH ||= '0';
const {closeBrowser}=require('./browser-lifecycle');
const {warmupWebKit,startupCode}=require('./webkit-warmup');
async function runHost({browserType,spawnAudio,ready,waitClose,finish,warmup=warmupWebKit,failure=()=>{}}) {
  let server,audio,warm,closing=false,cleanup;
  let stage='launch',requestedClose=false,published=false,failed=false,unexpectedExit;
  const stages=new Set(['launch','audio','connect','newContext','newPage','goto','validate']);
  const codes=new Set(['timeout','disconnect','browser-exit','audio-exit','unknown','unavailable','context-lost','texture-units','readback']);
  const reportFailure=error=>{
    if(requestedClose || published || failed) return;
    failed=true;
    const where=unexpectedExit?.stage || (stages.has(error?.startupStage)?error.startupStage:stage);
    let code=unexpectedExit?.code || (codes.has(error?.startupCode)?error.startupCode:startupCode(error));
    if(where!=='validate' && ['unavailable','context-lost','texture-units','readback'].includes(code)) code='unknown';
    failure({type:'startup-error',stage:where,code});
  };
  const lifetime=new AbortController();
  let resolveStartup;
  const startup=new Promise(resolve=>{resolveStartup=resolve});
  const close=(code=0)=>{
    closing=true;
    lifetime.abort();
    return cleanup ||= (async()=>{
      await startup;
      try {
        if(server) await closeBrowser(server,undefined,undefined,()=>server.kill().catch(()=>{}),false,2500);
      } catch {
        process.stderr.write('Windows WebKit host cleanup failed\n');
        code=2;
      } finally {
        audio?.kill();
        warm=null;
        finish(code);
      }
    })();
  };
  waitClose(()=>{requestedClose=true;return close().catch(()=>finish(1));});
  try {
    server=await browserType.launchServer({headless:true,host:'127.0.0.1',timeout:30000});
    server.once('close',()=>{
      if(!closing) unexpectedExit={code:'browser-exit'};
      close(closing?0:1).catch(()=>finish(1));
    });
    if(!closing) {
      stage='audio';
      audio=await spawnAudio(browserType.executablePath());
      audio.once?.('exit',()=>{
        if(!closing){unexpectedExit={stage:'audio',code:'audio-exit'};process.stderr.write('Windows WebKit audio helper exited; restarting host\n');close(1).catch(()=>finish(1))}
      });
    }
    if(!closing) {stage='connect';warm=await warmup(browserType,server,lifetime.signal);}
    if(!closing) {published=true;ready({type:'ready',endpoint:server.wsEndpoint(),browserPid:server.process().pid});}
  } catch(error) {
    // Connection endpoints must never be included in diagnostics.
    reportFailure(error);
    if(!requestedClose) process.stderr.write('Windows WebKit host startup failed\n');
    closing=true;
    resolveStartup();
    await close(requestedClose?0:1);
    return;
  } finally {resolveStartup()}
  if(closing) {reportFailure();await close();}
}
if(require.main===module){
  const readline=require('node:readline'),path=require('node:path');
  let exiting=false;
  runHost({
    browserType:require('webkit-win').webkit,
    spawnAudio:async executable=>{
      const child=require('node:child_process').spawn(path.resolve(__dirname,'../native/windows-webkit/audio-mute.exe'),[String(process.pid),path.dirname(executable)],{windowsHide:true,stdio:'ignore'});
      await require('node:events').once(child,'spawn');
      return child;
    },
    ready:message=>process.stdout.write(JSON.stringify(message)+'\n'),
    failure:message=>process.stdout.write(JSON.stringify(message)+'\n'),
    waitClose:close=>{
      const lines=readline.createInterface({input:process.stdin,crlfDelay:Infinity});
      lines.on('line',line=>{try{if(JSON.parse(line).type==='close')close()}catch{}});
      lines.on('close',close);process.once('SIGTERM',close);process.once('SIGINT',close);
    },
    finish:code=>{exiting=true;process.exit(code)}
  }).catch(()=>{process.stderr.write('Windows WebKit host cleanup failed\n');process.exit(1)});
}
module.exports={runHost};
