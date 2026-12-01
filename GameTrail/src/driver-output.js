// Keep one write in flight. Control/events retain FIFO order; previews coalesce.
function createOutput(stream,{maxMessages=4096,maxBytes=64*1024*1024,onError=()=>{}}={}) {
  const queue=[];let bytes=0,preview=null,writing=false,writingControl=false,failed,burst=0;
  const fail=error=>{if(failed)return;failed=error;for(const item of queue.splice(0))item.reject(error);bytes=0;if(preview){preview.reject(error);preview=null;}onError(error);};
  function pump() {
    if(writing||failed)return;
    let item;
    if(preview&&(burst>=32||!queue.length)){item=preview;preview=null;burst=0;}
    else if(queue.length){item=queue.shift();burst++;}
    if(!item)return;
    writing=true;writingControl=item.type!=='preview';
    try{stream.write(item.line,error=>{writing=false;writingControl=false;bytes-=item.size;if(error){item.reject(error);fail(error);}else{item.resolve();pump();}});}
    catch(error){writing=false;item.reject(error);fail(error);}
  }
  return {send(message){
    const line=JSON.stringify(message)+'\n',size=Buffer.byteLength(line);
    const promise=new Promise((resolve,reject)=>{
      if(failed)return reject(failed);
      const item={line,size,resolve,reject,type:message.type};
      if(message.type==='preview'){
        if(bytes-(preview?.size||0)+size>maxBytes){const error=Error('浏览器输出帧超过上限');reject(error);fail(error);return;}
        if(preview){bytes-=preview.size;preview.resolve();}preview=item;bytes+=size;
      }else{
        if(queue.length+(writingControl?1:0)>=maxMessages||bytes+size>maxBytes){const error=Error('浏览器输出队列已满');reject(error);fail(error);return;}
        queue.push(item);bytes+=size;
      }
      pump();
    });
    // Event emitters cannot await, but failure always aborts the driver.
    promise.catch(()=>{});return promise;
  },get pending(){return queue.length+(preview?1:0)+(writing?1:0)},get failed(){return failed}};
}
module.exports={createOutput};
