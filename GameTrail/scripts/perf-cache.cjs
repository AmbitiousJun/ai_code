// Controlled loopback-only cold/warm resource benchmark; never uses saved data.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const {performance} = require('node:perf_hooks');
const {spawnHost, hostReady, stopHost} = require('../test/service-host');

(async () => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), 'gt-perf-cache-'));
  let resources = 0;
  const site = http.createServer((req, res) => {
    if (req.url.startsWith('/asset/')) {
      resources++;
      res.writeHead(200, {'content-type':'application/json', 'cache-control':'public,max-age=600'});
      return res.end(JSON.stringify({payload:'x'.repeat(4096)}));
    }
    const id = req.url.split('/').pop();
    res.writeHead(200, {'content-type':'text/html'});
    res.end(`<body><script>Promise.all(Array.from({length:64},(_,i)=>fetch('/asset/${id}/'+i+'.json').then(r=>r.json()))).then(()=>document.title='ready')</script>`);
  });
  let child;
  try {
    await new Promise(resolve => site.listen(0, '127.0.0.1', resolve));
    child = spawnHost({env:{...process.env, PATH:path.dirname(process.execPath)+path.delimiter+process.env.PATH, GAMETRAIL_DATA:directory, GAMETRAIL_NO_OPEN:'1', PORT:'0'}});
    const base = await hostReady(child);
    const request = async (route, data, method='POST') => {
      const response = await fetch(base+route, {method, ...(data === undefined ? {} : {headers:{'content-type':'application/json'},body:JSON.stringify(data)})});
      assert.ok(response.ok, `${route}: ${response.status}`);
      return response.json();
    };
    const output = [];
    for (const concurrency of [1,4]) {
      await request('/api/cache', {clear:true});
      for (const cache of ['cold','warm']) {
        const before = resources, started = performance.now();
        await request('/api/start', {template:`http://127.0.0.1:${site.address().port}/entry/{gameId}`,variables:{gameId:['a','b','c','d']},selected:['win'],explore:false,replayConcurrency:concurrency,quietSeconds:0.1,waitSeconds:15});
        let state;
        const deadline = Date.now()+90000;
        do {
          await new Promise(resolve=>setTimeout(resolve,50));
          state = await request('/api/state', undefined, 'GET');
          if(Date.now()>deadline) throw Error('benchmark task timed out');
        } while(state.job.status==='running');
        assert.equal(state.job.status,'complete',JSON.stringify(state.job));
        assert.equal(state.job.done,4);
        const row = {concurrency,cache,elapsedMs:Number((performance.now()-started).toFixed(2)),networkResources:resources-before,stats:state.cache};
        assert.equal(row.networkResources,cache==='cold'?256:0,JSON.stringify({sample:row,previous:output}));
        output.push(row);
      }
    }
    console.log(JSON.stringify({node:process.version,cpu:os.cpus()[0].model,logicalCpus:os.cpus().length,rows:output},null,2));
  } finally {
    if(child) await stopHost(child);
    await new Promise(resolve=>site.close(resolve));
    fs.rmSync(directory,{recursive:true,force:true});
  }
})().catch(error=>{console.error(error);process.exitCode=1;});
