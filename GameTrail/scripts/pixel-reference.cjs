const {PNG} = require('playwright-core/lib/utilsBundle');
const {scan} = require('../test/reference/visual-match');
const {candidates, match} = require('../test/reference/pixel-button');
const {performance} = require('node:perf_hooks');

const cases = [];

// Exercise absent, unique and repeated controls using both saved sample sizes.
for (const side of [20, 32]) {
  for (const count of [0, 1, 2, 3]) {
    const width = 240, height = 160, w = 40, h = 40;
    const image = {width, height, data:Buffer.alloc(width * height * 4, 255)};
    function color(x, y) {
      return [x < 10 || y > 26 ? 195 : 30, x + y > 39 ? 159 : 32, y < 8 ? 170 : 75];
    }
    for (let c = 0; c < count; c++) {
      for (let y = 0; y < h; y++) {
        for (let x = 0; x < w; x++) {
          const p = 4 * ((y + 20 + c * 35) * width + x + 20 + c * 60);
          image.data.set([...color(x, y), 255], p);
        }
      }
    }
    const rgb = Buffer.alloc(side * side * 3);
    for (let i = 0; i < side * side; i++) {
      const x = Math.floor((i % side + .5) * w / side);
      const y = Math.floor((Math.floor(i / side) + .5) * h / side);
      rgb.set(color(x, y), i * 3);
    }
    const template = {
      side, width:w, height:h, viewWidth:width, viewHeight:height,
      rgb:rgb.toString('base64'), left:20, top:20,
    };
    const png = PNG.sync.write(image);
    const request = {bytes:png.toString('base64'), template, similarity:94};
    const result = side === 32
      ? scan(image, template, 94)
      : {hits:candidates(image, template, 94, true)};
    cases.push({request, result});
    if (side === 20) {
      cases.push({
        request:{...request, locate:true},
        result:{point:match(image, template, 94)},
      });
    }
    if (side === 32 && count === 1) {
      const crop = {width:w, height:h, data:Buffer.alloc(w * h * 4, 255)};
      for (let y = 0; y < h; y++) {
        for (let x = 0; x < w; x++) {
          crop.data.set([...color(x, y), 255], 4 * (y * w + x));
        }
      }
      const detailTemplate = {...template, detail:PNG.sync.write(crop).toString('base64')};
      cases.push({
        request:{...request, template:detailTemplate},
        result:scan(image, detailTemplate, 94),
      });
    }
  }
}

// Preserve the existing non-preset 69/80 scale and mild brightness fixture.
for (const count of [1, 2]) {
  const width = 360, height = 180, side = 32, rgb = Buffer.alloc(3072);
  for (let y = 0; y < 32; y++) {
    for (let x = 0; x < 32; x++) {
      const i = 3 * (y * 32 + x);
      rgb[i] = x < 8 || y > 20 ? 195 : 30;
      rgb[i + 1] = x + y > 31 ? 159 : 32;
      rgb[i + 2] = y < 6 ? 170 : 75;
    }
  }
  const template = {
    side, width:80, height:80, viewWidth:width, viewHeight:height,
    rgb:rgb.toString('base64'),
  };
  const image = {width, height, data:Buffer.alloc(width * height * 4)};
  for (const left of [177, 32].slice(0, count)) {
    for (let y = 0; y < 69; y++) {
      for (let x = 0; x < 69; x++) {
        const i = 3 * (Math.floor(y * side / 69) * side + Math.floor(x * side / 69));
        for (let c = 0; c < 3; c++) {
          image.data[4 * ((40 + y) * width + x + left) + c] = rgb[i + c] + 8;
        }
      }
    }
  }
  cases.push({
    request:{bytes:PNG.sync.write(image).toString('base64'), template, similarity:94},
    result:scan(image, template, 94),
  });
}

// Compare real quality-95 JPEG decoding as well as lossless source images.
for (const i of [2, 13]) {
  const {jpegjs} = require('playwright-core/lib/utilsBundle');
  const source = cases[i];
  const bytes = jpegjs.encode(PNG.sync.read(Buffer.from(source.request.bytes, 'base64')), 95).data;
  const image = jpegjs.decode(bytes);
  const template = source.request.template;
  cases.push({
    jpeg:true,
    request:{...source.request, bytes:bytes.toString('base64')},
    result:template.side === 32
      ? scan(image, template, 94)
      : {hits:candidates(image, template, 94, true)},
  });
}

if (process.argv.includes('--benchmark')) {
  for (const c of [cases[2], cases[9], cases[13]]) {
    const count = 50, start = performance.now();
    for (let n = 0; n < count; n++) {
      const image = PNG.sync.read(Buffer.from(c.request.bytes, 'base64'));
      if (c.request.template.side === 32) scan(image, c.request.template, 94);
      else candidates(image, c.request.template, 94, true);
    }
    console.log(c.request.template.side + ' ' + ((performance.now() - start) / count).toFixed(3) + 'ms/op');
  }
} else {
  console.log(JSON.stringify(cases));
}
