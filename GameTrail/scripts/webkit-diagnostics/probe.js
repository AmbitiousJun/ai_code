(function () {
  'use strict';

  const imageSamples = {
    // Locally encoded 2×2 red images, with no metadata or external references.
    webp: 'data:image/webp;base64,UklGRhwAAABXRUJQVlA4TA8AAAAvAUAAAAcQ7Y/+ByKi/wEA',
    avif: 'data:image/avif;base64,AAAAIGZ0eXBhdmlmAAAAAGF2aWZtaWYxbWlhZk1BMUIAAADrbWV0YQAAAAAAAAAhaGRscgAAAAAAAAAAcGljdAAAAAAAAAAAAAAAAAAAAAAOcGl0bQAAAAAAAQAAAB5pbG9jAAAAAEQAAAEAAQAAAAEAAAETAAAAHgAAAChpaW5mAAAAAAABAAAAGmluZmUCAAAAAAEAAGF2MDFDb2xvcgAAAABqaXBycAAAAEtpcGNvAAAAFGlzcGUAAAAAAAAAAgAAAAIAAAAQcGl4aQAAAAADCAgIAAAADGF2MUOBAAwAAAAAE2NvbHJuY2x4AAEADQAGgAAAABdpcG1hAAAAAAAAAAEAAQQBAoMEAAAAJm1kYXQSAAoFGAA2BCAyExNAAggghAAAaNMKhlGZGFdCYYA=',
  };

  const audioTypes = {
    mp3: 'audio/mpeg',
    aacLc: 'audio/mp4; codecs="mp4a.40.2"',
    aacHe: 'audio/mp4; codecs="mp4a.40.5"',
    opusOgg: 'audio/ogg; codecs="opus"',
    opusWebm: 'audio/webm; codecs="opus"',
    vorbisOgg: 'audio/ogg; codecs="vorbis"',
    flac: 'audio/flac',
    wavPcm: 'audio/wav; codecs="1"',
  };

  const videoTypes = {
    h264: 'video/mp4; codecs="avc1.42E01E"',
    hevcHvc1: 'video/mp4; codecs="hvc1.1.6.L93.B0"',
    hevcHev1: 'video/mp4; codecs="hev1.1.6.L93.B0"',
    vp8: 'video/webm; codecs="vp8"',
    vp9Webm: 'video/webm; codecs="vp09.00.10.08"',
    vp9Mp4: 'video/mp4; codecs="vp09.00.10.08"',
    av1Webm: 'video/webm; codecs="av01.0.04M.08"',
    av1Mp4: 'video/mp4; codecs="av01.0.04M.08"',
  };

  const webglLimits = [
    'MAX_TEXTURE_SIZE',
    'MAX_CUBE_MAP_TEXTURE_SIZE',
    'MAX_3D_TEXTURE_SIZE',
    'MAX_ARRAY_TEXTURE_LAYERS',
    'MAX_RENDERBUFFER_SIZE',
    'MAX_VIEWPORT_DIMS',
    'MAX_VERTEX_ATTRIBS',
    'MAX_TEXTURE_IMAGE_UNITS',
    'MAX_VERTEX_TEXTURE_IMAGE_UNITS',
    'MAX_COMBINED_TEXTURE_IMAGE_UNITS',
    'MAX_VERTEX_UNIFORM_VECTORS',
    'MAX_FRAGMENT_UNIFORM_VECTORS',
    'MAX_VARYING_VECTORS',
    'MAX_DRAW_BUFFERS',
    'MAX_COLOR_ATTACHMENTS',
    'MAX_SAMPLES',
  ];

  const shaderPrecisionTypes = ['LOW_FLOAT', 'MEDIUM_FLOAT', 'HIGH_FLOAT', 'LOW_INT', 'MEDIUM_INT', 'HIGH_INT'];

  function safely(read, fallback = null) {
    try {
      return read();
    } catch {
      return fallback;
    }
  }

  function finite(value) {
    return Number.isFinite(value) ? value : null;
  }

  function string(value) {
    return typeof value === 'string' ? value : null;
  }

  function sortedStrings(values) {
    return Array.from(new Set(Array.from(values || []).filter(value => typeof value === 'string'))).sort();
  }

  function matchesMedia(query) {
    return safely(() => matchMedia(query).matches);
  }

  function probeBrowser() {
    return {
      userAgent: safely(() => string(navigator.userAgent)),
      platform: safely(() => string(navigator.platform)),
      language: safely(() => string(navigator.language)),
      languages: safely(() => Array.from(navigator.languages || []).filter(value => typeof value === 'string'), []),
      timeZone: safely(() => string(Intl.DateTimeFormat().resolvedOptions().timeZone)),
      hardwareConcurrency: safely(() => finite(navigator.hardwareConcurrency)),
    };
  }

  function probeScreen() {
    return {
      width: safely(() => finite(screen.width)),
      height: safely(() => finite(screen.height)),
      availableWidth: safely(() => finite(screen.availWidth)),
      availableHeight: safely(() => finite(screen.availHeight)),
      colorDepth: safely(() => finite(screen.colorDepth)),
      colorGamut: {
        srgb: matchesMedia('(color-gamut: srgb)'),
        p3: matchesMedia('(color-gamut: p3)'),
        rec2020: matchesMedia('(color-gamut: rec2020)'),
      },
      dynamicRangeHigh: matchesMedia('(dynamic-range: high)'),
      devicePixelRatio: safely(() => finite(devicePixelRatio)),
      orientation: {
        type: safely(() => string(screen.orientation?.type)),
        angle: safely(() => finite(screen.orientation?.angle ?? globalThis.orientation)),
      },
      viewport: {
        width: safely(() => finite(innerWidth)),
        height: safely(() => finite(innerHeight)),
        visualWidth: safely(() => finite(globalThis.visualViewport?.width)),
        visualHeight: safely(() => finite(globalThis.visualViewport?.height)),
        visualScale: safely(() => finite(globalThis.visualViewport?.scale)),
      },
    };
  }

  function probeInput() {
    return {
      maxTouchPoints: safely(() => finite(navigator.maxTouchPoints)),
      touchEvents: 'ontouchstart' in globalThis || typeof TouchEvent === 'function',
      pointerEvents: typeof PointerEvent === 'function',
      primaryCoarsePointer: matchesMedia('(pointer: coarse)'),
      primaryFinePointer: matchesMedia('(pointer: fine)'),
      primaryHover: matchesMedia('(hover: hover)'),
      anyCoarsePointer: matchesMedia('(any-pointer: coarse)'),
      anyFinePointer: matchesMedia('(any-pointer: fine)'),
      anyHover: matchesMedia('(any-hover: hover)'),
    };
  }

  function probeCSS() {
    const supports = (...args) => safely(() => typeof CSS !== 'undefined' && CSS.supports(...args));
    return {
      grid: supports('display', 'grid'),
      backdropFilter: supports('backdrop-filter', 'blur(1px)'),
      webkitBackdropFilter: supports('-webkit-backdrop-filter', 'blur(1px)'),
      webkitTouchCallout: supports('-webkit-touch-callout', 'none'),
      touchAction: supports('touch-action', 'none'),
      safeAreaInsets: supports('padding-top', 'env(safe-area-inset-top)'),
      dynamicViewportUnits: supports('height', '100dvh'),
      containerQueries: supports('container-type', 'inline-size'),
      hasSelector: supports('selector(:has(*))'),
      displayP3: supports('color', 'color(display-p3 1 0 0)'),
    };
  }

  function probeAPIs() {
    return {
      secureContext: globalThis.isSecureContext === true,
      crossOriginIsolated: globalThis.crossOriginIsolated === true,
      webAssembly: typeof WebAssembly === 'object',
      sharedArrayBuffer: typeof SharedArrayBuffer === 'function',
      worker: typeof Worker === 'function',
      offscreenCanvas: typeof OffscreenCanvas === 'function',
      createImageBitmap: typeof createImageBitmap === 'function',
      imageDecoder: typeof ImageDecoder === 'function',
      webGPU: safely(() => Boolean(navigator.gpu)),
      serviceWorker: safely(() => Boolean(navigator.serviceWorker)),
      indexedDB: safely(() => Boolean(globalThis.indexedDB)),
      webSocket: typeof WebSocket === 'function',
      webTransport: typeof WebTransport === 'function',
      mediaSource: typeof MediaSource === 'function',
      managedMediaSource: typeof ManagedMediaSource === 'function',
      audioDecoder: typeof AudioDecoder === 'function',
      videoDecoder: typeof VideoDecoder === 'function',
      requestVideoFrameCallback: typeof globalThis.HTMLVideoElement?.prototype?.requestVideoFrameCallback === 'function',
      fullscreen: typeof globalThis.Element?.prototype?.requestFullscreen === 'function',
      webkitFullscreen: typeof globalThis.Element?.prototype?.webkitRequestFullscreen === 'function',
    };
  }

  function emptyWebGL() {
    return {
      available: false,
      extensions: [],
      version: null,
      shadingLanguageVersion: null,
      compressedTextureFormats: [],
      limits: Object.fromEntries(webglLimits.map(name => [name, null])),
      shaderPrecision: { vertex: null, fragment: null },
      astc: {
        supported: null,
        profiles: [],
        render: 'unavailable',
        stage: null,
        glError: null,
        pixel: null,
      },
    };
  }

  function readGLParameter(gl, name) {
    return safely(() => {
      if (typeof gl[name] !== 'number') return null;
      const value = gl.getParameter(gl[name]);
      if (ArrayBuffer.isView(value) || Array.isArray(value)) return Array.from(value, finite);
      return typeof value === 'string' ? value : finite(value);
    });
  }

  function readShaderPrecision(gl, shader) {
    return Object.fromEntries(shaderPrecisionTypes.map(name => [name, safely(() => {
      const precision = gl.getShaderPrecisionFormat(gl[shader], gl[name]);
      return precision ? {
        rangeMin: finite(precision.rangeMin),
        rangeMax: finite(precision.rangeMax),
        precision: finite(precision.precision),
      } : null;
    })]));
  }

  function probeASTC(gl, webgl2, result) {
    result.render = 'error';
    result.stage = 'extension';
    let texture, vertex, fragment, program, positions;
    function hasGLError() {
      const error = gl.getError();
      if (error === gl.NO_ERROR) return false;
      result.glError = finite(error);
      return true;
    }

    try {
      const extension = gl.getExtension('WEBGL_compressed_texture_astc');
      result.supported = Boolean(extension);
      if (!extension) {
        result.render = 'unsupported';
        result.stage = null;
        return;
      }
      result.profiles = safely(() => sortedStrings(extension.getSupportedProfiles()), []);
      if (hasGLError()) return;

      result.stage = 'texture';
      const format = extension.COMPRESSED_RGBA_ASTC_4x4_KHR;
      if (!Number.isInteger(format)) return;
      texture = gl.createTexture();
      if (hasGLError() || !texture) return;
      gl.activeTexture(gl.TEXTURE0);
      gl.bindTexture(gl.TEXTURE_2D, texture);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.NEAREST);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.NEAREST);
      if (hasGLError()) return;

      // ASTC LDR void-extent block with constant RGBA UNORM16 (65535, 0, 0, 65535).
      const block = new Uint8Array([
        0xfc, 0xfd, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
        0xff, 0xff, 0x00, 0x00, 0x00, 0x00, 0xff, 0xff,
      ]);
      result.stage = 'upload';
      gl.compressedTexImage2D(gl.TEXTURE_2D, 0, format, 4, 4, 0, block);
      if (hasGLError()) return;

      result.stage = 'compile';
      vertex = gl.createShader(gl.VERTEX_SHADER);
      fragment = gl.createShader(gl.FRAGMENT_SHADER);
      if (hasGLError() || !vertex || !fragment) return;
      gl.shaderSource(vertex, webgl2
        ? '#version 300 es\nin vec2 position;\nvoid main() { gl_Position = vec4(position, 0.0, 1.0); }'
        : 'attribute vec2 position;\nvoid main() { gl_Position = vec4(position, 0.0, 1.0); }');
      gl.shaderSource(fragment, webgl2
        ? '#version 300 es\nprecision mediump float;\nuniform sampler2D tex;\nout vec4 color;\nvoid main() { color = texture(tex, vec2(0.5)); }'
        : 'precision mediump float;\nuniform sampler2D tex;\nvoid main() { gl_FragColor = texture2D(tex, vec2(0.5)); }');
      gl.compileShader(vertex);
      gl.compileShader(fragment);
      const vertexCompiled = gl.getShaderParameter(vertex, gl.COMPILE_STATUS);
      const fragmentCompiled = gl.getShaderParameter(fragment, gl.COMPILE_STATUS);
      if (hasGLError() || !vertexCompiled || !fragmentCompiled) return;

      result.stage = 'link';
      program = gl.createProgram();
      if (hasGLError() || !program) return;
      gl.attachShader(program, vertex);
      gl.attachShader(program, fragment);
      gl.linkProgram(program);
      const linked = gl.getProgramParameter(program, gl.LINK_STATUS);
      if (hasGLError() || !linked) return;

      result.stage = 'geometry';
      positions = gl.createBuffer();
      if (hasGLError() || !positions) return;
      gl.useProgram(program);
      gl.bindBuffer(gl.ARRAY_BUFFER, positions);
      gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
      const position = gl.getAttribLocation(program, 'position');
      const tex = gl.getUniformLocation(program, 'tex');
      if (hasGLError() || position < 0 || tex === null) return;
      gl.enableVertexAttribArray(position);
      gl.vertexAttribPointer(position, 2, gl.FLOAT, false, 0, 0);
      gl.uniform1i(tex, 0);
      gl.viewport(0, 0, 4, 4);
      gl.clearColor(0, 0, 1, 1);
      gl.clear(gl.COLOR_BUFFER_BIT);
      if (hasGLError()) return;

      result.stage = 'draw';
      gl.drawArrays(gl.TRIANGLES, 0, 3);
      if (hasGLError()) return;

      result.stage = 'read';
      const pixel = new Uint8Array(4);
      gl.readPixels(2, 2, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, pixel);
      if (hasGLError()) return;
      result.pixel = Array.from(pixel);
      const [red, green, blue, alpha] = pixel;
      const passes = red >= 250 && green <= 5 && blue <= 5 && alpha >= 250;
      result.render = passes ? 'pass' : 'fail';
      result.stage = passes ? null : 'pixel';
    } catch {
      // The current stage identifies the failed operation without exposing driver messages.
    } finally {
      if (positions) safely(() => gl.deleteBuffer(positions));
      if (program) safely(() => gl.deleteProgram(program));
      if (fragment) safely(() => gl.deleteShader(fragment));
      if (vertex) safely(() => gl.deleteShader(vertex));
      if (texture) safely(() => gl.deleteTexture(texture));
    }
  }

  function probeWebGL(contextType) {
    const result = emptyWebGL();
    let gl;
    try {
      const canvas = document.createElement('canvas');
      canvas.width = canvas.height = 4;
      gl = canvas.getContext(contextType, { antialias: false, depth: false, stencil: false });
      if (!gl && contextType === 'webgl') {
        gl = canvas.getContext('experimental-webgl', { antialias: false, depth: false, stencil: false });
      }
      if (!gl || gl.isContextLost()) return result;

      result.available = true;
      result.extensions = safely(() => sortedStrings(gl.getSupportedExtensions()), []);
      probeASTC(gl, contextType === 'webgl2', result.astc);

      // COMPRESSED_TEXTURE_FORMATS includes extensions only after they are enabled.
      for (const name of result.extensions) {
        if (name !== 'WEBGL_compressed_texture_astc'
          && /^(?:(?:WEBKIT|MOZ)_)?(?:WEBGL_compressed_texture_|EXT_texture_compression_)/.test(name)) {
          safely(() => gl.getExtension(name));
        }
      }
      result.compressedTextureFormats = safely(() => {
        const formats = readGLParameter(gl, 'COMPRESSED_TEXTURE_FORMATS') || [];
        return Array.from(new Set(formats.filter(Number.isInteger))).sort((a, b) => a - b);
      }, []);
      result.version = string(readGLParameter(gl, 'VERSION'));
      result.shadingLanguageVersion = string(readGLParameter(gl, 'SHADING_LANGUAGE_VERSION'));
      for (const name of webglLimits) {
        result.limits[name] = name === 'MAX_VIEWPORT_DIMS'
          ? readGLParameter(gl, name)
          : finite(readGLParameter(gl, name));
      }
      result.shaderPrecision.vertex = readShaderPrecision(gl, 'VERTEX_SHADER');
      result.shaderPrecision.fragment = readShaderPrecision(gl, 'FRAGMENT_SHADER');
    } catch {
      if (!result.available) {
        result.astc.render = 'error';
        result.astc.stage = 'context';
      }
    } finally {
      if (gl) safely(() => gl.getExtension('WEBGL_lose_context')?.loseContext());
    }
    return result;
  }

  function probeMediaTypes(elementName, types) {
    const element = safely(() => document.createElement(elementName));
    return Object.fromEntries(Object.entries(types).map(([name, type]) => [name, safely(() => {
      const support = element?.canPlayType(type);
      return support === '' || support === 'maybe' || support === 'probably' ? support : null;
    })]));
  }

  function probeImage(source) {
    if (typeof Image !== 'function') {
      return Promise.resolve({ decoded: null, status: 'unavailable', width: null, height: null });
    }

    return new Promise(resolve => {
      let image, timer;
      let complete = false;
      function finish(decoded, status, width = null, height = null) {
        if (complete) return;
        complete = true;
        clearTimeout(timer);
        if (image) {
          image.onload = null;
          image.onerror = null;
          safely(() => image.removeAttribute('src'));
        }
        resolve({ decoded, status, width, height });
      }

      try {
        image = new Image();
        image.onerror = () => finish(false, 'fail');
        image.onload = () => {
          try {
            const width = finite(image.naturalWidth);
            const height = finite(image.naturalHeight);
            if (width !== 2 || height !== 2) return finish(false, 'fail', width, height);
            if (typeof image.decode === 'function') {
              image.decode().then(() => finish(true, 'pass', width, height), () => finish(false, 'fail', width, height));
              return;
            }
            const canvas = document.createElement('canvas');
            canvas.width = canvas.height = 2;
            const context = canvas.getContext('2d');
            if (!context) return finish(null, 'unavailable', width, height);
            context.drawImage(image, 0, 0);
            const [red, green, blue, alpha] = context.getImageData(0, 0, 1, 1).data;
            const passes = red > 200 && green < 60 && blue < 60 && alpha === 255;
            finish(passes, passes ? 'pass' : 'fail', width, height);
          } catch {
            finish(null, 'error');
          }
        };
        timer = setTimeout(() => finish(null, 'timeout'), 2000);
        image.src = source;
      } catch {
        finish(null, 'error');
      }
    });
  }

  async function probeAudioContext() {
    const AudioContextType = globalThis.AudioContext || globalThis.webkitAudioContext;
    const result = {
      available: typeof AudioContextType === 'function',
      offlineAvailable: typeof (globalThis.OfflineAudioContext || globalThis.webkitOfflineAudioContext) === 'function',
      created: null,
      state: null,
      sampleRate: null,
    };
    if (!result.available) return result;

    let context, timer;
    try {
      context = new AudioContextType();
      result.created = true;
      result.state = string(context.state);
      result.sampleRate = finite(context.sampleRate);
    } catch {
      result.created = Boolean(context);
    } finally {
      if (context) {
        try {
          await Promise.race([
            context.close(),
            new Promise(resolve => { timer = setTimeout(resolve, 1000); }),
          ]);
        } catch {
          // The context is never connected to a source or resumed by this probe.
        } finally {
          clearTimeout(timer);
        }
      }
    }
    return result;
  }

  globalThis.collectWebKitCapabilities = async function () {
    const result = {
      browser: probeBrowser(),
      screen: probeScreen(),
      input: probeInput(),
      css: probeCSS(),
      apis: probeAPIs(),
      webgl1: probeWebGL('webgl'),
      webgl2: probeWebGL('webgl2'),
    };
    const [webAudio, webp, avif] = await Promise.all([
      probeAudioContext(),
      probeImage(imageSamples.webp),
      probeImage(imageSamples.avif),
    ]);
    result.media = {
      audio: { canPlayType: probeMediaTypes('audio', audioTypes), webAudio },
      video: { canPlayType: probeMediaTypes('video', videoTypes) },
      images: { webp, avif },
    };
    return result;
  };
}());
