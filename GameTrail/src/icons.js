async function iconCandidatesAsync(bytes, words, width, height, signal) {
  if (!process.env.GAMETRAIL_PIXELS_URL) {
    if (process.env.NODE_TEST_CONTEXT || process.env.GAMETRAIL_REFERENCE_PIXELS === "1") return require('../test/reference/icons').iconCandidates(bytes,words,width,height);
    throw Error("缺少 Go 截图处理服务");
  }
  const response = await fetch(process.env.GAMETRAIL_PIXELS_URL, {method:'POST',headers:{'content-type':'application/json'},signal,
    body:JSON.stringify({operation:'icons',bytes:bytes.toString('base64'),words,width,height})});
  if (!response.ok) throw Error(await response.text());
  return response.json();
}
module.exports = {iconCandidatesAsync};
