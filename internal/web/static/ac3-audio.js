// Tektifin Tier 3 Engine — Browser-Side WASM Audio-Only Decoder (AC-3 / E-AC-3 + AAC/FLAC fallback)
// - For AC-3 & E-AC-3 (Dolby Digital / Dolby Digital Plus): uses self-hosted single-file FFmpeg
//   WASM ES module at /wasm/eac3/decode-eac3.js (442 KB, zero side files, plain HTTP + Firefox Mobile safe!).
// - Just-In-Time (JIT) decoding: holds tiny compressed packets (~2.5 KB each) and decodes ONLY 2.5s ahead
//   of <video>.currentTime into 128ms AudioBuffers -> low mobile RAM, zero dropped frames, zero gaps!
// - Downmixes 5.1/7.1 cleanly to Stereo WebAudio (preserving Center dialogue + optional Dialogue Boost).
(function (global) {
  'use strict';

  const EAC3_MOD_URL = '/wasm/eac3/decode-eac3.js';
  const LIBAV_BASE = '/wasm/libav';
  const LIBAV_LOADER = LIBAV_BASE + '/libav-4.10.6.1.1-fat.js';

  let eac3ModPromise = null;
  let libavLoaderPromise = null;
  let sharedAudioCtx = null;

  // Call synchronously inside a user tap/click handler so Firefox Mobile / iOS Safari unlock WebAudio!
  function unlockAudioContext() {
    try {
      const AudioCtx = global.AudioContext || global.webkitAudioContext;
      if (!AudioCtx) return null;
      if (!sharedAudioCtx || sharedAudioCtx.state === 'closed') {
        sharedAudioCtx = new AudioCtx();
      }
      if (sharedAudioCtx.state === 'suspended') {
        sharedAudioCtx.resume().catch(() => {});
      }
      return sharedAudioCtx;
    } catch (_) {
      return null;
    }
  }

  if (typeof document !== 'undefined') {
    const resumeIfSuspended = () => {
      if (sharedAudioCtx && sharedAudioCtx.state === 'suspended') {
        sharedAudioCtx.resume().catch(() => {});
      }
    };
    document.addEventListener('pointerdown', resumeIfSuspended, { passive: true });
    document.addEventListener('touchend', resumeIfSuspended, { passive: true });
    document.addEventListener('keydown', resumeIfSuspended, { passive: true });
  }

  function loadEac3Module() {
    if (!eac3ModPromise) {
      eac3ModPromise = import(EAC3_MOD_URL).catch((err) => {
        eac3ModPromise = null;
        throw err;
      });
    }
    return eac3ModPromise;
  }

  function ensureLibAVScript() {
    if (global.LibAV && typeof global.LibAV.LibAV === 'function') {
      return Promise.resolve(global.LibAV);
    }
    if (libavLoaderPromise) return libavLoaderPromise;
    libavLoaderPromise = new Promise((resolve, reject) => {
      global.LibAV = { base: LIBAV_BASE };
      const s = document.createElement('script');
      s.src = LIBAV_LOADER;
      s.async = true;
      s.onload = () => {
        if (global.LibAV && typeof global.LibAV.LibAV === 'function') resolve(global.LibAV);
        else reject(new Error('LibAV loader missing'));
      };
      s.onerror = () => { libavLoaderPromise = null; reject(new Error('Failed loading WASM libav')); };
      document.head.appendChild(s);
    });
    return libavLoaderPromise;
  }

  function convertToFloat32(arr, format) {
    if (arr instanceof Float32Array) return arr;
    const out = new Float32Array(arr.length);
    if (format === 1 || format === 6) {
      for (let i = 0; i < arr.length; i++) out[i] = arr[i] / 32768;
    } else if (format === 2 || format === 7) {
      for (let i = 0; i < arr.length; i++) out[i] = arr[i] / 2147483648;
    } else {
      for (let i = 0; i < arr.length; i++) out[i] = (arr[i] - 128) / 128;
    }
    return out;
  }

  // Downmix planar Float32Array[] (WAV/FFmpeg order: FL, FR, FC, LFE, BL, BR, SL, SR) -> Stereo
  function downmixPlanarToStereo(chArrays, boostDialogue) {
    if (!chArrays || !chArrays.length) return null;
    const ch = chArrays.length;
    const n = chArrays[0].length;
    if (!n) return null;
    if (ch === 1) return [chArrays[0], chArrays[0]];
    if (ch === 2) return [chArrays[0], chArrays[1]];

    const fl = chArrays[0];
    const fr = chArrays[1];
    const fc = ch >= 3 ? chArrays[2] : null;
    const bl = ch >= 5 ? chArrays[4] : null;
    const br = ch >= 6 ? chArrays[5] : null;
    const sl = ch >= 8 ? chArrays[6] : null;
    const sr = ch >= 8 ? chArrays[7] : null;

    const L = new Float32Array(n);
    const R = new Float32Array(n);
    const cGain = boostDialogue ? 0.98 : 0.72;
    const sGain = 0.55;
    const norm = boostDialogue ? 0.75 : 0.80;

    for (let i = 0; i < n; i++) {
      let lv = fl[i];
      let rv = fr[i];
      if (fc) { lv += fc[i] * cGain; rv += fc[i] * cGain; }
      if (bl) lv += bl[i] * sGain;
      if (br) rv += br[i] * sGain;
      if (sl) lv += sl[i] * 0.4;
      if (sr) rv += sr[i] * 0.4;
      lv *= norm;
      rv *= norm;
      L[i] = lv > 1 ? 1 : (lv < -1 ? -1 : lv);
      R[i] = rv > 1 ? 1 : (rv < -1 ? -1 : rv);
    }
    return [L, R];
  }

  function extractLibavStereo(frame, boostDialogue) {
    const ch = Math.max(1, frame.channels || 2);
    const n = frame.nb_samples || 0;
    if (n <= 0 || !frame.data) return null;
    const fmt = frame.format;
    const planar = fmt >= 5;
    const arrs = [];
    if (planar) {
      for (let ci = 0; ci < ch; ci++) arrs.push(convertToFloat32(frame.data[ci], fmt));
    } else {
      const flat = convertToFloat32(frame.data, fmt);
      for (let ci = 0; ci < ch; ci++) {
        const out = new Float32Array(n);
        for (let i = 0; i < n; i++) out[i] = flat[i * ch + ci];
        arrs.push(out);
      }
    }
    return downmixPlanarToStereo(arrs, boostDialogue);
  }

  class WasmAudioEngine {
    constructor(videoEl, onStatus) {
      this.video = videoEl;
      this.onStatus = onStatus || (() => {});
      this.backend = ''; // 'eac3' | 'libav'
      this.codecName = '';
      this.eac3Dec = null;
      this.libav = null;
      this.libavDec = null;

      this.audioCtx = null;
      this.gainNode = null;
      this.activeNodes = new Set();
      this.pendingPackets = []; // Raw compressed packets (tiny: ~2.5 KB each), NEVER front-truncated!
      this.decodedQueue = [];   // Decoded stereo AudioBuffers (JIT window ~2.5s ahead of video)
      this.libavBusy = false;
      this.destroyed = false;
      this.ready = false;
      this.nextScheduleCtxTime = 0;
      this.nextScheduleVideoPts = -1;
      this.syncTimer = null;
      this.dialogueBoost = false;
      this.gen = 0;
      this._suspendedNotified = false;

      this._onPlay = () => this._handlePlay();
      this._onPause = () => this._stopScheduledNodes();
      this._onVolume = () => this._applyVolume();
      this._onRate = () => this._resync();
      this._bindVideo();
    }

    _bindVideo() {
      if (!this.video) return;
      this.video.addEventListener('play', this._onPlay);
      this.video.addEventListener('playing', this._onPlay);
      this.video.addEventListener('pause', this._onPause);
      this.video.addEventListener('waiting', this._onPause);
      this.video.addEventListener('volumechange', this._onVolume);
      this.video.addEventListener('ratechange', this._onRate);
    }

    async init(codecName) {
      this.gen++;
      const myGen = this.gen;
      this.codecName = codecName;
      this.ready = false;
      this.flush();
      this._freeDecoders();

      let ffName = (codecName || 'eac3').toLowerCase();
      if (ffName === 'ec-3' || ffName === 'ec3') ffName = 'eac3';
      if (ffName === 'ac-3') ffName = 'ac3';

      this.onStatus('Loading WASM ' + ffName.toUpperCase() + ' audio decoder...');

      if (ffName === 'ac3' || ffName === 'eac3') {
        const mod = await loadEac3Module();
        if (this.destroyed || myGen !== this.gen) return;
        this.eac3Dec = await mod.decoder();
        if (this.destroyed || myGen !== this.gen) { this._freeDecoders(); return; }
        this.backend = 'eac3';
      } else {
        const LibAVGlobal = await ensureLibAVScript();
        if (this.destroyed || myGen !== this.gen) return;
        if (!this.libav) {
          this.libav = await LibAVGlobal.LibAV({ base: LIBAV_BASE, nothreads: true });
        }
        if (this.destroyed || myGen !== this.gen) return;
        this.libavDec = await this.libav.ff_init_decoder(ffName);
        if (this.destroyed || myGen !== this.gen) return;
        this.backend = 'libav';
      }

      this.audioCtx = unlockAudioContext();
      if (!this.audioCtx) {
        const AudioCtx = global.AudioContext || global.webkitAudioContext;
        this.audioCtx = new AudioCtx();
      }
      if (!this.gainNode) {
        this.gainNode = this.audioCtx.createGain();
        this.gainNode.connect(this.audioCtx.destination);
      }
      this._applyVolume();
      this.ready = true;
      this._suspendedNotified = false;
      this.onStatus('WASM Audio Active (' + ffName.toUpperCase() + ')');

      if (!this.syncTimer) {
        this.syncTimer = setInterval(() => this._tick(), 40);
      }
      this._tick();
    }

    setDialogueBoost(enabled) {
      this.dialogueBoost = !!enabled;
    }

    // Used by player.js to check if fast in-buffer seek has matching WASM audio packets
    hasPacketsNear(targetSec) {
      const checkRange = (arr) => {
        if (!arr.length) return false;
        return arr[0].ptsSec <= targetSec + 0.5 && arr[arr.length - 1].ptsSec >= targetSec - 0.5;
      };
      return checkRange(this.decodedQueue) || checkRange(this.pendingPackets);
    }

    bufferedAheadSec() {
      const now = this.video ? (this.video.currentTime || 0) : 0;
      let maxPts = now;
      if (this.decodedQueue.length) {
        const d = this.decodedQueue[this.decodedQueue.length - 1];
        maxPts = Math.max(maxPts, d.ptsSec + d.duration);
      }
      if (this.pendingPackets.length) {
        const p = this.pendingPackets[this.pendingPackets.length - 1];
        maxPts = Math.max(maxPts, p.ptsSec + (p.durSec || 0.032));
      }
      return Math.max(0, maxPts - now);
    }

    _applyVolume() {
      if (!this.gainNode || !this.video || !this.audioCtx) return;
      const vol = this.video.muted ? 0 : Math.max(0, Math.min(1, this.video.volume));
      try {
        this.gainNode.gain.setTargetAtTime(vol, this.audioCtx.currentTime, 0.015);
      } catch (_) {
        this.gainNode.gain.value = vol;
      }
    }

    _handlePlay() {
      if (this.audioCtx && this.audioCtx.state === 'suspended') {
        this.audioCtx.resume().catch(() => {});
      }
      this._tick();
    }

    _resync() {
      this._stopScheduledNodes();
      this._tick();
    }

    flush() {
      this._stopScheduledNodes();
      this.pendingPackets = [];
      this.decodedQueue = [];
      if (this.eac3Dec) {
        try { this.eac3Dec.flush(); } catch (_) {}
      }
    }

    _stopScheduledNodes() {
      for (const node of this.activeNodes) {
        try { node.stop(); node.disconnect(); } catch (_) {}
      }
      this.activeNodes.clear();
      this.nextScheduleCtxTime = 0;
      this.nextScheduleVideoPts = -1;
    }

    pushPackets(packets) {
      if (this.destroyed || !packets || !packets.length) return;
      for (let i = 0; i < packets.length; i++) {
        this.pendingPackets.push(packets[i]);
      }
      // Trim ONLY stale packets already played behind video.currentTime (NEVER drop upcoming audio!)
      const now = this.video ? (this.video.currentTime || 0) : 0;
      while (this.pendingPackets.length > 100 && this.pendingPackets[0].ptsSec < now - 2.0) {
        this.pendingPackets.shift();
      }
    }

    // Just-In-Time decode: decode ONLY up to video.currentTime + 2.5s so mobile RAM stays tiny and nothing ever drops!
    _jitDecodeEac3(horizonSec) {
      if (!this.eac3Dec || !this.audioCtx || !this.pendingPackets.length) return;
      const nowVideo = this.video ? (this.video.currentTime || 0) : 0;

      // Skip already-passed raw packets before wasting WASM CPU decoding them
      while (this.pendingPackets.length && (this.pendingPackets[0].ptsSec + (this.pendingPackets[0].durSec || 0.032)) < nowVideo - 0.35) {
        this.pendingPackets.shift();
      }

      // Decode in small 4-packet (~128ms) combined AudioBuffers for ultra-smooth mobile WebAudio playback
      let decodedThisTick = 0;
      while (this.pendingPackets.length && this.pendingPackets[0].ptsSec <= horizonSec && decodedThisTick < 16) {
        const groupL = [];
        const groupR = [];
        let groupSamples = 0;
        let groupSr = 0;
        let groupStartPts = this.pendingPackets[0].ptsSec;

        for (let g = 0; g < 4 && this.pendingPackets.length && this.pendingPackets[0].ptsSec <= horizonSec; g++) {
          const pkt = this.pendingPackets.shift();
          decodedThisTick++;
          const res = this.eac3Dec.decode(pkt.data);
          if (!res || !res.channelData || !res.channelData.length || !res.sampleRate) continue;
          const stereo = downmixPlanarToStereo(res.channelData, this.dialogueBoost);
          if (!stereo) continue;
          if (!groupSr) {
            groupSr = res.sampleRate;
            groupStartPts = pkt.ptsSec;
          }
          if (res.sampleRate !== groupSr) {
            // Flush current group before sample-rate change
            this._pushStereoBuffer(groupStartPts, groupSr, groupL, groupR, groupSamples);
            groupL.length = 0; groupR.length = 0; groupSamples = 0;
            groupSr = res.sampleRate;
            groupStartPts = pkt.ptsSec;
          }
          groupL.push(stereo[0]);
          groupR.push(stereo[1]);
          groupSamples += stereo[0].length;
        }

        if (groupSamples > 0 && groupSr > 0) {
          this._pushStereoBuffer(groupStartPts, groupSr, groupL, groupR, groupSamples);
        }
      }
    }

    _pushStereoBuffer(ptsSec, sr, chunksL, chunksR, totalSamples) {
      const ab = this.audioCtx.createBuffer(2, totalSamples, sr);
      if (chunksL.length === 1) {
        ab.copyToChannel(chunksL[0], 0);
        ab.copyToChannel(chunksR[0], 1);
      } else {
        const outL = new Float32Array(totalSamples);
        const outR = new Float32Array(totalSamples);
        let off = 0;
        for (let i = 0; i < chunksL.length; i++) {
          outL.set(chunksL[i], off);
          outR.set(chunksR[i], off);
          off += chunksL[i].length;
        }
        ab.copyToChannel(outL, 0);
        ab.copyToChannel(outR, 1);
      }
      this.decodedQueue.push({ ptsSec, duration: ab.duration, buffer: ab });
    }

    async _jitDecodeLibav(horizonSec) {
      if (this.libavBusy || !this.libav || !this.libavDec || !this.pendingPackets.length) return;
      if (this.pendingPackets[0].ptsSec > horizonSec) return;
      this.libavBusy = true;
      const myGen = this.gen;
      try {
        const batch = [];
        while (batch.length < 12 && this.pendingPackets.length && this.pendingPackets[0].ptsSec <= horizonSec) {
          batch.push(this.pendingPackets.shift());
        }
        const inPkts = batch.map((p) => {
          const ptsMs = Math.round(p.ptsSec * 1000);
          return { data: p.data, pts: ptsMs, ptshi: 0, dts: ptsMs, dtshi: 0 };
        });
        const frames = await this.libav.ff_decode_multi(this.libavDec[1], this.libavDec[2], this.libavDec[3], inPkts, { ignoreErrors: true });
        if (this.destroyed || myGen !== this.gen || !frames || !this.audioCtx) return;
        for (let i = 0; i < frames.length; i++) {
          const fr = frames[i];
          const sr = fr.sample_rate || 48000;
          const stereo = extractLibavStereo(fr, this.dialogueBoost);
          if (!stereo) continue;
          const ab = this.audioCtx.createBuffer(2, fr.nb_samples, sr);
          ab.copyToChannel(stereo[0], 0);
          ab.copyToChannel(stereo[1], 1);
          let ptsSec = (fr.pts || 0) / 1000;
          if (ptsSec <= 0 && batch[0]) ptsSec = batch[0].ptsSec;
          this.decodedQueue.push({ ptsSec, duration: ab.duration, buffer: ab });
        }
      } catch (err) {
        console.warn('[Tektifin WASM LibAV]', err);
      } finally {
        this.libavBusy = false;
      }
    }

    _tick() {
      if (this.destroyed || !this.ready || !this.audioCtx || !this.video) return;

      const nowVideo = this.video.currentTime || 0;
      const rate = this.video.playbackRate || 1.0;
      const decodeHorizon = nowVideo + 2.5 * rate;

      // 1. Just-In-Time decode next ~2.5s window
      if (this.backend === 'eac3') {
        this._jitDecodeEac3(decodeHorizon);
      } else if (this.backend === 'libav') {
        this._jitDecodeLibav(decodeHorizon);
      }

      // 2. Schedule decoded AudioBuffers cleanly when video is playing
      if (this.video.paused || this.video.readyState < 2) return;

      if (this.audioCtx.state === 'suspended') {
        this.audioCtx.resume().catch(() => {});
        if (!this._suspendedNotified) {
          this._suspendedNotified = true;
          this.onStatus('Tap screen once to unlock audio');
        }
        return;
      }

      const nowCtx = this.audioCtx.currentTime;

      // Drop any decoded buffers already behind video playback head
      while (this.decodedQueue.length && (this.decodedQueue[0].ptsSec + this.decodedQueue[0].duration) < nowVideo - 0.12) {
        this.decodedQueue.shift();
      }

      // Detect significant A/V drift (e.g. after browser stall/backgrounding) and re-anchor cleanly
      if (this.nextScheduleCtxTime > nowCtx && this.nextScheduleVideoPts >= 0) {
        const expectedVideoNow = this.nextScheduleVideoPts - (this.nextScheduleCtxTime - nowCtx) * rate;
        if (Math.abs(expectedVideoNow - nowVideo) > 0.25) {
          this._stopScheduledNodes();
        }
      }

      // Keep 0.9s of audio scheduled ahead on the WebAudio hardware clock for zero stutter
      while (this.decodedQueue.length) {
        const item = this.decodedQueue[0];
        const deltaVideo = item.ptsSec - nowVideo;
        if (deltaVideo > 0.95 * rate) break;
        this.decodedQueue.shift();

        let startAt = nowCtx + (deltaVideo / rate);
        let offset = 0;

        // Sample-accurate contiguous chaining when consecutive buffers align within 75ms
        if (this.nextScheduleCtxTime > nowCtx && Math.abs(startAt - this.nextScheduleCtxTime) < 0.075) {
          startAt = this.nextScheduleCtxTime;
        } else if (startAt < nowCtx + 0.004) {
          offset = (nowCtx + 0.008 - startAt) * rate;
          startAt = nowCtx + 0.008;
          if (offset >= item.duration - 0.008) continue;
        }

        const src = this.audioCtx.createBufferSource();
        src.buffer = item.buffer;
        src.playbackRate.value = rate;
        src.connect(this.gainNode);
        this.activeNodes.add(src);
        src.onended = () => {
          this.activeNodes.delete(src);
          try { src.disconnect(); } catch (_) {}
        };
        try {
          src.start(startAt, offset);
          this.nextScheduleCtxTime = startAt + ((item.duration - offset) / rate);
          this.nextScheduleVideoPts = item.ptsSec + item.duration;
        } catch (_) {
          this.activeNodes.delete(src);
        }
      }
    }

    _freeDecoders() {
      if (this.eac3Dec) {
        try { this.eac3Dec.free(); } catch (_) {}
        this.eac3Dec = null;
      }
      if (this.libav && this.libavDec) {
        try { this.libav.ff_free_decoder(this.libavDec[1], this.libavDec[2], this.libavDec[3]); } catch (_) {}
        this.libavDec = null;
      }
    }

    async destroy() {
      this.destroyed = true;
      this.gen++;
      if (this.syncTimer) { clearInterval(this.syncTimer); this.syncTimer = null; }
      this.flush();
      if (this.video) {
        this.video.removeEventListener('play', this._onPlay);
        this.video.removeEventListener('playing', this._onPlay);
        this.video.removeEventListener('pause', this._onPause);
        this.video.removeEventListener('waiting', this._onPause);
        this.video.removeEventListener('volumechange', this._onVolume);
        this.video.removeEventListener('ratechange', this._onRate);
      }
      this._freeDecoders();
      if (this.libav) {
        try { this.libav.terminate(); } catch (_) {}
        this.libav = null;
      }
      if (this.gainNode) {
        try { this.gainNode.disconnect(); } catch (_) {}
        this.gainNode = null;
      }
    }
  }

  WasmAudioEngine.unlockContext = unlockAudioContext;
  global.FinWasmAudio = WasmAudioEngine;
})(window);
