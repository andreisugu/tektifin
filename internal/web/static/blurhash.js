// Tektifin pure-JS BlurHash decoder (zero dependencies, ~1.8 KB)
// Renders instant atmospheric artwork placeholders while high-res posters/backdrops stream in.
(function (global) {
  'use strict';

  const DIGIT_CHARS = '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz#$%*+,-.:;=?@[]^_{|}~';
  const DIGIT_MAP = new Int8Array(128).fill(-1);
  for (let i = 0; i < DIGIT_CHARS.length; i++) {
    DIGIT_MAP[DIGIT_CHARS.charCodeAt(i)] = i;
  }

  function decode83(str, start, end) {
    let val = 0;
    for (let i = start; i < end; i++) {
      const code = str.charCodeAt(i);
      const d = code < 128 ? DIGIT_MAP[code] : -1;
      if (d < 0) return 0;
      val = val * 83 + d;
    }
    return val;
  }

  function srgbToLinear(v) {
    const x = v / 255;
    return x <= 0.04045 ? x / 12.92 : Math.pow((x + 0.055) / 1.055, 2.4);
  }

  function linearToSrgb(v) {
    const c = Math.max(0, Math.min(1, v));
    return c <= 0.0031308
      ? Math.round(c * 12.92 * 255 + 0.5)
      : Math.round((1.055 * Math.pow(c, 1 / 2.4) - 0.055) * 255 + 0.5);
  }

  function signPow(val, exp) {
    return (val < 0 ? -1 : 1) * Math.pow(Math.abs(val), exp);
  }

  function decodeDC(val) {
    return [srgbToLinear(val >> 16), srgbToLinear((val >> 8) & 255), srgbToLinear(val & 255)];
  }

  function decodeAC(val, maxVal) {
    const qr = Math.floor(val / 361);
    const qg = Math.floor(val / 19) % 19;
    const qb = val % 19;
    return [
      signPow((qr - 9) / 9, 2) * maxVal,
      signPow((qg - 9) / 9, 2) * maxVal,
      signPow((qb - 9) / 9, 2) * maxVal,
    ];
  }

  function decodeBlurHash(hash, width, height) {
    if (!hash || hash.length < 6) return null;
    const sizeFlag = decode83(hash, 0, 1);
    const numY = Math.floor(sizeFlag / 9) + 1;
    const numX = (sizeFlag % 9) + 1;
    if (hash.length !== 4 + 2 * numX * numY) return null;

    const quantMax = decode83(hash, 1, 2);
    const maxVal = (quantMax + 1) / 166;

    const colors = new Array(numX * numY);
    colors[0] = decodeDC(decode83(hash, 2, 6));
    for (let i = 1; i < colors.length; i++) {
      colors[i] = decodeAC(decode83(hash, 4 + i * 2, 6 + i * 2), maxVal);
    }

    const pixels = new Uint8ClampedArray(width * height * 4);
    const cosX = new Float32Array(width * numX);
    const cosY = new Float32Array(height * numY);
    for (let x = 0; x < width; x++) {
      for (let i = 0; i < numX; i++) {
        cosX[x * numX + i] = Math.cos((Math.PI * x * i) / width);
      }
    }
    for (let y = 0; y < height; y++) {
      for (let j = 0; j < numY; j++) {
        cosY[y * numY + j] = Math.cos((Math.PI * y * j) / height);
      }
    }

    for (let y = 0; y < height; y++) {
      const yOff = y * numY;
      for (let x = 0; x < width; x++) {
        const xOff = x * numX;
        let r = 0, g = 0, b = 0;
        for (let j = 0; j < numY; j++) {
          const cy = cosY[yOff + j];
          const row = j * numX;
          for (let i = 0; i < numX; i++) {
            const basis = cosX[xOff + i] * cy;
            const c = colors[row + i];
            r += c[0] * basis;
            g += c[1] * basis;
            b += c[2] * basis;
          }
        }
        const idx = 4 * (y * width + x);
        pixels[idx] = linearToSrgb(r);
        pixels[idx + 1] = linearToSrgb(g);
        pixels[idx + 2] = linearToSrgb(b);
        pixels[idx + 3] = 255;
      }
    }
    return pixels;
  }

  const cache = new Map();
  const colorCache = new Map();

  // Extracts a rich, cinema-balanced RGB triplet from a BlurHash string (zero network/CORS cost)
  // for ambient Hero/Detail glows while clamping luminance so text contrast stays crisp.
  function extractColor(hash) {
    if (!hash || hash.length < 6) return null;
    if (colorCache.has(hash)) return colorCache.get(hash);
    try {
      const px = decodeBlurHash(hash, 8, 8);
      if (!px) return null;
      let bestScore = -1;
      let br = 232, bg = 168, bb = 73;
      for (let i = 0; i < px.length; i += 4) {
        const r = px[i], g = px[i + 1], b = px[i + 2];
        const max = Math.max(r, g, b);
        const min = Math.min(r, g, b);
        const lum = (0.2126 * r + 0.7152 * g + 0.0722 * b) / 255;
        const sat = max === 0 ? 0 : (max - min) / max;
        // Prefer chromatic midtones over washed-out whites or dead blacks
        const lumScore = 1 - Math.abs(lum - 0.48) * 1.45;
        const score = sat * 1.35 + Math.max(0, lumScore) * 0.65;
        if (score > bestScore) {
          bestScore = score;
          br = r; bg = g; bb = b;
        }
      }
      // If artwork is effectively monochrome/very dark, softly blend toward warm cinema amber
      const max = Math.max(br, bg, bb);
      const min = Math.min(br, bg, bb);
      const sat = max === 0 ? 0 : (max - min) / max;
      if (sat < 0.14 || max < 42) {
        br = Math.round(br * 0.35 + 232 * 0.65);
        bg = Math.round(bg * 0.35 + 168 * 0.65);
        bb = Math.round(bb * 0.35 + 73 * 0.65);
      } else {
        // Lift dim chromatic tones slightly so ambient blooms stay luminous on obsidian
        const lift = max < 140 ? 150 / Math.max(1, max) : 1;
        br = Math.min(245, Math.round(br * lift));
        bg = Math.min(245, Math.round(bg * lift));
        bb = Math.min(245, Math.round(bb * lift));
      }
      const res = { r: br, g: bg, b: bb, css: br + ', ' + bg + ', ' + bb };
      if (colorCache.size > 300) {
        colorCache.delete(colorCache.keys().next().value);
      }
      colorCache.set(hash, res);
      return res;
    } catch (_) {
      return null;
    }
  }

  function renderToDataURL(hash, w, h) {
    if (!hash) return '';
    const key = hash + ':' + w + 'x' + h;
    if (cache.has(key)) return cache.get(key);
    try {
      const px = decodeBlurHash(hash, w, h);
      if (!px) return '';
      const c = document.createElement('canvas');
      c.width = w;
      c.height = h;
      const ctx = c.getContext('2d');
      const img = ctx.createImageData(w, h);
      img.data.set(px);
      ctx.putImageData(img, 0, 0);
      const url = c.toDataURL('image/png');
      if (cache.size > 300) {
        const first = cache.keys().next().value;
        cache.delete(first);
      }
      cache.set(key, url);
      return url;
    } catch (_) {
      return '';
    }
  }

  global.FinBlurHash = { decode: decodeBlurHash, toDataURL: renderToDataURL, extractColor: extractColor };
})(window);
