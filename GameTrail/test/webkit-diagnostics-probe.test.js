'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '../scripts/webkit-diagnostics/probe.js'), 'utf8');
const astcExtension = 'WEBGL_compressed_texture_astc';
const bptcExtension = 'EXT_texture_compression_bptc';
const etcExtension = 'WEBGL_compressed_texture_etc';

function webGL({ supportsASTC = true, pixel = [255, 0, 0, 255], errorAt } = {}) {
  const calls = [];
  const resources = {};
  let error = 0;
  const compressedFormats = [0x93b0, 0x93b0];
  const noop = () => {};
  const gl = {
    NO_ERROR: 0,
    TEXTURE0: 0x84c0,
    TEXTURE_2D: 0x0de1,
    VERTEX_SHADER: 0x8b31,
    FRAGMENT_SHADER: 0x8b30,
    TRIANGLES: 4,
    RGBA: 0x1908,
    UNSIGNED_BYTE: 0x1401,
    VERSION: 0x1f02,
    SHADING_LANGUAGE_VERSION: 0x8b8c,
    COMPRESSED_TEXTURE_FORMATS: 0x86a3,
    MAX_TEXTURE_SIZE: 0x0d33,
    MAX_VIEWPORT_DIMS: 0x0d3a,
    isContextLost: () => false,
    getSupportedExtensions: () => [etcExtension, astcExtension, etcExtension, bptcExtension],
    getExtension(name) {
      if (name === astcExtension && supportsASTC) {
        return { COMPRESSED_RGBA_ASTC_4x4_KHR: 0x93b0, getSupportedProfiles: () => ['ldr', 'hdr', 'ldr'] };
      }
      if (name === etcExtension) compressedFormats.push(0x9274);
      if (name === bptcExtension) compressedFormats.push(0x8e8c);
      if (name === 'WEBGL_lose_context') return { loseContext: () => calls.push(['lose']) };
      return null;
    },
    getParameter(name) {
      return {
        [this.VERSION]: 'WebGL mock',
        [this.SHADING_LANGUAGE_VERSION]: 'GLSL mock',
        [this.COMPRESSED_TEXTURE_FORMATS]: Uint32Array.from(compressedFormats),
        [this.MAX_TEXTURE_SIZE]: 4096,
        [this.MAX_VIEWPORT_DIMS]: Int32Array.from([4096, 4096]),
      }[name];
    },
    getShaderPrecisionFormat: () => ({ rangeMin: 127, rangeMax: 127, precision: 23 }),
    getError() {
      const current = error;
      error = 0;
      return current;
    },
    createTexture: () => resources.texture = {},
    activeTexture: noop,
    bindTexture: noop,
    texParameteri: noop,
    compressedTexImage2D(...args) {
      calls.push(['upload', ...args.slice(0, -1), Array.from(args.at(-1))]);
      if (errorAt === 'upload') error = 0x0500;
    },
    createShader: kind => (resources[kind] = { kind }),
    shaderSource: (shader, shaderSource) => calls.push(['shader', shader.kind, shaderSource]),
    compileShader: noop,
    getShaderParameter: () => true,
    createProgram: () => resources.program = {},
    attachShader: noop,
    linkProgram: noop,
    getProgramParameter: () => true,
    createBuffer: () => resources.buffer = {},
    useProgram: noop,
    bindBuffer: noop,
    bufferData: noop,
    getAttribLocation: () => 0,
    getUniformLocation: () => ({}),
    enableVertexAttribArray: noop,
    vertexAttribPointer: noop,
    uniform1i: noop,
    viewport: noop,
    clearColor: noop,
    clear: noop,
    drawArrays: (...args) => calls.push(['draw', ...args]),
    readPixels(...args) {
      calls.push(['read', ...args.slice(0, -1)]);
      args.at(-1).set(pixel);
      if (errorAt === 'read') error = 0x0502;
    },
    deleteBuffer: buffer => calls.push(['delete', buffer]),
    deleteProgram: program => calls.push(['delete', program]),
    deleteShader: shader => calls.push(['delete', shader]),
    deleteTexture: texture => calls.push(['delete', texture]),
  };
  return { gl, calls, resources };
}

async function capture(contexts = {}, globals = {}) {
  const contextCalls = [];
  const scope = {
    setTimeout,
    clearTimeout,
    document: {
      createElement(name) {
        if (name === 'canvas') return {
          getContext(kind) {
            contextCalls.push([kind, this.width, this.height]);
            return contexts[kind] || null;
          },
        };
        return { canPlayType: type => type === 'audio/mpeg' ? 'probably' : '' };
      },
    },
    ...globals,
  };
  vm.createContext(scope);
  vm.runInContext(source, scope);
  const report = await scope.collectWebKitCapabilities();
  return { report: JSON.parse(JSON.stringify(report)), contextCalls };
}

test('uploads a valid red ASTC block and samples it independently in WebGL 1 and 2', async () => {
  const first = webGL();
  const second = webGL();
  const { report, contextCalls } = await capture({ webgl: first.gl, webgl2: second.gl });
  assert.deepEqual(contextCalls, [['webgl', 4, 4], ['webgl2', 4, 4]]);
  for (const [version, context] of [[1, first], [2, second]]) {
    const result = report['webgl' + version];
    assert.equal(result.available, true);
    assert.deepEqual(result.extensions, [bptcExtension, astcExtension, etcExtension]);
    assert.deepEqual(result.compressedTextureFormats, [0x8e8c, 0x9274, 0x93b0]);
    assert.deepEqual(result.limits.MAX_VIEWPORT_DIMS, [4096, 4096]);
    assert.equal(result.limits.MAX_TEXTURE_SIZE, 4096);
    assert.deepEqual(result.shaderPrecision.fragment.HIGH_FLOAT, { rangeMin: 127, rangeMax: 127, precision: 23 });
    assert.deepEqual(result.astc, {
      supported: true, profiles: ['hdr', 'ldr'], render: 'pass', stage: null, glError: null, pixel: [255, 0, 0, 255],
    });
    assert.deepEqual(context.calls.find(call => call[0] === 'upload'), [
      'upload', 0x0de1, 0, 0x93b0, 4, 4, 0,
      [0xfc, 0xfd, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0xff, 0xff],
    ]);
    assert.deepEqual(context.calls.find(call => call[0] === 'draw'), ['draw', 4, 0, 3]);
    assert.deepEqual(context.calls.find(call => call[0] === 'read'), ['read', 2, 2, 1, 1, 0x1908, 0x1401]);
    const fragment = context.calls.find(call => call[0] === 'shader' && call[1] === context.gl.FRAGMENT_SHADER)[2];
    assert.match(fragment, version === 1 ? /texture2D\(tex, vec2\(0.5\)\)/ : /^#version 300 es[\s\S]*texture\(tex, vec2\(0.5\)\)/);
    assert.deepEqual(new Set(context.calls.filter(call => call[0] === 'delete').map(call => call[1])),
      new Set(Object.values(context.resources)));
    assert.deepEqual(context.calls.at(-1), ['lose']);
  }
});

test('distinguishes missing WebGL and a listed ASTC extension that cannot be enabled', async () => {
  const unsupported = webGL({ supportsASTC: false });
  const { report, contextCalls } = await capture({ 'experimental-webgl': unsupported.gl });
  assert.deepEqual(contextCalls, [['webgl', 4, 4], ['experimental-webgl', 4, 4], ['webgl2', 4, 4]]);
  assert.equal(report.webgl1.available, true);
  assert.ok(report.webgl1.extensions.includes(astcExtension));
  assert.equal(report.webgl1.astc.supported, false);
  assert.equal(report.webgl1.astc.render, 'unsupported');
  assert.equal(report.webgl2.available, false);
  assert.equal(report.webgl2.astc.supported, null);
  assert.equal(report.webgl2.astc.render, 'unavailable');
});

test('reports ASTC pixel mismatch and stops at a failed GL operation', async () => {
  const blue = webGL({ pixel: [0, 0, 255, 255] });
  const uploadError = webGL({ errorAt: 'upload' });
  const { report } = await capture({ webgl: blue.gl, webgl2: uploadError.gl });
  assert.equal(report.webgl1.astc.supported, true);
  assert.equal(report.webgl1.astc.render, 'fail');
  assert.equal(report.webgl1.astc.stage, 'pixel');
  assert.deepEqual(report.webgl1.astc.pixel, [0, 0, 255, 255]);
  assert.equal(report.webgl2.astc.supported, true);
  assert.equal(report.webgl2.astc.render, 'error');
  assert.equal(report.webgl2.astc.stage, 'upload');
  assert.equal(report.webgl2.astc.glError, 0x0500);
  assert.equal(uploadError.calls.some(call => call[0] === 'draw'), false);
  assert.ok(uploadError.calls.some(call => call[0] === 'delete' && call[1] === uploadError.resources.texture));

  const readError = webGL({ errorAt: 'read' });
  const { report: afterDraw } = await capture({ webgl2: readError.gl });
  assert.equal(afterDraw.webgl2.astc.render, 'error');
  assert.equal(afterDraw.webgl2.astc.stage, 'read');
  assert.equal(afterDraw.webgl2.astc.glError, 0x0502);
  assert.equal(afterDraw.webgl2.astc.pixel, null);
});

test('records gamut, input, MIME support and actual image decoding without playback', async () => {
  const images = [];
  let audioClosed = false;
  class AudioContext {
    state = 'suspended';
    sampleRate = 44100;
    close() {
      audioClosed = true;
      return Promise.resolve();
    }
  }
  class Image {
    naturalWidth = 2;
    naturalHeight = 2;
    constructor() {
      images.push(this);
    }
    set src(value) {
      this.source = value;
      queueMicrotask(() => this.onload());
    }
    decode() {
      this.decodeCalled = true;
      return this.source.startsWith('data:image/webp;') ? Promise.resolve() : Promise.reject(new Error('could not decode'));
    }
    removeAttribute(name) {
      this.removed = name;
    }
  }
  const { report } = await capture({}, {
    navigator: { userAgent: 'Local WebKit', languages: ['zh-CN', 'en-US'], hardwareConcurrency: 8, maxTouchPoints: 5 },
    screen: { width: 390, height: 844 },
    matchMedia: query => ({ matches: ['(color-gamut: srgb)', '(color-gamut: p3)', '(pointer: coarse)'].includes(query) }),
    CSS: { supports: (key, value) => key === 'color' && value.startsWith('color(display-p3') },
    Image,
    AudioContext,
  });
  assert.deepEqual(report.browser.languages, ['zh-CN', 'en-US']);
  assert.equal(report.browser.hardwareConcurrency, 8);
  assert.deepEqual(report.screen.colorGamut, { srgb: true, p3: true, rec2020: false });
  assert.equal(report.screen.dynamicRangeHigh, false);
  assert.equal(report.css.displayP3, true);
  assert.equal(report.input.maxTouchPoints, 5);
  assert.equal(report.input.primaryCoarsePointer, true);
  assert.equal(report.media.audio.canPlayType.mp3, 'probably');
  assert.equal(report.media.video.canPlayType.h264, '');
  assert.deepEqual(report.media.audio.webAudio, {
    available: true, offlineAvailable: false, created: true, state: 'suspended', sampleRate: 44100,
  });
  assert.equal(audioClosed, true);
  assert.deepEqual(report.media.images.webp, { decoded: true, status: 'pass', width: 2, height: 2 });
  assert.deepEqual(report.media.images.avif, { decoded: false, status: 'fail', width: 2, height: 2 });
  assert.deepEqual(images.map(image => image.source.match(/^data:image\/([^;]+);base64,/)[1]), ['webp', 'avif']);
  for (const image of images) {
    assert.equal(image.decodeCalled, true);
    assert.equal(image.removed, 'src');
    assert.equal(image.onload, null);
    assert.equal(image.onerror, null);
  }
});

test('finishes after image and audio cleanup deadlines', async () => {
  const images = [];
  const deadlines = [];
  class Image {
    constructor() {
      images.push(this);
    }
    removeAttribute() {
      this.cleaned = true;
    }
  }
  class AudioContext {
    close() {
      return new Promise(() => {});
    }
  }
  const { report } = await capture({}, {
    Image,
    AudioContext,
    setTimeout: (fn, duration) => {
      deadlines.push(duration);
      return setTimeout(fn, 1);
    },
  });
  assert.deepEqual(deadlines, [1000, 2000, 2000]);
  assert.equal(report.media.audio.webAudio.created, true);
  assert.equal(report.media.images.webp.status, 'timeout');
  assert.equal(report.media.images.avif.status, 'timeout');
  for (const image of images) {
    assert.equal(image.cleaned, true);
    assert.equal(image.onload, null);
    assert.equal(image.onerror, null);
  }
});
