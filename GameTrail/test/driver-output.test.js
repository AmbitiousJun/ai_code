const {test}=require('node:test'),assert=require('node:assert/strict');
const {createOutput}=require('../src/driver-output');
test('output bounds pending events, coalesces preview and preserves control order',async()=>{
 const lines=[],callbacks=[];const stream={write(line,callback){lines.push(JSON.parse(line));callbacks.push(callback);}};
 const output=createOutput(stream);const pending=[];
 for(let i=0;i<100;i++)pending.push(output.send({type:'event',i}));
 for(let i=0;i<10000;i++)void output.send({type:'preview',i});
 assert.equal(output.pending,101);
 while(callbacks.length)callbacks.shift()();
 await Promise.all(pending);
 assert.deepEqual(lines.filter(v=>v.type==='event').map(v=>v.i),Array.from({length:100},(_,i)=>i));
 assert.ok(lines.findIndex(v=>v.type==='preview')<=33);assert.equal(lines.find(v=>v.type==='preview').i,9999);
});
test('queue and byte saturation explicitly fail, and write errors propagate',async()=>{
 for(const options of [{maxMessages:1},{maxBytes:24}]){
  let failure;const callbacks=[];const output=createOutput({write(line,cb){callbacks.push(cb);}},{...options,onError:e=>failure=e});
  const a=output.send({type:'event'}),b=output.send({type:'event'}),c=output.send({type:'event'});
  await assert.rejects(c,/队列已满/);assert.ok(failure);callbacks.shift()();await a;await assert.rejects(b,/队列已满/);
 }
 let fail;const output=createOutput({write(line,cb){queueMicrotask(()=>cb(Error('broken pipe')));}},{onError:e=>fail=e});
 await assert.rejects(output.send({type:'event'}),/broken pipe/);assert.match(fail.message,/broken pipe/);
});
