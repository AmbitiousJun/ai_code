async function scanInWorker(input, signal) {
  signal?.throwIfAborted();
  if (!process.env.GAMETRAIL_PIXELS_URL) {
    if (process.env.NODE_TEST_CONTEXT || process.env.GAMETRAIL_REFERENCE_PIXELS === "1") return require('../test/reference/pixel-pool').scanInWorker(input,signal);
    throw Error("缺少 Go 截图处理服务");
  }
  const response = await fetch(process.env.GAMETRAIL_PIXELS_URL, {
    method:"POST", headers:{"content-type":"application/json"}, signal,
    body:JSON.stringify({...input, bytes:Buffer.from(input.bytes).toString("base64")})
  });
  if (!response.ok) throw Error(await response.text());
  return response.json();
}
module.exports = {scanInWorker};
