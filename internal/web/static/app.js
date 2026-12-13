// Tektifin v1.7.0 — Obsidian Liquid Glass & Dynamic Ambient Embedded Web UI (Zero Build Step, Zero Server Transcoding)
(function (global) {
  'use strict';

  const TICKS_PER_SEC = 10000000;
  const STORAGE_KEY = 'tektifin_web_session_v1';
  const DEVICE_KEY = 'tektifin_web_device_id';
  const DENSITY_KEY = 'tektifin_grid_density';
  const LEGACY_STORAGE_KEY = 'finlite_web_session_v1';
  const LEGACY_DEVICE_KEY = 'finlite_web_device_id';

  // Transparently migrates pre-rename localStorage keys so signed-in browsers stay authenticated.
  function readMigrated(primary, legacy) {
    const val = localStorage.getItem(primary);
    if (val !== null) return val;
    const old = localStorage.getItem(legacy);
    if (old !== null) {
      localStorage.setItem(primary, old);
      return old;
    }
    return null;
  }

  const ico = (name, cls) => (global.FinIcons ? global.FinIcons.svg(name, cls) : '');
  const brandMark = (size) => (global.FinIcons && global.FinIcons.brand ? global.FinIcons.brand(size) : ico('play'));

  function getDeviceId() {
    let id = readMigrated(DEVICE_KEY, LEGACY_DEVICE_KEY);
    if (!id) {
      id = 'web-' + Math.random().toString(36).slice(2, 10) + Date.now().toString(36);
      localStorage.setItem(DEVICE_KEY, id);
    }
    return id;
  }

  function esc(str) {
    return String(str == null ? '' : str).replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
    }[c]));
  }

  function fmtDuration(ticks) {
    if (!ticks || ticks <= 0) return '';
    const secs = Math.round(ticks / TICKS_PER_SEC);
    if (secs < 60) return Math.max(1, secs) + 's';
    const mins = Math.round(secs / 60);
    if (mins < 60) return mins + 'm';
    const h = Math.floor(mins / 60);
    const m = mins % 60;
    return h + 'h' + (m ? ' ' + m + 'm' : '');
  }

  function fmtRemaining(item) {
    const ud = item && item.UserData;
    if (!ud || !ud.PlaybackPositionTicks || !item.RunTimeTicks) return '';
    const rem = item.RunTimeTicks - ud.PlaybackPositionTicks;
    if (rem <= 60 * TICKS_PER_SEC) return '';
    return fmtDuration(rem) + ' left';
  }

  function fmtTimeSec(sec) {
    if (!sec || sec < 0) return '0:00';
    const s = Math.floor(sec);
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const r = s % 60;
    return h > 0
      ? h + ':' + String(m).padStart(2, '0') + ':' + String(r).padStart(2, '0')
      : m + ':' + String(r).padStart(2, '0');
  }

  function fmtBytes(n) {
    if (!n) return '';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0, v = n;
    while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return v.toFixed(v >= 10 || i < 2 ? 0 : 1) + ' ' + u[i];
  }

  function toast(msg) {
    const el = document.getElementById('global-toast');
    if (!el) return;
    el.textContent = msg;
    el.classList.add('visible');
    clearTimeout(toast._t);
    toast._t = setTimeout(() => el.classList.remove('visible'), 2900);
  }

  function getBlurHashData(item, kind, w, h) {
    if (!item || !item.ImageBlurHashes || !global.FinBlurHash) return '';
    const map = item.ImageBlurHashes[kind];
    if (!map) return '';
    const vals = Object.values(map);
    if (!vals.length || !vals[0]) return '';
    return global.FinBlurHash.toDataURL(vals[0], w || 24, h || 36);
  }

  function primaryImgUrl(item, fallbackSeries) {
    if (!item) return '';
    if (item.ImageTags && item.ImageTags.Primary) {
      return '/Items/' + item.Id + '/Images/Primary?tag=' + encodeURIComponent(item.ImageTags.Primary);
    }
    if (fallbackSeries && item.SeriesId) {
      return '/Items/' + item.SeriesId + '/Images/Primary' + (item.SeriesPrimaryImageTag ? '?tag=' + encodeURIComponent(item.SeriesPrimaryImageTag) : '');
    }
    if (item.Type === 'BoxSet') return '/Items/' + item.Id + '/Images/Primary';
    return '';
  }

  function backdropImgUrl(item) {
    if (!item) return '';
    if (item.BackdropImageTags && item.BackdropImageTags.length) {
      return '/Items/' + item.Id + '/Images/Backdrop?tag=' + encodeURIComponent(item.BackdropImageTags[0]);
    }
    if (item.SeriesId) return '/Items/' + item.SeriesId + '/Images/Backdrop';
    if (item.ImageTags && item.ImageTags.Primary) return '/Items/' + item.Id + '/Images/Primary?tag=' + encodeURIComponent(item.ImageTags.Primary);
    return '';
  }

  function logoImgUrl(item) {
    if (!item || !item.ImageTags || !item.ImageTags.Logo) return '';
    return '/Items/' + item.Id + '/Images/Logo?tag=' + encodeURIComponent(item.ImageTags.Logo);
  }

  function extractItemRGB(item) {
    if (!item || !item.ImageBlurHashes || !global.FinBlurHash || typeof global.FinBlurHash.extractColor !== 'function') return '';
    const kinds = ['Backdrop', 'Primary'];
    for (const k of kinds) {
      const map = item.ImageBlurHashes[k];
      if (!map) continue;
      const vals = Object.values(map);
      if (vals.length && vals[0]) {
        const col = global.FinBlurHash.extractColor(vals[0]);
        if (col && col.css) return col.css;
        if (typeof col === 'string' && col) return col;
      }
    }
    return '';
  }

  function setAmbientFromItem(item) {
    const rgb = item ? extractItemRGB(item) : '';
    document.documentElement.style.setProperty('--ambient-rgb', rgb || '232, 168, 73');
  }

  // ============================================================
  // Jellyfin 10.10 REST Client (FinAPI)
  // ============================================================
  class FinAPI {
    constructor() {
      this.token = '';
      this.user = null;
      this.serverInfo = null;
      this.views = [];
      this.deviceId = getDeviceId();
      try {
        const saved = JSON.parse(readMigrated(STORAGE_KEY, LEGACY_STORAGE_KEY) || 'null');
        if (saved && saved.token) this.token = saved.token;
      } catch (_) {}
    }

    authHeader() {
      const dev = navigator.userAgent.includes('Mobile') ? 'Mobile Browser' : 'Web Browser';
      let h = 'MediaBrowser Client="Tektifin Web", Device="' + dev + '", DeviceId="' + this.deviceId + '", Version="1.7.0"';
      if (this.token) h += ', Token="' + this.token + '"';
      return h;
    }

    authedUrl(path) {
      if (!path) return '';
      const sep = path.includes('?') ? '&' : '?';
      return path + sep + 'ApiKey=' + encodeURIComponent(this.token);
    }

    async req(method, path, body, opts = {}) {
      const headers = Object.assign({ 'X-Emby-Authorization': this.authHeader() }, opts.headers || {});
      let payload;
      if (body !== undefined && body !== null) {
        if (body instanceof Blob || body instanceof ArrayBuffer || body instanceof Uint8Array) {
          payload = body;
        } else {
          headers['Content-Type'] = 'application/json';
          payload = JSON.stringify(body);
        }
      }
      const resp = await fetch(path, { method, headers, body: payload });
      if (resp.status === 401 && !opts.allow401) {
        this.clearSession();
        App.renderLogin();
        throw new Error('Session expired — please sign in again');
      }
      if (!resp.ok) {
        const txt = await resp.text().catch(() => '');
        throw new Error(txt.trim() || ('HTTP ' + resp.status));
      }
      if (resp.status === 204) return null;
      const ct = resp.headers.get('Content-Type') || '';
      if (ct.includes('application/json')) return resp.json();
      return resp.text();
    }

    saveSession(token, user) {
      this.token = token;
      this.user = user;
      localStorage.setItem(STORAGE_KEY, JSON.stringify({ token }));
    }

    clearSession() {
      this.token = '';
      this.user = null;
      this.views = [];
      localStorage.removeItem(STORAGE_KEY);
      localStorage.removeItem(LEGACY_STORAGE_KEY);
    }

    async publicInfo() {
      this.serverInfo = await this.req('GET', '/System/Info/Public', null, { allow401: true });
      return this.serverInfo;
    }
    publicUsers() { return this.req('GET', '/Users/Public', null, { allow401: true }); }
    async login(username, password) {
      const res = await this.req('POST', '/Users/AuthenticateByName', { Username: username, Pw: password }, { allow401: true });
      this.saveSession(res.AccessToken, res.User);
      return res;
    }
    async logout() {
      try { await this.req('POST', '/Sessions/Logout'); } catch (_) {}
      this.clearSession();
    }
    async me() {
      this.user = await this.req('GET', '/Users/Me', null, { allow401: true });
      return this.user;
    }
    async getViews() {
      const res = await this.req('GET', '/Users/' + this.user.Id + '/Views');
      this.views = (res && res.Items) || [];
      return this.views;
    }
    getResume(limit = 16) { return this.req('GET', '/Users/' + this.user.Id + '/Items/Resume?Limit=' + limit); }
    hideFromResume(itemId) { return this.req('POST', '/Users/' + this.user.Id + '/Items/' + itemId + '/HideFromResume?hide=true'); }
    getNextUp(limit = 16) { return this.req('GET', '/Shows/NextUp?Limit=' + limit); }
    getLatest(parentId, limit = 16) {
      const q = parentId ? '?ParentId=' + encodeURIComponent(parentId) + '&Limit=' + limit : '?Limit=' + limit;
      return this.req('GET', '/Users/' + this.user.Id + '/Items/Latest' + q);
    }
    getRecommendations() { return this.req('GET', '/Movies/Recommendations'); }
    getSuggestions(limit = 16) { return this.req('GET', '/Users/' + this.user.Id + '/Suggestions?Limit=' + limit); }
    getLocalTrailers(id) { return this.req('GET', '/Users/' + this.user.Id + '/Items/' + id + '/LocalTrailers'); }
    getSpecialFeatures(id) { return this.req('GET', '/Users/' + this.user.Id + '/Items/' + id + '/SpecialFeatures'); }
    getThemeSongs(id) { return this.req('GET', '/Users/' + this.user.Id + '/Items/' + id + '/ThemeSongs'); }
    getUpcoming(limit = 40) { return this.req('GET', '/Shows/Upcoming?Limit=' + limit); }
    getFilters(parentId) { return this.req('GET', '/Items/Filters' + (parentId ? '?ParentId=' + encodeURIComponent(parentId) : '')); }
    queryItems(params) {
      const usp = new URLSearchParams();
      for (const [k, v] of Object.entries(params || {})) {
        if (v !== undefined && v !== null && v !== '') usp.set(k, String(v));
      }
      return this.req('GET', '/Users/' + this.user.Id + '/Items?' + usp.toString());
    }
    getItem(id) { return this.req('GET', '/Users/' + this.user.Id + '/Items/' + id); }
    getSeasons(seriesId) { return this.req('GET', '/Shows/' + seriesId + '/Seasons'); }
    getEpisodes(seriesId, opts = {}) {
      const usp = new URLSearchParams();
      if (opts.seasonId) usp.set('seasonId', opts.seasonId);
      if (opts.adjacentTo) usp.set('adjacentTo', opts.adjacentTo);
      if (opts.limit) usp.set('limit', String(opts.limit));
      return this.req('GET', '/Shows/' + seriesId + '/Episodes?' + usp.toString());
    }
    getSimilar(id, limit = 12) { return this.req('GET', '/Items/' + id + '/Similar?Limit=' + limit); }
    searchHints(term, limit = 12) { return this.req('GET', '/Search/Hints?searchTerm=' + encodeURIComponent(term) + '&limit=' + limit); }
    playbackInfo(id) { return this.req('POST', '/Items/' + id + '/PlaybackInfo', {}); }
    directUrl(id, mediaSourceId) {
      const q = mediaSourceId ? '?mediaSourceId=' + encodeURIComponent(mediaSourceId) : '';
      return this.req('GET', '/Videos/' + id + '/DirectUrl' + q);
    }
    mediaSegments(id) { return this.req('GET', '/MediaSegments/' + id); }
    reportPlayback(kind, payload) {
      const path = kind === 'stopped' ? '/Sessions/Playing/Stopped' : (kind === 'start' ? '/Sessions/Playing' : '/Sessions/Playing/Progress');
      return this.req('POST', path, payload);
    }
    setPlayed(id, played) { return this.req(played ? 'POST' : 'DELETE', '/Users/' + this.user.Id + '/PlayedItems/' + id); }
    setFavorite(id, fav) { return this.req(fav ? 'POST' : 'DELETE', '/Users/' + this.user.Id + '/FavoriteItems/' + id); }
    searchRemoteSubtitles(id, lang) { return this.req('GET', '/Items/' + id + '/RemoteSearch/Subtitles/' + encodeURIComponent(lang || 'eng')); }
    downloadRemoteSubtitle(id, token) { return this.req('POST', '/Items/' + id + '/RemoteSearch/Subtitles/' + encodeURIComponent(token)); }
    listPlaylists() { return this.req('GET', '/Playlists'); }
    createPlaylist(name, ids) { return this.req('POST', '/Playlists', { Name: name, Ids: ids || [] }); }
    updatePlaylist(id, name, overview) { return this.req('POST', '/Playlists/' + id, { Name: name, Overview: overview || '' }); }
    getPlaylistItems(id) { return this.req('GET', '/Playlists/' + id + '/Items'); }
    addPlaylistItems(id, ids) { return this.req('POST', '/Playlists/' + id + '/Items?ids=' + encodeURIComponent(ids.join(','))); }
    removePlaylistItems(id, ids) { return this.req('DELETE', '/Playlists/' + id + '/Items?entryIds=' + encodeURIComponent(ids.join(','))); }
    movePlaylistItem(plId, itemId, newIndex) { return this.req('POST', '/Playlists/' + plId + '/Items/' + encodeURIComponent(itemId) + '/Move/' + newIndex); }
    listCollections() { return this.req('GET', '/Collections'); }
    createCollection(name, ids) { return this.req('POST', '/Collections?name=' + encodeURIComponent(name) + (ids && ids.length ? '&ids=' + encodeURIComponent(ids.join(',')) : '')); }
    getCollectionItems(id) { return this.req('GET', '/Collections/' + id + '/Items'); }
    addCollectionItems(id, ids) { return this.req('POST', '/Collections/' + id + '/Items?ids=' + encodeURIComponent(ids.join(','))); }
    removeCollectionItems(id, ids) { return this.req('DELETE', '/Collections/' + id + '/Items?ids=' + encodeURIComponent(ids.join(','))); }
    deleteItem(id) { return this.req('DELETE', '/Items/' + id); }
    authorizeQuickConnect(code) { return this.req('POST', '/QuickConnect/Authorize?code=' + encodeURIComponent(code.trim())); }
    updateUserConfig(cfg) { return this.req('POST', '/Users/' + this.user.Id + '/Configuration', cfg); }
    changePassword(curPw, newPw) { return this.req('POST', '/Users/' + this.user.Id + '/Password', { CurrentPw: curPw, NewPw: newPw }, { allow401: true }); }
    uploadAvatar(blob) { return this.req('POST', '/Users/' + this.user.Id + '/Images/Primary', blob, { headers: { 'Content-Type': blob.type || 'image/png' } }); }
    deleteAvatar() { return this.req('DELETE', '/Users/' + this.user.Id + '/Images/Primary'); }
    listDevices() { return this.req('GET', '/Devices'); }
    deleteDevice(id) { return this.req('DELETE', '/Devices?id=' + encodeURIComponent(id)); }
    refreshItem(id) { return this.req('POST', '/Items/' + id + '/Refresh'); }
    remoteSearch(kind, name, year) {
      return this.req('POST', '/Items/RemoteSearch/' + kind, { SearchInfo: { Name: name, Year: year ? parseInt(year, 10) : undefined } });
    }
    applyRemoteSearch(id, resObj) { return this.req('POST', '/Items/RemoteSearch/Apply/' + id, resObj); }
  }

  // ============================================================
  // Editorial Card, Skeleton & Rail Builders
  // ============================================================
  function buildCard(item, opts = {}) {
    const wide = !!opts.wide;
    const isEp = item.Type === 'Episode';
    const isPlayable = item.Type === 'Movie' || item.Type === 'Episode';
    const imgUrl = wide && isEp
      ? (primaryImgUrl(item, false) || backdropImgUrl(item) || primaryImgUrl(item, true))
      : (wide ? (backdropImgUrl(item) || primaryImgUrl(item, true)) : primaryImgUrl(item, true));
    const bh = getBlurHashData(item, wide ? 'Backdrop' : 'Primary', wide ? 32 : 20, wide ? 18 : 30)
      || getBlurHashData(item, 'Primary', wide ? 32 : 20, wide ? 18 : 30);

    let title = item.Name || 'Untitled';
    let subHtml = '';
    if (isEp) {
      const code = item.ParentIndexNumber != null && item.IndexNumber != null
        ? 'S' + String(item.ParentIndexNumber).padStart(2, '0') + 'E' + String(item.IndexNumber).padStart(2, '0')
        : '';
      title = item.SeriesName || item.Name;
      subHtml = [code ? '<span class="mono">' + esc(code) + '</span>' : '', esc(item.Name)].filter(Boolean).join(' · ');
    } else if (item.Type === 'BoxSet' || item.Type === 'Playlist') {
      subHtml = '<span class="mono">' + (item.ChildCount || 0) + ' titles</span>';
    } else {
      const bits = [];
      if (item.ProductionYear) bits.push('<span class="mono">' + item.ProductionYear + '</span>');
      if (item.CommunityRating) bits.push('<span class="star">&#9733;</span> <span class="mono">' + item.CommunityRating.toFixed(1) + '</span>');
      subHtml = bits.join(' · ');
    }

    const ud = item.UserData || {};
    const pct = ud.PlayedPercentage || (ud.PlaybackPositionTicks && item.RunTimeTicks ? (ud.PlaybackPositionTicks / item.RunTimeTicks) * 100 : 0);
    const remStr = wide ? fmtRemaining(item) : '';
    const cardRgb = extractItemRGB(item);

    let wideEyebrow = '';
    let wideSub = '';
    if (wide) {
      if (opts.eyebrow) {
        wideEyebrow = opts.eyebrow;
        wideSub = item.RunTimeTicks ? fmtDuration(item.RunTimeTicks) : '';
      } else if (isEp) {
        const code = item.ParentIndexNumber != null && item.IndexNumber != null
          ? 'S' + String(item.ParentIndexNumber).padStart(2, '0') + 'E' + String(item.IndexNumber).padStart(2, '0')
          : '';
        wideEyebrow = [code, remStr].filter(Boolean).join(' · ');
        wideSub = item.Name || '';
      } else {
        wideEyebrow = [item.ProductionYear || '', remStr || (item.RunTimeTicks ? fmtDuration(item.RunTimeTicks) : '')].filter(Boolean).join(' · ');
        wideSub = item.CommunityRating ? '★ ' + item.CommunityRating.toFixed(1) : '';
      }
    }

    const card = document.createElement('div');
    card.className = 'card' + (wide ? ' card-wide' : '');
    if (cardRgb) card.style.setProperty('--card-rgb', cardRgb);
    card.innerHTML = `
      <div class="card-art" ${bh ? 'style="background-image:url(' + bh + ');background-size:cover"' : ''}>
        ${!imgUrl ? '<div class="card-fallback">' + ico('film', 'ico-lg') + '<span>' + esc(title) + '</span></div>' : '<img loading="lazy" alt="' + esc(title) + '">'}
        <div class="card-hover-play"><div class="play-circle">${ico('play')}</div></div>
        <div class="card-badge-tl">
          ${ud.UnplayedItemCount > 0 ? '<span class="card-pill amber">' + ud.UnplayedItemCount + '</span>' : ''}
          ${ud.Played && !ud.UnplayedItemCount ? '<span class="card-pill ok" title="Watched">' + ico('check', 'ico-xs') + '</span>' : ''}
        </div>
        <div class="card-badge-tr">
          ${opts.dismissible ? '<button class="card-dismiss" type="button" title="Remove from Continue Watching" aria-label="Remove from Continue Watching">' + ico('close', 'ico-sm') + '</button>' : ''}
        </div>
        ${wide ? `
          <div class="card-wide-caption">
            ${wideEyebrow ? '<div class="card-wide-eyebrow">' + esc(wideEyebrow) + '</div>' : ''}
            <div class="card-wide-title" title="${esc(title)}">${esc(title)}</div>
            ${wideSub ? '<div class="card-wide-sub">' + esc(wideSub) + '</div>' : ''}
          </div>
        ` : ''}
        ${pct > 1 && pct < 96 ? '<div class="card-prog"><div style="width:' + Math.min(100, pct).toFixed(1) + '%"></div></div>' : ''}
      </div>
      ${wide ? '' : `
        <div class="card-info">
          <div class="card-title" title="${esc(title)}">${esc(title)}</div>
          <div class="card-sub">${subHtml}</div>
        </div>
      `}
    `;

    const img = card.querySelector('img');
    if (img && imgUrl) {
      img.onload = () => img.classList.add('loaded');
      img.onerror = () => {
        img.remove();
        const fb = document.createElement('div');
        fb.className = 'card-fallback';
        fb.innerHTML = ico('film', 'ico-lg') + '<span>' + esc(title) + '</span>';
        card.querySelector('.card-art').prepend(fb);
      };
      img.src = imgUrl;
    }

    if (opts.dismissible) {
      const db = card.querySelector('.card-dismiss');
      if (db) {
        db.onclick = async (ev) => {
          ev.stopPropagation();
          try {
            await App.api.hideFromResume(item.Id);
            card.style.opacity = '0';
            card.style.transform = 'scale(0.92)';
            setTimeout(() => card.remove(), 180);
            toast('Removed from Continue Watching');
          } catch (e) { toast(e.message); }
        };
      }
    }

    card.onclick = () => {
      if (opts.playOnClick && (isPlayable || item.Type === 'Trailer' || item.Type === 'Video')) {
        App.playItem(item.Id);
      } else if (isEp && !opts.openSeries) {
        App.playItem(item.Id);
      } else {
        App.go('#/item/' + item.Id);
      }
    };
    return card;
  }

  function wireRailArrows(wrap) {
    const rail = wrap.querySelector('.rail');
    const btnL = wrap.querySelector('.rail-arrow.left');
    const btnR = wrap.querySelector('.rail-arrow.right');
    if (!rail || !btnL || !btnR) return;
    const sync = () => {
      const canL = rail.scrollLeft > 8;
      const canR = rail.scrollLeft + rail.clientWidth < rail.scrollWidth - 8;
      btnL.classList.toggle('can-scroll', canL);
      btnR.classList.toggle('can-scroll', canR);
      wrap.classList.toggle('fade-l', canL);
      wrap.classList.toggle('fade-r', canR);
    };
    btnL.onclick = () => rail.scrollBy({ left: -Math.max(280, rail.clientWidth * 0.8), behavior: 'smooth' });
    btnR.onclick = () => rail.scrollBy({ left: Math.max(280, rail.clientWidth * 0.8), behavior: 'smooth' });
    rail.addEventListener('scroll', sync, { passive: true });
    requestAnimationFrame(sync);
    setTimeout(sync, 260);
  }

  function renderRail(container, title, items, opts = {}) {
    if (!items || !items.length) return;
    const sec = document.createElement('section');
    sec.className = 'section';
    sec.innerHTML = `
      <div class="section-head">
        <h2 class="section-title">${esc(title)} <span class="section-kicker">${items.length}</span></h2>
        ${opts.seeAllHash ? '<a class="see-all-link" href="' + esc(opts.seeAllHash) + '">See All ' + ico('chevR', 'ico-xs') + '</a>' : ''}
      </div>
      <div class="rail-wrap">
        <button class="rail-arrow left" type="button" aria-label="Scroll left">${ico('chevL')}</button>
        <div class="rail"></div>
        <button class="rail-arrow right" type="button" aria-label="Scroll right">${ico('chevR')}</button>
      </div>
    `;
    const rail = sec.querySelector('.rail');
    for (const it of items) rail.appendChild(buildCard(it, opts));
    container.appendChild(sec);
    wireRailArrows(sec.querySelector('.rail-wrap'));
  }

  function homeSkeletonHtml() {
    const wideCards = Array.from({ length: 5 }, () => '<div class="skel skel-wide"></div>').join('');
    const posters = Array.from({ length: 8 }, () => '<div class="skel skel-poster"></div>').join('');
    return `
      <div class="skel-hero"></div>
      <div class="container">
        <div class="section"><div class="skel skel-line"></div><div class="skel-rail">${wideCards}</div></div>
        <div class="section"><div class="skel skel-line"></div><div class="skel-rail">${posters}</div></div>
      </div>
    `;
  }

  function gridSkeletonHtml(count) {
    return Array.from({ length: count || 12 }, () => '<div class="skel" style="aspect-ratio:2/3;border-radius:var(--radius-lg)"></div>').join('');
  }

  function avatarHtml(user, cls = '') {
    const initial = ((user && user.Name) || 'U').charAt(0).toUpperCase();
    if (user && user.PrimaryImageTag) {
      return '<div class="avatar ' + cls + '"><img src="/Users/' + user.Id + '/Images/Primary?tag=' + encodeURIComponent(user.PrimaryImageTag) + '" alt="' + esc(user.Name) + '"></div>';
    }
    return '<div class="avatar ' + cls + '">' + esc(initial) + '</div>';
  }

  // ============================================================
  // Application Controller (App)
  // ============================================================
  const App = {
    api: new FinAPI(),
    player: null,
    heroTimer: null,
    searchDebounce: null,
    browseState: {},
    _routeSeq: 0,
    _cmdOpen: false,
    _ws: null,
    _wsKeepAlive: null,
    _wsReconnect: null,
    _wsAttempt: 0,
    _wsRefreshTimer: null,
    _themeAudio: null,

    async boot() {
      try {
        await this.api.publicInfo();
        document.title = (this.api.serverInfo && this.api.serverInfo.ServerName) || 'Tektifin';
      } catch (_) {}

      if (this.api.token) {
        try {
          await this.api.me();
          await this.api.getViews();
          this.mountShell();
          this._bindHashChange();
          this.connectSocket();
          this.route();
          return;
        } catch (_) {
          this.api.clearSession();
        }
      }
      this.renderLogin();
    },

    stopThemeAudio() {
      if (this._themeAudio) {
        try {
          this._themeAudio.pause();
          this._themeAudio.src = '';
        } catch (_) {}
        this._themeAudio = null;
      }
    },

    _syncWsDot(live) {
      const dot = document.getElementById('ws-dot');
      if (!dot) return;
      dot.classList.toggle('live', !!live);
      dot.title = live ? 'Live sync connected' : 'Reconnecting live sync...';
    },

    connectSocket() {
      this.disconnectSocket();
      if (!this.api.token || typeof global.WebSocket === 'undefined') return;
      const proto = location.protocol === 'https:' ? 'wss://' : 'ws://';
      const url = proto + location.host + '/socket?api_key=' + encodeURIComponent(this.api.token) + '&deviceId=' + encodeURIComponent(this.api.deviceId);
      let ws;
      try {
        ws = new global.WebSocket(url);
      } catch (_) {
        return;
      }
      this._ws = ws;

      const scheduleRefresh = (reason) => {
        if (this.player && !this.player.closed) return;
        clearTimeout(this._wsRefreshTimer);
        this._wsRefreshTimer = setTimeout(() => {
          if (this.player && !this.player.closed) return;
          const h = location.hash || '#/home';
          if (reason === 'library') toast('Library updated');
          if (h === '#/home' || h === '' || h === '#') {
            this.renderHome(this._routeSeq);
          } else if (reason === 'userdata' && h === '#/favorites') {
            this.renderFavorites(this._routeSeq);
          }
        }, 1200);
      };

      ws.onopen = () => {
        if (this._ws !== ws) return;
        this._wsAttempt = 0;
        this._syncWsDot(true);
      };

      ws.onmessage = (ev) => {
        if (this._ws !== ws || !ev.data) return;
        try {
          const msg = JSON.parse(ev.data);
          if (msg.MessageType === 'ForceKeepAlive') {
            const sec = Math.max(15, Math.floor((Number(msg.Data) || 60) / 2));
            clearInterval(this._wsKeepAlive);
            this._wsKeepAlive = setInterval(() => {
              if (this._ws === ws && ws.readyState === 1) {
                try { ws.send(JSON.stringify({ MessageType: 'KeepAlive' })); } catch (_) {}
              }
            }, sec * 1000);
          } else if (msg.MessageType === 'UserDataChanged') {
            scheduleRefresh('userdata');
          } else if (msg.MessageType === 'LibraryChanged') {
            scheduleRefresh('library');
          }
        } catch (_) {}
      };

      ws.onclose = () => {
        if (this._ws !== ws) return;
        this._ws = null;
        clearInterval(this._wsKeepAlive);
        this._wsKeepAlive = null;
        this._syncWsDot(false);
        if (!this.api.token) return;
        const delay = Math.min(30000, 2000 * Math.pow(2, Math.min(4, this._wsAttempt++)));
        this._wsReconnect = setTimeout(() => this.connectSocket(), delay);
      };

      ws.onerror = () => {
        try { ws.close(); } catch (_) {}
      };
    },

    disconnectSocket() {
      clearInterval(this._wsKeepAlive);
      this._wsKeepAlive = null;
      clearTimeout(this._wsReconnect);
      this._wsReconnect = null;
      clearTimeout(this._wsRefreshTimer);
      this._wsRefreshTimer = null;
      if (this._ws) {
        const old = this._ws;
        this._ws = null;
        try { old.onclose = null; old.onerror = null; old.onmessage = null; old.close(); } catch (_) {}
      }
      this._syncWsDot(false);
    },

    _bindHashChange() {
      if (this._hashBound) return;
      this._hashBound = true;
      window.addEventListener('hashchange', () => this.route());
    },

    refreshShell() {
      this.mountShell();
      this.route();
    },

    go(hash) {
      this.closeDrawer();
      this.closeCommandPalette();
      if (location.hash === hash) this.route();
      else location.hash = hash;
    },

    _setTopbarSolid(isSolid) {
      const tb = document.getElementById('topbar');
      if (tb) tb.classList.toggle('solid', !!isSolid);
    },

    // ============================================================
    // LOGIN ATELIER
    // ============================================================
    async renderLogin() {
      clearInterval(this.heroTimer);
      this.disconnectSocket();
      this.stopThemeAudio();
      setAmbientFromItem(null);
      this.closeCommandPalette();
      document.body.classList.remove('drawer-open', 'player-open', 'modal-open');
      const app = document.getElementById('app');
      const serverName = (this.api.serverInfo && this.api.serverInfo.ServerName) || 'Tektifin';
      let users = [];
      try { users = await this.api.publicUsers(); } catch (_) {}

      app.innerHTML = `
        <div class="login-page">
          <div class="login-orb login-orb-a"></div>
          <div class="login-orb login-orb-b"></div>
          <div class="film-grain"></div>
          <div class="login-card">
            <div class="login-brand">
              <div class="brand-mark">${brandMark(36)}</div>
              <h1>${esc(serverName)}</h1>
            </div>
            <div class="login-kicker">Direct-Play Cinema Atelier</div>
            <p class="login-sub">Zero-transcode Jellyfin 10.10 media hub. Choose your profile or sign in to continue.</p>
            ${users && users.length ? '<div class="profile-grid" id="login-profiles"></div>' : ''}
            <form id="login-form">
              <div class="field">
                <label for="login-user">Username</label>
                <input class="input" id="login-user" autocomplete="username" required placeholder="Enter username">
              </div>
              <div class="field">
                <label for="login-pw">Password</label>
                <div class="pw-wrap">
                  <input class="input" id="login-pw" type="password" autocomplete="current-password" placeholder="Enter password">
                  <button class="pw-toggle" type="button" id="login-pw-eye" aria-label="Show password">${ico('eye')}</button>
                </div>
              </div>
              <div class="form-err" id="login-err"></div>
              <button class="btn btn-primary" style="width:100%;min-height:46px" type="submit" id="login-submit">Sign In</button>
            </form>
          </div>
        </div>
      `;

      const uIn = document.getElementById('login-user');
      const pIn = document.getElementById('login-pw');
      const eyeBtn = document.getElementById('login-pw-eye');
      eyeBtn.onclick = () => {
        const show = pIn.type === 'password';
        pIn.type = show ? 'text' : 'password';
        eyeBtn.innerHTML = show ? ico('eyeOff') : ico('eye');
        eyeBtn.setAttribute('aria-label', show ? 'Hide password' : 'Show password');
      };

      const grid = document.getElementById('login-profiles');
      if (grid && users && users.length) {
        users.forEach((u, idx) => {
          const tile = document.createElement('button');
          tile.type = 'button';
          tile.className = 'profile-tile';
          tile.innerHTML = avatarHtml(u, 'avatar-lg') + '<div class="profile-name">' + esc(u.Name) + '</div>';
          tile.onclick = () => {
            grid.querySelectorAll('.profile-tile').forEach((t) => t.classList.remove('selected'));
            tile.classList.add('selected');
            uIn.value = u.Name;
            pIn.focus();
          };
          grid.appendChild(tile);
          if (users.length === 1 && idx === 0) {
            tile.classList.add('selected');
            uIn.value = u.Name;
          }
        });
      }

      document.getElementById('login-form').onsubmit = async (ev) => {
        ev.preventDefault();
        const err = document.getElementById('login-err');
        const btn = document.getElementById('login-submit');
        err.textContent = '';
        btn.disabled = true;
        btn.textContent = 'Signing in...';
        try {
          await this.api.login(uIn.value.trim(), pIn.value);
          await this.api.getViews();
          this.mountShell();
          this._bindHashChange();
          this.connectSocket();
          this.go('#/home');
        } catch (e) {
          btn.disabled = false;
          btn.textContent = 'Sign In';
          err.textContent = e.message || 'Sign in failed';
        }
      };
    },

    // ============================================================
    // FLOATING SHELL (TOPBAR + DRAWER + MOBILE DOCK)
    // ============================================================
    mountShell() {
      const app = document.getElementById('app');
      const serverName = (this.api.serverInfo && this.api.serverInfo.ServerName) || 'Tektifin';
      const u = this.api.user;
      const isAdmin = !!(u && u.Policy && u.Policy.IsAdministrator);

      const realLibs = this.api.views.filter((v) => v.CollectionType !== 'boxsets');
      const hasCols = this.api.views.some((v) => v.CollectionType === 'boxsets');

      const libLinks = realLibs.map((v) =>
        '<a class="nav-link" data-nav="lib:' + esc(v.Id) + '" href="#/library/' + esc(v.Id) + '">' + esc(v.Name) + '</a>'
      ).join('');

      const drawerLibLinks = realLibs.map((v) =>
        '<a class="drawer-link" data-nav="lib:' + esc(v.Id) + '" href="#/library/' + esc(v.Id) + '">' + ico('folder') + '<span>' + esc(v.Name) + '</span></a>'
      ).join('');

      app.innerHTML = `
        <div class="topbar-wrap">
          <header class="topbar" id="topbar">
            <div class="nav-left">
              <a class="nav-logo" href="#/home">
                <span class="brand-mark">${brandMark(30)}</span>
                <span>${esc(serverName)}</span>
              </a>
              <nav class="nav-links desk-only" id="nav-links" aria-label="Primary">
                <a class="nav-link" data-nav="home" href="#/home">Home</a>
                ${libLinks}
                ${hasCols ? '<a class="nav-link nav-sec-desk" data-nav="collections" href="#/collections">Collections</a>' : ''}
                <a class="nav-link nav-sec-desk" data-nav="playlists" href="#/playlists">Playlists</a>
                <a class="nav-link" data-nav="favorites" href="#/favorites">Favorites</a>
                <a class="nav-link nav-sec-desk" data-nav="upcoming" href="#/upcoming">Upcoming</a>
              </nav>
              <div class="menu-wrap nav-more-wrap desk-only">
                <button class="nav-link" id="nav-more-btn" type="button">More ${ico('chevD', 'ico-sm')}</button>
                <div class="dropdown-menu left" id="nav-more-menu">
                  ${hasCols ? '<a class="dropdown-item" data-nav="collections" href="#/collections">' + ico('library', 'ico-sm') + '<span>Collections</span></a>' : ''}
                  <a class="dropdown-item" data-nav="playlists" href="#/playlists">${ico('chapters', 'ico-sm')}<span>Playlists</span></a>
                  <a class="dropdown-item" data-nav="upcoming" href="#/upcoming">${ico('calendar', 'ico-sm')}<span>Upcoming</span></a>
                </div>
              </div>
            </div>
            <div class="nav-right">
              <button class="cmd-trigger desk-only" id="btn-cmd-open" type="button" aria-label="Search library">
                ${ico('search', 'ico-sm')}
                <span class="cmd-trigger-text">Search titles...</span>
                <span class="kbd">/</span>
              </button>
              <button class="btn btn-ghost btn-icon desk-only" id="btn-qc" type="button" title="TV Quick Connect" aria-label="TV Quick Connect">${ico('tv')}</button>
              ${isAdmin ? '<a class="btn btn-ghost btn-icon desk-only" id="btn-admin-top" href="/admin" title="Admin Control Panel" aria-label="Admin Control Panel">' + ico('shield') + '</a>' : ''}
              <button class="btn btn-ghost btn-icon mob-only" id="btn-mob-search" type="button" aria-label="Search">${ico('search')}</button>
              <button class="btn btn-ghost btn-icon mob-only" id="btn-mob-menu" type="button" aria-label="Menu">${ico('menu')}</button>
              <span class="ws-dot desk-only ${this._ws && this._ws.readyState === 1 ? 'live' : ''}" id="ws-dot" title="Realtime sync"></span>
              <button class="user-pill" id="btn-account" type="button" aria-label="Account">
                ${avatarHtml(u, 'avatar-sm')}
                <span class="user-name">${esc(u ? u.Name : '')}</span>
              </button>
            </div>
          </header>
        </div>

        <div class="drawer-backdrop" id="drawer-backdrop"></div>
        <aside class="mobile-drawer" id="mobile-drawer" aria-label="Navigation menu">
          <div class="drawer-head">
            <div class="nav-logo">
              <span class="brand-mark">${brandMark(28)}</span>
              <span>${esc(serverName)}</span>
            </div>
            <button class="btn btn-ghost btn-icon" id="drawer-close" type="button" aria-label="Close menu">${ico('close')}</button>
          </div>
          <div class="drawer-section">Libraries</div>
          ${drawerLibLinks || '<div style="padding:8px 12px;color:var(--ink-2);font-size:13px">No libraries yet</div>'}
          <div class="drawer-section">Browse</div>
          <a class="drawer-link" data-nav="home" href="#/home">${ico('home')}<span>Home</span></a>
          <a class="drawer-link" data-nav="collections" href="#/collections">${ico('library')}<span>Collections</span></a>
          <a class="drawer-link" data-nav="playlists" href="#/playlists">${ico('chapters')}<span>Playlists</span></a>
          <a class="drawer-link" data-nav="favorites" href="#/favorites">${ico('heart')}<span>Favorites</span></a>
          <a class="drawer-link" data-nav="upcoming" href="#/upcoming">${ico('calendar')}<span>Upcoming</span></a>
          <div class="drawer-section">Tools</div>
          <button class="drawer-link" id="drawer-qc" type="button">${ico('tv')}<span>TV Quick Connect</span></button>
          ${isAdmin ? '<a class="drawer-link" href="/admin">' + ico('shield') + '<span>Admin Control Panel</span></a>' : ''}
        </aside>

        <main class="main" id="view-root"></main>

        <nav class="mobile-nav" id="mobile-nav" aria-label="Mobile navigation">
          <a class="mob-tab" data-mob-nav="home" href="#/home">${ico('home')}<span>Home</span></a>
          <button class="mob-tab" data-mob-nav="library" id="mob-tab-lib" type="button">${ico('library')}<span>Libraries</span></button>
          <button class="mob-tab" data-mob-nav="search" id="mob-tab-search" type="button">${ico('search')}<span>Search</span></button>
          <a class="mob-tab" data-mob-nav="favorites" href="#/favorites">${ico('heart')}<span>Favorites</span></a>
          <button class="mob-tab" data-mob-nav="more" id="mob-tab-more" type="button">${ico('menu')}<span>More</span></button>
        </nav>
      `;

      const navMoreBtn = document.getElementById('nav-more-btn');
      const navMoreMenu = document.getElementById('nav-more-menu');
      if (navMoreBtn && navMoreMenu) {
        navMoreBtn.onclick = (e) => { e.stopPropagation(); navMoreMenu.classList.toggle('open'); };
        navMoreMenu.querySelectorAll('a').forEach((a) => a.addEventListener('click', () => navMoreMenu.classList.remove('open')));
      }
      document.getElementById('btn-cmd-open').onclick = () => this.openCommandPalette();
      document.getElementById('btn-qc').onclick = () => this.openQuickConnectModal();
      document.getElementById('btn-account').onclick = () => this.openAccountModal();
      document.getElementById('btn-mob-menu').onclick = () => this.openDrawer();
      document.getElementById('drawer-close').onclick = () => this.closeDrawer();
      document.getElementById('drawer-backdrop').onclick = () => this.closeDrawer();
      document.getElementById('drawer-qc').onclick = () => { this.closeDrawer(); this.openQuickConnectModal(); };
      document.getElementById('btn-mob-search').onclick = () => this.openCommandPalette();
      document.getElementById('mob-tab-search').onclick = () => this.openCommandPalette();
      document.getElementById('mob-tab-more').onclick = () => this.openDrawer();
      document.getElementById('mob-tab-lib').onclick = () => {
        if (realLibs.length === 1) this.go('#/library/' + realLibs[0].Id);
        else this.openDrawer();
      };
      document.querySelectorAll('#mobile-drawer a.drawer-link').forEach((a) => {
        a.addEventListener('click', () => this.closeDrawer());
      });

      if (!this._globalListenersBound) {
        this._globalListenersBound = true;
        document.addEventListener('click', (e) => {
          document.querySelectorAll('.dropdown-menu.open').forEach((m) => {
            if (!e.target.closest('.menu-wrap')) m.classList.remove('open');
          });
        });
        window.addEventListener('scroll', () => {
          const tb = document.getElementById('topbar');
          if (tb) tb.classList.toggle('scrolled', window.scrollY > 24);
        }, { passive: true });
        document.addEventListener('keydown', (e) => {
          if (this.player && !this.player.closed) return;
          if ((e.metaKey || e.ctrlKey) && (e.key === 'k' || e.key === 'K')) {
            e.preventDefault();
            if (this._cmdOpen) this.closeCommandPalette();
            else if (this.api.user) this.openCommandPalette();
            return;
          }
          if (e.key === 'Escape') {
            if (this._cmdOpen) { this.closeCommandPalette(); return; }
            this.closeDrawer();
            this.closeModal();
            return;
          }
          if (e.key === '/' && !this._cmdOpen && this.api.user &&
              document.activeElement.tagName !== 'INPUT' &&
              document.activeElement.tagName !== 'TEXTAREA') {
            e.preventDefault();
            this.openCommandPalette();
          }
        });
      }
    },

    openDrawer() {
      this.closeCommandPalette();
      const d = document.getElementById('mobile-drawer');
      const b = document.getElementById('drawer-backdrop');
      if (d) d.classList.add('open');
      if (b) b.classList.add('open');
      document.body.classList.add('drawer-open');
    },

    closeDrawer() {
      const d = document.getElementById('mobile-drawer');
      const b = document.getElementById('drawer-backdrop');
      if (d) d.classList.remove('open');
      if (b) b.classList.remove('open');
      document.body.classList.remove('drawer-open');
    },

    // ============================================================
    // SPOTLIGHT COMMAND PALETTE (/ or Cmd+K)
    // ============================================================
    openCommandPalette() {
      this.closeDrawer();
      const cr = document.getElementById('cmd-root');
      if (!cr) return;
      this._cmdOpen = true;
      document.body.classList.add('modal-open');

      const realLibs = this.api.views.filter((v) => v.CollectionType !== 'boxsets');
      const isAdmin = !!(this.api.user && this.api.user.Policy && this.api.user.Policy.IsAdministrator);

      cr.innerHTML = `
        <div class="cmd-backdrop" id="cmd-bg">
          <div class="cmd-dialog" role="dialog" aria-modal="true" aria-label="Search library">
            <div class="cmd-input-row">
              ${ico('search')}
              <input class="cmd-input" id="cmd-input" placeholder="Search movies, series, episodes, or jump..." autocomplete="off">
              <button class="btn btn-ghost btn-icon" id="cmd-close" type="button" aria-label="Close search">${ico('close', 'ico-sm')}</button>
            </div>
            <div class="cmd-results" id="cmd-results"></div>
            <div class="cmd-foot">
              <div class="cmd-foot-hints">
                <span><span class="kbd">&uarr;</span><span class="kbd">&darr;</span> Navigate</span>
                <span><span class="kbd">&crarr;</span> Open</span>
                <span><span class="kbd">ESC</span> Close</span>
              </div>
              <span class="mono">TEKTIFIN</span>
            </div>
          </div>
        </div>
      `;

      const inp = document.getElementById('cmd-input');
      const resBox = document.getElementById('cmd-results');
      let activeIdx = 0;

      const quickActions = [
        { icon: 'home', title: 'Home', sub: 'Featured & Continue Watching', run: () => this.go('#/home') },
        ...realLibs.map((l) => ({ icon: 'folder', title: l.Name, sub: 'Browse library', run: () => this.go('#/library/' + l.Id) })),
        { icon: 'heart', title: 'Favorites', sub: 'Your favorited titles', run: () => this.go('#/favorites') },
        { icon: 'library', title: 'Collections', sub: 'Curated box sets', run: () => this.go('#/collections') },
        { icon: 'chapters', title: 'Playlists', sub: 'Custom queues', run: () => this.go('#/playlists') },
        { icon: 'calendar', title: 'Upcoming Episodes', sub: '30-day schedule', run: () => this.go('#/upcoming') },
        { icon: 'tv', title: 'TV Quick Connect', sub: 'Authorize a TV or mobile app', run: () => { this.closeCommandPalette(); this.openQuickConnectModal(); } },
        ...(isAdmin ? [{ icon: 'shield', title: 'Admin Control Panel', sub: 'Server telemetry, users & scans', run: () => { location.href = '/admin'; } }] : []),
      ];

      const syncActive = () => {
        const items = resBox.querySelectorAll('.cmd-hit');
        if (!items.length) return;
        activeIdx = Math.max(0, Math.min(items.length - 1, activeIdx));
        items.forEach((el, i) => {
          el.classList.toggle('kbd-active', i === activeIdx);
          if (i === activeIdx) el.scrollIntoView({ block: 'nearest' });
        });
      };

      const renderQuick = () => {
        activeIdx = 0;
        resBox.innerHTML = '<div class="cmd-group-label">Quick Jump</div>' + quickActions.map((a, i) => `
          <button class="cmd-hit ${i === 0 ? 'kbd-active' : ''}" type="button" data-qidx="${i}">
            <div class="cmd-hit-ico">${ico(a.icon, 'ico-sm')}</div>
            <div class="cmd-hit-body">
              <div class="cmd-hit-title">${esc(a.title)}</div>
              <div class="cmd-hit-sub">${esc(a.sub)}</div>
            </div>
          </button>
        `).join('');
        resBox.querySelectorAll('[data-qidx]').forEach((b) => {
          b.onclick = () => {
            const act = quickActions[parseInt(b.dataset.qidx, 10)];
            if (act) act.run();
          };
        });
      };

      let reqSeq = 0;
      const runSearch = async (q) => {
        const mySeq = ++reqSeq;
        resBox.innerHTML = '<div style="padding:26px;text-align:center"><div class="spinner" style="margin:0 auto"></div></div>';
        try {
          const res = await this.api.searchHints(q, 12);
          if (mySeq !== reqSeq || !this._cmdOpen) return;
          const hits = (res && res.SearchHints) || [];
          if (!hits.length) {
            resBox.innerHTML = '<div style="padding:28px;text-align:center;color:var(--ink-2);font-size:13.5px">No titles matching "' + esc(q) + '"</div>';
            return;
          }
          activeIdx = 0;
          resBox.innerHTML = '<div class="cmd-group-label">Matches (' + hits.length + ')</div>' + hits.map((h, idx) => {
            const imgId = h.PrimaryImageTag ? h.Id : (h.Type === 'Episode' && h.SeriesId ? h.SeriesId : '');
            const img = imgId ? '/Items/' + imgId + '/Images/Primary' + (h.PrimaryImageTag ? '?tag=' + encodeURIComponent(h.PrimaryImageTag) : '') : '';
            const sub = h.Type === 'Episode'
              ? [h.Series, h.ParentIndexNumber != null ? 'S' + String(h.ParentIndexNumber).padStart(2, '0') + 'E' + String(h.IndexNumber).padStart(2, '0') : ''].filter(Boolean).join(' · ')
              : [h.Type, h.ProductionYear].filter(Boolean).join(' · ');
            return `
              <button class="cmd-hit ${idx === 0 ? 'kbd-active' : ''}" type="button" data-hid="${esc(h.Id)}" data-htype="${esc(h.Type)}">
                ${img ? '<img src="' + esc(img) + '" alt="">' : '<div class="cmd-hit-ph">' + ico('film', 'ico-sm') + '</div>'}
                <div class="cmd-hit-body">
                  <div class="cmd-hit-title">${esc(h.Name)}</div>
                  <div class="cmd-hit-sub">${esc(sub)}</div>
                </div>
                <span class="badge">${esc(h.Type === 'Episode' ? 'Play' : h.Type || 'Open')}</span>
              </button>
            `;
          }).join('') + `
            <button class="cmd-hit" type="button" id="cmd-see-all" style="margin-top:4px">
              <div class="cmd-hit-ico">${ico('search', 'ico-sm')}</div>
              <div class="cmd-hit-body">
                <div class="cmd-hit-title">See all results for "${esc(q)}"</div>
                <div class="cmd-hit-sub">Open full grid view</div>
              </div>
              ${ico('chevR', 'ico-sm')}
            </button>
          `;

          resBox.querySelectorAll('[data-hid]').forEach((b) => {
            b.onclick = () => {
              this.closeCommandPalette();
              if (b.dataset.htype === 'Episode') this.playItem(b.dataset.hid);
              else this.go('#/item/' + b.dataset.hid);
            };
          });
          const seeAll = resBox.querySelector('#cmd-see-all');
          if (seeAll) {
            seeAll.onclick = () => {
              this.closeCommandPalette();
              this.go('#/search/' + encodeURIComponent(q));
            };
          }
        } catch (err) {
          if (mySeq === reqSeq) resBox.innerHTML = '<div style="padding:22px;text-align:center;color:#fda4af">' + esc(err.message) + '</div>';
        }
      };

      renderQuick();
      setTimeout(() => inp.focus(), 20);

      inp.addEventListener('input', () => {
        clearTimeout(this.searchDebounce);
        const q = inp.value.trim();
        if (!q) { renderQuick(); return; }
        this.searchDebounce = setTimeout(() => runSearch(q), 170);
      });
      inp.addEventListener('keydown', (e) => {
        const items = resBox.querySelectorAll('.cmd-hit');
        if (e.key === 'ArrowDown' && items.length) {
          e.preventDefault();
          activeIdx = (activeIdx + 1) % items.length;
          syncActive();
        } else if (e.key === 'ArrowUp' && items.length) {
          e.preventDefault();
          activeIdx = (activeIdx - 1 + items.length) % items.length;
          syncActive();
        } else if (e.key === 'Enter') {
          e.preventDefault();
          if (items[activeIdx]) items[activeIdx].click();
          else if (inp.value.trim()) {
            const q = inp.value.trim();
            this.closeCommandPalette();
            this.go('#/search/' + encodeURIComponent(q));
          }
        }
      });

      document.getElementById('cmd-close').onclick = () => this.closeCommandPalette();
      document.getElementById('cmd-bg').onclick = (e) => { if (e.target.id === 'cmd-bg') this.closeCommandPalette(); };
    },

    closeCommandPalette() {
      this._cmdOpen = false;
      const cr = document.getElementById('cmd-root');
      if (cr) cr.innerHTML = '';
      if (!document.getElementById('modal-root')?.innerHTML) {
        document.body.classList.remove('modal-open');
      }
    },

    setActiveNav(key) {
      document.querySelectorAll('#nav-links .nav-link, #nav-more-menu .dropdown-item, #mobile-drawer .drawer-link').forEach((el) => {
        el.classList.toggle('active', el.dataset.nav === key);
      });
      const mobKey = key === 'home' ? 'home'
        : key === 'favorites' ? 'favorites'
        : (key.startsWith('lib:') || key === 'collections') ? 'library'
        : (key === 'playlists' || key === 'upcoming') ? 'more'
        : '';
      document.querySelectorAll('#mobile-nav .mob-tab').forEach((el) => {
        el.classList.toggle('active', el.dataset.mobNav === mobKey);
      });
    },

    // ============================================================
    // ROUTER
    // ============================================================
    route() {
      const seq = ++this._routeSeq;
      clearInterval(this.heroTimer);
      this.stopThemeAudio();
      if (this.player && !this.player.closed) {
        this.player.close();
      }
      window.scrollTo({ top: 0 });
      const raw = (location.hash || '#/home').replace(/^#\/?/, '');
      const parts = raw.split('/').filter(Boolean);
      const page = parts[0] || 'home';
      const arg = parts[1] ? decodeURIComponent(parts.slice(1).join('/')) : '';

      if (page === 'home') this.renderHome(seq);
      else if (page === 'library' && arg) this.renderLibrary(arg, seq);
      else if (page === 'item' && arg) this.renderItemDetail(arg, seq);
      else if (page === 'collections') this.renderCollections(seq);
      else if (page === 'playlists') this.renderPlaylists(seq);
      else if (page === 'favorites') this.renderFavorites(seq);
      else if (page === 'upcoming') this.renderUpcoming(seq);
      else if (page === 'search') this.renderSearchPage(arg, seq);
      else if (page === 'person' && arg) this.renderFilteredPage('Cast: ' + arg, { person: arg }, seq);
      else if (page === 'genre' && arg) this.renderFilteredPage('Genre: ' + arg, { genres: arg }, seq);
      else if (page === 'studio' && arg) this.renderFilteredPage('Studio: ' + arg, { studios: arg }, seq);
      else this.renderHome(seq);
    },

    // ============================================================
    // HOME VIEW (Full-Bleed Cross-Fading Hero + Cinema Rails)
    // ============================================================
    async renderHome(seq) {
      this.setActiveNav('home');
      this._setTopbarSolid(false);
      const root = document.getElementById('view-root');
      root.innerHTML = homeSkeletonHtml();

      try {
        const realLibs = this.api.views.filter((v) => v.CollectionType !== 'boxsets');
        const [resumeRes, nextUpRes, recsRes, suggRes, ...latestLists] = await Promise.all([
          this.api.getResume(16).catch(() => ({ Items: [] })),
          this.api.getNextUp(16).catch(() => ({ Items: [] })),
          this.api.getRecommendations().catch(() => []),
          this.api.getSuggestions(16).catch(() => ({ Items: [] })),
          ...realLibs.map((l) => this.api.getLatest(l.Id, 16).catch(() => [])),
        ]);
        if (seq !== this._routeSeq) return;

        const resumeItems = (resumeRes && resumeRes.Items) || [];
        const nextUpItems = (nextUpRes && nextUpRes.Items) || [];
        const suggItems = (suggRes && suggRes.Items) || [];

        const heroPool = [];
        const seenHero = new Set();
        const addHero = (it) => {
          if (!it || seenHero.has(it.Id)) return;
          if ((it.BackdropImageTags && it.BackdropImageTags.length) || it.Overview) {
            seenHero.add(it.Id);
            heroPool.push(it);
          }
        };
        latestLists.forEach((list) => (list || []).slice(0, 4).forEach(addHero));
        const heroItems = heroPool.slice(0, 6);

        root.innerHTML = '';

        // 1. Cross-Fading Editorial Hero with Dynamic Ambient Glow & ClearLogo
        if (heroItems.length) {
          const heroEl = document.createElement('section');
          heroEl.className = 'hero';
          heroEl.innerHTML = `
            <div class="hero-stage" id="hero-stage">
              <div class="hero-layer active" id="hero-layer-a"></div>
              <div class="hero-layer" id="hero-layer-b"></div>
            </div>
            <div class="hero-ambient"></div>
            <div class="film-grain"></div>
            <div class="hero-scrim"></div>
            <div class="hero-inner" id="hero-inner"></div>
          `;
          root.appendChild(heroEl);

          const layerA = heroEl.querySelector('#hero-layer-a');
          const layerB = heroEl.querySelector('#hero-layer-b');
          const innerEl = heroEl.querySelector('#hero-inner');
          let useA = true;
          let hIdx = 0;
          let heroPaused = false;
          let slideSeq = 0;

          heroEl.addEventListener('mouseenter', () => { heroPaused = true; heroEl.classList.add('paused'); });
          heroEl.addEventListener('mouseleave', () => { heroPaused = false; heroEl.classList.remove('paused'); });

          let swipeX = 0;
          heroEl.addEventListener('touchstart', (e) => {
            if (e.touches && e.touches.length) swipeX = e.touches[0].clientX;
          }, { passive: true });
          heroEl.addEventListener('touchend', (e) => {
            if (!swipeX || !e.changedTouches || !e.changedTouches.length) return;
            const dx = e.changedTouches[0].clientX - swipeX;
            swipeX = 0;
            if (Math.abs(dx) > 48 && heroItems.length > 1) {
              hIdx = (hIdx + (dx < 0 ? 1 : -1) + heroItems.length) % heroItems.length;
              paintHero(hIdx);
              restartTimer();
            }
          }, { passive: true });

          const paintHero = (idx) => {
            const mySlide = ++slideSeq;
            const it = heroItems[idx];
            setAmbientFromItem(it);
            const bgUrl = backdropImgUrl(it);
            const logoUrl = logoImgUrl(it);
            const bh = getBlurHashData(it, 'Backdrop', 32, 18) || getBlurHashData(it, 'Primary', 24, 36);
            const incoming = useA ? layerA : layerB;
            const outgoing = useA ? layerB : layerA;
            useA = !useA;

            incoming.style.backgroundImage = bh ? 'url(' + bh + ')' : '';
            incoming.innerHTML = bgUrl ? '<img src="' + esc(bgUrl) + '" alt="">' : '';
            requestAnimationFrame(() => {
              incoming.classList.add('active');
              outgoing.classList.remove('active');
            });

            const genres = (it.Genres || []).slice(0, 3).join(' · ');
            const isFav = !!(it.UserData && it.UserData.IsFavorite);
            const numLabel = String(idx + 1).padStart(2, '0') + ' / ' + String(heroItems.length).padStart(2, '0');
            const metaBits = [
              it.ProductionYear ? '<span class="mono">' + it.ProductionYear + '</span>' : '',
              it.CommunityRating ? '<span class="badge badge-star">&#9733; ' + it.CommunityRating.toFixed(1) + '</span>' : '',
              it.OfficialRating ? '<span class="badge">' + esc(it.OfficialRating) + '</span>' : '',
              it.RunTimeTicks ? '<span class="mono">' + fmtDuration(it.RunTimeTicks) + '</span>' : '',
              genres ? '<span>' + esc(genres) + '</span>' : '',
            ].filter(Boolean);

            innerEl.innerHTML = `
              <div class="hero-body">
                <div class="hero-kicker">
                  <span class="hero-kicker-dot"></span>
                  <span>Featured · ${numLabel} · ${esc(it.Type === 'Movie' ? 'Film' : 'Series')}</span>
                </div>
                <div id="hero-title-slot">
                  ${logoUrl
                    ? '<img class="hero-logo" id="hero-logo-img" src="' + esc(logoUrl) + '" alt="' + esc(it.Name) + '">'
                    : '<h1 class="hero-title">' + esc(it.Name) + '</h1>'}
                </div>
                <div class="hero-meta">${metaBits.join('<span class="hero-meta-dot"></span>')}</div>
                ${it.Overview ? '<p class="hero-overview">' + esc(it.Overview) + '</p>' : ''}
                <div class="hero-actions">
                  <button class="btn btn-primary" id="hero-play" type="button">${ico('play', 'ico-sm')}<span>${it.Type === 'Movie' ? 'Play Film' : 'Watch Series'}</span></button>
                  <button class="btn btn-secondary" id="hero-info" type="button">${ico('info', 'ico-sm')}<span>Details</span></button>
                  <span id="hero-trailer-slot" style="display:contents"></span>
                  <button class="btn btn-secondary btn-icon ${isFav ? 'is-fav' : ''}" id="hero-fav" type="button" title="${isFav ? 'Remove favorite' : 'Add to favorites'}" aria-label="Toggle favorite">${isFav ? ico('heartFill', 'ico-sm') : ico('heart', 'ico-sm')}</button>
                </div>
              </div>
              ${heroItems.length > 1 ? `
                <div class="hero-controls">
                  <div class="hero-arrows">
                    <button class="hero-arrow" id="hero-prev" type="button" aria-label="Previous featured">${ico('chevL')}</button>
                    <button class="hero-arrow" id="hero-next" type="button" aria-label="Next featured">${ico('chevR')}</button>
                  </div>
                  <div class="hero-bars" role="tablist" aria-label="Featured slides">
                    ${heroItems.map((hi, i) => '<button class="hero-bar ' + (i === idx ? 'active' : '') + '" type="button" data-hi="' + i + '" aria-label="Slide ' + (i + 1) + ': ' + esc(hi.Name) + '"></button>').join('')}
                  </div>
                </div>
              ` : ''}
            `;

            const logoImg = innerEl.querySelector('#hero-logo-img');
            if (logoImg) {
              logoImg.onerror = () => {
                const slot = innerEl.querySelector('#hero-title-slot');
                if (slot) slot.innerHTML = '<h1 class="hero-title">' + esc(it.Name) + '</h1>';
              };
            }

            innerEl.querySelector('#hero-play').onclick = () => {
              if (it.Type === 'Movie') this.playItem(it.Id);
              else this.playNextForSeries(it.Id);
            };
            innerEl.querySelector('#hero-info').onclick = () => this.go('#/item/' + it.Id);
            const hFav = innerEl.querySelector('#hero-fav');
            if (hFav) {
              hFav.onclick = async () => {
                const nextFav = !(it.UserData && it.UserData.IsFavorite);
                await this.api.setFavorite(it.Id, nextFav);
                if (!it.UserData) it.UserData = {};
                it.UserData.IsFavorite = nextFav;
                hFav.classList.toggle('is-fav', nextFav);
                hFav.innerHTML = nextFav ? ico('heartFill', 'ico-sm') : ico('heart', 'ico-sm');
                toast(nextFav ? 'Added to Favorites' : 'Removed from Favorites');
              };
            }

            this.api.getLocalTrailers(it.Id).then((trList) => {
              if (seq !== this._routeSeq || mySlide !== slideSeq) return;
              const trailer = Array.isArray(trList) && trList[0];
              const slot = innerEl.querySelector('#hero-trailer-slot');
              if (!trailer || !slot) return;
              const btn = document.createElement('button');
              btn.type = 'button';
              btn.className = 'btn btn-secondary';
              btn.innerHTML = ico('film', 'ico-sm') + '<span>Trailer</span>';
              btn.onclick = () => this.playItem(trailer.Id);
              slot.replaceWith(btn);
            }).catch(() => {});

            const prevB = innerEl.querySelector('#hero-prev');
            const nextB = innerEl.querySelector('#hero-next');
            if (prevB) prevB.onclick = () => { hIdx = (hIdx - 1 + heroItems.length) % heroItems.length; paintHero(hIdx); restartTimer(); };
            if (nextB) nextB.onclick = () => { hIdx = (hIdx + 1) % heroItems.length; paintHero(hIdx); restartTimer(); };
            innerEl.querySelectorAll('.hero-bar').forEach((d) => {
              d.onclick = () => {
                hIdx = parseInt(d.dataset.hi, 10);
                paintHero(hIdx);
                restartTimer();
              };
            });
          };

          const restartTimer = () => {
            clearInterval(this.heroTimer);
            if (heroItems.length <= 1) return;
            this.heroTimer = setInterval(() => {
              if (!document.body.contains(heroEl)) { clearInterval(this.heroTimer); return; }
              if (heroPaused) return;
              hIdx = (hIdx + 1) % heroItems.length;
              paintHero(hIdx);
            }, 12000);
          };

          paintHero(0);
          restartTimer();
        } else {
          setAmbientFromItem(null);
          this._setTopbarSolid(true);
        }

        const wrap = document.createElement('div');
        wrap.className = heroItems.length ? 'container home-rails' : 'container';
        root.appendChild(wrap);

        // 2. Continue Watching
        renderRail(wrap, 'Continue Watching', resumeItems, { wide: true, playOnClick: true, dismissible: true });

        // 3. Next Up
        renderRail(wrap, 'Next Up', nextUpItems, { wide: true, playOnClick: true });

        // 4. Recently Added per Library
        realLibs.forEach((lib, idx) => {
          const list = latestLists[idx] || [];
          renderRail(wrap, 'Recently Added in ' + lib.Name, list, { seeAllHash: '#/library/' + lib.Id });
        });

        // 5. Recommendations
        if (Array.isArray(recsRes) && recsRes.length) {
          for (const rec of recsRes) {
            if (rec.Items && rec.Items.length) {
              renderRail(wrap, 'Because You Watched ' + (rec.BaselineItemName || 'Recently'), rec.Items);
            }
          }
        }

        // 6. Discover / Suggestions
        if (suggItems.length) {
          renderRail(wrap, 'Discover', suggItems);
        }

        if (!wrap.children.length) {
          wrap.innerHTML = '<div class="empty-state" style="margin-top:42px"><h3>Your library is empty</h3><p>Configure media libraries in <a href="/admin" style="color:var(--amber-hi);text-decoration:underline">/admin</a> and run a scan.</p></div>';
        }
      } catch (err) {
        if (seq !== this._routeSeq) return;
        this._setTopbarSolid(true);
        root.innerHTML = '<div class="container" style="padding-top:36px"><div class="empty-state"><h3>Unable to load Home</h3><p>' + esc(err.message) + '</p></div></div>';
      }
    },

    // ============================================================
    // LIBRARY OBSERVATORY (Filters + A-Z Jump + Surprise Me + Paging)
    // ============================================================
    async renderLibrary(libId, seq) {
      this.setActiveNav('lib:' + libId);
      this._setTopbarSolid(true);
      setAmbientFromItem(null);
      const lib = this.api.views.find((v) => v.Id === libId) || { Id: libId, Name: 'Library' };
      const root = document.getElementById('view-root');

      const st = this.browseState[libId] || {
        sortBy: 'SortName', sortOrder: 'Ascending',
        genre: '', year: '', filter: '', letter: '',
        isHD: false, is4K: false, hasSubs: false, minRating: '',
      };
      this.browseState[libId] = st;

      let density = localStorage.getItem(DENSITY_KEY) || 'cozy';
      if (density !== 'compact' && density !== 'wide') density = 'cozy';

      const sortOptsHtml = `
        <option value="SortName:Ascending">Title (A–Z)</option>
        <option value="SortName:Descending">Title (Z–A)</option>
        <option value="DateCreated:Descending">Recently Added</option>
        <option value="PremiereDate:Descending">Newest Release</option>
        <option value="CommunityRating:Descending">Highest Rated</option>
        <option value="Random:Ascending">Shuffle / Random</option>
      `;
      const activeFilterCount = () =>
        [st.genre, st.year, st.filter, st.minRating, st.isHD, st.is4K, st.hasSubs].filter(Boolean).length;

      const densityCls = density === 'compact' ? ' density-compact' : (density === 'wide' ? ' density-wide' : '');

      root.innerHTML = `
        <div class="container">
          <div class="page-header">
            <h1 class="page-title">${esc(lib.Name)} <span class="page-count" id="lib-count"></span></h1>
            <div class="page-header-actions">
              <div class="seg-group desk-only" id="lib-density" role="group" aria-label="Grid density">
                <button class="seg-btn ${density === 'compact' ? 'active' : ''}" data-den="compact" type="button">Compact</button>
                <button class="seg-btn ${density === 'cozy' ? 'active' : ''}" data-den="cozy" type="button">Cozy</button>
                <button class="seg-btn ${density === 'wide' ? 'active' : ''}" data-den="wide" type="button">Wide</button>
              </div>
              <button class="btn btn-secondary btn-sm" id="lib-surprise" type="button" title="Jump to a random title in this library">${ico('shuffle', 'ico-sm')}<span>Surprise Me</span></button>
            </div>
          </div>
          <div class="filter-shell">
            <div class="filter-mob-row">
              <select class="select" id="f-sort-mob" aria-label="Sort">${sortOptsHtml}</select>
              <button class="btn btn-secondary btn-sm" id="f-mob-toggle" type="button">${ico('filter', 'ico-sm')}<span id="f-mob-lbl">Filters</span></button>
            </div>
            <div class="filter-bar" id="lib-filters">
              <select class="select" id="f-sort" aria-label="Sort">${sortOptsHtml}</select>
              <select class="select" id="f-genre" aria-label="Genre"><option value="">All Genres</option></select>
              <select class="select" id="f-year" aria-label="Year"><option value="">All Years</option></select>
              <select class="select" id="f-status" aria-label="Status">
                <option value="">All Status</option>
                <option value="IsUnplayed">Unplayed</option>
                <option value="IsPlayed">Played</option>
                <option value="IsFavorite">Favorites</option>
              </select>
              <select class="select" id="f-rating" aria-label="Minimum Rating">
                <option value="">Any Rating</option>
                <option value="7">★ 7.0+</option>
                <option value="8">★ 8.0+</option>
                <option value="8.5">★ 8.5+</option>
              </select>
              <button class="chip ${st.isHD ? 'active' : ''}" id="f-hd" type="button">HD</button>
              <button class="chip ${st.is4K ? 'active' : ''}" id="f-4k" type="button">4K</button>
              <button class="chip ${st.hasSubs ? 'active' : ''}" id="f-subs" type="button">Subtitles</button>
              <button class="btn btn-ghost btn-sm" id="f-reset" type="button">Reset</button>
            </div>
          </div>
          <div class="active-filters" id="lib-active-filters"></div>
          <div class="az-bar" id="lib-az"></div>
          <div class="poster-grid${densityCls}" id="lib-grid">${gridSkeletonHtml(14)}</div>
          <div style="text-align:center;margin-top:28px" id="lib-more-wrap"></div>
        </div>
      `;

      const grid = document.getElementById('lib-grid');
      const denGroup = document.getElementById('lib-density');
      if (denGroup) {
        denGroup.querySelectorAll('[data-den]').forEach((b) => {
          b.onclick = () => {
            density = b.dataset.den;
            localStorage.setItem(DENSITY_KEY, density);
            denGroup.querySelectorAll('[data-den]').forEach((x) => x.classList.toggle('active', x.dataset.den === density));
            grid.classList.toggle('density-compact', density === 'compact');
            grid.classList.toggle('density-wide', density === 'wide');
          };
        });
      }

      const renderActivePills = () => {
        const box = document.getElementById('lib-active-filters');
        if (!box) return;
        const pills = [];
        if (st.genre) pills.push({ label: 'Genre: ' + st.genre, clear: () => { st.genre = ''; document.getElementById('f-genre').value = ''; } });
        if (st.year) pills.push({ label: 'Year: ' + st.year, clear: () => { st.year = ''; document.getElementById('f-year').value = ''; } });
        if (st.filter) {
          const map = { IsUnplayed: 'Unplayed', IsPlayed: 'Played', IsFavorite: 'Favorites' };
          pills.push({ label: map[st.filter] || st.filter, clear: () => { st.filter = ''; document.getElementById('f-status').value = ''; } });
        }
        if (st.minRating) pills.push({ label: '★ ' + st.minRating + '+', clear: () => { st.minRating = ''; document.getElementById('f-rating').value = ''; } });
        if (st.isHD) pills.push({ label: 'HD', clear: () => { st.isHD = false; document.getElementById('f-hd').classList.remove('active'); } });
        if (st.is4K) pills.push({ label: '4K', clear: () => { st.is4K = false; document.getElementById('f-4k').classList.remove('active'); } });
        if (st.hasSubs) pills.push({ label: 'Subtitles', clear: () => { st.hasSubs = false; document.getElementById('f-subs').classList.remove('active'); } });
        if (st.letter) pills.push({ label: 'Starts with: ' + st.letter, clear: () => {
          st.letter = '';
          const azEl = document.getElementById('lib-az');
          if (azEl) azEl.querySelectorAll('.az-btn').forEach((x, idx) => x.classList.toggle('active', idx === 0));
        } });
        box.innerHTML = '';
        for (const p of pills) {
          const btn = document.createElement('button');
          btn.type = 'button';
          btn.className = 'af-pill';
          btn.innerHTML = '<span>' + esc(p.label) + '</span>' + ico('close', 'ico-xs');
          btn.onclick = () => {
            p.clear();
            syncMobFilterBtn();
            renderActivePills();
            loadPage(true);
          };
          box.appendChild(btn);
        }
      };

      const syncMobFilterBtn = () => {
        const cnt = activeFilterCount();
        const lbl = document.getElementById('f-mob-lbl');
        const btn = document.getElementById('f-mob-toggle');
        if (lbl) lbl.textContent = cnt ? 'Filters (' + cnt + ')' : 'Filters';
        if (btn) btn.classList.toggle('is-active', cnt > 0);
      };
      syncMobFilterBtn();
      renderActivePills();
      const mobTog = document.getElementById('f-mob-toggle');
      const filterBar = document.getElementById('lib-filters');
      if (mobTog && filterBar) {
        mobTog.onclick = () => filterBar.classList.toggle('mob-open');
      }

      document.getElementById('lib-surprise').onclick = async () => {
        try {
          const r = await this.api.queryItems({
            ParentId: libId,
            IncludeItemTypes: 'Series,Movie',
            Recursive: 'true',
            SortBy: 'Random',
            Limit: 1,
          });
          const pick = r && r.Items && r.Items[0];
          if (pick) this.go('#/item/' + pick.Id);
          else toast('No titles in this library yet');
        } catch (e) { toast(e.message); }
      };

      this.api.getFilters(libId).then((fo) => {
        if (seq !== this._routeSeq) return;
        const gSel = document.getElementById('f-genre');
        const ySel = document.getElementById('f-year');
        if (gSel && fo && fo.Genres) {
          fo.Genres.forEach((g) => {
            const o = document.createElement('option');
            o.value = g; o.textContent = g;
            gSel.appendChild(o);
          });
          gSel.value = st.genre;
        }
        if (ySel && fo && fo.Years) {
          fo.Years.forEach((y) => {
            const o = document.createElement('option');
            o.value = String(y); o.textContent = String(y);
            ySel.appendChild(o);
          });
          ySel.value = st.year;
        }
      }).catch(() => {});

      const az = document.getElementById('lib-az');
      const letters = ['', '#', ...'ABCDEFGHIJKLMNOPQRSTUVWXYZ'.split('')];
      for (const ch of letters) {
        const b = document.createElement('button');
        b.type = 'button';
        b.className = 'az-btn' + (st.letter === ch ? ' active' : '');
        b.textContent = ch || 'All';
        b.onclick = () => {
          st.letter = ch;
          az.querySelectorAll('.az-btn').forEach((x) => x.classList.remove('active'));
          b.classList.add('active');
          renderActivePills();
          loadPage(true);
        };
        az.appendChild(b);
      }

      const sortSel = document.getElementById('f-sort');
      const sortMobSel = document.getElementById('f-sort-mob');
      const genreSel = document.getElementById('f-genre');
      const yearSel = document.getElementById('f-year');
      const statusSel = document.getElementById('f-status');
      const ratingSel = document.getElementById('f-rating');
      sortSel.value = st.sortBy + ':' + st.sortOrder;
      if (sortMobSel) sortMobSel.value = sortSel.value;
      statusSel.value = st.filter;
      ratingSel.value = st.minRating;

      let startIdx = 0;
      let loadSeq = 0;
      const PAGE_SIZE = 60;
      const moreWrap = document.getElementById('lib-more-wrap');
      const countEl = document.getElementById('lib-count');

      const loadPage = async (reset) => {
        const myLoad = ++loadSeq;
        if (reset) {
          startIdx = 0;
          grid.innerHTML = gridSkeletonHtml(14);
          moreWrap.innerHTML = '';
        }
        const params = {
          ParentId: libId,
          IncludeItemTypes: 'Series,Movie',
          Recursive: 'true',
          SortBy: st.sortBy,
          SortOrder: st.sortOrder,
          StartIndex: startIdx,
          Limit: PAGE_SIZE,
        };
        if (st.genre) params.Genres = st.genre;
        if (st.year) params.Years = st.year;
        if (st.filter) params.Filters = st.filter;
        if (st.minRating) params.MinCommunityRating = st.minRating;
        if (st.isHD) params.IsHD = 'true';
        if (st.is4K) params.Is4K = 'true';
        if (st.hasSubs) params.HasSubtitles = 'true';
        if (st.letter === '#') params.NameLessThan = 'A';
        else if (st.letter) params.NameStartsWith = st.letter;

        try {
          const res = await this.api.queryItems(params);
          if (seq !== this._routeSeq || myLoad !== loadSeq) return;
          if (reset) grid.innerHTML = '';
          const items = (res && res.Items) || [];
          const total = (res && res.TotalRecordCount) || items.length;
          countEl.textContent = total + ' titles';

          if (reset && !items.length) {
            grid.innerHTML = '<div class="empty-state" style="grid-column:1/-1"><h3>No matches</h3><p>Try clearing one or more filters.</p></div>';
            return;
          }
          for (const it of items) grid.appendChild(buildCard(it));
          startIdx += items.length;

          if (startIdx < total) {
            moreWrap.innerHTML = '<button class="btn btn-secondary" type="button" id="btn-load-more">Load More <span class="mono" style="opacity:0.7">(' + startIdx + ' / ' + total + ')</span></button>';
            moreWrap.querySelector('#btn-load-more').onclick = () => loadPage(false);
          } else {
            moreWrap.innerHTML = '';
          }
        } catch (err) {
          if (seq !== this._routeSeq || myLoad !== loadSeq) return;
          grid.innerHTML = '<div class="empty-state" style="grid-column:1/-1">' + esc(err.message) + '</div>';
        }
      };

      const applySort = (val) => {
        const [sb, so] = val.split(':');
        st.sortBy = sb; st.sortOrder = so;
        sortSel.value = val;
        if (sortMobSel) sortMobSel.value = val;
        loadPage(true);
      };
      sortSel.onchange = () => applySort(sortSel.value);
      if (sortMobSel) sortMobSel.onchange = () => applySort(sortMobSel.value);
      genreSel.onchange = () => { st.genre = genreSel.value; syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      yearSel.onchange = () => { st.year = yearSel.value; syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      statusSel.onchange = () => { st.filter = statusSel.value; syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      ratingSel.onchange = () => { st.minRating = ratingSel.value; syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      document.getElementById('f-hd').onclick = (e) => { st.isHD = !st.isHD; e.currentTarget.classList.toggle('active', st.isHD); syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      document.getElementById('f-4k').onclick = (e) => { st.is4K = !st.is4K; e.currentTarget.classList.toggle('active', st.is4K); syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      document.getElementById('f-subs').onclick = (e) => { st.hasSubs = !st.hasSubs; e.currentTarget.classList.toggle('active', st.hasSubs); syncMobFilterBtn(); renderActivePills(); loadPage(true); };
      document.getElementById('f-reset').onclick = () => {
        Object.assign(st, { sortBy: 'SortName', sortOrder: 'Ascending', genre: '', year: '', filter: '', letter: '', isHD: false, is4K: false, hasSubs: false, minRating: '' });
        this.renderLibrary(libId, seq);
      };

      loadPage(true);
    },

    // ============================================================
    // THEATRICAL DETAIL VIEW (Series / Movie / BoxSet / Playlist)
    // ============================================================
    async renderItemDetail(itemId, seq) {
      this.setActiveNav('');
      this._setTopbarSolid(false);
      const root = document.getElementById('view-root');
      root.innerHTML = '<div class="boot-screen"><div class="spinner"></div></div>';

      try {
        const item = await this.api.getItem(itemId);
        if (seq !== this._routeSeq) return;
        if (item.Type === 'BoxSet') { this.renderBoxSetDetail(item, seq); return; }
        if (item.Type === 'Playlist') { this.renderPlaylistDetail(item, seq); return; }
        if (item.Type === 'Episode' && item.SeriesId) {
          this.playItem(item.Id);
          this.go('#/item/' + item.SeriesId);
          return;
        }

        setAmbientFromItem(item);
        const isMovie = item.Type === 'Movie';
        const isAdmin = this.api.user?.Policy?.IsAdministrator;
        const posterUrl = primaryImgUrl(item, false);
        const bgUrl = backdropImgUrl(item);
        const logoUrl = logoImgUrl(item);
        const ud = item.UserData || {};
        const resumeSec = ud.PlaybackPositionTicks > 5 * TICKS_PER_SEC ? ud.PlaybackPositionTicks / TICKS_PER_SEC : 0;
        const resumePct = resumeSec && item.RunTimeTicks ? Math.min(99, (ud.PlaybackPositionTicks / item.RunTimeTicks) * 100) : 0;

        let selectedSource = (item.MediaSources && item.MediaSources[0]) || null;
        let specsExpanded = false;
        const renderTechSlate = (src) => {
          if (!src || !src.MediaStreams) return '';
          const vs = src.MediaStreams.find((s) => s.Type === 'Video');
          const as = src.MediaStreams.filter((s) => s.Type === 'Audio');
          const ss = src.MediaStreams.filter((s) => s.Type === 'Subtitle');
          const ribbonBits = [];
          const cells = [];
          if (vs) {
            const res = vs.Height >= 2000 ? '4K UHD' : (vs.Height ? vs.Height + 'p' : '');
            const fps = vs.AverageFrameRate ? vs.AverageFrameRate.toFixed(vs.AverageFrameRate % 1 ? 2 : 0) + ' fps' : '';
            const range = vs.VideoRangeType && vs.VideoRangeType !== 'SDR' ? vs.VideoRangeType : (vs.VideoRange && vs.VideoRange !== 'SDR' ? vs.VideoRange : '');
            if (res) ribbonBits.push('<b>' + esc(res) + '</b>');
            if (vs.Codec) ribbonBits.push(esc(vs.Codec.toUpperCase()));
            if (range) ribbonBits.push('<span class="badge badge-hdr">' + esc(range) + '</span>');
            cells.push(`<div class="tech-cell"><div class="tech-cell-label">Video</div><div class="tech-cell-val">${esc([res, vs.Codec?.toUpperCase(), vs.VideoRangeType || vs.VideoRange, vs.BitDepth ? vs.BitDepth + '-bit' : '', fps].filter(Boolean).join(' · '))}</div></div>`);
          }
          if (as.length) {
            const a0 = as[0];
            ribbonBits.push(esc([(a0.Codec || '').toUpperCase(), a0.ChannelLayout || ''].filter(Boolean).join(' ')));
            cells.push(`<div class="tech-cell"><div class="tech-cell-label">Audio (${as.length})</div><div class="tech-cell-val">${esc(as.slice(0, 3).map((a) => (a.Language || 'und').toUpperCase() + ' ' + (a.Codec || '').toUpperCase() + (a.ChannelLayout ? ' ' + a.ChannelLayout : '')).join(', '))}</div></div>`);
          }
          if (ss.length) {
            ribbonBits.push(ss.length + ' CC');
            cells.push(`<div class="tech-cell"><div class="tech-cell-label">Subtitles</div><div class="tech-cell-val">${ss.length} track${ss.length === 1 ? '' : 's'}</div></div>`);
          }
          if (src.Size) {
            ribbonBits.push(esc((src.Container || '').toUpperCase() + ' · ' + fmtBytes(src.Size)));
            cells.push(`<div class="tech-cell"><div class="tech-cell-label">Container</div><div class="tech-cell-val">${esc((src.Container || '').toUpperCase() + ' · ' + fmtBytes(src.Size))}</div></div>`);
          }
          if (!cells.length) return '';
          return `
            <div class="spec-ribbon-wrap">
              <div class="spec-ribbon">
                ${ribbonBits.join('<span class="spec-sep">·</span>')}
                <button class="spec-toggle" id="det-specs-toggle" type="button" aria-expanded="${specsExpanded ? 'true' : 'false'}">${specsExpanded ? 'Hide Specs' : 'Specs'}</button>
              </div>
              <div class="tech-slate${specsExpanded ? '' : ' collapsed'}" id="det-tech-slate">${cells.join('')}</div>
            </div>
          `;
        };
        const mountTechSlate = () => {
          const box = document.getElementById('det-tech');
          if (!box || !isMovie) return;
          box.innerHTML = renderTechSlate(selectedSource);
          const tog = box.querySelector('#det-specs-toggle');
          const slate = box.querySelector('#det-tech-slate');
          if (tog && slate) {
            tog.onclick = () => {
              specsExpanded = !specsExpanded;
              slate.classList.toggle('collapsed', !specsExpanded);
              tog.textContent = specsExpanded ? 'Hide Specs' : 'Specs';
              tog.setAttribute('aria-expanded', specsExpanded ? 'true' : 'false');
            };
          }
        };

        root.innerHTML = `
          <section class="detail-hero">
            ${bgUrl ? '<div class="detail-backdrop" style="background-image:url(\'' + esc(bgUrl) + '\')"></div>' : ''}
            <div class="detail-ambient"></div>
            <div class="film-grain"></div>
            <div class="detail-backdrop-scrim"></div>
            <div class="container">
              <div class="detail-grid">
                <div class="detail-poster">
                  ${posterUrl ? '<img src="' + esc(posterUrl) + '" alt="' + esc(item.Name) + '">' : '<div class="card-fallback">' + ico('film', 'ico-lg') + '<span>' + esc(item.Name) + '</span></div>'}
                </div>
                <div class="detail-info">
                  <div class="detail-head-block">
                    <div id="det-title-slot">
                      ${logoUrl
                        ? '<img class="detail-logo" id="det-logo-img" src="' + esc(logoUrl) + '" alt="' + esc(item.Name) + '">'
                        : '<h1 class="detail-title">' + esc(item.Name) + '</h1>'}
                    </div>
                    ${item.OriginalTitle && item.OriginalTitle !== item.Name ? '<div class="detail-orig">' + esc(item.OriginalTitle) + '</div>' : ''}
                    <div class="detail-meta">
                      ${item.ProductionYear ? '<span class="badge">' + item.ProductionYear + '</span>' : ''}
                      ${item.CommunityRating ? '<span class="badge badge-star">&#9733; ' + item.CommunityRating.toFixed(1) + '</span>' : ''}
                      ${item.OfficialRating ? '<span class="badge">' + esc(item.OfficialRating) + '</span>' : ''}
                      ${item.Status ? '<span class="badge badge-amber">' + esc(item.Status) + '</span>' : ''}
                      ${item.RunTimeTicks ? '<span class="badge">' + fmtDuration(item.RunTimeTicks) + '</span>' : ''}
                    </div>
                  </div>
                  <div class="detail-body-block">
                    ${(item.Genres && item.Genres.length) || (item.Studios && item.Studios.length) ? `
                      <div class="detail-chips">
                        ${(item.Genres || []).map((g) => '<a class="chip" href="#/genre/' + encodeURIComponent(g) + '">' + esc(g) + '</a>').join('')}
                        ${(item.Studios || []).slice(0, 2).map((s) => '<a class="chip" href="#/studio/' + encodeURIComponent(s.Name) + '">' + esc(s.Name) + '</a>').join('')}
                      </div>
                    ` : ''}
                    ${item.Taglines && item.Taglines.length && item.Taglines[0] ? '<p class="detail-tagline">' + esc(item.Taglines[0]) + '</p>' : ''}
                    ${item.Overview ? '<p class="detail-overview">' + esc(item.Overview) + '</p>' : ''}

                    ${isMovie && resumePct > 1 && resumePct < 96 ? `
                      <div class="detail-resume-bar">
                        <div class="detail-resume-label">
                          <span>RESUME AT ${esc(fmtTimeSec(resumeSec))}</span>
                          <span>${esc(fmtRemaining(item) || Math.round(resumePct) + '%')}</span>
                        </div>
                        <div class="detail-resume-track"><div style="width:${resumePct.toFixed(1)}%"></div></div>
                      </div>
                    ` : ''}

                    ${isMovie && item.MediaSources && item.MediaSources.length > 1 ? `
                      <div class="field detail-version">
                        <label for="det-version">Version</label>
                        <select class="select" id="det-version">
                          ${item.MediaSources.map((ms) => '<option value="' + esc(ms.Id) + '">' + esc(ms.Name + ' (' + fmtBytes(ms.Size) + ')') + '</option>').join('')}
                        </select>
                      </div>
                    ` : ''}

                    <div class="detail-actions" id="det-actions">
                      <button class="btn btn-primary" id="det-play" type="button">${ico('play', 'ico-sm')}<span>${isMovie ? (resumeSec ? 'Resume (' + fmtTimeSec(resumeSec) + ')' : 'Play Film') : 'Play Next Episode'}</span></button>
                      ${isMovie && resumeSec ? '<button class="btn btn-secondary" id="det-restart" type="button">Start Over</button>' : ''}
                      <button class="btn btn-secondary ${ud.IsFavorite ? 'is-fav' : ''}" id="det-fav" type="button">${ud.IsFavorite ? ico('heartFill', 'ico-sm') : ico('heart', 'ico-sm')}<span>${ud.IsFavorite ? 'Favorited' : 'Favorite'}</span></button>
                      <button class="btn btn-secondary ${ud.Played ? 'is-active' : ''}" id="det-played" type="button">${ico('check', 'ico-sm')}<span>${ud.Played ? 'Watched' : 'Mark Watched'}</span></button>
                      <button class="btn btn-secondary" id="det-playlist" type="button">${ico('plus', 'ico-sm')}<span>Playlist</span></button>
                      ${isMovie ? '<button class="btn btn-secondary" id="det-external" type="button">' + ico('external', 'ico-sm') + '<span>External</span></button>' : ''}
                      ${isMovie ? '<button class="btn btn-secondary" id="det-opensubs" type="button">' + ico('subs', 'ico-sm') + '<span>Subtitles</span></button>' : ''}
                      <span id="det-theme-slot" style="display:contents"></span>
                      ${isAdmin ? `
                        <div class="menu-wrap">
                          <button class="btn btn-ghost btn-icon" id="det-more-btn" type="button" title="Admin actions" aria-label="More actions">${ico('more')}</button>
                          <div class="dropdown-menu" id="det-more-menu">
                            <button class="dropdown-item" id="det-identify" type="button">${ico('search', 'ico-sm')}<span>Identify Metadata</span></button>
                            <button class="dropdown-item" id="det-refresh" type="button">${ico('refresh', 'ico-sm')}<span>Refresh Metadata</span></button>
                            <button class="dropdown-item" id="det-col" type="button">${ico('plus', 'ico-sm')}<span>Add to Collection</span></button>
                          </div>
                        </div>
                      ` : ''}
                    </div>
                    <div id="det-tech"></div>
                  </div>
                </div>
              </div>
            </div>
          </section>
          <div class="container" id="det-body"></div>
        `;

        mountTechSlate();
        const detLogo = document.getElementById('det-logo-img');
        if (detLogo) {
          detLogo.onerror = () => {
            const slot = document.getElementById('det-title-slot');
            if (slot) slot.innerHTML = '<h1 class="detail-title">' + esc(item.Name) + '</h1>';
          };
        }

        const verSel = document.getElementById('det-version');
        if (verSel) {
          verSel.onchange = () => {
            selectedSource = item.MediaSources.find((m) => m.Id === verSel.value) || selectedSource;
            mountTechSlate();
          };
        }

        document.getElementById('det-play').onclick = () => {
          if (isMovie) this.playItem(item.Id, { mediaSourceId: selectedSource?.Id });
          else this.playNextForSeries(item.Id);
        };
        const restBtn = document.getElementById('det-restart');
        if (restBtn) restBtn.onclick = () => this.playItem(item.Id, { mediaSourceId: selectedSource?.Id, fromStart: true });

        const favBtn = document.getElementById('det-fav');
        let isFav = !!ud.IsFavorite;
        favBtn.onclick = async () => {
          isFav = !isFav;
          await this.api.setFavorite(item.Id, isFav);
          favBtn.classList.toggle('is-fav', isFav);
          favBtn.innerHTML = (isFav ? ico('heartFill', 'ico-sm') : ico('heart', 'ico-sm')) + '<span>' + (isFav ? 'Favorited' : 'Favorite') + '</span>';
          toast(isFav ? 'Added to Favorites' : 'Removed from Favorites');
        };

        const plBtn = document.getElementById('det-played');
        let isPl = !!ud.Played;
        plBtn.onclick = async () => {
          isPl = !isPl;
          await this.api.setPlayed(item.Id, isPl);
          plBtn.classList.toggle('is-active', isPl);
          plBtn.innerHTML = ico('check', 'ico-sm') + '<span>' + (isPl ? 'Watched' : 'Mark Watched') + '</span>';
          toast(isPl ? 'Marked as watched' : 'Marked as unwatched');
        };

        document.getElementById('det-playlist').onclick = () => this.openAddToPlaylistModal(item);
        const extBtn = document.getElementById('det-external');
        if (extBtn) extBtn.onclick = () => this.openExternalPlayerModal(item, selectedSource?.Id);
        const osBtn = document.getElementById('det-opensubs');
        if (osBtn) osBtn.onclick = () => this.openSubtitleSearchModal(item);

        if (isAdmin) {
          const moreBtn = document.getElementById('det-more-btn');
          const moreMenu = document.getElementById('det-more-menu');
          if (moreBtn && moreMenu) {
            moreBtn.onclick = (e) => { e.stopPropagation(); moreMenu.classList.toggle('open'); };
          }
          document.getElementById('det-identify').onclick = () => { if (moreMenu) moreMenu.classList.remove('open'); this.openIdentifyModal(item); };
          document.getElementById('det-refresh').onclick = async () => {
            if (moreMenu) moreMenu.classList.remove('open');
            await this.api.refreshItem(item.Id);
            toast('Metadata refreshed');
            this.renderItemDetail(item.Id, this._routeSeq);
          };
          document.getElementById('det-col').onclick = () => { if (moreMenu) moreMenu.classList.remove('open'); this.openAddToCollectionModal(item); };
        }

        const body = document.getElementById('det-body');

        if (item.Type === 'Series') {
          await this._renderSeasonsAndEpisodes(body, item, seq);
          if (seq !== this._routeSeq) return;
        }

        if (isMovie && item.Chapters && item.Chapters.length) {
          const cSec = document.createElement('section');
          cSec.className = 'section';
          cSec.innerHTML = `
            <div class="section-head"><h2 class="section-title">Chapters <span class="section-kicker">${item.Chapters.length}</span></h2></div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              ${item.Chapters.map((c) => '<button class="chip" type="button" data-sec="' + (c.StartPositionTicks / TICKS_PER_SEC) + '"><span class="mono" style="color:var(--amber)">' + fmtTimeSec(c.StartPositionTicks / TICKS_PER_SEC) + '</span><span>' + esc(c.Name) + '</span></button>').join('')}
            </div>
          `;
          cSec.querySelectorAll('[data-sec]').forEach((b) => {
            b.onclick = () => this.playItem(item.Id, { mediaSourceId: selectedSource?.Id, startSec: parseFloat(b.dataset.sec) });
          });
          body.appendChild(cSec);
        }

        if (item.People && item.People.length) {
          const pSec = document.createElement('section');
          pSec.className = 'section';
          pSec.innerHTML = '<div class="section-head"><h2 class="section-title">Cast & Crew</h2></div><div class="rail-wrap"><button class="rail-arrow left" type="button" aria-label="Scroll left">' + ico('chevL') + '</button><div class="rail"></div><button class="rail-arrow right" type="button" aria-label="Scroll right">' + ico('chevR') + '</button></div>';
          const prail = pSec.querySelector('.rail');
          for (const p of item.People.slice(0, 24)) {
            const pc = document.createElement('div');
            pc.className = 'cast-card';
            pc.innerHTML = `
              <div class="cast-avatar">${esc((p.Name || '?').charAt(0).toUpperCase())}</div>
              <div class="cast-name" title="${esc(p.Name)}">${esc(p.Name)}</div>
              <div class="cast-role" title="${esc(p.Role || p.Type)}">${esc(p.Role || p.Type)}</div>
            `;
            pc.onclick = () => this.go('#/person/' + encodeURIComponent(p.Name));
            prail.appendChild(pc);
          }
          body.appendChild(pSec);
          wireRailArrows(pSec.querySelector('.rail-wrap'));
        }

        // Lazy Theme Song toggle (opt-in click, stops cleanly on navigation or playback)
        this.api.getThemeSongs(item.Id).then((tsRes) => {
          if (seq !== this._routeSeq) return;
          const songs = (tsRes && tsRes.Items) || [];
          const song = songs[0];
          const slot = document.getElementById('det-theme-slot');
          if (!song || !slot) return;
          const btn = document.createElement('button');
          btn.type = 'button';
          btn.className = 'theme-pill';
          btn.id = 'det-theme-btn';
          btn.innerHTML = '<span class="eq-bars"><i></i><i></i><i></i></span><span>Theme</span>';
          btn.onclick = () => {
            if (this._themeAudio && !this._themeAudio.paused) {
              this.stopThemeAudio();
              btn.classList.remove('playing');
              return;
            }
            this.stopThemeAudio();
            const streamPath = (song.MediaSources && song.MediaSources[0] && song.MediaSources[0].DirectStreamUrl)
              || ('/Audio/' + song.Id + '/stream?Static=true');
            const audio = new Audio(this.api.authedUrl(streamPath));
            audio.volume = 0.45;
            audio.onended = () => { btn.classList.remove('playing'); if (this._themeAudio === audio) this._themeAudio = null; };
            audio.onerror = () => { btn.classList.remove('playing'); toast('Could not play theme audio'); };
            this._themeAudio = audio;
            btn.classList.add('playing');
            audio.play().catch(() => { btn.classList.remove('playing'); });
          };
          slot.replaceWith(btn);
        }).catch(() => {});

        const extrasHost = document.createElement('div');
        body.appendChild(extrasHost);
        Promise.all([
          this.api.getLocalTrailers(item.Id).catch(() => []),
          this.api.getSpecialFeatures(item.Id).catch(() => []),
        ]).then(([trailers, specials]) => {
          if (seq !== this._routeSeq) return;
          if (Array.isArray(trailers) && trailers.length) {
            renderRail(extrasHost, 'Trailers', trailers, { wide: true, playOnClick: true, eyebrow: 'TRAILER' });
          }
          if (Array.isArray(specials) && specials.length) {
            renderRail(extrasHost, 'Extras & Featurettes', specials, { wide: true, playOnClick: true, eyebrow: 'EXTRA' });
          }
        });

        this.api.getSimilar(item.Id, 12).then((sim) => {
          if (seq !== this._routeSeq) return;
          if (sim && sim.Items && sim.Items.length) {
            renderRail(body, 'More Like This', sim.Items);
          }
        }).catch(() => {});
      } catch (err) {
        if (seq !== this._routeSeq) return;
        this._setTopbarSolid(true);
        root.innerHTML = '<div class="container" style="padding-top:36px"><div class="empty-state"><h3>Item not found</h3><p>' + esc(err.message) + '</p></div></div>';
      }
    },

    async _renderSeasonsAndEpisodes(container, series, seq) {
      const sRes = await this.api.getSeasons(series.Id);
      if (seq !== this._routeSeq) return;
      const seasons = (sRes && sRes.Items) || [];
      if (!seasons.length) return;

      const sec = document.createElement('section');
      sec.className = 'section';
      sec.innerHTML = `
        <div class="section-head"><h2 class="section-title">Episodes</h2></div>
        <div class="season-tabs" id="season-tabs"></div>
        <div class="episode-list" id="ep-list"></div>
      `;
      container.appendChild(sec);

      const tabs = sec.querySelector('#season-tabs');
      const epList = sec.querySelector('#ep-list');

      let activeSeason = seasons.find((s) => (s.IndexNumber || 0) > 0 && s.UserData && s.UserData.UnplayedItemCount > 0)
        || seasons.find((s) => (s.IndexNumber || 0) > 0)
        || seasons[0];

      const loadSeason = async (season) => {
        activeSeason = season;
        tabs.querySelectorAll('.chip').forEach((c) => c.classList.toggle('active', c.dataset.sid === season.Id));
        epList.innerHTML = '<div style="padding:32px;text-align:center"><div class="spinner" style="margin:0 auto"></div></div>';
        const res = await this.api.getEpisodes(series.Id, { seasonId: season.Id });
        if (seq !== this._routeSeq) return;
        const eps = (res && res.Items) || [];
        epList.innerHTML = '';
        for (const ep of eps) {
          const ud = ep.UserData || {};
          const pct = ud.PlayedPercentage || (ud.PlaybackPositionTicks && ep.RunTimeTicks ? (ud.PlaybackPositionTicks / ep.RunTimeTicks) * 100 : 0);
          const streams = ep.MediaStreams || (ep.MediaSources && ep.MediaSources[0] && ep.MediaSources[0].MediaStreams) || [];
          const vs = streams.find((s) => s.Type === 'Video');
          const as = streams.find((s) => s.Type === 'Audio');
          const thumbUrl = primaryImgUrl(ep, true);
          const code = ep.IndexNumber != null ? 'E' + String(ep.IndexNumber).padStart(2, '0') : '';

          const row = document.createElement('div');
          row.className = 'ep-row';
          const multiSrc = ep.MediaSources && ep.MediaSources.length > 1;
          let epSourceId = ep.MediaSources && ep.MediaSources[0] ? ep.MediaSources[0].Id : undefined;
          row.innerHTML = `
            <div class="ep-thumb">
              ${thumbUrl ? '<img loading="lazy" src="' + esc(thumbUrl) + '" alt="">' : '<div class="card-fallback"><span class="mono">' + esc(code) + '</span></div>'}
              <div class="card-hover-play"><div class="play-circle" style="width:42px;height:42px">${ico('play', 'ico-sm')}</div></div>
              ${pct > 1 && pct < 96 ? '<div class="card-prog"><div style="width:' + Math.min(100, pct).toFixed(1) + '%"></div></div>' : ''}
            </div>
            <div class="ep-body">
              <div class="ep-title">
                ${code ? '<span class="ep-code">' + esc(code) + '</span>' : ''}
                <span>${esc(ep.Name)}</span>
              </div>
              <div class="ep-meta">
                ${ep.RunTimeTicks ? '<span class="mono">' + fmtDuration(ep.RunTimeTicks) + '</span>' : ''}
                ${vs && vs.Height ? '<span class="badge">' + (vs.Height >= 2000 ? '4K' : vs.Height + 'p') + '</span>' : ''}
                ${vs && vs.Codec ? '<span class="badge">' + esc(vs.Codec.toUpperCase()) + '</span>' : ''}
                ${vs && vs.VideoRangeType && vs.VideoRangeType !== 'SDR' ? '<span class="badge badge-hdr">' + esc(vs.VideoRangeType) + '</span>' : ''}
                ${as && as.Codec ? '<span class="badge">' + esc(as.Codec.toUpperCase() + (as.ChannelLayout ? ' ' + as.ChannelLayout : '')) + '</span>' : ''}
                <span class="badge badge-ok ep-watched-pill" style="${ud.Played ? '' : 'display:none'}">${ico('check', 'ico-xs')} Watched</span>
              </div>
              ${ep.Overview ? '<div class="ep-overview">' + esc(ep.Overview) + '</div>' : ''}
              ${multiSrc ? '<select class="select ep-ver-select" aria-label="Episode version">' + ep.MediaSources.map((ms) => '<option value="' + esc(ms.Id) + '">' + esc((ms.Name || 'Version') + (ms.Size ? ' · ' + fmtBytes(ms.Size) : '')) + '</option>').join('') + '</select>' : ''}
            </div>
            <div class="ep-actions">
              <button class="btn btn-primary btn-sm ep-play-btn" type="button">${ico('play', 'ico-sm')}<span>Play</span></button>
              <button class="btn btn-ghost btn-sm ep-mark-btn ${ud.Played ? 'is-active' : ''}" type="button" title="Toggle Watched" aria-label="Toggle Watched">${ico('check', 'ico-sm')}</button>
              <button class="btn btn-ghost btn-sm ep-ext-btn" type="button" title="External Player / Download" aria-label="External Player">${ico('external', 'ico-sm')}</button>
            </div>
          `;
          const epVerSel = row.querySelector('.ep-ver-select');
          if (epVerSel) {
            epVerSel.onchange = (ev) => { ev.stopPropagation(); epSourceId = epVerSel.value; };
            epVerSel.onclick = (ev) => ev.stopPropagation();
          }
          const launchEp = () => this.playItem(ep.Id, epSourceId ? { mediaSourceId: epSourceId } : {});
          row.querySelector('.ep-thumb').onclick = launchEp;
          row.querySelector('.ep-title').onclick = launchEp;
          row.querySelector('.ep-play-btn').onclick = launchEp;
          row.querySelector('.ep-ext-btn').onclick = () => this.openExternalPlayerModal(ep, epSourceId);
          const markBtn = row.querySelector('.ep-mark-btn');
          const watchedPill = row.querySelector('.ep-watched-pill');
          let epPlayed = !!ud.Played;
          markBtn.onclick = async () => {
            epPlayed = !epPlayed;
            await this.api.setPlayed(ep.Id, epPlayed);
            markBtn.classList.toggle('is-active', epPlayed);
            if (watchedPill) watchedPill.style.display = epPlayed ? '' : 'none';
            toast(epPlayed ? 'Episode marked watched' : 'Episode marked unwatched');
          };
          epList.appendChild(row);
        }
      };

      for (const s of seasons) {
        const b = document.createElement('button');
        b.type = 'button';
        b.className = 'chip' + (s.Id === activeSeason.Id ? ' active' : '');
        b.dataset.sid = s.Id;
        const unw = s.UserData && s.UserData.UnplayedItemCount > 0;
        const dotHtml = s.ChildCount ? '<span class="season-dot' + (unw ? ' unwatched' : '') + '"></span>' : '';
        b.innerHTML = dotHtml + '<span>' + esc(s.Name + (s.ChildCount ? ' (' + s.ChildCount + ')' : '')) + '</span>';
        b.onclick = () => loadSeason(s);
        tabs.appendChild(b);
      }
      await loadSeason(activeSeason);
    },

    async playNextForSeries(seriesId) {
      try {
        const res = await this.api.getEpisodes(seriesId, { limit: 200 });
        const eps = (res && res.Items) || [];
        if (!eps.length) { toast('No episodes found'); return; }
        const target = eps.find((e) => e.UserData && e.UserData.PlaybackPositionTicks > 5 * TICKS_PER_SEC && !e.UserData.Played)
          || eps.find((e) => (e.ParentIndexNumber || 1) > 0 && !(e.UserData && e.UserData.Played))
          || eps[0];
        this.playItem(target.Id);
      } catch (e) { toast(e.message); }
    },

    // ============================================================
    // COLLECTIONS, PLAYLISTS, FAVORITES, UPCOMING, SEARCH
    // ============================================================
    async renderCollections(seq) {
      this.setActiveNav('collections');
      this._setTopbarSolid(true);
      setAmbientFromItem(null);
      const root = document.getElementById('view-root');
      const isAdmin = this.api.user?.Policy?.IsAdministrator;
      root.innerHTML = `
        <div class="container">
          <div class="page-header">
            <h1 class="page-title">Collections</h1>
            ${isAdmin ? '<button class="btn btn-primary btn-sm" id="btn-new-col" type="button">' + ico('plus', 'ico-sm') + '<span>New Collection</span></button>' : ''}
          </div>
          <div class="poster-grid" id="col-grid">${gridSkeletonHtml(8)}</div>
        </div>
      `;
      if (isAdmin) {
        document.getElementById('btn-new-col').onclick = () => {
          this.openPromptModal('New Collection', 'Collection name (e.g. Ghibli Marathon, Trilogy)', 'Create Collection', async (name) => {
            await this.api.createCollection(name, []);
            toast('Collection created');
            this.renderCollections(this._routeSeq);
          });
        };
      }
      const res = await this.api.listCollections();
      if (seq !== this._routeSeq) return;
      const items = (res && res.Items) || [];
      const grid = document.getElementById('col-grid');
      grid.innerHTML = '';
      if (!items.length) {
        grid.innerHTML = '<div class="empty-state" style="grid-column:1/-1"><h3>No collections yet</h3><p>Group related films or series together into curated box sets.</p></div>';
        return;
      }
      items.forEach((c) => grid.appendChild(buildCard(c)));
    },

    async renderBoxSetDetail(col, seq) {
      this._setTopbarSolid(true);
      setAmbientFromItem(col);
      const root = document.getElementById('view-root');
      const isAdmin = this.api.user?.Policy?.IsAdministrator;
      const res = await this.api.getCollectionItems(col.Id);
      if (seq !== this._routeSeq) return;
      const items = (res && res.Items) || [];
      root.innerHTML = `
        <div class="container">
          <div class="page-header">
            <div>
              <h1 class="page-title">${esc(col.Name)} <span class="page-count">${items.length} titles</span></h1>
              ${col.Overview ? '<p style="color:var(--ink-2);margin:6px 0 0">' + esc(col.Overview) + '</p>' : ''}
            </div>
            ${isAdmin ? '<button class="btn btn-danger btn-sm" id="del-col" type="button">' + ico('trash', 'ico-sm') + '<span>Delete Collection</span></button>' : ''}
          </div>
          <div class="poster-grid" id="bs-grid"></div>
        </div>
      `;
      if (isAdmin) {
        document.getElementById('del-col').onclick = () => {
          this.openConfirmModal('Delete Collection', 'Delete collection "' + col.Name + '"? Your media files are not affected.', 'Delete', async () => {
            await this.api.deleteItem(col.Id);
            toast('Collection deleted');
            this.go('#/collections');
          });
        };
      }
      const grid = document.getElementById('bs-grid');
      if (!items.length) grid.innerHTML = '<div class="empty-state" style="grid-column:1/-1"><h3>Empty collection</h3><p>Add titles from any film or series detail page.</p></div>';
      items.forEach((it) => grid.appendChild(buildCard(it)));
    },

    async renderPlaylists(seq) {
      this.setActiveNav('playlists');
      this._setTopbarSolid(true);
      setAmbientFromItem(null);
      const root = document.getElementById('view-root');
      root.innerHTML = `
        <div class="container">
          <div class="page-header">
            <h1 class="page-title">Playlists</h1>
            <button class="btn btn-primary btn-sm" id="btn-new-pl" type="button">${ico('plus', 'ico-sm')}<span>New Playlist</span></button>
          </div>
          <div class="poster-grid" id="pl-grid">${gridSkeletonHtml(8)}</div>
        </div>
      `;
      document.getElementById('btn-new-pl').onclick = () => {
        this.openPromptModal('New Playlist', 'Playlist name (e.g. Weekend Watchlist)', 'Create Playlist', async (name) => {
          await this.api.createPlaylist(name, []);
          toast('Playlist created');
          this.renderPlaylists(this._routeSeq);
        });
      };
      const res = await this.api.listPlaylists();
      if (seq !== this._routeSeq) return;
      const items = (res && res.Items) || [];
      const grid = document.getElementById('pl-grid');
      grid.innerHTML = '';
      if (!items.length) {
        grid.innerHTML = '<div class="empty-state" style="grid-column:1/-1"><h3>No playlists yet</h3><p>Create one here or add items from any film or series page.</p></div>';
        return;
      }
      items.forEach((p) => grid.appendChild(buildCard(p)));
    },

    async renderPlaylistDetail(pl, seq) {
      this._setTopbarSolid(true);
      setAmbientFromItem(null);
      const root = document.getElementById('view-root');
      const res = await this.api.getPlaylistItems(pl.Id);
      if (seq !== this._routeSeq) return;
      const items = (res && res.Items) || [];
      root.innerHTML = `
        <div class="container">
          <div class="page-header">
            <h1 class="page-title">${esc(pl.Name)} <span class="page-count">${items.length} titles</span></h1>
            <div class="page-header-actions">
              <button class="btn btn-secondary btn-sm" id="rename-pl" type="button">${ico('edit', 'ico-sm')}<span>Rename</span></button>
              <button class="btn btn-danger btn-sm" id="del-pl" type="button">${ico('trash', 'ico-sm')}<span>Delete Playlist</span></button>
            </div>
          </div>
          <div class="pl-queue" id="pl-items"></div>
        </div>
      `;
      document.getElementById('rename-pl').onclick = () => {
        this.openPromptModal('Rename Playlist', 'Playlist name', 'Save Name', async (name) => {
          await this.api.updatePlaylist(pl.Id, name, pl.Overview || '');
          pl.Name = name;
          toast('Playlist renamed');
          this.renderPlaylistDetail(pl, this._routeSeq);
        }, pl.Name);
      };
      document.getElementById('del-pl').onclick = () => {
        this.openConfirmModal('Delete Playlist', 'Delete playlist "' + pl.Name + '"?', 'Delete', async () => {
          await this.api.deleteItem(pl.Id);
          toast('Playlist deleted');
          this.go('#/playlists');
        });
      };
      const queue = document.getElementById('pl-items');
      if (!items.length) {
        queue.innerHTML = '<div class="empty-state"><h3>This playlist is empty</h3><p>Add titles from any film or series detail page.</p></div>';
        return;
      }
      items.forEach((it, idx) => {
        const entryId = it.PlaylistItemId || it.Id;
        const imgUrl = primaryImgUrl(it, true);
        const sub = it.Type === 'Episode'
          ? [it.SeriesName, it.ParentIndexNumber != null && it.IndexNumber != null ? 'S' + String(it.ParentIndexNumber).padStart(2, '0') + 'E' + String(it.IndexNumber).padStart(2, '0') : ''].filter(Boolean).join(' · ')
          : [it.ProductionYear, it.RunTimeTicks ? fmtDuration(it.RunTimeTicks) : ''].filter(Boolean).join(' · ');
        const row = document.createElement('div');
        row.className = 'pl-row';
        row.innerHTML = `
          <div class="pl-idx">${String(idx + 1).padStart(2, '0')}</div>
          <div class="pl-art">${imgUrl ? '<img loading="lazy" src="' + esc(imgUrl) + '" alt="">' : '<div class="card-fallback">' + ico('film', 'ico-sm') + '</div>'}</div>
          <div class="pl-info">
            <div class="pl-name">${esc(it.Name)}</div>
            <div class="pl-sub">${esc(sub || it.Type || '')}</div>
          </div>
          <div class="pl-controls">
            <button class="btn btn-ghost btn-icon pl-up" type="button" title="Move up" aria-label="Move up" ${idx === 0 ? 'disabled' : ''}>${ico('arrowUp', 'ico-sm')}</button>
            <button class="btn btn-ghost btn-icon pl-down" type="button" title="Move down" aria-label="Move down" ${idx === items.length - 1 ? 'disabled' : ''}>${ico('arrowDown', 'ico-sm')}</button>
            <button class="btn btn-secondary btn-icon pl-play" type="button" title="Play" aria-label="Play">${ico('play', 'ico-sm')}</button>
            <button class="btn btn-ghost btn-icon pl-rem" type="button" title="Remove from playlist" aria-label="Remove">${ico('close', 'ico-sm')}</button>
          </div>
        `;
        const openIt = () => {
          if (it.Type === 'Episode') this.playItem(it.Id);
          else this.go('#/item/' + it.Id);
        };
        row.querySelector('.pl-art').onclick = openIt;
        row.querySelector('.pl-info').onclick = openIt;
        row.querySelector('.pl-play').onclick = () => {
          if (it.Type === 'Series') this.playNextForSeries(it.Id);
          else this.playItem(it.Id);
        };
        row.querySelector('.pl-up').onclick = async () => {
          if (idx <= 0) return;
          try {
            await this.api.movePlaylistItem(pl.Id, entryId, idx - 1);
            this.renderPlaylistDetail(pl, this._routeSeq);
          } catch (e) { toast(e.message); }
        };
        row.querySelector('.pl-down').onclick = async () => {
          if (idx >= items.length - 1) return;
          try {
            await this.api.movePlaylistItem(pl.Id, entryId, idx + 1);
            this.renderPlaylistDetail(pl, this._routeSeq);
          } catch (e) { toast(e.message); }
        };
        row.querySelector('.pl-rem').onclick = async () => {
          try {
            await this.api.removePlaylistItems(pl.Id, [entryId]);
            toast('Removed from playlist');
            this.renderPlaylistDetail(pl, this._routeSeq);
          } catch (e) { toast(e.message); }
        };
        queue.appendChild(row);
      });
    },

    async renderFavorites(seq) {
      this.setActiveNav('favorites');
      await this.renderFilteredPage('Favorites', { Filters: 'IsFavorite' }, seq);
    },

    async renderUpcoming(seq) {
      this.setActiveNav('upcoming');
      this._setTopbarSolid(true);
      setAmbientFromItem(null);
      const root = document.getElementById('view-root');
      root.innerHTML = '<div class="container"><div class="page-header"><h1 class="page-title">Upcoming Episodes</h1></div><div id="up-list"><div style="padding:36px;text-align:center"><div class="spinner" style="margin:0 auto"></div></div></div></div>';
      try {
        const res = await this.api.getUpcoming(50);
        if (seq !== this._routeSeq) return;
        const items = (res && res.Items) || [];
        const box = document.getElementById('up-list');
        if (!items.length) {
          box.innerHTML = '<div class="empty-state"><h3>All quiet on the schedule</h3><p>No upcoming episodes in the next 30 days for your continuing series.</p></div>';
          return;
        }
        box.innerHTML = '';
        for (const ep of items) {
          const code = ep.ParentIndexNumber != null && ep.IndexNumber != null
            ? 'S' + String(ep.ParentIndexNumber).padStart(2, '0') + 'E' + String(ep.IndexNumber).padStart(2, '0')
            : '';
          const dateStr = ep.PremiereDate ? ep.PremiereDate.slice(0, 10) : 'TBA';
          const row = document.createElement('div');
          row.className = 'upcoming-row';
          row.innerHTML = `
            <div>
              <div style="font-weight:750;font-size:15.5px;display:flex;align-items:center;gap:8px;flex-wrap:wrap">
                <span>${esc(ep.SeriesName || 'Series')}</span>
                ${code ? '<span class="badge badge-amber">' + esc(code) + '</span>' : ''}
              </div>
              <div style="color:var(--ink-2);font-size:13.5px;margin-top:4px">${esc(ep.Name)}</div>
            </div>
            <div class="badge">${esc(dateStr)}</div>
          `;
          row.onclick = () => { if (ep.SeriesId) this.go('#/item/' + ep.SeriesId); };
          box.appendChild(row);
        }
      } catch (e) {
        if (seq !== this._routeSeq) return;
        document.getElementById('up-list').innerHTML = '<div class="empty-state">' + esc(e.message) + '</div>';
      }
    },

    async renderSearchPage(q, seq) {
      this.setActiveNav('');
      await this.renderFilteredPage('Search: "' + q + '"', { SearchTerm: q }, seq);
    },

    async renderFilteredPage(title, extraParams, seq) {
      this._setTopbarSolid(true);
      setAmbientFromItem(null);
      const root = document.getElementById('view-root');
      root.innerHTML = `
        <div class="container">
          <div class="page-header"><h1 class="page-title">${esc(title)} <span class="page-count" id="fp-cnt"></span></h1></div>
          <div class="poster-grid" id="fp-grid">${gridSkeletonHtml(12)}</div>
        </div>
      `;
      try {
        const res = await this.api.queryItems(Object.assign({ IncludeItemTypes: 'Series,Movie', Recursive: 'true', Limit: 100 }, extraParams));
        if (seq !== this._routeSeq) return;
        const items = (res && res.Items) || [];
        const total = (res && res.TotalRecordCount) || items.length;
        document.getElementById('fp-cnt').textContent = total + ' titles';
        const grid = document.getElementById('fp-grid');
        grid.innerHTML = '';
        if (!items.length) {
          grid.innerHTML = '<div class="empty-state" style="grid-column:1/-1"><h3>Nothing found</h3><p>No matching titles in your library.</p></div>';
          return;
        }
        items.forEach((it) => grid.appendChild(buildCard(it)));
      } catch (err) {
        if (seq !== this._routeSeq) return;
        document.getElementById('fp-grid').innerHTML = '<div class="empty-state" style="grid-column:1/-1">' + esc(err.message) + '</div>';
      }
    },

    // ============================================================
    // LAUNCH CINEMA PLAYER
    // ============================================================
    playItem(itemId, opts = {}) {
      this.stopThemeAudio();
      this.closeCommandPalette();
      this.closeModal();
      if (this.player && !this.player.closed) {
        this.player.close();
      }
      this.player = new global.FinPlayer(this.api, () => {
        if ((location.hash || '#/home').startsWith('#/home')) {
          this.renderHome(this._routeSeq);
        }
      });
      this.player.open(itemId, opts);
    },

    // ============================================================
    // BESPOKE GLASSMORPHIC MODALS (Zero Native Prompt/Confirm!)
    // ============================================================
    openModal(title, bodyHtml, onReady) {
      const mr = document.getElementById('modal-root');
      document.body.classList.add('modal-open');
      mr.innerHTML = `
        <div class="modal-backdrop" id="m-bg">
          <div class="modal-box" role="dialog" aria-modal="true">
            <div class="modal-head">
              <h2>${esc(title)}</h2>
              <button class="btn btn-ghost btn-icon" id="m-close" type="button" aria-label="Close">${ico('close')}</button>
            </div>
            <div id="m-body">${bodyHtml}</div>
          </div>
        </div>
      `;
      const close = () => this.closeModal();
      mr.querySelector('#m-close').onclick = close;
      mr.querySelector('#m-bg').onclick = (e) => { if (e.target.id === 'm-bg') close(); };
      if (onReady) onReady(mr.querySelector('#m-body'), close);
    },

    closeModal() {
      const mr = document.getElementById('modal-root');
      if (mr) mr.innerHTML = '';
      if (!this._cmdOpen) document.body.classList.remove('modal-open');
    },

    openPromptModal(title, placeholder, submitLabel, onSubmit, initialValue) {
      this.openModal(title, `
        <form id="m-prompt-form">
          <div class="field">
            <label for="m-prompt-in">Name</label>
            <input class="input" id="m-prompt-in" required placeholder="${esc(placeholder)}" value="${esc(initialValue || '')}">
          </div>
          <div class="form-err" id="m-prompt-err"></div>
          <div class="modal-actions">
            <button class="btn btn-ghost" type="button" id="m-prompt-cancel">Cancel</button>
            <button class="btn btn-primary" type="submit" id="m-prompt-ok">${esc(submitLabel || 'Save')}</button>
          </div>
        </form>
      `, (body, close) => {
        const inp = body.querySelector('#m-prompt-in');
        setTimeout(() => { inp.focus(); if (initialValue) inp.select(); }, 20);
        body.querySelector('#m-prompt-cancel').onclick = close;
        body.querySelector('#m-prompt-form').onsubmit = async (e) => {
          e.preventDefault();
          const val = inp.value.trim();
          if (!val) return;
          const btn = body.querySelector('#m-prompt-ok');
          btn.disabled = true;
          try {
            await onSubmit(val);
            close();
          } catch (err) {
            body.querySelector('#m-prompt-err').textContent = err.message;
            btn.disabled = false;
          }
        };
      });
    },

    openConfirmModal(title, message, confirmLabel, onConfirm) {
      this.openModal(title, `
        <p style="color:var(--ink-2);font-size:14px;line-height:1.55;margin:0">${esc(message)}</p>
        <div class="modal-actions">
          <button class="btn btn-ghost" type="button" id="m-conf-cancel">Cancel</button>
          <button class="btn btn-danger" type="button" id="m-conf-ok">${esc(confirmLabel || 'Confirm')}</button>
        </div>
      `, (body, close) => {
        body.querySelector('#m-conf-cancel').onclick = close;
        body.querySelector('#m-conf-ok').onclick = async () => {
          const btn = body.querySelector('#m-conf-ok');
          btn.disabled = true;
          try {
            await onConfirm();
            close();
          } catch (err) {
            toast(err.message);
            btn.disabled = false;
          }
        };
      });
    },

    openQuickConnectModal() {
      this.openModal('Approve TV / App Quick Connect', `
        <p style="color:var(--ink-2);font-size:13.5px;margin-top:0;line-height:1.5">Enter the 6-digit code shown on Fladder, Findroid, Infuse, or Jellyfin TV to sign in as <b>${esc(this.api.user.Name)}</b>.</p>
        <div class="field">
          <label for="qc-code">6-Digit Code</label>
          <input class="input mono" id="qc-code" maxlength="10" placeholder="482910" style="font-size:22px;letter-spacing:0.25em;text-align:center">
        </div>
        <div class="form-err" id="qc-err"></div>
        <button class="btn btn-primary" id="qc-go" type="button" style="width:100%">Authorize Device</button>
      `, (body, close) => {
        const inp = body.querySelector('#qc-code');
        setTimeout(() => inp.focus(), 20);
        const go = async () => {
          try {
            await this.api.authorizeQuickConnect(inp.value);
            toast('Quick Connect approved');
            close();
          } catch (e) { body.querySelector('#qc-err').textContent = e.message; }
        };
        body.querySelector('#qc-go').onclick = go;
        inp.addEventListener('keydown', (e) => { if (e.key === 'Enter') go(); });
      });
    },

    openAccountModal() {
      const u = this.api.user;
      const cfg = (u && u.Configuration) || {};
      this.openModal('Account — ' + (u ? u.Name : ''), `
        <div class="modal-tabs">
          <button class="chip active" type="button" data-tab="prefs">Profile & Prefs</button>
          <button class="chip" type="button" data-tab="pw">Password</button>
          <button class="chip" type="button" data-tab="devs">Devices</button>
        </div>
        <div id="acc-pane"></div>
        <div style="margin-top:18px;padding-top:14px;border-top:1px solid var(--hairline);display:flex;justify-content:space-between;align-items:center">
          <button class="btn btn-danger btn-sm" type="button" id="acc-logout">Sign Out</button>
          ${u && u.Policy && u.Policy.IsAdministrator ? '<a class="btn btn-ghost btn-sm" href="/admin">Open /admin &rarr;</a>' : ''}
        </div>
      `, (body, close) => {
        const pane = body.querySelector('#acc-pane');
        const showTab = (t) => {
          body.querySelectorAll('[data-tab]').forEach((b) => b.classList.toggle('active', b.dataset.tab === t));
          if (t === 'prefs') {
            pane.innerHTML = `
              <div style="display:flex;align-items:center;gap:14px;margin-bottom:18px">
                ${avatarHtml(u, 'avatar-lg')}
                <div>
                  <div style="font-weight:750;margin-bottom:6px">${esc(u.Name)}</div>
                  <div style="display:flex;gap:8px;flex-wrap:wrap">
                    <label class="btn btn-secondary btn-sm">Upload Avatar<input type="file" id="acc-av-file" accept="image/png,image/jpeg,image/webp" hidden></label>
                    ${u.PrimaryImageTag ? '<button class="btn btn-ghost btn-sm" type="button" id="acc-av-del">Remove</button>' : ''}
                  </div>
                </div>
              </div>
              <div class="field"><label>Preferred Audio Language (ISO-639-2, e.g. jpn, eng)</label><input class="input" id="acc-alang" value="${esc(cfg.AudioLanguagePreference || '')}"></div>
              <div class="field"><label>Preferred Subtitle Language (e.g. eng, ron)</label><input class="input" id="acc-slang" value="${esc(cfg.SubtitleLanguagePreference || 'eng')}"></div>
              <div class="field"><label>Subtitle Mode</label>
                <select class="select" id="acc-smode">
                  ${['Default', 'Smart', 'Always', 'OnlyForced', 'None'].map((m) => '<option value="' + m + '" ' + (cfg.SubtitleMode === m ? 'selected' : '') + '>' + m + '</option>').join('')}
                </select>
              </div>
              <button class="btn btn-primary" type="button" id="acc-save">Save Preferences</button>
            `;
            pane.querySelector('#acc-av-file').onchange = async (e) => {
              const f = e.target.files[0];
              if (!f) return;
              try {
                await this.api.uploadAvatar(f);
                await this.api.me();
                this.refreshShell();
                toast('Avatar updated');
                close();
              } catch (err) { toast(err.message); }
            };
            const delAv = pane.querySelector('#acc-av-del');
            if (delAv) delAv.onclick = async () => {
              await this.api.deleteAvatar();
              await this.api.me();
              this.refreshShell();
              toast('Avatar removed');
              close();
            };
            pane.querySelector('#acc-save').onclick = async () => {
              await this.api.updateUserConfig({
                AudioLanguagePreference: pane.querySelector('#acc-alang').value.trim(),
                SubtitleLanguagePreference: pane.querySelector('#acc-slang').value.trim(),
                SubtitleMode: pane.querySelector('#acc-smode').value,
              });
              await this.api.me();
              toast('Preferences saved');
              close();
            };
          } else if (t === 'pw') {
            pane.innerHTML = `
              <div class="field"><label>Current Password</label><input class="input" type="password" id="pw-cur"></div>
              <div class="field"><label>New Password (min 4 chars)</label><input class="input" type="password" id="pw-new"></div>
              <div class="form-err" id="pw-err"></div>
              <button class="btn btn-primary" type="button" id="pw-save">Update Password</button>
            `;
            pane.querySelector('#pw-save').onclick = async () => {
              try {
                await this.api.changePassword(pane.querySelector('#pw-cur').value, pane.querySelector('#pw-new').value);
                toast('Password updated');
                close();
              } catch (e) { pane.querySelector('#pw-err').textContent = e.message; }
            };
          } else if (t === 'devs') {
            pane.innerHTML = '<div class="spinner" style="margin:22px auto"></div>';
            this.api.listDevices().then((res) => {
              const list = (res && res.Items) || [];
              if (!list.length) { pane.innerHTML = '<div class="fp-pop-hint">No active devices.</div>'; return; }
              pane.innerHTML = list.map((d) => `
                <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;padding:10px 0;border-bottom:1px solid var(--hairline)">
                  <div style="min-width:0">
                    <div style="font-weight:700;font-size:13.5px">${esc(d.Name || d.AppName || 'Device')} <span class="badge">${esc(d.AppName || '')}</span></div>
                    <div style="font-size:12px;color:var(--ink-2);margin-top:2px">${esc(d.LastUserName || '')} &middot; <span class="mono">${esc((d.DateLastActivity || '').slice(0, 16).replace('T', ' '))}</span></div>
                  </div>
                  <button class="btn btn-danger btn-sm" type="button" data-rev="${esc(d.Id)}">Revoke</button>
                </div>
              `).join('');
              pane.querySelectorAll('[data-rev]').forEach((b) => {
                b.onclick = async () => {
                  await this.api.deleteDevice(b.dataset.rev);
                  toast('Device session revoked');
                  showTab('devs');
                };
              });
            }).catch((e) => { pane.innerHTML = '<div class="form-err">' + esc(e.message) + '</div>'; });
          }
        };
        body.querySelectorAll('[data-tab]').forEach((b) => { b.onclick = () => showTab(b.dataset.tab); });
        body.querySelector('#acc-logout').onclick = async () => {
          close();
          await this.api.logout();
          this.renderLogin();
        };
        showTab('prefs');
      });
    },

    async openAddToPlaylistModal(item) {
      const res = await this.api.listPlaylists();
      const pls = (res && res.Items) || [];
      this.openModal('Add to Playlist', `
        <div id="pl-pick">
          ${pls.map((p) => '<button class="fp-pop-item" type="button" data-pid="' + esc(p.Id) + '"><span>' + esc(p.Name) + '</span><span class="fp-badge">' + (p.ChildCount || 0) + '</span></button>').join('') || '<div class="fp-pop-hint">No playlists yet — create one below.</div>'}
        </div>
        <div class="fp-pop-sep"></div>
        <div style="display:flex;gap:8px">
          <input class="input" id="pl-new-name" placeholder="Create new playlist...">
          <button class="btn btn-primary btn-sm" type="button" id="pl-new-go">Create & Add</button>
        </div>
      `, (body, close) => {
        body.querySelectorAll('[data-pid]').forEach((b) => {
          b.onclick = async () => {
            await this.api.addPlaylistItems(b.dataset.pid, [item.Id]);
            toast('Added to playlist');
            close();
          };
        });
        body.querySelector('#pl-new-go').onclick = async () => {
          const n = body.querySelector('#pl-new-name').value.trim();
          if (!n) return;
          await this.api.createPlaylist(n, [item.Id]);
          toast('Created playlist & added');
          close();
        };
      });
    },

    async openAddToCollectionModal(item) {
      const res = await this.api.listCollections();
      const cols = (res && res.Items) || [];
      this.openModal('Add to Collection', `
        <div>
          ${cols.map((c) => '<button class="fp-pop-item" type="button" data-cid="' + esc(c.Id) + '"><span>' + esc(c.Name) + '</span><span class="fp-badge">' + (c.ChildCount || 0) + '</span></button>').join('') || '<div class="fp-pop-hint">No collections yet — create one below.</div>'}
        </div>
        <div class="fp-pop-sep"></div>
        <div style="display:flex;gap:8px">
          <input class="input" id="col-new-name" placeholder="New collection name...">
          <button class="btn btn-primary btn-sm" type="button" id="col-new-go">Create</button>
        </div>
      `, (body, close) => {
        body.querySelectorAll('[data-cid]').forEach((b) => {
          b.onclick = async () => {
            await this.api.addCollectionItems(b.dataset.cid, [item.Id]);
            toast('Added to collection');
            close();
          };
        });
        body.querySelector('#col-new-go').onclick = async () => {
          const n = body.querySelector('#col-new-name').value.trim();
          if (!n) return;
          await this.api.createCollection(n, [item.Id]);
          await this.api.getViews();
          this.refreshShell();
          toast('Created collection');
          close();
        };
      });
    },

    async openExternalPlayerModal(item, mediaSourceId) {
      try {
        const d = await this.api.directUrl(item.Id, mediaSourceId);
        const url = d.direct_url || d.proxy_url;
        const fullUrl = url.startsWith('http') ? url : new URL(url, location.href).href;
        const dlUrl = this.api.authedUrl('/Items/' + item.Id + '/Download?mediaSourceId=' + encodeURIComponent(d.source_id || item.Id));
        this.openModal('External Player — ' + item.Name, `
          <p style="color:var(--ink-2);font-size:13px;margin-top:0;line-height:1.5">Direct signed 6-hour stream at original bitrate (HDR10, Dolby Vision, 7.1 Atmos, 0% server CPU).</p>
          <a class="fp-pop-item" href="vlc://${esc(fullUrl)}"><span>Open in VLC</span><span class="fp-badge">vlc://</span></a>
          <a class="fp-pop-item" href="iina://weblink?url=${encodeURIComponent(fullUrl)}"><span>Open in IINA</span><span class="fp-badge">iina://</span></a>
          <button class="fp-pop-item" type="button" id="ex-m3u"><span>Download .m3u (mpv / Kodi / Infuse)</span><span class="fp-badge accent">.m3u</span></button>
          <button class="fp-pop-item" type="button" id="ex-copy"><span>Copy Direct Stream URL</span><span class="fp-badge">Copy</span></button>
          <a class="fp-pop-item" href="${esc(dlUrl)}" download><span>Download Original File (${fmtBytes(d.size_bytes)})</span><span class="fp-badge">Save</span></a>
        `, (body) => {
          body.querySelector('#ex-m3u').onclick = () => {
            const m3u = '#EXTM3U\n#EXTINF:-1,' + item.Name + '\n' + fullUrl + '\n';
            const blob = new Blob([m3u], { type: 'audio/x-mpegurl' });
            const a = document.createElement('a');
            a.href = URL.createObjectURL(blob);
            a.download = (item.Name.replace(/[^a-zA-Z0-9._ -]+/g, '_') || 'tektifin') + '.m3u';
            a.click();
            setTimeout(() => URL.revokeObjectURL(a.href), 2000);
          };
          body.querySelector('#ex-copy').onclick = async () => {
            try { await navigator.clipboard.writeText(fullUrl); toast('Copied direct stream URL'); }
            catch (_) { window.prompt('Direct URL:', fullUrl); }
          };
        });
      } catch (e) { toast(e.message); }
    },

    openSubtitleSearchModal(item) {
      const defLang = this.api.user?.Configuration?.SubtitleLanguagePreference || 'eng';
      this.openModal('Download Subtitles (Keyless OpenSubtitles)', `
        <div style="display:flex;gap:8px;margin-bottom:14px">
          <input class="input" id="os-lang" value="${esc(defLang)}" style="max-width:120px" placeholder="eng">
          <button class="btn btn-primary btn-sm" type="button" id="os-go">Search</button>
        </div>
        <div id="os-list"><div class="fp-pop-hint">Search for matching .srt subtitles and save directly next to the video file.</div></div>
      `, (body, close) => {
        const run = async () => {
          const listEl = body.querySelector('#os-list');
          listEl.innerHTML = '<div class="spinner" style="margin:18px auto"></div>';
          try {
            const res = await this.api.searchRemoteSubtitles(item.Id, body.querySelector('#os-lang').value.trim() || 'eng');
            if (!res || !res.length) { listEl.innerHTML = '<div class="fp-pop-hint">No results found (item requires an IMDb ID).</div>'; return; }
            listEl.innerHTML = res.slice(0, 10).map((r) => '<button class="fp-pop-item" type="button" data-tok="' + esc(r.Id) + '"><span>' + esc(r.Name) + '</span><span class="fp-badge accent">Save Sidecar</span></button>').join('');
            listEl.querySelectorAll('[data-tok]').forEach((b) => {
              b.onclick = async () => {
                b.disabled = true;
                try {
                  await this.api.downloadRemoteSubtitle(item.Id, b.dataset.tok);
                  toast('Subtitle sidecar saved');
                  close();
                  this.renderItemDetail(item.Id, this._routeSeq);
                } catch (e) { toast(e.message); b.disabled = false; }
              };
            });
          } catch (e) {
            listEl.innerHTML = '<div class="form-err">' + esc(e.message) + '</div>';
          }
        };
        body.querySelector('#os-go').onclick = run;
        run();
      });
    },

    openIdentifyModal(item) {
      const kind = item.Type === 'Movie' ? 'movie' : 'series';
      this.openModal('Identify — ' + item.Name, `
        <div style="display:flex;gap:8px;margin-bottom:14px">
          <input class="input" id="id-q" value="${esc(item.Name)}" placeholder="Title">
          <input class="input" id="id-yr" value="${esc(item.ProductionYear || '')}" placeholder="Year" style="max-width:90px">
          <button class="btn btn-primary btn-sm" type="button" id="id-go">Search</button>
        </div>
        <div id="id-res"></div>
      `, (body, close) => {
        body.querySelector('#id-go').onclick = async () => {
          const box = body.querySelector('#id-res');
          box.innerHTML = '<div class="spinner" style="margin:18px auto"></div>';
          try {
            const list = await this.api.remoteSearch(kind, body.querySelector('#id-q').value.trim(), body.querySelector('#id-yr').value.trim());
            if (!list || !list.length) { box.innerHTML = '<div class="fp-pop-hint">No matches found.</div>'; return; }
            box.innerHTML = '';
            for (const r of list.slice(0, 8)) {
              const btn = document.createElement('button');
              btn.type = 'button';
              btn.className = 'fp-pop-item';
              btn.innerHTML = '<span><b>' + esc(r.Name) + '</b> ' + (r.ProductionYear ? '(' + r.ProductionYear + ')' : '') + '</span><span class="fp-badge accent">' + esc(r.SearchProviderName || 'Apply') + '</span>';
              btn.onclick = async () => {
                await this.api.applyRemoteSearch(item.Id, r);
                toast('Metadata updated');
                close();
                this.renderItemDetail(item.Id, this._routeSeq);
              };
              box.appendChild(btn);
            }
          } catch (e) {
            box.innerHTML = '<div class="form-err">' + esc(e.message) + '</div>';
          }
        };
      });
    },
  };

  global.FinApp = App;
  document.addEventListener('DOMContentLoaded', () => App.boot());
})(window);
