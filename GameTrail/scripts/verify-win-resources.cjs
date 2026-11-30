const fs = require('node:fs');
const path = require('node:path');
const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const [directory, version] = process.argv.slice(2);
function images(file) {
  const bytes=fs.readFileSync(file), result=[];
  assert.equal(bytes.readUInt16LE(2),1);
  for(let i=0;i<bytes.readUInt16LE(4);i++) {
    const offset=6+i*16, length=bytes.readUInt32LE(offset+8), start=bytes.readUInt32LE(offset+12);
    result.push({width:bytes[offset]||256,height:bytes[offset+1]||256,sha256:createHash('sha256').update(bytes.subarray(start,start+length)).digest('hex')});
  }
  return result.sort((a,b)=>a.width-b.width);
}
const expected=images(path.join(__dirname,'../native/GameTrail.ico'));
const actual=images(path.join(directory,'#32512_0000.ico'));
assert.deepEqual(actual,expected,'EXE extracted icon images differ');
const resources=JSON.parse(fs.readFileSync(path.join(directory,'winres.json'),'utf8'));
assert.ok(resources.RT_MANIFEST,'missing Windows manifest');
assert.ok(resources.RT_VERSION,'missing Windows version resource');
assert.ok(JSON.stringify(resources.RT_VERSION).includes(version),'incorrect version resource');
console.log('Verified PE icon dimensions and image hashes: '+actual.map(image=>image.width).join(',')+'; version '+version);
