// Tektifin Unified Subtitle Engine — External VTT/SRT/ASS + Live Embedded MKV SRT/ASS + Self-Hosted JASSUB (libass WASM)
// - Zero bandwidth wasted: live MKV embedded subtitles stream out of the exact same byte chunks as video!
// - Lazy-loads self-hosted /wasm/jassub/ (non-threaded libass WASM, works on plain HTTP!) ONLY for styled .ass/.ssa tracks.
// - Instant cinema-styled overlay for SRT/VTT (and resilient fallback if libass cannot start).
(function (global) {
  'use strict';

  const JASSUB_SCRIPT = '/wasm/jassub/jassub.umd.js';
  const JASSUB_WORKER = '/wasm/jassub/jassub-worker.js';
  const JASSUB_WASM = '/wasm/jassub/jassub-worker.wasm';
  const JASSUB_MODERN = '/wasm/jassub/jassub-worker-modern.wasm';
  const JASSUB_FONT = '/wasm/jassub/default.woff2';

  let jassubScriptPromise = null;

  function loadJassubScript() {
    if (global.JASSUB) return Promise.resolve(global.JASSUB);
    if (jassubScriptPromise) return jassubScriptPromise;
    jassubScriptPromise = new Promise((resolve, reject) => {
      const s = document.createElement('script');
      s.src = JASSUB_SCRIPT;
      s.async = true;
      s.onload = () => global.JASSUB ? resolve(global.JASSUB) : reject(new Error('JASSUB global missing'));
      s.onerror = () => reject(new Error('Failed loading self-hosted JASSUB'));
      document.head.appendChild(s);
    });
    return jassubScriptPromise;
  }

  function parseTimestamp(str) {
    const clean = str.trim().replace(',', '.');
    const parts = clean.split(':');
    if (parts.length === 3) {
      return parseFloat(parts[0]) * 3600 + parseFloat(parts[1]) * 60 + parseFloat(parts[2]);
    }
    if (parts.length === 2) {
      return parseFloat(parts[0]) * 60 + parseFloat(parts[1]);
    }
    return parseFloat(clean) || 0;
  }

  function parseSrtOrVtt(text) {
    const cues = [];
    const norm = text.replace(/^\uFEFF/, '').replace(/\r\n/g, '\n').replace(/\r/g, '\n');
    const blocks = norm.split(/\n{2,}/);
    for (let i = 0; i < blocks.length; i++) {
      const lines = blocks[i].split('\n').map((l) => l.trimEnd()).filter((l) => l.length > 0);
      if (!lines.length) continue;
      let timeIdx = -1;
      for (let j = 0; j < Math.min(2, lines.length); j++) {
        if (lines[j].includes('-->')) { timeIdx = j; break; }
      }
      if (timeIdx < 0) continue;
      const parts = lines[timeIdx].split('-->');
      if (parts.length < 2) continue;
      const startSec = parseTimestamp(parts[0]);
      const endSec = parseTimestamp(parts[1].trim().split(/\s+/)[0]);
      const body = lines.slice(timeIdx + 1).join('\n');
      if (body) cues.push({ startSec, endSec, text: body, top: false });
    }
    return cues;
  }

  function parseAssFallbackCues(assContent) {
    const cues = [];
    const lines = assContent.replace(/\r\n/g, '\n').split('\n');
    for (let i = 0; i < lines.length; i++) {
      const l = lines[i];
      if (!l.startsWith('Dialogue:')) continue;
      const body = l.slice(9).trim();
      const parts = [];
      let cur = 0;
      for (let c = 0; c < 9; c++) {
        const comma = body.indexOf(',', cur);
        if (comma < 0) break;
        parts.push(body.slice(cur, comma));
        cur = comma + 1;
      }
      if (parts.length < 9) continue;
      const startSec = parseTimestamp(parts[1]);
      const endSec = parseTimestamp(parts[2]);
      const rawText = body.slice(cur);
      const top = /\\an[789]/.test(rawText);
      const clean = cleanAssText(rawText);
      if (clean) cues.push({ startSec, endSec, text: clean, top });
    }
    return cues;
  }

  function cleanAssText(raw) {
    return raw
      .replace(/\\N|\\n/g, '\n')
      .replace(/\\h/g, ' ')
      .replace(/\{[^}]*\}/g, '')
      .trim();
  }

  function escapeHtml(str) {
    return str
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;');
  }

  function formatCueHtml(raw) {
    // Strip ASS/SRT inline override tags (e.g. {\an8}, {\i1}) before escaping.
    const cleaned = String(raw || '').replace(/\{\\[^}]*\}/g, '');
    // Escape everything first for XSS safety, then selectively restore safe
    // subtitle formatting (<i>, <b>, <u>, and validated <font color="...">).
    let s = escapeHtml(cleaned);
    s = s
      .replace(/&lt;(\/?)(i|b|u)&gt;/gi, '<$1$2>')
      .replace(/&lt;font\b[^&]*?color\s*=\s*(?:&quot;|"|')?(#[0-9a-f]{3,6}|[a-z]{3,20})(?:&quot;|"|')?[^&]*?&gt;/gi, '<span style="color:$1">')
      .replace(/&lt;font\b[^&]*?&gt;/gi, '<span>')
      .replace(/&lt;\/font&gt;/gi, '</span>')
      .replace(/&lt;\/?(?:c(?:\.[^&]*)?|v(?:\s[^&]*)?|ruby|rt|lang(?:\s[^&]*)?)&gt;/gi, '')
      .replace(/\n/g, '<br>');
    return s;
  }

  class SubtitleEngine {
    constructor(videoEl, overlayEl, onEngineChange) {
      this.video = videoEl;
      this.overlay = overlayEl;
      this.onEngineChange = onEngineChange || (() => {});

      this.jassub = null;
      this.jassubReady = false;
      this.mode = 'off'; // 'off' | 'overlay' | 'jassub'
      this.activeTrack = null; // { source: 'external'|'embedded', mkvTrackNum, format, url, assHeader }
      this.offsetSec = 0;
      this.fontScale = 1.0;

      // Live embedded cue stores keyed by mkvTrackNum
      this.embeddedCues = new Map();     // mkvTrackNum -> Array<{startSec, endSec, text, top, assEvent}>
      this.embeddedDedup = new Map();    // mkvTrackNum -> Set<string>
      this.embeddedHeaders = new Map();  // mkvTrackNum -> string (ASS header)
      this.externalCues = [];

      this._rafId = null;
      this._lastRenderedKey = '';
      this._destroyed = false;
      this._startLoop();
    }

    _startLoop() {
      const tick = () => {
        if (this._destroyed) return;
        this._renderOverlayFrame();
        this._rafId = requestAnimationFrame(tick);
      };
      this._rafId = requestAnimationFrame(tick);
    }

    setOffset(sec) {
      this.offsetSec = sec || 0;
      if (this.jassub) {
        try { this.jassub.timeOffset = this.offsetSec; } catch (_) {}
      }
      this._lastRenderedKey = '';
    }

    setFontScale(scale) {
      this.fontScale = Math.max(0.6, Math.min(2.0, scale || 1.0));
      if (this.overlay) {
        this.overlay.style.setProperty('--sub-scale', String(this.fontScale));
      }
    }

    registerEmbeddedTracks(tracks) {
      this.embeddedCues.clear();
      this.embeddedDedup.clear();
      this.embeddedHeaders.clear();
      for (const t of tracks || []) {
        this.embeddedCues.set(t.mkvTrackNum, []);
        this.embeddedDedup.set(t.mkvTrackNum, new Set());
        if (t.assHeader) this.embeddedHeaders.set(t.mkvTrackNum, t.assHeader);
      }
    }

    ingestEmbeddedCues(cues) {
      if (!cues || !cues.length) return;
      for (let i = 0; i < cues.length; i++) {
        const c = cues[i];
        let arr = this.embeddedCues.get(c.trackNum);
        let dedup = this.embeddedDedup.get(c.trackNum);
        if (!arr) {
          arr = [];
          dedup = new Set();
          this.embeddedCues.set(c.trackNum, arr);
          this.embeddedDedup.set(c.trackNum, dedup);
        }
        const key = c.kind === 'ass'
          ? (c.readOrder + ':' + Math.round(c.startSec * 100) + ':' + c.text.slice(0, 32))
          : (Math.round(c.startSec * 100) + ':' + c.text.slice(0, 32));
        if (dedup.has(key)) continue;
        dedup.add(key);

        if (c.kind === 'ass') {
          const ev = {
            Start: Math.round(c.startSec * 1000),
            Duration: Math.max(100, Math.round((c.endSec - c.startSec) * 1000)),
            ReadOrder: c.readOrder || 0,
            Layer: c.layer || 0,
            Style: c.style || 'Default',
            Name: c.name || '',
            MarginL: c.marginL || 0,
            MarginR: c.marginR || 0,
            MarginV: c.marginV || 0,
            Effect: c.effect || '',
            Text: c.text || '',
          };
          arr.push({
            startSec: c.startSec,
            endSec: c.endSec,
            text: cleanAssText(c.text || ''),
            top: /\\an[789]/.test(c.text || ''),
            assEvent: ev,
          });
          // Live stream straight into active JASSUB libass WASM worker!
          if (this.mode === 'jassub' && this.jassub && this.jassubReady &&
              this.activeTrack && this.activeTrack.source === 'embedded' &&
              this.activeTrack.mkvTrackNum === c.trackNum) {
            try { this.jassub.createEvent(ev); } catch (_) {}
          }
        } else {
          arr.push({
            startSec: c.startSec,
            endSec: c.endSec,
            text: c.text || '',
            top: false,
            assEvent: null,
          });
        }
      }
    }

    async selectOff() {
      this.activeTrack = null;
      this.mode = 'off';
      this.externalCues = [];
      this._clearOverlay();
      this._destroyJassub();
      this.onEngineChange('off');
    }

    async selectExternal(url, codec) {
      this._destroyJassub();
      this._clearOverlay();
      const fmt = (codec || '').toLowerCase();
      const isAss = fmt === 'ass' || fmt === 'ssa' || /\.ass($|\?)/i.test(url) || /\.ssa($|\?)/i.test(url);
      this.activeTrack = { source: 'external', url, format: isAss ? 'ass' : 'text' };

      try {
        const resp = await fetch(url);
        if (!resp.ok) throw new Error('HTTP ' + resp.status);
        const text = await resp.text();
        if (this._destroyed || !this.activeTrack || this.activeTrack.url !== url) return;

        if (isAss) {
          const ok = await this._startJassub(text);
          if (ok) {
            this.mode = 'jassub';
            this.onEngineChange('libass-wasm');
            return;
          }
          // Fallback to crisp text overlay
          this.externalCues = parseAssFallbackCues(text);
        } else {
          this.externalCues = parseSrtOrVtt(text);
        }
        this.mode = 'overlay';
        this._lastRenderedKey = '';
        this.onEngineChange('overlay');
      } catch (err) {
        console.warn('[Tektifin Subtitles] Failed loading external track:', err);
        this.mode = 'off';
        this.onEngineChange('error');
      }
    }

    async selectEmbedded(mkvTrackNum, codecId) {
      this._destroyJassub();
      this._clearOverlay();
      const isAss = codecId === 'S_TEXT/ASS' || codecId === 'S_TEXT/SSA';
      const header = this.embeddedHeaders.get(mkvTrackNum) ||
        '[Script Info]\nScriptType: v4.00+\nPlayResX: 1920\nPlayResY: 1080\n\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\nStyle: Default,Liberation Sans,54,&H00FFFFFF,&H000000FF,&H00000000,&H64000000,0,0,0,0,100,100,0,0,1,2.4,1.2,2,40,40,36,1\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n';
      this.activeTrack = { source: 'embedded', mkvTrackNum, format: isAss ? 'ass' : 'text' };

      if (isAss) {
        const ok = await this._startJassub(header);
        if (ok && this.activeTrack && this.activeTrack.mkvTrackNum === mkvTrackNum) {
          this.mode = 'jassub';
          // Replay any already-ingested ASS events for this track
          const existing = this.embeddedCues.get(mkvTrackNum) || [];
          for (let i = 0; i < existing.length; i++) {
            if (existing[i].assEvent) {
              try { this.jassub.createEvent(existing[i].assEvent); } catch (_) {}
            }
          }
          this.onEngineChange('libass-wasm');
          return;
        }
      }

      this.mode = 'overlay';
      this._lastRenderedKey = '';
      this.onEngineChange('overlay');
    }

    async _startJassub(assHeaderOrFull) {
      try {
        const JASSUB = await loadJassubScript();
        if (this._destroyed) return false;
        this._destroyJassub();
        this.jassub = new JASSUB({
          video: this.video,
          subContent: assHeaderOrFull,
          workerUrl: JASSUB_WORKER,
          wasmUrl: JASSUB_WASM,
          modernWasmUrl: JASSUB_MODERN,
          fallbackFont: 'liberation sans',
          availableFonts: { 'liberation sans': JASSUB_FONT },
          fonts: [JASSUB_FONT],
          timeOffset: this.offsetSec,
          prescaleFactor: 1.0,
          offscreenRender: false, // Maximum cross-browser reliability on plain HTTP + mobile/Safari
        });
        await this.jassub.ready;
        this.jassubReady = true;
        return true;
      } catch (err) {
        console.warn('[Tektifin Subtitles] JASSUB libass unavailable, using styled overlay:', err);
        this._destroyJassub();
        return false;
      }
    }

    _destroyJassub() {
      this.jassubReady = false;
      if (this.jassub) {
        try { this.jassub.destroy(); } catch (_) {}
        this.jassub = null;
      }
    }

    _clearOverlay() {
      this._lastRenderedKey = '';
      if (this.overlay) this.overlay.innerHTML = '';
    }

    _renderOverlayFrame() {
      if (this.mode !== 'overlay' || !this.overlay || !this.video) return;
      const t = (this.video.currentTime || 0) - this.offsetSec;
      const cues = this.activeTrack && this.activeTrack.source === 'embedded'
        ? (this.embeddedCues.get(this.activeTrack.mkvTrackNum) || [])
        : this.externalCues;

      const bottomLines = [];
      const topLines = [];
      for (let i = 0; i < cues.length; i++) {
        const c = cues[i];
        if (t >= c.startSec && t <= c.endSec && c.text) {
          if (c.top) topLines.push(c.text);
          else bottomLines.push(c.text);
        }
      }

      const key = topLines.join('|') + '||' + bottomLines.join('|');
      if (key === this._lastRenderedKey) return;
      this._lastRenderedKey = key;

      if (!topLines.length && !bottomLines.length) {
        this.overlay.innerHTML = '';
        return;
      }
      let html = '';
      if (topLines.length) {
        html += '<div class="sub-box sub-top">' + topLines.map((l) => '<span>' + formatCueHtml(l) + '</span>').join('<br>') + '</div>';
      }
      if (bottomLines.length) {
        html += '<div class="sub-box sub-bottom">' + bottomLines.map((l) => '<span>' + formatCueHtml(l) + '</span>').join('<br>') + '</div>';
      }
      this.overlay.innerHTML = html;
    }

    destroy() {
      this._destroyed = true;
      if (this._rafId) cancelAnimationFrame(this._rafId);
      this._destroyJassub();
      this._clearOverlay();
    }
  }

  global.FinSubtitles = SubtitleEngine;
})(window);
