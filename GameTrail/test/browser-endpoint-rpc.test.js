const test=require('node:test'),assert=require('node:assert/strict'),vm=require('node:vm'),fs=require('node:fs'),{EventEmitter}=require('node:events');
test('endpoint acquisition cancellation removes pending RPC and ignores late reply',async()=>{
 const sent=[],lines=new EventEmitter(),module={exports:{}};
 const requireMock=name=>name==='node:readline'?{createInterface:()=>lines}:name==='./runner'?{}:name==='./preview'?{}:name==='./driver-output'?{createOutput:()=>({send:async m=>sent.push(m)})}:require(name);
 vm.runInNewContext(fs.readFileSync(require.resolve('../src/browser-driver'),'utf8')+'\nmodule.exports={controlledRpc,pending};',{require:requireMock,module,process:{stdout:{},stdin:{},stderr:{write(){}},exit(){}},AbortController,Map,Error,Promise});
 const controller=new AbortController();const work=module.exports.controlledRpc('browserEndpoint',[],controller.signal);assert.equal(sent[0].method,'browserEndpoint');assert.equal(sent[0].args.length,0);assert.equal(module.exports.pending.size,1);
 controller.abort(Error('stop'));await assert.rejects(work,/stop/);assert.equal(module.exports.pending.size,0);lines.emit('line',JSON.stringify({type:'rpcResult',id:sent[0].id,result:{endpoint:'private'}}));assert.equal(module.exports.pending.size,0);
});
