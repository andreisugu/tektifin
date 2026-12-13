// Tektifin v1.7.0 Cinema Zero-Server-CPU Video Player + Bespoke Icon System
// 4-Tier Adaptive Browser Playback Engine:
//   Tier 1: Direct <video> fast path (MP4/WebM/native fallback) via direct CORS stream
//   Tier 2: Pure-JS MKV -> fMP4 Live MSE Remuxer Worker (multi-audio, Cues seeking, live embedded subs)
//   Tier 3: Lazy Browser WASM JASSUB (libass anime ASS) + @audio/decode-eac3 (AC3/EAC3 audio-only + silent AAC keepalive)
//   Tier 4: 1-Click External Player launchers (VLC, IINA, mpv .m3u, Copy Direct URL, Offline Download)
(function (global) {
  'use strict';

  const TICKS_PER_SEC = 10000000;

  // Reads a preference flag, falling back to the pre-rename localStorage key so a
  // returning viewer keeps their Auto-Skip / Dialogue-Boost settings after the rename.
  function readFlag(primary, legacy) {
    const val = localStorage.getItem(primary);
    if (val !== null) return val;
    return localStorage.getItem(legacy);
  }

  // Bespoke faceted Tektifin obsidian-prism emblem (0 external requests)
  function brandMarkSvg(size) {
    const s = size || 30;
    return '<svg viewBox="0 0 64 64" width="' + s + '" height="' + s + '" fill="none" aria-hidden="true">' +
      '<defs><linearGradient id="tk-gold" x1="0" y1="0" x2="1" y2="1">' +
      '<stop offset="0%" stop-color="#f4c675"/><stop offset="100%" stop-color="#d48926"/></linearGradient></defs>' +
      '<polygon points="32,4 58,19 58,45 32,60 6,45 6,19" fill="#12151a" stroke="rgba(232,168,73,0.52)" stroke-width="2.2"/>' +
      '<polygon points="32,4 58,19 32,32 6,19" fill="rgba(255,255,255,0.045)"/>' +
      '<polygon points="25,20 46,32 25,44" fill="url(#tk-gold)"/>' +
      '</svg>';
  }

  // Crisp inline SVG icons (1.85px geometric stroke, 0 external requests)
  const SVG_PATHS = {
    play: '<polygon points="6.5 4 20 12 6.5 20 6.5 4" fill="currentColor" stroke="none"/>',
    pause: '<rect x="6" y="4" width="4" height="16" rx="1.2" fill="currentColor" stroke="none"/><rect x="14" y="4" width="4" height="16" rx="1.2" fill="currentColor" stroke="none"/>',
    rw10: '<path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><polyline points="3 3 3 8 8 8"/><text x="12" y="15.5" text-anchor="middle" font-size="8" font-weight="800" fill="currentColor" stroke="none" font-family="ui-monospace,monospace">10</text>',
    ff10: '<path d="M21 12a9 9 0 1 1-3-6.7L21 8"/><polyline points="21 3 21 8 16 8"/><text x="12" y="15.5" text-anchor="middle" font-size="8" font-weight="800" fill="currentColor" stroke="none" font-family="ui-monospace,monospace">10</text>',
    prevEp: '<polygon points="19 20 9 12 19 4 19 20" fill="currentColor" stroke="none"/><line x1="5" y1="5" x2="5" y2="19"/>',
    nextEp: '<polygon points="5 4 15 12 5 20 5 4" fill="currentColor" stroke="none"/><line x1="19" y1="5" x2="19" y2="19"/>',
    volHigh: '<polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.5 8.5a5 5 0 0 1 0 7"/><path d="M19 5a9.5 9.5 0 0 1 0 14"/>',
    volLow: '<polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.5 8.5a5 5 0 0 1 0 7"/>',
    volMute: '<polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><line x1="22" y1="9" x2="16" y2="15"/><line x1="16" y1="9" x2="22" y2="15"/>',
    subs: '<rect x="2" y="5" width="20" height="14" rx="2.5"/><line x1="6" y1="13" x2="12" y2="13"/><line x1="15" y1="13" x2="18" y2="13"/><line x1="6" y1="16" x2="9" y2="16"/><line x1="12" y1="16" x2="18" y2="16"/>',
    audio: '<path d="M9 18V5l12-2v13"/><circle cx="6" cy="18" r="3"/><circle cx="18" cy="16" r="3"/>',
    chapters: '<line x1="8" y1="6" x2="21" y2="6"/><line x1="8" y1="12" x2="21" y2="12"/><line x1="8" y1="18" x2="21" y2="18"/><circle cx="4" cy="6" r="1.1" fill="currentColor"/><circle cx="4" cy="12" r="1.1" fill="currentColor"/><circle cx="4" cy="18" r="1.1" fill="currentColor"/>',
    settings: '<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.01a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.01a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.01a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/>',
    pip: '<rect x="2" y="4" width="20" height="16" rx="2.5"/><rect x="12" y="11" width="7" height="6" rx="1" fill="currentColor" stroke="none"/>',
    fullscreen: '<polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" y1="3" x2="14" y2="10"/><line x1="3" y1="21" x2="10" y2="14"/>',
    exitFs: '<polyline points="4 14 10 14 10 20"/><polyline points="20 10 14 10 14 4"/><line x1="14" y1="10" x2="21" y2="3"/><line x1="3" y1="21" x2="10" y2="14"/>',
    external: '<path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/><polyline points="15 3 21 3 21 9"/><line x1="10" y1="14" x2="21" y2="3"/>',
    info: '<circle cx="12" cy="12" r="10"/><line x1="12" y1="16" x2="12" y2="12"/><line x1="12" y1="8" x2="12.01" y2="8"/>',
    back: '<line x1="19" y1="12" x2="5" y2="12"/><polyline points="12 19 5 12 12 5"/>',
    search: '<circle cx="11" cy="11" r="7"/><line x1="21" y1="21" x2="16.65" y2="16.65"/>',
    home: '<path d="M3 10.5L12 3l9 7.5"/><path d="M5 9.5V20a1 1 0 0 0 1 1h4v-6h4v6h4a1 1 0 0 0 1-1V9.5"/>',
    library: '<rect x="3" y="4" width="7" height="7" rx="1.5"/><rect x="14" y="4" width="7" height="7" rx="1.5"/><rect x="3" y="14" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/>',
    heart: '<path d="M20.8 4.6a5.5 5.5 0 0 0-7.8 0L12 5.7l-1-1.1a5.5 5.5 0 0 0-7.8 7.8l1 1.1L12 21.3l7.8-7.8 1-1.1a5.5 5.5 0 0 0 0-7.8z"/>',
    heartFill: '<path d="M20.8 4.6a5.5 5.5 0 0 0-7.8 0L12 5.7l-1-1.1a5.5 5.5 0 0 0-7.8 7.8l1 1.1L12 21.3l7.8-7.8 1-1.1a5.5 5.5 0 0 0 0-7.8z" fill="currentColor"/>',
    check: '<polyline points="20 6 9 17 4 12"/>',
    plus: '<line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/>',
    more: '<circle cx="5" cy="12" r="1.5" fill="currentColor"/><circle cx="12" cy="12" r="1.5" fill="currentColor"/><circle cx="19" cy="12" r="1.5" fill="currentColor"/>',
    menu: '<line x1="4" y1="7" x2="20" y2="7"/><line x1="4" y1="12" x2="20" y2="12"/><line x1="4" y1="17" x2="20" y2="17"/>',
    tv: '<rect x="2" y="6" width="20" height="13" rx="2"/><polyline points="8 2 12 6 16 2"/>',
    shield: '<path d="M12 2l7 4v6c0 5-3.5 9-7 10-3.5-1-7-5-7-10V6l7-4z"/>',
    close: '<line x1="18" y1="6" x2="6" y2="18"/><line x1="6" y1="6" x2="18" y2="18"/>',
    chevL: '<polyline points="15 18 9 12 15 6"/>',
    chevR: '<polyline points="9 18 15 12 9 6"/>',
    chevD: '<polyline points="6 9 12 15 18 9"/>',
    filter: '<polygon points="22 3 2 3 10 12.5 10 19 14 21 14 12.5 22 3"/>',
    eye: '<path d="M1 12s4-7 11-7 11 7 11 7-4 7-11 7S1 12 1 12z"/><circle cx="12" cy="12" r="3"/>',
    eyeOff: '<path d="M17.94 17.94A10.9 10.9 0 0 1 12 19c-7 0-11-7-11-7a21.8 21.8 0 0 1 5.06-5.94"/><path d="M9.9 4.24A10.9 10.9 0 0 1 12 4c7 0 11 7 11 7a21.8 21.8 0 0 1-2.16 3.19"/><line x1="1" y1="1" x2="23" y2="23"/>',
    calendar: '<rect x="3" y="4" width="18" height="18" rx="2"/><line x1="16" y1="2" x2="16" y2="6"/><line x1="8" y1="2" x2="8" y2="6"/><line x1="3" y1="10" x2="21" y2="10"/>',
    folder: '<path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/>',
    refresh: '<polyline points="23 4 23 10 17 10"/><path d="M20.49 15a9 9 0 1 1-2.12-9.36L23 10"/>',
    shuffle: '<polyline points="16 3 21 3 21 8"/><line x1="4" y1="20" x2="21" y2="3"/><polyline points="21 16 21 21 16 21"/><line x1="15" y1="15" x2="21" y2="21"/><line x1="4" y1="4" x2="9" y2="9"/>',
    spark: '<path d="M12 2l2.4 7.2L22 12l-7.6 2.8L12 22l-2.4-7.2L2 12l7.6-2.8z"/>',
    trash: '<polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/>',
    film: '<rect x="2" y="4" width="20" height="16" rx="2"/><line x1="7" y1="4" x2="7" y2="20"/><line x1="17" y1="4" x2="17" y2="20"/><line x1="2" y1="12" x2="22" y2="12"/>',
    edit: '<path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/><path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/>',
    arrowUp: '<polyline points="18 15 12 9 6 15"/>',
    arrowDown: '<polyline points="6 9 12 15 18 9"/>',
  };

  function svgIcon(name, cls) {
    const p = SVG_PATHS[name] || '';
    return '<svg class="ico' + (cls ? ' ' + cls : '') + '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">' + p + '</svg>';
  }
  global.FinIcons = { svg: svgIcon, brand: brandMarkSvg };

  function fmtTime(sec) {
    if (!isFinite(sec) || sec < 0) sec = 0;
    const s = Math.floor(sec);
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const r = s % 60;
    if (h > 0) return h + ':' + String(m).padStart(2, '0') + ':' + String(r).padStart(2, '0');
    return m + ':' + String(r).padStart(2, '0');
  }

  function esc(str) {
    return String(str || '').replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
    }[c]));
  }

  function detectMseSupport() {
    const hasMSE = typeof global.MediaSource !== 'undefined' && typeof global.MediaSource.isTypeSupported === 'function';
    if (!hasMSE) return { hasMSE: false, video: {}, audio: {} };
    const ok = (m) => { try { return global.MediaSource.isTypeSupported(m); } catch (_) { return false; } };
    return {
      hasMSE: true,
      video: {
        avc: ok('video/mp4; codecs="avc1.640028"'),
        hvc1: ok('video/mp4; codecs="hvc1.1.6.L120.90"'),
        hev1: ok('video/mp4; codecs="hev1.1.6.L120.90"'),
        av1: ok('video/mp4; codecs="av01.0.08M.08"'),
      },
      audio: {
        aac: ok('audio/mp4; codecs="mp4a.40.2"'),
        opus: ok('audio/mp4; codecs="opus"'),
        ac3: ok('audio/mp4; codecs="ac-3"'),
        eac3: ok('audio/mp4; codecs="ec-3"'),
        flac: ok('audio/mp4; codecs="flac"'),
      },
    };
  }

  class FinPlayer {
    constructor(api, onClose, onNavigateEpisode) {
      this.api = api;
      this.onClose = onClose || (() => {});
      this.onNavigateEpisode = onNavigateEpisode || null;

      this.root = null;
      this.video = null;
      this.subOverlay = null;
      this.subEngine = null;
      this.wasmAudio = null;

      this.item = null;
      this.mediaSource = null;
      this.directInfo = null;
      this.segments = [];
      this.chapters = [];
      this.nextEpisode = null;
      this.prevEpisode = null;

      this.engineMode = 'auto';
      this.activeEngine = '';
      this.streamRoute = '';
      this.audioMode = 'native';
      this.audioWasmCodec = '';
      this.subRendererMode = 'off';
      this.videoCodecLabel = '';
      this.durationSec = 0;

      // MSE state
      this.worker = null;
      this.ms = null;
      this.msUrl = null;
      this.videoSB = null;
      this.audioSB = null;
      this.videoQueue = [];
      this.audioQueue = [];
      this.videoInitCache = null;
      this.audioInitCache = null;
      this.workerReady = false;
      this.mkvAudioTracks = [];
      this.mkvSubTracks = [];
      this.activeMkvAudioNum = -1;
      this.activeJellyfinAudioIdx = null;
      this.activeJellyfinSubIdx = -1;
      this.seeking = false;
      this.pendingStartSec = 0;
      this.startAnchored = false;
      this.workerPaused = false;
      this.eosReceived = false;

      // UI state
      this.hudTimer = null;
      this.progressTimer = null;
      this.bufferTimer = null;
      this.upNextDismissed = false;
      this.showRemaining = false;
      this.autoSkipIntro = readFlag('tektifin_autoskip', 'finlite_autoskip') === '1';
      this.dialogueBoost = readFlag('tektifin_dialogboost', 'finlite_dialogboost') === '1';
      this.showStats = false;
      this.openPopover = null;
      this.lastSkippedSegId = '';
      this.playSessionId = '';
      this.closed = false;
      this.wakeLock = null;
      this._trickSpec = null;
      this._trickLoaded = new Set();
      this._trickPending = new Set();
      this._trickFailed = new Set();

      this._onKeyDown = (e) => this._handleKey(e);
      this._onUnload = () => this._reportStoppedBeacon();
      this._onVisibility = () => {
        if (!this.closed && document.visibilityState === 'visible' && this.video && !this.video.paused) {
          this._acquireWakeLock();
        }
      };
    }

    async open(itemOrId, opts = {}) {
      this.closed = false;
      const openSeq = (this._openSeq = (this._openSeq || 0) + 1);
      if (this.progressTimer) { clearInterval(this.progressTimer); this.progressTimer = null; }
      if (this.bufferTimer) { clearInterval(this.bufferTimer); this.bufferTimer = null; }
      if (this.subEngine) { this.subEngine.destroy(); this.subEngine = null; }
      // Synchronously unlock WebAudio inside user gesture (Firefox Mobile & iOS Safari)
      if (global.FinWasmAudio && typeof global.FinWasmAudio.unlockContext === 'function') {
        global.FinWasmAudio.unlockContext();
      }
      this._mountDOM();
      this._showLoading('Preparing stream...');
      document.addEventListener('keydown', this._onKeyDown);
      document.addEventListener('visibilitychange', this._onVisibility);
      window.addEventListener('beforeunload', this._onUnload);

      try {
        const itemId = typeof itemOrId === 'string' ? itemOrId : itemOrId.Id;
        const [item, pbInfo, directInfo, segResp] = await Promise.all([
          this.api.getItem(itemId),
          this.api.playbackInfo(itemId),
          this.api.directUrl(itemId, opts.mediaSourceId),
          this.api.mediaSegments(itemId).catch(() => ({ Items: [] })),
        ]);
        if (this.closed || openSeq !== this._openSeq) return;

        this.item = item;
        this.playSessionId = pbInfo.PlaySessionId || '';
        const sources = pbInfo.MediaSources || item.MediaSources || [];
        this.mediaSource = (opts.mediaSourceId && sources.find((s) => s.Id === opts.mediaSourceId)) || sources[0] || null;
        this.directInfo = directInfo;
        this.segments = (segResp && segResp.Items) || [];
        this.chapters = (item && item.Chapters) || [];
        this.durationSec = item.RunTimeTicks ? item.RunTimeTicks / TICKS_PER_SEC : 0;
        this._trickLoaded = new Set();
        this._trickPending = new Set();
        this._trickFailed = new Set();
        this._trickSpec = this._resolveTrickplay();

        this.pendingStartSec = typeof opts.startSec === 'number'
          ? opts.startSec
          : (!opts.fromStart && item.UserData && item.UserData.PlaybackPositionTicks > 5 * TICKS_PER_SEC
              ? Math.max(0, (item.UserData.PlaybackPositionTicks / TICKS_PER_SEC) - 2)
              : 0);

        this._updateHeaderTitle();
        this._updateMediaSession();
        this._renderChaptersOnBar();
        this._loadAdjacentEpisodes();

        const streams = (this.mediaSource && this.mediaSource.MediaStreams) || item.MediaStreams || [];
        const vStream = streams.find((s) => s.Type === 'Video');
        this.videoCodecLabel = vStream ? [vStream.Codec?.toUpperCase(), vStream.Height ? vStream.Height + 'p' : '', vStream.VideoRangeType || ''].filter(Boolean).join(' · ') : '';

        this.activeJellyfinAudioIdx = this.mediaSource && this.mediaSource.DefaultAudioStreamIndex != null
          ? this.mediaSource.DefaultAudioStreamIndex
          : null;
        this.activeJellyfinSubIdx = this.mediaSource && this.mediaSource.DefaultSubtitleStreamIndex != null
          ? this.mediaSource.DefaultSubtitleStreamIndex
          : -1;

        this.subEngine = new global.FinSubtitles(this.video, this.subOverlay, (mode) => {
          this.subRendererMode = mode;
          this._updateStatsHud();
        });

        await this._startPlaybackEngine(opts.forceEngine || 'auto', this.pendingStartSec);
        if (this.closed || openSeq !== this._openSeq) return;

        this._reportProgress(false);
        this.progressTimer = setInterval(() => this._reportProgress(false), 10000);
        this.bufferTimer = setInterval(() => this._monitorBufferAndSegments(), 400);
      } catch (err) {
        if (!this.closed && openSeq === this._openSeq) {
          this._showError('Playback Error', (err && err.message) || String(err));
        }
      }
    }

    async _loadAdjacentEpisodes() {
      this.nextEpisode = null;
      this.prevEpisode = null;
      if (!this.item || this.item.Type !== 'Episode' || !this.item.SeriesId) return;
      try {
        const res = await this.api.getEpisodes(this.item.SeriesId, { adjacentTo: this.item.Id });
        const list = (res && res.Items) || [];
        const idx = list.findIndex((e) => e.Id === this.item.Id);
        if (idx > 0) this.prevEpisode = list[idx - 1];
        if (idx >= 0 && idx + 1 < list.length) this.nextEpisode = list[idx + 1];
        this._syncNavButtons();
        this._updateMediaSession();
      } catch (_) {}
    }

    _syncNavButtons() {
      const btnPrev = this.root && this.root.querySelector('#fp-prev-ep');
      const btnNext = this.root && this.root.querySelector('#fp-next-ep');
      const cPrev = this.root && this.root.querySelector('#fp-c-prev');
      const cNext = this.root && this.root.querySelector('#fp-c-next');
      if (btnPrev) btnPrev.style.display = this.prevEpisode ? '' : 'none';
      if (btnNext) btnNext.style.display = this.nextEpisode ? '' : 'none';
      if (cPrev) cPrev.style.display = this.prevEpisode ? '' : 'none';
      if (cNext) cNext.style.display = this.nextEpisode ? '' : 'none';
    }

    async _startPlaybackEngine(mode, startSec) {
      this._teardownEngine();
      this.engineMode = mode;
      this.startAnchored = false;
      this.eosReceived = false;
      this.pendingStartSec = startSec || 0;

      const container = (this.directInfo?.container || this.item?.Container || 'mkv').toLowerCase();
      const mse = detectMseSupport();
      const streams = (this.mediaSource && this.mediaSource.MediaStreams) || [];
      const audioStreams = streams.filter((s) => s.Type === 'Audio');
      const hasEmbeddedTextSubs = streams.some((s) => s.Type === 'Subtitle' && !s.IsExternal && s.IsTextSubtitleStream);

      const useMse = mode === 'mse' || (mode === 'auto' && mse.hasMSE && (container === 'mkv' || container === 'webm'));

      if (useMse) {
        await this._startMkvMse(startSec, mse, audioStreams, hasEmbeddedTextSubs);
      } else {
        await this._startDirectVideo(startSec);
      }
    }

    async _startDirectVideo(startSec) {
      this.activeEngine = 'Direct <video>';
      this.audioMode = 'native';
      this.streamRoute = this.directInfo.direct_url ? 'direct-signed' : 'server-proxy';
      this._showLoading('Connecting direct stream...');

      const url = this.directInfo.direct_url || this.directInfo.proxy_url;
      this.video.crossOrigin = 'anonymous';
      this.video.src = url;
      this.video.load();

      let fellBack = false;
      const cleanupDirectListeners = () => {
        if (this.video && this._directErrHandler) {
          this.video.removeEventListener('error', this._directErrHandler);
          this._directErrHandler = null;
        }
        if (this.video && this._directMetaHandler) {
          this.video.removeEventListener('loadedmetadata', this._directMetaHandler);
          this._directMetaHandler = null;
        }
      };
      const onErr = () => {
        if (this.closed || !this.video || !this.video.getAttribute('src')) return;
        if (!fellBack && this.directInfo.proxy_url && this.video.src !== new URL(this.directInfo.proxy_url, location.href).href) {
          fellBack = true;
          this.streamRoute = 'server-proxy';
          this.video.removeAttribute('crossorigin');
          this.video.src = this.directInfo.proxy_url;
          this.video.load();
          this._updateStatsHud();
          return;
        }
        cleanupDirectListeners();
        this._showError(
          'Browser could not decode this file directly',
          'Switch to the built-in MKV Remuxer or open instantly in mpv / VLC / IINA with zero transcoding.'
        );
      };
      const onMeta = () => {
        cleanupDirectListeners();
        if (this.closed) return;
        if (this.video.duration && isFinite(this.video.duration)) this.durationSec = this.video.duration;
        if (startSec > 0 && startSec < this.durationSec - 2) {
          this.video.currentTime = startSec;
        }
        this._hideLoading();
        this.video.play().catch(() => {});
        this._applyDefaultExternalSubtitle();
        this._updateStatsHud();
      };
      this._directErrHandler = onErr;
      this._directMetaHandler = onMeta;
      this.video.addEventListener('error', onErr);
      this.video.addEventListener('loadedmetadata', onMeta);
    }

    async _startMkvMse(startSec, mse, jfAudioStreams) {
      this.activeEngine = 'MKV -> fMP4 MSE';
      this._showLoading('Parsing Matroska headers & Cues...');

      let prefAudioIdx = -1;
      if (this.activeJellyfinAudioIdx != null) {
        prefAudioIdx = jfAudioStreams.findIndex((s) => s.Index === this.activeJellyfinAudioIdx);
      }
      const prefLang = this.api.user?.Configuration?.AudioLanguagePreference || '';

      this.ms = new global.MediaSource();
      this.msUrl = URL.createObjectURL(this.ms);
      this.video.removeAttribute('crossorigin');
      this.video.src = this.msUrl;

      await new Promise((resolve) => {
        if (this.ms.readyState === 'open') resolve();
        else this.ms.addEventListener('sourceopen', resolve, { once: true });
      });
      if (this.closed) return;

      this.worker = new Worker('/web/mkv-worker.js?v=1.7.0');
      this.worker.onmessage = (ev) => this._handleWorkerMessage(ev.data);
      this.worker.onerror = (ev) => {
        if (this.closed) return;
        this._showError('MKV Demuxer Error', ev.message || 'Worker failed');
      };

      this.worker.postMessage({
        cmd: 'start',
        directUrl: this.directInfo.direct_url || '',
        proxyUrl: this.directInfo.proxy_url || '',
        fileSize: this.directInfo.size_bytes || 0,
        startTimeSec: startSec || 0,
        preferredAudioIndex: prefAudioIdx,
        preferredAudioLang: prefLang,
        mseVideoSupport: mse.video,
        mseAudioSupport: mse.audio,
      });
    }

    async _handleWorkerMessage(msg) {
      if (this.closed || !msg) return;

      switch (msg.type) {
        case 'route':
          this.streamRoute = msg.route;
          this._updateStatsHud();
          break;

        case 'ready': {
          this.workerReady = true;
          this.streamRoute = msg.route || this.streamRoute;
          if (msg.durationSec > 0) {
            this.durationSec = msg.durationSec;
            try { if (this.ms && this.ms.readyState === 'open') this.ms.duration = msg.durationSec; } catch (_) {}
          }
          this.mkvAudioTracks = msg.audioTracks || [];
          this.mkvSubTracks = msg.subtitleTracks || [];
          this.activeMkvAudioNum = msg.activeAudioTrackNum;
          this.audioMode = msg.audioMode;
          this.audioWasmCodec = msg.audioWasmCodec || '';

          if (this.subEngine) {
            this.subEngine.registerEmbeddedTracks(this.mkvSubTracks);
          }

          if (!global.MediaSource.isTypeSupported(msg.videoMime)) {
            this._toast('Browser MSE declined ' + msg.videoMime + ' — trying Direct fallback');
            await this._startDirectVideo(this.pendingStartSec);
            return;
          }

          try {
            this.videoSB = this.ms.addSourceBuffer(msg.videoMime);
            this.videoSB.mode = 'segments';
            this.videoSB.addEventListener('updateend', () => this._drainSB('video'));
            this.videoSB.addEventListener('error', (e) => console.warn('[Tektifin MSE videoSB error]', e));

            if (msg.audioMode === 'mse' && msg.audioMime && global.MediaSource.isTypeSupported(msg.audioMime)) {
              this.audioSB = this.ms.addSourceBuffer(msg.audioMime);
              this.audioSB.mode = 'segments';
              this.audioSB.addEventListener('updateend', () => this._drainSB('audio'));
              this.audioSB.addEventListener('error', (e) => console.warn('[Tektifin MSE audioSB error]', e));
            } else if (msg.audioMode === 'wasm' && msg.audioWasmCodec) {
              // Companion whisper-silent AAC MSE track holds native mobile screen wake-lock
              if (msg.keepaliveAudioMime && global.MediaSource.isTypeSupported(msg.keepaliveAudioMime)) {
                this.audioSB = this.ms.addSourceBuffer(msg.keepaliveAudioMime);
                this.audioSB.mode = 'segments';
                this.audioSB.addEventListener('updateend', () => this._drainSB('audio'));
                this.audioSB.addEventListener('error', (e) => console.warn('[Tektifin MSE keepaliveSB error]', e));
              }
              await this._startWasmAudio(msg.audioWasmCodec);
            }
          } catch (err) {
            this._showError('MSE Buffer Init Failed', err.message || String(err));
            return;
          }

          this._autoSelectInitialSubtitle();
          this._updateStatsHud();
          break;
        }

        case 'init': {
          if (msg.media === 'video') {
            this.videoInitCache = msg.data;
            this._enqueueSB('video', msg.data);
          } else if (msg.media === 'audio') {
            this.audioInitCache = msg.data;
            this._enqueueSB('audio', msg.data);
          }
          break;
        }

        case 'segment': {
          if (msg.media === 'video') {
            this._enqueueSB('video', msg.data);
          } else if (msg.media === 'audio') {
            this._enqueueSB('audio', msg.data);
          }
          break;
        }

        case 'wasmAudio': {
          if (this.wasmAudio && msg.packets) {
            this.wasmAudio.pushPackets(msg.packets);
          }
          break;
        }

        case 'subtitles': {
          if (this.subEngine && msg.cues) {
            this.subEngine.ingestEmbeddedCues(msg.cues);
          }
          break;
        }

        case 'audioSwitched': {
          this.activeMkvAudioNum = msg.activeAudioTrackNum;
          this.audioMode = msg.audioMode;
          this.audioWasmCodec = msg.audioWasmCodec || '';
          if (msg.audioMode === 'wasm' && msg.audioWasmCodec) {
            if (msg.keepaliveAudioMime && global.MediaSource.isTypeSupported(msg.keepaliveAudioMime)) {
              if (this.audioSB) {
                try {
                  if (typeof this.audioSB.changeType === 'function') this.audioSB.changeType(msg.keepaliveAudioMime);
                  else {
                    this.ms.removeSourceBuffer(this.audioSB);
                    this.audioSB = this.ms.addSourceBuffer(msg.keepaliveAudioMime);
                    this.audioSB.mode = 'segments';
                    this.audioSB.addEventListener('updateend', () => this._drainSB('audio'));
                  }
                } catch (_) {}
              } else if (this.ms && this.ms.readyState === 'open') {
                this.audioSB = this.ms.addSourceBuffer(msg.keepaliveAudioMime);
                this.audioSB.mode = 'segments';
                this.audioSB.addEventListener('updateend', () => this._drainSB('audio'));
              }
            } else if (this.audioSB && this.ms && this.ms.readyState === 'open') {
              try { this.ms.removeSourceBuffer(this.audioSB); } catch (_) {}
              this.audioSB = null;
              this.audioQueue = [];
            }
            await this._startWasmAudio(msg.audioWasmCodec);
          } else if (msg.audioMode === 'mse' && msg.audioMime) {
            await this._stopWasmAudio();
            if (this.audioSB) {
              try {
                if (typeof this.audioSB.changeType === 'function') {
                  this.audioSB.changeType(msg.audioMime);
                } else {
                  this.ms.removeSourceBuffer(this.audioSB);
                  this.audioSB = this.ms.addSourceBuffer(msg.audioMime);
                  this.audioSB.mode = 'segments';
                  this.audioSB.addEventListener('updateend', () => this._drainSB('audio'));
                }
              } catch (_) {}
            } else if (this.ms && this.ms.readyState === 'open') {
              this.audioSB = this.ms.addSourceBuffer(msg.audioMime);
              this.audioSB.mode = 'segments';
              this.audioSB.addEventListener('updateend', () => this._drainSB('audio'));
            }
          }
          this._updateStatsHud();
          break;
        }

        case 'seeked': {
          this.seeking = false;
          this.startAnchored = false;
          this.eosReceived = false;
          this.pendingStartSec = msg.targetSec || 0;
          break;
        }

        case 'eos': {
          this.eosReceived = true;
          this._maybeEndOfStream();
          break;
        }

        case 'error': {
          if (this.engineMode === 'auto') {
            this._toast('MKV Remuxer fallback: ' + msg.message);
            await this._startDirectVideo(this.video.currentTime || this.pendingStartSec);
          } else {
            this._showError('MKV Stream Error', msg.message);
          }
          break;
        }
      }
    }

    async _startWasmAudio(codec) {
      if (!this.wasmAudio) {
        this.wasmAudio = new global.FinWasmAudio(this.video, (st) => {
          this._toast(st);
          this._updateStatsHud();
        });
      }
      this.wasmAudio.setDialogueBoost(this.dialogueBoost);
      try {
        await this.wasmAudio.init(codec);
      } catch (err) {
        this._toast('WASM Audio failed (' + codec + '): ' + err.message);
      }
    }

    async _stopWasmAudio() {
      if (this.wasmAudio) {
        await this.wasmAudio.destroy();
        this.wasmAudio = null;
      }
    }

    _enqueueSB(kind, bytes) {
      const q = kind === 'video' ? this.videoQueue : this.audioQueue;
      q.push(bytes);
      this._drainSB(kind);
    }

    _drainSB(kind) {
      const sb = kind === 'video' ? this.videoSB : this.audioSB;
      const q = kind === 'video' ? this.videoQueue : this.audioQueue;
      if (!sb || sb.updating || !q.length || !this.ms || this.ms.readyState !== 'open') {
        this._maybeEndOfStream();
        return;
      }
      const next = q.shift();
      try {
        sb.appendBuffer(next);
        if (kind === 'video') this._checkStartAnchor();
      } catch (err) {
        if (err && err.name === 'QuotaExceededError') {
          q.unshift(next);
          this._evictBuffer(sb);
        } else {
          console.warn('[Tektifin MSE append]', kind, err);
        }
      }
    }

    _evictBuffer(sb) {
      if (!sb || sb.updating || !sb.buffered || sb.buffered.length === 0) return;
      const start = sb.buffered.start(0);
      const cutTo = Math.max(start + 1, (this.video.currentTime || 0) - 20);
      if (cutTo > start + 2) {
        try { sb.remove(start, cutTo); } catch (_) {}
      }
    }

    _checkStartAnchor() {
      if (this.startAnchored || !this.videoSB || !this.videoSB.buffered || this.videoSB.buffered.length === 0) return;
      const rStart = this.videoSB.buffered.start(0);
      const rEnd = this.videoSB.buffered.end(0);
      if (rEnd - rStart < 0.25) return;

      this.startAnchored = true;
      const target = Math.max(rStart + 0.02, Math.min(rEnd - 0.1, this.pendingStartSec || rStart));
      if (Math.abs(this.video.currentTime - target) > 0.4) {
        this.video.currentTime = target;
      }
      this._hideLoading();
      this.video.play().catch(() => {});
    }

    _maybeEndOfStream() {
      if (!this.eosReceived || !this.ms || this.ms.readyState !== 'open') return;
      if ((this.videoSB && (this.videoSB.updating || this.videoQueue.length)) ||
          (this.audioSB && (this.audioSB.updating || this.audioQueue.length))) return;
      try { this.ms.endOfStream(); } catch (_) {}
    }

    seekTo(sec) {
      if (!isFinite(sec) || sec < 0) sec = 0;
      if (this.durationSec > 0) sec = Math.min(this.durationSec - 0.5, sec);

      if (this.activeEngine === 'Direct <video>' || !this.worker) {
        this.video.currentTime = sec;
        return;
      }

      const wasmCovers = !this.wasmAudio || (typeof this.wasmAudio.hasPacketsNear === 'function' && this.wasmAudio.hasPacketsNear(sec));
      if (wasmCovers && this.videoSB && this.videoSB.buffered) {
        for (let i = 0; i < this.videoSB.buffered.length; i++) {
          if (sec >= this.videoSB.buffered.start(i) && sec <= this.videoSB.buffered.end(i) - 0.5) {
            this.video.currentTime = sec;
            if (this.wasmAudio) this.wasmAudio._resync();
            return;
          }
        }
      }

      this.seeking = true;
      this.startAnchored = false;
      this.pendingStartSec = sec;
      this.videoQueue = [];
      this.audioQueue = [];
      if (this.wasmAudio) this.wasmAudio.flush();

      const clearSB = (sb) => {
        if (!sb) return;
        try {
          if (sb.updating) sb.abort();
          if (sb.buffered && sb.buffered.length) {
            sb.remove(0, Infinity);
          }
        } catch (_) {}
      };
      clearSB(this.videoSB);
      clearSB(this.audioSB);

      this._showLoading('Seeking to ' + fmtTime(sec) + '...');
      this.workerPaused = false;
      this.worker.postMessage({ cmd: 'seek', timeSec: sec });
    }

    _autoSelectInitialSubtitle() {
      if (!this.subEngine) return;
      const streams = (this.mediaSource && this.mediaSource.MediaStreams) || [];
      const subStreams = streams.filter((s) => s.Type === 'Subtitle');
      const wantIdx = this.activeJellyfinSubIdx;

      if (wantIdx >= 0) {
        const chosen = subStreams.find((s) => s.Index === wantIdx);
        if (chosen) {
          if (chosen.IsExternal && chosen.DeliveryUrl) {
            this.subEngine.selectExternal(this.api.authedUrl(chosen.DeliveryUrl), chosen.Codec);
            return;
          }
          const embList = subStreams.filter((s) => !s.IsExternal);
          const embOrd = embList.findIndex((s) => s.Index === chosen.Index);
          if (embOrd >= 0 && this.mkvSubTracks[embOrd]) {
            const mt = this.mkvSubTracks[embOrd];
            this.subEngine.selectEmbedded(mt.mkvTrackNum, mt.codecId);
            return;
          }
        }
      }
      const subMode = this.api.user?.Configuration?.SubtitleMode || 'Default';
      if (subMode === 'None') return;
      const prefLang = (this.api.user?.Configuration?.SubtitleLanguagePreference || 'eng').toLowerCase().slice(0, 2);
      const extMatch = subStreams.find((s) => s.IsExternal && s.DeliveryUrl && (s.Language || '').toLowerCase().startsWith(prefLang));
      if (extMatch) {
        this.activeJellyfinSubIdx = extMatch.Index;
        this.subEngine.selectExternal(this.api.authedUrl(extMatch.DeliveryUrl), extMatch.Codec);
        return;
      }
      const mkvTextSubs = this.mkvSubTracks.filter((s) => s.codecId === 'S_TEXT/UTF8' || s.codecId === 'S_TEXT/ASS' || s.codecId === 'S_TEXT/SSA');
      const mkvMatch = mkvTextSubs.find((s) => (s.language || '').toLowerCase().startsWith(prefLang)) ||
                       mkvTextSubs.find((s) => s.isDefault) ||
                       mkvTextSubs[0];
      if (mkvMatch) {
        this.subEngine.selectEmbedded(mkvMatch.mkvTrackNum, mkvMatch.codecId);
      }
    }

    _applyDefaultExternalSubtitle() {
      if (!this.subEngine) return;
      const streams = (this.mediaSource && this.mediaSource.MediaStreams) || [];
      const extSubs = streams.filter((s) => s.Type === 'Subtitle' && s.IsExternal && s.DeliveryUrl);
      if (!extSubs.length) return;
      const chosen = extSubs.find((s) => s.Index === this.activeJellyfinSubIdx) || extSubs[0];
      if (chosen) {
        this.activeJellyfinSubIdx = chosen.Index;
        this.subEngine.selectExternal(this.api.authedUrl(chosen.DeliveryUrl), chosen.Codec);
      }
    }

    _monitorBufferAndSegments() {
      if (this.closed || !this.video) return;
      const t = this.video.currentTime || 0;
      const dur = this.durationSec || this.video.duration || 0;

      // 1. Flow-control MSE worker buffer
      if (this.worker && this.workerReady && this.videoSB && this.videoSB.buffered) {
        let ahead = 0;
        for (let i = 0; i < this.videoSB.buffered.length; i++) {
          const s = this.videoSB.buffered.start(i);
          const e = this.videoSB.buffered.end(i);
          if (t >= s - 1 && t <= e + 0.5) {
            ahead = Math.max(0, e - t);
            break;
          }
        }
        const wasmAhead = this.wasmAudio && typeof this.wasmAudio.bufferedAheadSec === 'function'
          ? this.wasmAudio.bufferedAheadSec()
          : ahead;
        const effectiveAhead = this.wasmAudio ? Math.min(ahead, wasmAhead) : ahead;
        const maxAhead = this.wasmAudio ? Math.max(ahead, wasmAhead) : ahead;
        if (!this.workerPaused && (effectiveAhead >= 22 || maxAhead >= 34)) {
          this.workerPaused = true;
          this.worker.postMessage({ cmd: 'pause' });
        } else if (this.workerPaused && effectiveAhead < 12 && maxAhead < 24) {
          this.workerPaused = false;
          this.worker.postMessage({ cmd: 'resume' });
        }
      }

      // 2. Skip Intro / Outro / Recap button + Auto-Skip Intro
      const skipBtn = this.root.querySelector('#fp-skip-btn');
      let activeSeg = null;
      for (let i = 0; i < this.segments.length; i++) {
        const seg = this.segments[i];
        const s = seg.StartTicks / TICKS_PER_SEC;
        const e = seg.EndTicks / TICKS_PER_SEC;
        if (t >= s && t < e - 1.0) {
          activeSeg = { id: seg.Id, type: seg.Type, start: s, end: e };
          break;
        }
      }
      if (activeSeg) {
        if (this.autoSkipIntro && activeSeg.type === 'Intro' && this.lastSkippedSegId !== activeSeg.id && !this.video.paused) {
          this.lastSkippedSegId = activeSeg.id;
          this._toast('Auto-skipped Intro');
          this.seekTo(activeSeg.end);
        } else if (skipBtn) {
          skipBtn.dataset.end = String(activeSeg.end);
          skipBtn.innerHTML = '<span>Skip ' + esc(activeSeg.type) + '</span><span class="kbd">S</span>';
          skipBtn.classList.add('visible');
        }
      } else if (skipBtn) {
        skipBtn.classList.remove('visible');
      }

      // 3. Up Next Episode overlay in last 25 seconds or during Outro
      if (this.nextEpisode && !this.upNextDismissed && dur > 60) {
        const remaining = dur - t;
        const inOutro = activeSeg && activeSeg.type === 'Outro';
        const card = this.root.querySelector('#fp-upnext');
        if ((remaining <= 25 && remaining > 0.5) || inOutro) {
          if (card && !card.classList.contains('visible')) {
            this._showUpNextCard();
          }
        } else if (card && card.classList.contains('visible')) {
          card.classList.remove('visible');
        }
      }

      // 4. Update HUD timeline, buffer bar, time text & current chapter
      this._updateTimeUI(t, dur);
      if (this.showStats) this._updateStatsHud();
    }

    _updateTimeUI(t, dur) {
      const fill = this.root.querySelector('#fp-prog-fill');
      const buf = this.root.querySelector('#fp-prog-buf');
      const thumb = this.root.querySelector('#fp-prog-thumb');
      const lbl = this.root.querySelector('#fp-time-label');
      const chapLbl = this.root.querySelector('#fp-chap-label');

      const pct = dur > 0 ? Math.max(0, Math.min(100, (t / dur) * 100)) : 0;
      if (fill) fill.style.width = pct + '%';
      if (thumb) thumb.style.left = pct + '%';
      if (lbl) {
        lbl.textContent = this.showRemaining && dur > 0
          ? fmtTime(t) + ' / -' + fmtTime(Math.max(0, dur - t))
          : fmtTime(t) + ' / ' + fmtTime(dur);
      }

      if (buf && dur > 0 && this.video.buffered && this.video.buffered.length) {
        let maxEnd = 0;
        for (let i = 0; i < this.video.buffered.length; i++) {
          if (this.video.buffered.start(i) <= t + 2) {
            maxEnd = Math.max(maxEnd, this.video.buffered.end(i));
          }
        }
        buf.style.width = Math.min(100, (maxEnd / dur) * 100) + '%';
      }

      if (chapLbl && this.chapters.length) {
        let cur = '';
        for (let i = 0; i < this.chapters.length; i++) {
          if (t >= this.chapters[i].StartPositionTicks / TICKS_PER_SEC) {
            cur = this.chapters[i].Name;
          }
        }
        chapLbl.textContent = cur;
      }
    }

    _renderChaptersOnBar() {
      const holder = this.root.querySelector('#fp-chap-ticks');
      if (!holder) return;
      holder.innerHTML = '';
      if (!this.durationSec) return;
      for (const ch of this.chapters) {
        const s = ch.StartPositionTicks / TICKS_PER_SEC;
        if (s <= 1 || s >= this.durationSec - 1) continue;
        const tick = document.createElement('div');
        tick.className = 'fp-chap-tick';
        tick.style.left = ((s / this.durationSec) * 100) + '%';
        tick.title = ch.Name + ' (' + fmtTime(s) + ')';
        holder.appendChild(tick);
      }
      for (const seg of this.segments) {
        const s = seg.StartTicks / TICKS_PER_SEC;
        const e = seg.EndTicks / TICKS_PER_SEC;
        const span = document.createElement('div');
        span.className = 'fp-seg-band';
        span.style.left = ((s / this.durationSec) * 100) + '%';
        span.style.width = (Math.max(0.4, ((e - s) / this.durationSec) * 100)) + '%';
        span.title = seg.Type;
        holder.appendChild(span);
      }
    }

    _showUpNextCard() {
      const card = this.root.querySelector('#fp-upnext');
      if (!card || !this.nextEpisode) return;
      const ep = this.nextEpisode;
      const code = ep.ParentIndexNumber != null && ep.IndexNumber != null
        ? 'S' + String(ep.ParentIndexNumber).padStart(2, '0') + 'E' + String(ep.IndexNumber).padStart(2, '0')
        : '';
      let thumb = '';
      if (ep.ImageTags && ep.ImageTags.Primary) {
        thumb = '/Items/' + ep.Id + '/Images/Primary?tag=' + encodeURIComponent(ep.ImageTags.Primary);
      } else if (ep.SeriesId) {
        thumb = '/Items/' + ep.SeriesId + '/Images/Backdrop';
      }
      card.innerHTML = `
        <div class="fp-upnext-row">
          ${thumb ? '<img class="fp-upnext-thumb" src="' + esc(thumb) + '" alt="">' : ''}
          <div style="min-width:0">
            <div class="fp-upnext-kicker">UP NEXT ${code ? '· ' + esc(code) : ''}</div>
            <div class="fp-upnext-title">${esc(ep.Name)}</div>
          </div>
        </div>
        <div class="fp-upnext-actions">
          <button class="btn btn-primary btn-sm" id="fp-un-play" type="button">${svgIcon('play', 'ico-sm')}<span>Play Next</span></button>
          <button class="btn btn-ghost btn-sm" id="fp-un-dismiss" type="button">Stay</button>
        </div>
      `;
      card.classList.add('visible');
      card.querySelector('#fp-un-play').onclick = () => this._playOtherEpisode(ep);
      card.querySelector('#fp-un-dismiss').onclick = () => {
        this.upNextDismissed = true;
        card.classList.remove('visible');
      };
    }

    async _playOtherEpisode(ep) {
      if (!ep) return;
      await this._reportProgress(true);
      this._teardownEngine();
      this.upNextDismissed = false;
      const card = this.root.querySelector('#fp-upnext');
      if (card) card.classList.remove('visible');
      if (this.onNavigateEpisode) this.onNavigateEpisode(ep);
      await this.open(ep.Id, { fromStart: true });
    }

    // ============================================================
    // Popover Menus: Audio, Subtitles, Chapters, Settings, External
    // ============================================================
    _syncPopoverBtns() {
      const map = { audio: '#fp-btn-audio', subs: '#fp-btn-subs', chapters: '#fp-btn-chap', settings: '#fp-btn-set', external: '#fp-btn-ext' };
      for (const [k, sel] of Object.entries(map)) {
        const b = this.root && this.root.querySelector(sel);
        if (b) b.classList.toggle('active', this.openPopover === k);
      }
      if (this.root) this.root.classList.toggle('popover-open', !!this.openPopover);
    }

    _popTitle(label) {
      return '<div class="fp-pop-title"><span>' + esc(label) + '</span><button class="fp-pop-close" type="button" aria-label="Close">' + svgIcon('close', 'ico-sm') + '</button></div>';
    }

    _togglePopover(name) {
      const pop = this.root.querySelector('#fp-popover');
      if (!pop) return;
      if (this.openPopover === name) {
        this._closePopover();
        return;
      }
      this.openPopover = name;
      pop.classList.add('open');
      this._syncPopoverBtns();
      if (name === 'audio') this._renderAudioPopover(pop);
      else if (name === 'subs') this._renderSubsPopover(pop);
      else if (name === 'chapters') this._renderChaptersPopover(pop);
      else if (name === 'settings') this._renderSettingsPopover(pop);
      else if (name === 'external') this._renderExternalPopover(pop);
      const clsBtn = pop.querySelector('.fp-pop-close');
      if (clsBtn) clsBtn.onclick = () => this._closePopover();
      this._pokeHud(true);
    }

    _closePopover() {
      this.openPopover = null;
      const pop = this.root && this.root.querySelector('#fp-popover');
      if (pop) pop.classList.remove('open');
      this._syncPopoverBtns();
    }

    _renderAudioPopover(pop) {
      const jfStreams = ((this.mediaSource && this.mediaSource.MediaStreams) || []).filter((s) => s.Type === 'Audio');
      let html = this._popTitle('Audio Tracks');
      if (this.mkvAudioTracks.length) {
        for (let i = 0; i < this.mkvAudioTracks.length; i++) {
          const t = this.mkvAudioTracks[i];
          const jf = jfStreams[i];
          const active = t.mkvTrackNum === this.activeMkvAudioNum;
          const label = (jf && jf.DisplayTitle) ||
            ((t.language || 'und').toUpperCase() + ' · ' + t.codecId.replace(/^A_/, '') + ' ' + t.channels + 'ch' + (t.name ? ' (' + t.name + ')' : ''));
          html += `<button class="fp-pop-item ${active ? 'active' : ''}" type="button" data-mkv-audio="${t.mkvTrackNum}" data-jf-idx="${jf ? jf.Index : ''}">
            <span>${esc(label)}</span>${active ? '<span class="fp-badge accent">Active</span>' : ''}
          </button>`;
        }
      } else if (jfStreams.length) {
        for (const s of jfStreams) {
          html += `<div class="fp-pop-item muted"><span>${esc(s.DisplayTitle || s.Language || 'Audio')}</span><span class="fp-badge">Direct</span></div>`;
        }
        html += `<div class="fp-pop-hint">Switch Engine to <b>MKV MSE</b> in Settings to change audio tracks live in browser.</div>`;
      } else {
        html += '<div class="fp-pop-hint">No selectable audio tracks found.</div>';
      }

      if (this.audioMode === 'wasm') {
        html += `<div class="fp-pop-sep"></div>
          <label class="fp-pop-toggle">
            <span>5.1 Dialogue Boost (WASM)</span>
            <input type="checkbox" id="fp-dialog-boost" ${this.dialogueBoost ? 'checked' : ''}>
          </label>`;
      }

      pop.innerHTML = html;
      pop.querySelectorAll('[data-mkv-audio]').forEach((btn) => {
        btn.onclick = () => {
          const num = parseInt(btn.dataset.mkvAudio, 10);
          if (btn.dataset.jfIdx !== '') this.activeJellyfinAudioIdx = parseInt(btn.dataset.jfIdx, 10);
          if (this.worker && num !== this.activeMkvAudioNum) {
            this._toast('Switching audio track...');
            this.worker.postMessage({ cmd: 'switchAudio', trackNum: num, currentTimeSec: this.video.currentTime || 0 });
            this._reportProgress(false);
          }
          this._closePopover();
        };
      });
      const db = pop.querySelector('#fp-dialog-boost');
      if (db) {
        db.onchange = () => {
          this.dialogueBoost = db.checked;
          localStorage.setItem('tektifin_dialogboost', db.checked ? '1' : '0');
          if (this.wasmAudio) this.wasmAudio.setDialogueBoost(db.checked);
        };
      }
    }

    _renderSubsPopover(pop) {
      const jfSubs = ((this.mediaSource && this.mediaSource.MediaStreams) || []).filter((s) => s.Type === 'Subtitle');
      const extSubs = jfSubs.filter((s) => s.IsExternal && s.DeliveryUrl);
      const embJfSubs = jfSubs.filter((s) => !s.IsExternal);
      const active = this.subEngine ? this.subEngine.activeTrack : null;

      let html = this._popTitle('Subtitles');
      html += `<button class="fp-pop-item ${!active ? 'active' : ''}" type="button" data-sub-off="1"><span>Off</span>${!active ? '<span class="fp-badge accent">Active</span>' : ''}</button>`;

      if (extSubs.length) {
        html += '<div class="fp-pop-section">External Sidecars</div>';
        for (const s of extSubs) {
          const url = this.api.authedUrl(s.DeliveryUrl);
          const isAct = active && active.source === 'external' && active.url === url;
          html += `<button class="fp-pop-item ${isAct ? 'active' : ''}" type="button" data-sub-ext="${esc(url)}" data-sub-codec="${esc(s.Codec || 'srt')}" data-jf-idx="${s.Index}">
            <span>${esc(s.DisplayTitle || (s.Language + ' ' + s.Codec))}</span>
            <span class="fp-badge">${(s.Codec || 'SRT').toUpperCase()}</span>
          </button>`;
        }
      }

      if (this.mkvSubTracks.length) {
        html += '<div class="fp-pop-section">Embedded in MKV (Live Stream)</div>';
        for (let i = 0; i < this.mkvSubTracks.length; i++) {
          const t = this.mkvSubTracks[i];
          const jf = embJfSubs[i];
          const isText = t.codecId === 'S_TEXT/UTF8' || t.codecId === 'S_TEXT/ASS' || t.codecId === 'S_TEXT/SSA';
          const isAss = t.codecId === 'S_TEXT/ASS' || t.codecId === 'S_TEXT/SSA';
          const isAct = active && active.source === 'embedded' && active.mkvTrackNum === t.mkvTrackNum;
          const label = (jf && jf.DisplayTitle) || ((t.language || 'und').toUpperCase() + (t.name ? ' · ' + t.name : ''));
          if (isText) {
            html += `<button class="fp-pop-item ${isAct ? 'active' : ''}" type="button" data-sub-emb="${t.mkvTrackNum}" data-sub-cid="${esc(t.codecId)}" data-jf-idx="${jf ? jf.Index : ''}">
              <span>${esc(label)}</span>
              <span class="fp-badge ${isAss ? 'accent' : ''}">${isAss ? 'ASS · libass' : 'SRT'}</span>
            </button>`;
          } else {
            html += `<div class="fp-pop-item muted"><span>${esc(label)}</span><span class="fp-badge">Bitmap (mpv/VLC)</span></div>`;
          }
        }
      }

      const curOff = this.subEngine ? this.subEngine.offsetSec : 0;
      const curScale = this.subEngine ? this.subEngine.fontScale : 1.0;
      html += `
        <div class="fp-pop-sep"></div>
        <div class="fp-pop-row">
          <span>Timing Offset</span>
          <div class="fp-stepper">
            <button type="button" id="fp-sub-off-m">-0.5s</button>
            <span id="fp-sub-off-v">${curOff >= 0 ? '+' : ''}${curOff.toFixed(1)}s</span>
            <button type="button" id="fp-sub-off-p">+0.5s</button>
          </div>
        </div>
        <div class="fp-pop-row">
          <span>Text Size</span>
          <div class="fp-stepper">
            <button type="button" id="fp-sub-sz-m">A-</button>
            <span id="fp-sub-sz-v">${Math.round(curScale * 100)}%</span>
            <button type="button" id="fp-sub-sz-p">A+</button>
          </div>
        </div>
        <div class="fp-pop-sep"></div>
        <button class="fp-pop-action" type="button" id="fp-os-search">Search OpenSubtitles (Keyless)...</button>
        <div id="fp-os-results"></div>
      `;

      pop.innerHTML = html;

      pop.querySelector('[data-sub-off]').onclick = () => {
        this.activeJellyfinSubIdx = -1;
        this.subEngine.selectOff();
        this._reportProgress(false);
        this._closePopover();
      };
      pop.querySelectorAll('[data-sub-ext]').forEach((btn) => {
        btn.onclick = () => {
          this.activeJellyfinSubIdx = parseInt(btn.dataset.jfIdx, 10);
          this.subEngine.selectExternal(btn.dataset.subExt, btn.dataset.subCodec);
          this._reportProgress(false);
          this._closePopover();
        };
      });
      pop.querySelectorAll('[data-sub-emb]').forEach((btn) => {
        btn.onclick = () => {
          const num = parseInt(btn.dataset.subEmb, 10);
          if (btn.dataset.jfIdx !== '') this.activeJellyfinSubIdx = parseInt(btn.dataset.jfIdx, 10);
          this.subEngine.selectEmbedded(num, btn.dataset.subCid);
          this._reportProgress(false);
          this._closePopover();
        };
      });

      const updOff = (delta) => {
        const nv = Math.round(((this.subEngine.offsetSec || 0) + delta) * 10) / 10;
        this.subEngine.setOffset(nv);
        pop.querySelector('#fp-sub-off-v').textContent = (nv >= 0 ? '+' : '') + nv.toFixed(1) + 's';
      };
      pop.querySelector('#fp-sub-off-m').onclick = () => updOff(-0.5);
      pop.querySelector('#fp-sub-off-p').onclick = () => updOff(0.5);

      const updSz = (delta) => {
        const nv = Math.max(0.6, Math.min(2.0, Math.round(((this.subEngine.fontScale || 1.0) + delta) * 10) / 10));
        this.subEngine.setFontScale(nv);
        pop.querySelector('#fp-sub-sz-v').textContent = Math.round(nv * 100) + '%';
      };
      pop.querySelector('#fp-sub-sz-m').onclick = () => updSz(-0.1);
      pop.querySelector('#fp-sub-sz-p').onclick = () => updSz(0.1);

      pop.querySelector('#fp-os-search').onclick = async () => {
        const box = pop.querySelector('#fp-os-results');
        const lang = this.api.user?.Configuration?.SubtitleLanguagePreference || 'eng';
        box.innerHTML = '<div class="fp-pop-hint">Searching OpenSubtitles (' + esc(lang) + ')...</div>';
        try {
          const list = await this.api.searchRemoteSubtitles(this.item.Id, lang);
          if (!list || !list.length) {
            box.innerHTML = '<div class="fp-pop-hint">No remote subtitles found (requires IMDb ID on series/movie).</div>';
            return;
          }
          box.innerHTML = list.slice(0, 6).map((r) => `
            <button class="fp-pop-item" type="button" data-dl-sub="${esc(r.Id)}">
              <span>${esc(r.Name)}</span><span class="fp-badge accent">Save & Load</span>
            </button>
          `).join('');
          box.querySelectorAll('[data-dl-sub]').forEach((b) => {
            b.onclick = async () => {
              b.disabled = true;
              b.querySelector('.fp-badge').textContent = 'Saving...';
              try {
                await this.api.downloadRemoteSubtitle(this.item.Id, b.dataset.dlSub);
                const pb = await this.api.playbackInfo(this.item.Id);
                this.mediaSource = (pb.MediaSources || [])[0] || this.mediaSource;
                const exts = ((this.mediaSource && this.mediaSource.MediaStreams) || []).filter((s) => s.Type === 'Subtitle' && s.IsExternal && s.DeliveryUrl);
                const newest = exts[exts.length - 1];
                if (newest) {
                  this.subEngine.selectExternal(this.api.authedUrl(newest.DeliveryUrl), newest.Codec);
                }
                this._toast('Subtitle saved & loaded!');
                this._closePopover();
              } catch (e) {
                this._toast('Subtitle download failed: ' + e.message);
                b.disabled = false;
              }
            };
          });
        } catch (e) {
          box.innerHTML = '<div class="fp-pop-hint">Search failed: ' + esc(e.message) + '</div>';
        }
      };
    }

    _renderChaptersPopover(pop) {
      let html = this._popTitle('Chapters');
      if (!this.chapters.length) {
        html += '<div class="fp-pop-hint">No chapters embedded in this file.</div>';
      } else {
        const t = this.video.currentTime || 0;
        for (let i = 0; i < this.chapters.length; i++) {
          const ch = this.chapters[i];
          const s = ch.StartPositionTicks / TICKS_PER_SEC;
          const nextS = i + 1 < this.chapters.length ? this.chapters[i + 1].StartPositionTicks / TICKS_PER_SEC : Infinity;
          const active = t >= s && t < nextS;
          html += `<button class="fp-pop-item ${active ? 'active' : ''}" type="button" data-chap-sec="${s}">
            <span>${esc(ch.Name)}</span><span class="fp-badge ${active ? 'accent' : ''}">${fmtTime(s)}</span>
          </button>`;
        }
      }
      pop.innerHTML = html;
      pop.querySelectorAll('[data-chap-sec]').forEach((b) => {
        b.onclick = () => {
          this.seekTo(parseFloat(b.dataset.chapSec));
          this._closePopover();
        };
      });
    }

    _renderSettingsPopover(pop) {
      const rate = this.video.playbackRate || 1;
      const rates = [0.5, 0.75, 1, 1.25, 1.5, 1.75, 2];
      pop.innerHTML = `
        ${this._popTitle('Playback Settings')}
        <div class="fp-pop-section">Speed</div>
        <div class="fp-speed-grid">
          ${rates.map((r) => `<button class="fp-chip ${Math.abs(rate - r) < 0.01 ? 'active' : ''}" type="button" data-rate="${r}">${r}x</button>`).join('')}
        </div>
        <div class="fp-pop-section">Browser Playback Engine</div>
        <div class="fp-speed-grid">
          <button class="fp-chip ${this.engineMode === 'auto' ? 'active' : ''}" type="button" data-eng="auto">Auto</button>
          <button class="fp-chip ${this.engineMode === 'mse' ? 'active' : ''}" type="button" data-eng="mse">MKV MSE</button>
          <button class="fp-chip ${this.engineMode === 'direct' ? 'active' : ''}" type="button" data-eng="direct">Direct</button>
        </div>
        <div class="fp-pop-sep"></div>
        <label class="fp-pop-toggle">
          <span>Auto-Skip Intro</span>
          <input type="checkbox" id="fp-autoskip" ${this.autoSkipIntro ? 'checked' : ''}>
        </label>
        <label class="fp-pop-toggle">
          <span>Stream Telemetry [I]</span>
          <input type="checkbox" id="fp-stats-chk" ${this.showStats ? 'checked' : ''}>
        </label>
        <div class="fp-pop-sep"></div>
        <div class="fp-pop-hint">Shortcuts: Space Play · &larr;/&rarr; 10s · F Fullscreen · C Subs · S Skip · M Mute · Double-tap edges on touch.</div>
      `;
      const clsBtn = pop.querySelector('.fp-pop-close');
      if (clsBtn) clsBtn.onclick = () => this._closePopover();
      pop.querySelectorAll('[data-rate]').forEach((b) => {
        b.onclick = () => {
          this.video.playbackRate = parseFloat(b.dataset.rate);
          this._renderSettingsPopover(pop);
        };
      });
      pop.querySelectorAll('[data-eng]').forEach((b) => {
        b.onclick = () => {
          const cur = this.video.currentTime || 0;
          this._closePopover();
          this._startPlaybackEngine(b.dataset.eng, cur);
        };
      });
      pop.querySelector('#fp-autoskip').onchange = (e) => {
        this.autoSkipIntro = e.target.checked;
        localStorage.setItem('tektifin_autoskip', this.autoSkipIntro ? '1' : '0');
      };
      pop.querySelector('#fp-stats-chk').onchange = (e) => {
        this.showStats = e.target.checked;
        this._updateStatsHud();
      };
    }

    _renderExternalPopover(pop) {
      const url = (this.directInfo && (this.directInfo.direct_url || this.directInfo.proxy_url)) || '';
      const fullUrl = url.startsWith('http') ? url : new URL(url, location.href).href;
      const dlUrl = this.api.authedUrl('/Items/' + this.item.Id + '/Download?mediaSourceId=' + encodeURIComponent(this.directInfo?.source_id || this.item.Id));
      pop.innerHTML = `
        ${this._popTitle('External Player (Zero Transcoding)')}
        <div class="fp-pop-hint">Direct signed 6-hour stream at full original bitrate (HDR10, Dolby Vision, 7.1 Atmos, PGS subs).</div>
        <a class="fp-pop-item" href="vlc://${esc(fullUrl)}"><span>Open in VLC</span><span class="fp-badge">vlc://</span></a>
        <a class="fp-pop-item" href="iina://weblink?url=${encodeURIComponent(fullUrl)}"><span>Open in IINA (macOS)</span><span class="fp-badge">iina://</span></a>
        <button class="fp-pop-item" type="button" id="fp-dl-m3u"><span>Download .m3u for mpv / Kodi</span><span class="fp-badge accent">.m3u</span></button>
        <button class="fp-pop-item" type="button" id="fp-copy-url"><span>Copy Direct Stream URL</span><span class="fp-badge">Copy</span></button>
        <a class="fp-pop-item" href="${esc(dlUrl)}" download><span>Download Original File</span><span class="fp-badge">Save</span></a>
      `;
      pop.querySelector('#fp-dl-m3u').onclick = () => {
        const title = this._displayTitle();
        const m3u = '#EXTM3U\n#EXTINF:-1,' + title + '\n' + fullUrl + '\n';
        const blob = new Blob([m3u], { type: 'audio/x-mpegurl' });
        const a = document.createElement('a');
        a.href = URL.createObjectURL(blob);
        a.download = (title.replace(/[^a-zA-Z0-9._ -]+/g, '_') || 'tektifin') + '.m3u';
        a.click();
        setTimeout(() => URL.revokeObjectURL(a.href), 2000);
        this._toast('Downloaded .m3u — double-click to launch in mpv / VLC');
      };
      pop.querySelector('#fp-copy-url').onclick = async () => {
        try {
          await navigator.clipboard.writeText(fullUrl);
          this._toast('Copied direct stream URL');
        } catch (_) {
          window.prompt('Direct Stream URL:', fullUrl);
        }
      };
    }

    _displayTitle() {
      if (!this.item) return '';
      if (this.item.Type === 'Episode') {
        const code = this.item.ParentIndexNumber != null && this.item.IndexNumber != null
          ? 'S' + String(this.item.ParentIndexNumber).padStart(2, '0') + 'E' + String(this.item.IndexNumber).padStart(2, '0')
          : '';
        return [this.item.SeriesName, code, this.item.Name].filter(Boolean).join(' · ');
      }
      return this.item.Name + (this.item.ProductionYear ? ' (' + this.item.ProductionYear + ')' : '');
    }

    _updateHeaderTitle() {
      const el = this.root && this.root.querySelector('#fp-title');
      if (el) el.textContent = this._displayTitle();
    }

    _updateStatsHud() {
      const box = this.root && this.root.querySelector('#fp-stats');
      const btn = this.root && this.root.querySelector('#fp-btn-stats');
      if (btn) btn.classList.toggle('active', this.showStats);
      if (!box) return;
      box.style.display = this.showStats ? 'block' : 'none';
      if (!this.showStats) return;

      let bufAhead = 0;
      const t = this.video ? this.video.currentTime : 0;
      if (this.video && this.video.buffered) {
        for (let i = 0; i < this.video.buffered.length; i++) {
          if (t >= this.video.buffered.start(i) - 1 && t <= this.video.buffered.end(i)) {
            bufAhead = this.video.buffered.end(i) - t;
          }
        }
      }
      const routeLabel = this.streamRoute === 'direct-signed' ? 'Direct Signed CORS (0% Server BW)' : 'Server Range Proxy';
      const audioLabel = this.audioMode === 'wasm'
        ? 'Browser WASM (' + this.audioWasmCodec.toUpperCase() + ' -> WebAudio)'
        : (this.audioMode === 'mse' ? 'Browser MSE Native' : 'Native <video>');
      const subLabel = this.subRendererMode === 'libass-wasm'
        ? 'JASSUB (libass WASM)'
        : (this.subRendererMode === 'overlay' ? 'Cinema Overlay' : 'Off');

      box.innerHTML = `
        <div><b>ENGINE</b> &nbsp;${esc(this.activeEngine)} (0% Server CPU)</div>
        <div><b>ROUTE</b> &nbsp;&nbsp;${esc(routeLabel)}</div>
        <div><b>VIDEO</b> &nbsp;&nbsp;${esc(this.videoCodecLabel || 'Direct')} (${this.video.videoWidth || 0}×${this.video.videoHeight || 0})</div>
        <div><b>AUDIO</b> &nbsp;&nbsp;${esc(audioLabel)}</div>
        <div><b>SUBS</b> &nbsp;&nbsp;&nbsp;${esc(subLabel)}</div>
        <div><b>BUFFER</b> &nbsp;${bufAhead.toFixed(1)}s ahead</div>
      `;
    }

    // ============================================================
    // Jellyfin Progress Reporting
    // ============================================================
    _buildProgressPayload() {
      if (!this.item || !this.video) return null;
      const posTicks = Math.max(0, Math.round((this.video.currentTime || 0) * TICKS_PER_SEC));
      return {
        ItemId: this.item.Id,
        MediaSourceId: (this.mediaSource && this.mediaSource.Id) || this.item.Id,
        PlaySessionId: this.playSessionId,
        PositionTicks: posTicks,
        IsPaused: this.video.paused,
        AudioStreamIndex: this.activeJellyfinAudioIdx,
        SubtitleStreamIndex: this.activeJellyfinSubIdx,
      };
    }

    async _reportProgress(stopped) {
      const payload = this._buildProgressPayload();
      if (!payload) return;
      try {
        await this.api.reportPlayback(stopped ? 'stopped' : 'progress', payload);
      } catch (_) {}
    }

    _reportStoppedBeacon() {
      const payload = this._buildProgressPayload();
      if (!payload || !this.api.token) return;
      try {
        fetch('/Sessions/Playing/Stopped?ApiKey=' + encodeURIComponent(this.api.token), {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
          keepalive: true,
        }).catch(() => {});
      } catch (_) {}
    }

    // ============================================================
    // DOM Mounting, HUD Auto-Hide & Touch/Keyboard Controls
    // ============================================================
    _mountDOM() {
      if (this._onFsChange) {
        document.removeEventListener('fullscreenchange', this._onFsChange);
        this._onFsChange = null;
      }
      if (this.root) this.root.remove();
      document.body.classList.add('player-open');
      const div = document.createElement('div');
      div.className = 'fp-root';
      div.innerHTML = `
        <div class="fp-stage" id="fp-stage">
          <video id="fp-video" playsinline></video>
          <div class="fp-sub-overlay" id="fp-sub-overlay"></div>
          <div class="fp-seek-flash" id="fp-seek-flash"></div>
          <div class="fp-stats" id="fp-stats" style="display:none"></div>
          <div class="fp-toast" id="fp-toast"></div>
          <div class="fp-loading" id="fp-loading"><div class="spinner"></div><div id="fp-loading-txt">Loading...</div></div>
          <div class="fp-error" id="fp-error" style="display:none">
            <h3 id="fp-err-title">Playback Error</h3>
            <p id="fp-err-msg"></p>
            <div class="fp-err-actions">
              <button class="btn btn-primary" type="button" id="fp-err-mse">Try MKV MSE</button>
              <button class="btn btn-secondary" type="button" id="fp-err-direct">Try Direct &lt;video&gt;</button>
              <button class="btn btn-secondary" type="button" id="fp-err-ext">Open in External Player</button>
              <button class="btn btn-ghost" type="button" id="fp-err-close">Close</button>
            </div>
          </div>

          <button class="fp-skip-btn" type="button" id="fp-skip-btn"><span>Skip Intro</span><span class="kbd">S</span></button>
          <div class="fp-upnext" id="fp-upnext"></div>
          <div class="fp-popover" id="fp-popover"></div>

          <div class="fp-hud" id="fp-hud">
            <div class="fp-top">
              <button class="fp-icon-btn" type="button" id="fp-back" title="Back (Esc)" aria-label="Back">${svgIcon('back', 'ico-lg')}</button>
              <div class="fp-title-wrap">
                <div class="fp-title" id="fp-title"></div>
                <div class="fp-chap-label" id="fp-chap-label"></div>
              </div>
              <div class="fp-top-right">
                <button class="fp-pill-btn" type="button" id="fp-btn-ext" title="External Player (VLC / mpv / IINA)" aria-label="External Player">${svgIcon('external', 'ico-sm')}<span class="fp-pill-label">External</span></button>
                <button class="fp-icon-btn" type="button" id="fp-btn-stats" title="Stream Telemetry (I)" aria-label="Stream Telemetry">${svgIcon('info')}</button>
              </div>
            </div>

            <div class="fp-center-controls" id="fp-center-controls">
              <button class="fp-center-btn" type="button" id="fp-c-prev" style="display:none" aria-label="Previous Episode">${svgIcon('prevEp', 'ico-lg')}</button>
              <button class="fp-center-btn" type="button" id="fp-c-rw" aria-label="Back 10 seconds">${svgIcon('rw10', 'ico-lg')}</button>
              <button class="fp-center-btn fp-center-play" type="button" id="fp-c-play" aria-label="Play or Pause">${svgIcon('play', 'ico-xl')}</button>
              <button class="fp-center-btn" type="button" id="fp-c-ff" aria-label="Forward 10 seconds">${svgIcon('ff10', 'ico-lg')}</button>
              <button class="fp-center-btn" type="button" id="fp-c-next" style="display:none" aria-label="Next Episode">${svgIcon('nextEp', 'ico-lg')}</button>
            </div>

            <div class="fp-bottom">
              <div class="fp-dock">
                <div class="fp-timeline-wrap" id="fp-timeline">
                  <div class="fp-hover-tip" id="fp-hover-tip">
                    <div class="fp-trick-thumb" id="fp-trick-thumb" style="display:none"></div>
                    <div class="fp-hover-label" id="fp-hover-label">0:00</div>
                  </div>
                  <div class="fp-track">
                    <div class="fp-prog-buf" id="fp-prog-buf"></div>
                    <div class="fp-prog-fill" id="fp-prog-fill"></div>
                    <div class="fp-chap-ticks" id="fp-chap-ticks"></div>
                    <div class="fp-prog-thumb" id="fp-prog-thumb"></div>
                  </div>
                </div>

                <div class="fp-controls">
                  <div class="fp-ctrl-left">
                    <button class="fp-icon-btn fp-desk-only" type="button" id="fp-play" title="Play/Pause (Space)" aria-label="Play or Pause">${svgIcon('play')}</button>
                    <button class="fp-icon-btn fp-desk-only" type="button" id="fp-rw" title="Back 10s (Left)" aria-label="Back 10 seconds">${svgIcon('rw10')}</button>
                    <button class="fp-icon-btn fp-desk-only" type="button" id="fp-ff" title="Forward 10s (Right)" aria-label="Forward 10 seconds">${svgIcon('ff10')}</button>
                    <button class="fp-icon-btn fp-desk-only" type="button" id="fp-prev-ep" style="display:none" title="Previous Episode" aria-label="Previous Episode">${svgIcon('prevEp')}</button>
                    <button class="fp-icon-btn fp-desk-only" type="button" id="fp-next-ep" style="display:none" title="Next Episode (N)" aria-label="Next Episode">${svgIcon('nextEp')}</button>
                    <div class="fp-vol-wrap">
                      <button class="fp-icon-btn" type="button" id="fp-mute" title="Mute (M)" aria-label="Mute">${svgIcon('volHigh')}</button>
                      <input class="fp-desk-only" type="range" id="fp-vol" min="0" max="1" step="0.02" value="1" aria-label="Volume">
                    </div>
                    <button class="fp-time-label" type="button" id="fp-time-label" title="Toggle remaining time">0:00 / 0:00</button>
                  </div>
                  <div class="fp-ctrl-right">
                    <button class="fp-pill-btn" type="button" id="fp-btn-chap" title="Chapters" aria-label="Chapters">${svgIcon('chapters', 'ico-sm')}<span class="fp-lbl-md">Chapters</span></button>
                    <button class="fp-pill-btn" type="button" id="fp-btn-audio" title="Audio Tracks" aria-label="Audio Tracks">${svgIcon('audio', 'ico-sm')}<span class="fp-lbl-md">Audio</span></button>
                    <button class="fp-pill-btn" type="button" id="fp-btn-subs" title="Subtitles (C)" aria-label="Subtitles">${svgIcon('subs', 'ico-sm')}<span class="fp-lbl-md">CC</span></button>
                    <button class="fp-pill-btn" type="button" id="fp-btn-set" title="Settings" aria-label="Settings">${svgIcon('settings', 'ico-sm')}</button>
                    <button class="fp-icon-btn fp-desk-only" type="button" id="fp-pip" title="Picture-in-Picture (P)" aria-label="Picture-in-Picture">${svgIcon('pip')}</button>
                    <button class="fp-icon-btn" type="button" id="fp-fs" title="Fullscreen (F)" aria-label="Fullscreen">${svgIcon('fullscreen')}</button>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
      `;
      document.body.appendChild(div);
      this.root = div;
      this.video = div.querySelector('#fp-video');
      this.subOverlay = div.querySelector('#fp-sub-overlay');
      this._wireDOMEvents();
      this._pokeHud();
    }

    _resolveTrickplay() {
      const tp = this.item && this.item.Trickplay;
      if (!tp || typeof tp !== 'object') return null;
      const byWidth = (this.mediaSource && tp[this.mediaSource.Id]) || tp[this.item.Id] || Object.values(tp)[0];
      if (!byWidth || typeof byWidth !== 'object') return null;
      const keys = Object.keys(byWidth).filter((k) => byWidth[k] && byWidth[k].Width > 0);
      if (!keys.length) return null;
      keys.sort((a, b) => Math.abs((byWidth[a].Width || 0) - 320) - Math.abs((byWidth[b].Width || 0) - 320));
      const widthKey = keys[0];
      const raw = byWidth[widthKey];
      return {
        widthKey,
        cols: Math.max(1, raw.TileWidth || 1),
        rows: Math.max(1, raw.TileHeight || 1),
        thumbCount: raw.ThumbnailCount || 0,
        intervalMs: raw.Interval > 0 ? raw.Interval : 10000,
      };
    }

    _flashSeek(label, side) {
      const el = this.root && this.root.querySelector('#fp-seek-flash');
      if (!el) return;
      el.textContent = label;
      el.classList.remove('left', 'right');
      if (side) el.classList.add(side);
      el.classList.add('visible');
      clearTimeout(this._seekFlashTimer);
      this._seekFlashTimer = setTimeout(() => el.classList.remove('visible'), 650);
    }

    _syncVolumeUI() {
      if (!this.root || !this.video) return;
      const volSlider = this.root.querySelector('#fp-vol');
      const muteBtn = this.root.querySelector('#fp-mute');
      if (muteBtn) {
        const icoName = (this.video.muted || this.video.volume === 0)
          ? 'volMute'
          : (this.video.volume < 0.5 ? 'volLow' : 'volHigh');
        muteBtn.innerHTML = svgIcon(icoName);
      }
      if (volSlider) volSlider.value = this.video.muted ? 0 : this.video.volume;
    }

    _wireDOMEvents() {
      const r = this.root;
      const v = this.video;

      const updatePlayIcon = () => {
        const b = r.querySelector('#fp-play');
        const cb = r.querySelector('#fp-c-play');
        if (b) b.innerHTML = v.paused ? svgIcon('play') : svgIcon('pause');
        if (cb) cb.innerHTML = v.paused ? svgIcon('play', 'ico-xl') : svgIcon('pause', 'ico-xl');
      };
      v.addEventListener('play', () => { updatePlayIcon(); this._acquireWakeLock(); this._setMediaPlaybackState('playing'); });
      v.addEventListener('pause', () => { updatePlayIcon(); this._releaseWakeLock(); this._setMediaPlaybackState('paused'); this._pokeHud(true); this._reportProgress(false); });
      v.addEventListener('waiting', () => this._showLoading('Buffering...'));
      v.addEventListener('playing', () => { this._hideLoading(); updatePlayIcon(); this._acquireWakeLock(); this._setMediaPlaybackState('playing'); });
      v.addEventListener('canplay', () => this._hideLoading());
      v.addEventListener('ended', () => {
        this._releaseWakeLock();
        this._setMediaPlaybackState('none');
        this._reportProgress(true);
        if (this.nextEpisode && !this.upNextDismissed) {
          this._playOtherEpisode(this.nextEpisode);
        }
      });

      r.querySelector('#fp-back').onclick = () => this.close();
      r.querySelector('#fp-play').onclick = () => this._togglePlay();
      r.querySelector('#fp-rw').onclick = () => { this.seekTo((v.currentTime || 0) - 10); this._flashSeek('-10s', 'left'); };
      r.querySelector('#fp-ff').onclick = () => { this.seekTo((v.currentTime || 0) + 10); this._flashSeek('+10s', 'right'); };
      r.querySelector('#fp-prev-ep').onclick = () => this._playOtherEpisode(this.prevEpisode);
      r.querySelector('#fp-next-ep').onclick = () => this._playOtherEpisode(this.nextEpisode);
      r.querySelector('#fp-c-play').onclick = () => { this._togglePlay(); this._pokeHud(); };
      r.querySelector('#fp-c-rw').onclick = () => { this.seekTo((v.currentTime || 0) - 10); this._flashSeek('-10s', 'left'); this._pokeHud(); };
      r.querySelector('#fp-c-ff').onclick = () => { this.seekTo((v.currentTime || 0) + 10); this._flashSeek('+10s', 'right'); this._pokeHud(); };
      r.querySelector('#fp-c-prev').onclick = () => this._playOtherEpisode(this.prevEpisode);
      r.querySelector('#fp-c-next').onclick = () => this._playOtherEpisode(this.nextEpisode);

      const volSlider = r.querySelector('#fp-vol');
      const muteBtn = r.querySelector('#fp-mute');
      muteBtn.onclick = () => { v.muted = !v.muted; this._syncVolumeUI(); };
      volSlider.oninput = () => { v.muted = false; v.volume = parseFloat(volSlider.value); this._syncVolumeUI(); };

      r.querySelector('#fp-time-label').onclick = () => {
        this.showRemaining = !this.showRemaining;
        this._updateTimeUI(v.currentTime || 0, this.durationSec || v.duration || 0);
      };

      r.querySelector('#fp-btn-chap').onclick = () => this._togglePopover('chapters');
      r.querySelector('#fp-btn-audio').onclick = () => this._togglePopover('audio');
      r.querySelector('#fp-btn-subs').onclick = () => this._togglePopover('subs');
      r.querySelector('#fp-btn-set').onclick = () => this._togglePopover('settings');
      r.querySelector('#fp-btn-ext').onclick = () => this._togglePopover('external');
      r.querySelector('#fp-btn-stats').onclick = () => { this.showStats = !this.showStats; this._updateStatsHud(); };
      const fsBtn = r.querySelector('#fp-fs');
      fsBtn.onclick = () => this._toggleFullscreen();
      this._onFsChange = () => {
        fsBtn.innerHTML = document.fullscreenElement ? svgIcon('exitFs') : svgIcon('fullscreen');
      };
      document.addEventListener('fullscreenchange', this._onFsChange);
      r.querySelector('#fp-pip').onclick = () => {
        if (document.pictureInPictureElement) document.exitPictureInPicture().catch(() => {});
        else if (v.requestPictureInPicture) v.requestPictureInPicture().catch(() => {});
      };

      r.querySelector('#fp-skip-btn').onclick = (e) => {
        const end = parseFloat(e.currentTarget.dataset.end || '0');
        if (end > 0) this.seekTo(end);
      };

      r.querySelector('#fp-err-mse').onclick = () => { this._hideError(); this._startPlaybackEngine('mse', this.pendingStartSec); };
      r.querySelector('#fp-err-direct').onclick = () => { this._hideError(); this._startPlaybackEngine('direct', this.pendingStartSec); };
      r.querySelector('#fp-err-ext').onclick = () => { this._hideError(); this._togglePopover('external'); };
      r.querySelector('#fp-err-close').onclick = () => this.close();

      // Smart touch vs mouse stage gestures (v1.3.5 verified):
      // - Touch single tap while hidden reveals HUD immediately (0ms); tapping while visible hides cleanly
      // - Touch double-tap left/right seeks -10s/+10s (with 700ms dblclick fullscreen guard)
      // - Mouse click toggles play/pause (or closes popover); double-click toggles fullscreen
      let lastTapTime = 0;
      let lastTapSide = '';
      let lastTouchTs = 0;
      let tapTimer = null;
      v.addEventListener('pointerup', (ev) => {
        if (this.openPopover) { this._closePopover(); return; }
        if (ev.pointerType === 'touch') {
          const now = Date.now();
          lastTouchTs = now;
          const rect = v.getBoundingClientRect();
          const relX = (ev.clientX - rect.left) / Math.max(1, rect.width);
          const side = relX < 0.35 ? 'left' : (relX > 0.65 ? 'right' : 'mid');
          const hud = r.querySelector('#fp-hud');
          const wasVisible = !!(hud && hud.classList.contains('visible'));

          if (now - lastTapTime < 300 && side === lastTapSide && side !== 'mid') {
            clearTimeout(tapTimer);
            lastTapTime = 0;
            const delta = side === 'left' ? -10 : 10;
            this.seekTo((v.currentTime || 0) + delta);
            this._flashSeek(delta < 0 ? '-10s' : '+10s', side);
            this._pokeHud();
            return;
          }
          lastTapTime = now;
          lastTapSide = side;
          clearTimeout(tapTimer);

          if (!wasVisible || v.paused) {
            this._pokeHud(v.paused);
            return;
          }
          if (side === 'mid') {
            hud.classList.remove('visible');
            if (this.hudTimer) clearTimeout(this.hudTimer);
            return;
          }
          tapTimer = setTimeout(() => {
            if (!this.closed && hud && !v.paused && !this.openPopover) {
              hud.classList.remove('visible');
              if (this.hudTimer) clearTimeout(this.hudTimer);
            }
          }, 280);
          return;
        }
        if (ev.button && ev.button !== 0) return;
        this._togglePlay();
        this._pokeHud();
      });
      v.addEventListener('dblclick', () => {
        if (Date.now() - lastTouchTs < 700) return;
        this._toggleFullscreen();
      });

      // Unified Mouse + Touch Timeline Scrubbing (with Trickplay Preview)
      const tl = r.querySelector('#fp-timeline');
      const tip = r.querySelector('#fp-hover-tip');
      const tipLabel = r.querySelector('#fp-hover-label');
      const trickThumb = r.querySelector('#fp-trick-thumb');
      const posToSec = (ev) => {
        const rect = tl.getBoundingClientRect();
        const frac = Math.max(0, Math.min(1, (ev.clientX - rect.left) / Math.max(1, rect.width)));
        return { frac, sec: frac * (this.durationSec || v.duration || 0), rect };
      };
      const applyTrickplayThumb = (sec) => {
        if (!trickThumb || !this._trickSpec || !this.item) {
          if (trickThumb) trickThumb.style.display = 'none';
          tip.classList.remove('has-thumb');
          return false;
        }
        const sp = this._trickSpec;
        const perSheet = sp.cols * sp.rows;
        let idx = Math.max(0, Math.floor((sec * 1000) / sp.intervalMs));
        if (sp.thumbCount > 0 && idx >= sp.thumbCount) idx = sp.thumbCount - 1;
        const sheetIdx = Math.floor(idx / perSheet);
        const inSheet = idx % perSheet;
        const col = inSheet % sp.cols;
        const row = Math.floor(inSheet / sp.cols);
        const sheetUrl = this.api.authedUrl('/Videos/' + this.item.Id + '/Trickplay/' + encodeURIComponent(sp.widthKey) + '/' + sheetIdx + '.jpg');
        if (this._trickFailed.has(sheetUrl)) {
          trickThumb.style.display = 'none';
          tip.classList.remove('has-thumb');
          return false;
        }
        const thumbW = 168;
        const thumbH = 94;
        const paint = (c, rw, url) => {
          trickThumb.style.backgroundImage = 'url("' + url + '")';
          trickThumb.style.backgroundSize = (sp.cols * thumbW) + 'px ' + (sp.rows * thumbH) + 'px';
          trickThumb.style.backgroundPosition = '-' + (c * thumbW) + 'px -' + (rw * thumbH) + 'px';
          trickThumb.style.display = 'block';
          tip.classList.add('has-thumb');
        };
        if (this._trickLoaded.has(sheetUrl)) {
          paint(col, row, sheetUrl);
          return true;
        }
        if (typeof global.Image === 'function' && !this._trickPending.has(sheetUrl)) {
          this._trickPending.add(sheetUrl);
          const probe = new global.Image();
          probe.onload = () => {
            this._trickPending.delete(sheetUrl);
            this._trickLoaded.add(sheetUrl);
            if (!this.closed && tip.classList.contains('visible')) paint(col, row, sheetUrl);
          };
          probe.onerror = () => {
            this._trickPending.delete(sheetUrl);
            this._trickFailed.add(sheetUrl);
            if (!this.closed) {
              trickThumb.style.display = 'none';
              tip.classList.remove('has-thumb');
            }
          };
          probe.src = sheetUrl;
        }
        return false;
      };
      const showTip = (frac, sec, rect) => {
        let chap = '';
        for (const c of this.chapters) {
          if (sec >= c.StartPositionTicks / TICKS_PER_SEC) chap = c.Name;
        }
        const label = chap ? fmtTime(sec) + ' · ' + chap : fmtTime(sec);
        if (tipLabel) tipLabel.textContent = label;
        else tip.textContent = label;
        const hasThumb = applyTrickplayThumb(sec);
        const halfW = hasThumb ? 96 : 52;
        const px = Math.max(halfW, Math.min(rect.width - halfW, frac * rect.width));
        tip.style.left = px + 'px';
        tip.classList.add('visible');
      };

      let dragging = false;
      let dragSec = 0;
      tl.addEventListener('pointerdown', (ev) => {
        dragging = true;
        tl.classList.add('scrubbing');
        try { tl.setPointerCapture(ev.pointerId); } catch (_) {}
        const { frac, sec, rect } = posToSec(ev);
        dragSec = sec;
        showTip(frac, sec, rect);
        this._updateTimeUI(sec, this.durationSec || v.duration || 0);
        this._pokeHud(true);
      });
      tl.addEventListener('pointermove', (ev) => {
        const { frac, sec, rect } = posToSec(ev);
        if (dragging) {
          dragSec = sec;
          showTip(frac, sec, rect);
          this._updateTimeUI(sec, this.durationSec || v.duration || 0);
        } else if (ev.pointerType === 'mouse') {
          showTip(frac, sec, rect);
        }
      });
      const endScrub = (ev) => {
        if (!dragging) return;
        dragging = false;
        tl.classList.remove('scrubbing');
        tip.classList.remove('visible');
        try { tl.releasePointerCapture(ev.pointerId); } catch (_) {}
        this.seekTo(dragSec);
        this._pokeHud();
      };
      tl.addEventListener('pointerup', endScrub);
      tl.addEventListener('pointercancel', endScrub);
      tl.addEventListener('pointerleave', () => { if (!dragging) tip.classList.remove('visible'); });

      // HUD visibility on real mouse movement only (never touch-synthesized mousemove)
      const stage = r.querySelector('#fp-stage');
      stage.addEventListener('pointermove', (ev) => {
        if (ev.pointerType === 'mouse') this._pokeHud();
      });
      const hudEl = r.querySelector('#fp-hud');
      if (hudEl) {
        hudEl.addEventListener('pointerdown', () => {
          if (hudEl.classList.contains('visible')) this._pokeHud();
        });
      }
    }

    _pokeHud(keep) {
      const hud = this.root && this.root.querySelector('#fp-hud');
      if (!hud) return;
      hud.classList.add('visible');
      this.root.style.cursor = 'default';
      if (this.hudTimer) clearTimeout(this.hudTimer);
      if (!keep) {
        this.hudTimer = setTimeout(() => {
          if (!this.closed && this.video && !this.video.paused && !this.openPopover) {
            hud.classList.remove('visible');
            this.root.style.cursor = 'none';
          }
        }, 3200);
      }
    }

    _togglePlay() {
      if (!this.video) return;
      if (this.video.paused) this.video.play().catch(() => {});
      else this.video.pause();
    }

    _toggleFullscreen() {
      if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
      else if (this.root && this.root.requestFullscreen) this.root.requestFullscreen().catch(() => {});
    }

    _handleKey(e) {
      if (this.closed) return;
      if (e.target && (e.target.tagName === 'INPUT' || e.target.tagName === 'TEXTAREA')) return;
      const k = e.key;
      if (k === 'Escape') {
        if (this.openPopover) this._closePopover();
        else if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
        else this.close();
        e.preventDefault();
      } else if (k === ' ' || k === 'k' || k === 'K') {
        this._togglePlay(); this._pokeHud(); e.preventDefault();
      } else if (k === 'ArrowLeft') {
        this.seekTo((this.video.currentTime || 0) - 10); this._flashSeek('-10s', 'left'); this._pokeHud(); e.preventDefault();
      } else if (k === 'ArrowRight') {
        this.seekTo((this.video.currentTime || 0) + 10); this._flashSeek('+10s', 'right'); this._pokeHud(); e.preventDefault();
      } else if (k === 'j' || k === 'J') {
        this.seekTo((this.video.currentTime || 0) - 15); this._flashSeek('-15s', 'left'); this._pokeHud(); e.preventDefault();
      } else if (k === 'l' || k === 'L') {
        this.seekTo((this.video.currentTime || 0) + 15); this._flashSeek('+15s', 'right'); this._pokeHud(); e.preventDefault();
      } else if (k === 'ArrowUp') {
        this.video.muted = false;
        this.video.volume = Math.min(1, this.video.volume + 0.05);
        this._syncVolumeUI();
        this._toast('Volume ' + Math.round(this.video.volume * 100) + '%');
        this._pokeHud();
        e.preventDefault();
      } else if (k === 'ArrowDown') {
        this.video.muted = false;
        this.video.volume = Math.max(0, this.video.volume - 0.05);
        this._syncVolumeUI();
        this._toast('Volume ' + Math.round(this.video.volume * 100) + '%');
        this._pokeHud();
        e.preventDefault();
      } else if (k === 'm' || k === 'M') {
        this.video.muted = !this.video.muted;
        this._syncVolumeUI();
        this._toast(this.video.muted ? 'Muted' : 'Unmuted');
        this._pokeHud();
        e.preventDefault();
      } else if (k === 'f' || k === 'F') {
        this._toggleFullscreen(); e.preventDefault();
      } else if (k === 'c' || k === 'C') {
        this._togglePopover('subs'); e.preventDefault();
      } else if (k === 's' || k === 'S') {
        const b = this.root.querySelector('#fp-skip-btn');
        if (b && b.classList.contains('visible')) b.click();
        e.preventDefault();
      } else if (k === 'n' || k === 'N') {
        if (this.nextEpisode) this._playOtherEpisode(this.nextEpisode);
        e.preventDefault();
      } else if (k === 'p' || k === 'P') {
        const pb = this.root.querySelector('#fp-pip');
        if (pb) pb.click();
        e.preventDefault();
      } else if (k === 'i' || k === 'I') {
        this.showStats = !this.showStats; this._updateStatsHud(); e.preventDefault();
      }
    }

    _showLoading(txt) {
      const el = this.root && this.root.querySelector('#fp-loading');
      if (!el) return;
      el.querySelector('#fp-loading-txt').textContent = txt || 'Loading...';
      el.style.display = 'flex';
    }

    _hideLoading() {
      const el = this.root && this.root.querySelector('#fp-loading');
      if (el) el.style.display = 'none';
    }

    _showError(title, msg) {
      this._hideLoading();
      const el = this.root && this.root.querySelector('#fp-error');
      if (!el) return;
      el.querySelector('#fp-err-title').textContent = title;
      el.querySelector('#fp-err-msg').textContent = msg;
      el.style.display = 'flex';
    }

    _hideError() {
      const el = this.root && this.root.querySelector('#fp-error');
      if (el) el.style.display = 'none';
    }

    _toast(msg) {
      const el = this.root && this.root.querySelector('#fp-toast');
      if (!el) return;
      el.textContent = msg;
      el.classList.add('visible');
      clearTimeout(this._toastTimer);
      this._toastTimer = setTimeout(() => el.classList.remove('visible'), 2600);
    }

    _teardownEngine() {
      this.workerReady = false;
      this.workerPaused = false;
      if (this.worker) {
        try { this.worker.postMessage({ cmd: 'stop' }); this.worker.terminate(); } catch (_) {}
        this.worker = null;
      }
      this._stopWasmAudio();
      this.videoSB = null;
      this.audioSB = null;
      this.videoQueue = [];
      this.audioQueue = [];
      this.ms = null;
      if (this.msUrl) {
        try { URL.revokeObjectURL(this.msUrl); } catch (_) {}
        this.msUrl = null;
      }
      if (this.video) {
        if (this._directErrHandler) {
          this.video.removeEventListener('error', this._directErrHandler);
          this._directErrHandler = null;
        }
        if (this._directMetaHandler) {
          this.video.removeEventListener('loadedmetadata', this._directMetaHandler);
          this._directMetaHandler = null;
        }
        try { this.video.pause(); this.video.removeAttribute('src'); this.video.load(); } catch (_) {}
      }
    }

    async _acquireWakeLock() {
      if (this.closed || this.wakeLock || !navigator.wakeLock || !navigator.wakeLock.request) return;
      try {
        const wl = await navigator.wakeLock.request('screen');
        if (this.closed) { wl.release().catch(() => {}); return; }
        this.wakeLock = wl;
        wl.addEventListener('release', () => { if (this.wakeLock === wl) this.wakeLock = null; });
      } catch (_) {}
    }

    _releaseWakeLock() {
      if (this.wakeLock) {
        const wl = this.wakeLock;
        this.wakeLock = null;
        wl.release().catch(() => {});
      }
    }

    _updateMediaSession() {
      if (!('mediaSession' in navigator) || !this.item) return;
      try {
        const posterId = this.item.SeriesId || this.item.Id;
        const artworkUrl = location.origin + '/Items/' + posterId + '/Images/Primary';
        const title = this.item.Type === 'Episode' ? this.item.Name : this._displayTitle();
        const artist = this.item.Type === 'Episode' ? (this.item.SeriesName || 'Tektifin') : 'Tektifin';
        const album = this.item.Type === 'Episode' && this.item.ParentIndexNumber != null
          ? 'Season ' + this.item.ParentIndexNumber
          : '';
        navigator.mediaSession.metadata = new MediaMetadata({
          title,
          artist,
          album,
          artwork: [{ src: artworkUrl, sizes: '512x512', type: 'image/jpeg' }],
        });
        navigator.mediaSession.setActionHandler('play', () => this.video && this.video.play().catch(() => {}));
        navigator.mediaSession.setActionHandler('pause', () => this.video && this.video.pause());
        navigator.mediaSession.setActionHandler('seekbackward', () => this.seekTo((this.video.currentTime || 0) - 10));
        navigator.mediaSession.setActionHandler('seekforward', () => this.seekTo((this.video.currentTime || 0) + 10));
        navigator.mediaSession.setActionHandler('previoustrack', this.prevEpisode ? () => this._playOtherEpisode(this.prevEpisode) : null);
        navigator.mediaSession.setActionHandler('nexttrack', this.nextEpisode ? () => this._playOtherEpisode(this.nextEpisode) : null);
      } catch (_) {}
    }

    _setMediaPlaybackState(state) {
      if ('mediaSession' in navigator) {
        try { navigator.mediaSession.playbackState = state; } catch (_) {}
      }
    }

    async close() {
      if (this.closed) return;
      this.closed = true;
      document.body.classList.remove('player-open');
      this._releaseWakeLock();
      this._setMediaPlaybackState('none');
      document.removeEventListener('keydown', this._onKeyDown);
      document.removeEventListener('visibilitychange', this._onVisibility);
      if (this._onFsChange) {
        document.removeEventListener('fullscreenchange', this._onFsChange);
        this._onFsChange = null;
      }
      window.removeEventListener('beforeunload', this._onUnload);
      if (this.hudTimer) { clearTimeout(this.hudTimer); this.hudTimer = null; }
      if (this._seekFlashTimer) { clearTimeout(this._seekFlashTimer); this._seekFlashTimer = null; }
      if (this.progressTimer) { clearInterval(this.progressTimer); this.progressTimer = null; }
      if (this.bufferTimer) { clearInterval(this.bufferTimer); this.bufferTimer = null; }
      if (document.fullscreenElement) document.exitFullscreen().catch(() => {});

      await this._reportProgress(true);
      this._teardownEngine();
      if (this.subEngine) {
        this.subEngine.destroy();
        this.subEngine = null;
      }
      if (this.root) {
        this.root.remove();
        this.root = null;
      }
      this.onClose();
    }
  }

  global.FinPlayer = FinPlayer;
})(window);
