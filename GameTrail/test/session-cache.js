const {Cache:ReferenceCache}=require('./reference/cache');
// Adapt the old snapshot contract without modifying its reference algorithms.
class Cache extends ReferenceCache {
 lookup(url,headers,engine){return this.bypassReason(url,headers,engine)?null:this.get(this.key(url));}
 storePolicy(url,requestHeaders,engine,headers){
  const reason=this.bypassReason(url,requestHeaders,engine),ttl=reason?0:this.policy(headers,url);
  return {key:this.key(url),ttl,cap:this.cap,reason:reason||(ttl?'':this.responseRestricted(headers)?'响应限制缓存':'缺少有效期或已过期')};
 }
}
module.exports={Cache};
