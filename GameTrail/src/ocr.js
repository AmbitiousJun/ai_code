const { iconCandidatesAsync } = require("./icons");
async function recognize(png, signal) {
  if (!process.env.GAMETRAIL_PIXELS_URL) {
    if (process.env.NODE_TEST_CONTEXT || process.env.GAMETRAIL_REFERENCE_PIXELS === "1") return require('../test/reference/ocr-recognize').recognize(png);
    throw Error("缺少 Go 截图处理服务");
  }
  const response=await fetch(process.env.GAMETRAIL_PIXELS_URL,{method:'POST',headers:{'content-type':'application/json'},signal,
    body:JSON.stringify({operation:'ocr',bytes:png.toString('base64')})});
  if(!response.ok) throw Error(await response.text());
  return response.json();
}
async function scanCanvas(frame, signal) {
  const result = [];
  const canvases = await frame.locator("canvas:visible").all();
  for (const [index, canvas] of canvases.entries()) {
    const png = await canvas.screenshot({ timeout: 2000 }).catch(() => null);
    if (!png) continue;
    const items = await recognize(png, signal);
    const box = await canvas.boundingBox();
    if (!box) continue;
    items.push(...await iconCandidatesAsync(png, items, box.width, box.height, signal));
    const found = await canvas.evaluate((el, items) => {
      const rect = el.getBoundingClientRect();
      return items.flatMap(({ text, kind = "OCR", shape, x: rx, y: ry, rw, rh }) => {
        const x = rect.x + rx * rect.width, y = rect.y + ry * rect.height;
        if (!text.trim() || document.elementFromPoint(x, y) !== el) return [];
        return [{ name: text.trim(), kind, shape, x, y, rx, ry, rw, rh }];
      });
    }, items).catch(() => []);
    for (const item of found) result.push({ ...item, anchor: String(index) });
  }
  return result;
}
module.exports = { scanCanvas };
