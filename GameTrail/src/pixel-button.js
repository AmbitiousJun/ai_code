const {captureMatchFrame} = require("./preview");
const {scanInWorker} = require("./pixel-pool");
async function screenshot(page, timeout) {
  const view = page.viewportSize();
  if (!view || view.width*view.height>8_500_000) throw Error("当前视口过大，无法进行像素匹配");
  return captureMatchFrame(page, timeout);
}
async function gameArea(canvas) {
  const bounds = await canvas.boundingBox({timeout:500});
  if (!bounds) return;
  const vp = await canvas.evaluate(el => {
    const cc = window.cc;
    if (cc?.game?.canvas !== el || cc.view?._isRotated) return;
    const v = cc.view?.getViewportRect?.();
    if (v && el.width && el.height)
      return {x:v.x/el.width,y:1-(v.y+v.height)/el.height,w:v.width/el.width,h:v.height/el.height};
  },undefined,{timeout:500});
  if (!vp) return bounds;
  const left=Math.max(0,vp.x), top=Math.max(0,vp.y);
  return {x:bounds.x+left*bounds.width,y:bounds.y+top*bounds.height,
    width:bounds.width*(Math.min(1,vp.x+vp.w)-left),height:bounds.height*(Math.min(1,vp.y+vp.h)-top)};
}
async function locatePixels(page, template, similarity, timeout = 3000, signal) {
  const bytes = await screenshot(page, timeout);
  const result = await scanInWorker({bytes, template, similarity, locate:true}, signal);
  if (template.side !== 32) return result.point;
  return result.hits.length === 1 ? result.hits[0] : null;
}
async function scanPixels(page, template, similarity, timeout, gameScale, signal) {
  const bytes = await screenshot(page, timeout);
  const image = {bytes, ...page.viewportSize()};
  try {
    const result = await scanInWorker({bytes, template, similarity, gameScale}, signal);
    return {...result, image};
  } catch (error) {
    if (signal?.aborted && error.name === "TimeoutError") return {image, hits:[], interrupted:true};
    throw error;
  }
}
module.exports = { locatePixels, scanPixels, gameArea };
