const { randomUUID } = require("node:crypto");
const { gameArea } = require("./pixel-button");

function address(url, lang) {
  const u = new URL(url);
  const parts = u.pathname.split("/").map(p => lang && p === encodeURIComponent(lang) ? "{lang}" : p);
  return u.origin + parts.join("/");
}
function frameKey(frame, lang) {
  if (frame.name()) return { name: frame.name() };
  return { path: address(frame.url(), lang) };
}
function sameKey(frame, key, lang) {
  // A newly attached frame can have an empty URL until its first navigation commits.
  if (key.name) return frame.name() === key.name;
  return !frame.name() && !!frame.url() && address(frame.url(), lang) === key.path;
}
function routeOf(frame, lang) {
  const route = [];
  while (frame.parentFrame()) {
    const key = frameKey(frame, lang);
    const parent = frame.parentFrame();
    if (parent.childFrames().filter(f => sameKey(f, key, lang)).length !== 1)
      throw Error("子页面无法唯一定位");
    route.unshift(key);
    frame = parent;
  }
  return route;
}
function resolveFrame(page, route, lang) {
  let frame = page.mainFrame();
  for (const key of route) {
    const matches = frame.childFrames().filter(f => sameKey(f, key, lang));
    if (matches.length !== 1) return;
    frame = matches[0];
  }
  return frame;
}
function watchFrames(page, lang, callback) {
  const listener = f => {
    if (f.parentFrame() && /^https?:/.test(f.url())) {
      callback(address(f.url(), lang));
    }
  };
  page.on("framenavigated", listener);
  return () => page.off("framenavigated", listener);
}
function pixelFailure(message,scan,template,shot,emit) {
  if (scan?.best) {
    const p = scan.best;
    message += " · 最佳采样候选 " + (100*(1-p.score/255)).toFixed(1)+"%，倍率 "+(p.w/template.width).toFixed(2);
  }
  if (shot && scan) {
    const fs = require("node:fs"), path = require("node:path");
    const file = "match-"+randomUUID()+".svg";
    const {image,hits,best} = scan;
    const marks = (hits.length ? hits : best ? [best] : []).map(p => {
      const x = p.x-p.w/2, y = p.y-p.h/2;
      const label = (100*(1-p.score/255)).toFixed(1)+"% / "+(p.w/template.width).toFixed(2)+"x";
      return '<rect x="'+x+'" y="'+y+'" width="'+p.w+'" height="'+p.h+'" fill="none" stroke="#ffbf00" stroke-width="3"/><text x="'+Math.min(x,image.width-85)+'" y="'+Math.max(16,y-3)+'" fill="white" stroke="black" paint-order="stroke" stroke-width="3">'+label+'</text>';
    });
    const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="'+image.width+'" height="'+image.height+'"><image width="100%" height="100%" href="data:image/jpeg;base64,'+image.bytes.toString("base64")+'"/>'+marks.join("")+'</svg>';
    fs.writeFileSync(path.join(path.dirname(shot),file),svg);
    emit({kind:"action",message,diagnostic:file});
  }
  return Error(message);
}
async function rememberCanvas(page,template,lang) {
  for (const frame of page.frames()) {
    const canvases = frame.locator("canvas");
    for (let index=0; index<await canvases.count(); index++) {
      const box = await gameArea(canvases.nth(index)).catch(()=>null);
      if (!box || template.left < box.x || template.top < box.y ||
          template.left+template.width > box.x+box.width || template.top+template.height > box.y+box.height) continue;
      try { template.game = {route:routeOf(frame,lang),index,width:box.width,height:box.height}; } catch {}
      return;
    }
  }
}
// Only the current prompt accepts commands. A reload or delayed second click
// cannot submit an old decision to a different game or recording.
async function clickPoint(page, point, touch) {
  if (touch) await page.touchscreen.tap(point.x, point.y);
  else await page.mouse.click(point.x, point.y);
}

module.exports = {routeOf,resolveFrame,watchFrames,rememberCanvas,clickPoint,pixelFailure};
