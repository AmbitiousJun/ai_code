const {PNG}=require('playwright-core/lib/utilsBundle');
function tiles(bytes,width,height){const columns=Math.ceil(width/8),rows=Math.ceil(height/8);
    const png = PNG.sync.read(bytes);
    if (png.width !== width || png.height !== height) throw Error("画布采样尺寸已改变");
    const tiles = new Uint8Array(columns * rows * 3);
    for (let row = 0; row < rows; row++) {
      for (let col = 0; col < columns; col++) {
        let r = 0, g = 0, b = 0, count = 0;
        for (let py = row * 8; py < Math.min(height, row * 8 + 8); py += 2) {
          for (let px = col * 8; px < Math.min(width, col * 8 + 8); px += 2) {
            const i = (py * width + px) * 4;
            r += png.data[i]; g += png.data[i + 1]; b += png.data[i + 2]; count++;
          }
        }
        const k = (row * columns + col) * 3;
        tiles[k] = r / count; tiles[k + 1] = g / count; tiles[k + 2] = b / count;
      }
    }
    return tiles;
}
module.exports={tiles};
