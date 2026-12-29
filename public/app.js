'use strict';
/* MusicHub 前端：原生 JS，无构建。audio 常驻 DOM，切视图不销毁、不中断播放。 */
const favKeys = new Set();
const svgIco = p => '<svg viewBox="0 0 24 24" width="19" height="19" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">' + p + '</svg>';
const icoHeart = svgIco('<path d="M12 20.5C7 16.5 3.5 13.3 3.5 9.6 3.5 7 5.5 5 8 5c1.6 0 3.1.8 4 2.1C12.9 5.8 14.4 5 16 5c2.5 0 4.5 2 4.5 4.6 0 3.7-3.5 6.9-8.5 10.9z"/>');
const icoDownload = svgIco('<path d="M12 4v11m0 0l-4.5-4.5M12 15l4.5-4.5M4.5 19.5h15"/>');
const icoUpload = svgIco('<path d="M7 18.5a4.5 4.5 0 1 1 .6-8.96A6 6 0 0 1 19.3 11 3.8 3.8 0 0 1 18.5 18.5H7z"/><path d="M12 12v7m0-7L9.5 14.5M12 12l2.5 2.5"/>');
const icoPlus = svgIco('<path d="M12 5v14M5 12h14"/>');
const $ = (s, r) => (r || document).querySelector(s);
const $$ = (s, r) => Array.from((r || document).querySelectorAll(s));
const audio = $('#audio'); // 全局唯一，常驻
const SOURCE_LABEL = { local: '本地', openlist: '云端', netease: '网易云', qq: 'QQ', kugou: '酷狗', kuwo: '酷我', migu: '咪咕' };
const ONLINE = ['netease', 'qq', 'kugou', 'kuwo', 'migu'];
const LS_KEY = 'musichub-player-v1';

const state = {
  view: 'discover',
  queue: [], index: -1, mode: 'sequential', // sequential | shuffle | repeat
  openlistPath: '/', playlistId: null, pendingAdd: null,
  loaded: { discover: false, local: false, openlist: false, playlists: false, settings: false, favorites: false },
};
const MODE_LABEL = { sequential: '顺序', shuffle: '随机', repeat: '单曲循环' };
const MODE_ICON = { sequential: '⇄', shuffle: '🔀', repeat: '🔂' };

/* ---------- 工具 ---------- */
function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}
function fmt(sec) {
  sec = Number(sec);
  if (!isFinite(sec) || sec < 0) return '0:00';
  sec = Math.floor(sec);
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  const mm = h ? String(m).padStart(2, '0') : String(m);
  return (h ? h + ':' : '') + mm + ':' + String(s).padStart(2, '0');
}
function fmtSize(n) {
  n = Number(n); if (!isFinite(n) || n <= 0) return '';
  const u = ['B', 'KB', 'MB', 'GB']; let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return n.toFixed(i ? 1 : 0) + ' ' + u[i];
}
let toastTimer = null;
function toast(msg) {
  const t = $('#toast'); t.textContent = msg; t.hidden = false;
  clearTimeout(toastTimer); toastTimer = setTimeout(() => { t.hidden = true; }, 2800);
}
async function api(path, opts) {
  const res = await fetch(path, Object.assign({ headers: { 'Content-Type': 'application/json' } }, opts || {}));
  let data = null;
  try { data = await res.json(); } catch (e) { /* 非 JSON */ }
  if (!res.ok) throw new Error((data && data.error) || ('请求失败 (' + res.status + ')'));
  return data || {};
}
function badge(source) {
  const label = SOURCE_LABEL[source] || source || '未知';
  const cls = SOURCE_LABEL[source] ? 'badge-' + source : 'badge-default';
  return '<span class="badge ' + cls + '">' + esc(label) + '</span>';
}
function coverHTML(song, cls) {
  const img = song && song.cover
    ? '<img src="' + esc(song.cover) + '" alt="" loading="lazy" onerror="this.remove()">'
    : '';
  return '<div class="' + (cls || 'song-cover') + '"><span>♪</span>' + img + '</div>';
}
/* 统一歌曲结构 */
function norm(raw, fallbackSource) {
  raw = raw || {};
  return {
    id: raw.id != null ? raw.id : (raw.ref_id != null ? raw.ref_id : ''),
    ref_id: raw.ref_id != null ? String(raw.ref_id) : (raw.id != null ? String(raw.id) : ''),
    item_id: raw.item_id != null ? raw.item_id : null,
    title: raw.title || raw.name || '未知歌曲',
    artist: raw.artist || '未知歌手',
    album: raw.album || '',
    duration: raw.duration || 0,
    source: raw.source || fallbackSource || 'local',
    cover: raw.cover || '',
    mvid: raw.mvid || '',
    stream: raw.stream || '',
  };
}
function isCurrent(song) {
  const cur = state.queue[state.index];
  if (!cur || !song) return false;
  return cur.source === song.source && String(cur.ref_id || cur.id) === String(song.ref_id || song.id)
    && cur.title === song.title && (cur.stream || '') === (song.stream || '');
}

/* ---------- 歌曲行渲染 ---------- */
function songRow(song, opts) {
  opts = opts || {};
  const row = document.createElement('div');
  row.className = 'song-row' + (isCurrent(song) ? ' playing' : '');
  row.innerHTML = coverHTML(song)
    + '<div class="song-info"><div class="song-title">' + esc(song.title) + '</div>'
    + '<div class="song-sub">' + badge(song.source) + '<span>' + esc(song.artist) + (song.album ? ' · ' + esc(song.album) : '') + '</span></div></div>'
    + '<span class="song-dur">' + (song.duration ? fmt(song.duration) : '') + '</span>'
    + '<span class="row-actions">'
    + (song.mvid ? '<button class="mini-btn mv-btn" title="MV" aria-label="MV">▶</button>' : '')
    + '<button class="mini-btn fav-btn" title="收藏" aria-label="收藏">' + icoHeart + '</button>'
    + '<button class="mini-btn dl-btn" title="下载" aria-label="下载">' + icoDownload + '</button>'
    + '<button class="mini-btn up-btn" title="上传到云盘" aria-label="上传到云盘">' + icoUpload + '</button>'
    + '<button class="mini-btn add-btn" title="加入歌单" aria-label="加入歌单">' + icoPlus + '</button>'
    + (opts.removable ? '<button class="mini-btn danger remove-btn" title="从歌单移除" aria-label="从歌单移除">✕</button>' : '')
    + '</span>';
  row.addEventListener('click', () => { if (opts.onPlay) opts.onPlay(); });
  $('.add-btn', row).addEventListener('click', e => { e.stopPropagation(); openAddModal(song); });
  const mvBtn = $('.mv-btn', row);
  if (mvBtn) mvBtn.addEventListener('click', e => { e.stopPropagation(); playMV(song); });
  const favBtn = $('.fav-btn', row);
  if (isFav(song)) favBtn.classList.add('fav-on');
  favBtn.addEventListener('click', e => { e.stopPropagation(); toggleFav(song, favBtn); });
  $('.dl-btn', row).addEventListener('click', e => { e.stopPropagation(); downloadSong(song); });
  $('.up-btn', row).addEventListener('click', e => { e.stopPropagation(); uploadSong(song); });
  const rm = $('.remove-btn', row);
  if (rm) rm.addEventListener('click', e => { e.stopPropagation(); if (opts.onRemove) opts.onRemove(); });
  return row;
}
function renderSongs(el, songs, opts) {
  opts = opts || {};
  el.innerHTML = '';
  if (!songs.length) { el.innerHTML = '<div class="empty">' + esc(opts.empty || '暂无歌曲') + '</div>'; return; }
  songs.forEach((song, i) => {
    el.appendChild(songRow(song, {
      removable: opts.removable,
      onPlay: () => playFromList(songs, i),
      onRemove: opts.onRemove ? () => opts.onRemove(song) : null,
    }));
  });
}
function markPlayingRows() {
  // 轻量刷新：重渲染队列并给当前行加高亮（各列表下次渲染时自动带 playing 类）
  renderQueue();
  $$('.song-row').forEach(r => r.classList.remove('playing'));
}

/* ---------- 播放核心 ---------- */
async function resolveStream(song) {
  if (song.stream) return song.stream;
  if (ONLINE.includes(song.source)) {
    const data = await api('/api/resolve?source=' + encodeURIComponent(song.source) + '&id=' + encodeURIComponent(song.ref_id || song.id) + '&name=' + encodeURIComponent(song.title||'') + '&singer=' + encodeURIComponent(song.artist||''));
    if (data.error) throw new Error(data.error);
    if (!data.url) throw new Error('未配置解析源');
    song.stream = data.url.startsWith('http://') ? '/api/proxy?url=' + encodeURIComponent(data.url) : data.url;
    return song.stream;
  }
  throw new Error('该歌曲没有可播放的地址');
}
async function playCurrent(autoplay) {
  const song = state.queue[state.index];
  if (!song) return;
  updatePlayerUI();
  let url;
  try { url = await resolveStream(song); }
  catch (e) { toast(e.message || '播放失败'); updateMediaSession(); persist(); return; }
  if (audio.dataset.src !== url) { audio.src = url; audio.dataset.src = url; }
  if (autoplay !== false) {
    try { await audio.play(); } catch (e) { /* 浏览器策略拦截时静默 */ }
  }
  updatePlayerUI(); updateMediaSession(); persist(); loadLyrics(song); syncPlayerFav();
}
function playFromList(list, i) {
  state.queue = list.slice(); state.index = i;
  playCurrent(true);
}
function togglePlay() {
  if (state.index < 0 || !state.queue.length) { toast('先选一首歌播放'); return; }
  if (!audio.src) { playCurrent(true); return; }
  if (audio.paused) audio.play().catch(() => {}); else audio.pause();
}
function next(auto) {
  if (!state.queue.length) return;
  if (auto && state.mode === 'repeat') { audio.currentTime = 0; audio.play().catch(() => {}); return; }
  if (state.mode === 'shuffle' && state.queue.length > 1) {
    let n; do { n = Math.floor(Math.random() * state.queue.length); } while (n === state.index);
    state.index = n;
  } else {
    state.index = (state.index + 1) % state.queue.length;
  }
  playCurrent(true);
}
function prev() {
  if (!state.queue.length) return;
  if (audio.currentTime > 3) { audio.currentTime = 0; return; }
  state.index = (state.index - 1 + state.queue.length) % state.queue.length;
  playCurrent(true);
}
function cycleMode() {
  const order = ['sequential', 'shuffle', 'repeat'];
  state.mode = order[(order.indexOf(state.mode) + 1) % order.length];
  updateModeUI(); toast('播放模式：' + MODE_LABEL[state.mode]); persist();
}
function updateModeUI() {
  $('#mode-btn').textContent = MODE_ICON[state.mode];
  $('#mode-btn').title = '播放模式：' + MODE_LABEL[state.mode] + '播放';
  $('#mode-btn').classList.toggle('on', state.mode !== 'sequential');
  $('#mode-label').textContent = MODE_LABEL[state.mode];
}
function setCover(imgEl, cover) {
  if (cover) { imgEl.src = cover; imgEl.hidden = false; imgEl.onerror = () => { imgEl.hidden = true; }; }
  else { imgEl.hidden = true; imgEl.removeAttribute('src'); }
}
function updatePlayerUI() {
  const song = state.queue[state.index];
  $('#play-btn').textContent = (!audio.paused && !audio.ended) ? '⏸' : '▶';
  if (!song) return;
  $('#player-title').textContent = song.title;
  $('#player-artist').textContent = song.artist + (song.album ? ' · ' + song.album : '');
  $('#player-badge').innerHTML = badge(song.source);
  setCover($('#player-cover-img'), song.cover);
  $('#now-title').textContent = song.title;
  $('#now-artist').textContent = song.artist + (song.album ? ' · ' + song.album : '');
  $('#now-badge').innerHTML = badge(song.source);
  setCover($('#now-cover-img'), song.cover);
  $('#now-cover-fallback').style.display = song.cover ? 'none' : '';
  document.title = song.title + ' · ' + song.artist + ' — MusicHub';
  renderQueue();
}
function renderQueue() {
  const el = $('#queue-list');
  $('#queue-count').textContent = state.queue.length ? state.queue.length + ' 首' : '';
  if (!state.queue.length) { el.innerHTML = '<div class="empty">队列为空，播放任意歌曲后将显示在这里</div>'; return; }
  el.innerHTML = '';
  state.queue.forEach((song, i) => {
    const row = songRow(song, { onPlay: () => { state.index = i; playCurrent(true); } });
    if (i === state.index) row.classList.add('playing');
    el.appendChild(row);
  });
}

/* ---------- Media Session（后台/锁屏播放控制） ---------- */
function updateMediaSession() {
  if (!('mediaSession' in navigator)) return;
  const song = state.queue[state.index];
  if (song) {
    const artwork = [];
    if (song.cover) {
      const src = new URL(song.cover, location.href).href;
      [96, 128, 192, 256, 384, 512].forEach(sz => artwork.push({ src, sizes: sz + 'x' + sz, type: 'image/jpeg' }));
    } else {
      [192, 512].forEach(sz => artwork.push({ src: new URL('icon.svg', location.href).href, sizes: sz + 'x' + sz, type: 'image/svg+xml' }));
    }
    try {
      navigator.mediaSession.metadata = new MediaMetadata({
        title: song.title, artist: song.artist, album: song.album || 'MusicHub', artwork,
      });
    } catch (e) { /* 旧浏览器忽略 */ }
  }
  navigator.mediaSession.playbackState = audio.paused ? 'paused' : 'playing';
  updatePositionState();
}
function updatePositionState() {
  if (!('mediaSession' in navigator) || !navigator.mediaSession.setPositionState) return;
  if (!isFinite(audio.duration) || audio.duration <= 0) return;
  try {
    navigator.mediaSession.setPositionState({
      duration: audio.duration,
      playbackRate: audio.playbackRate || 1,
      position: Math.min(audio.currentTime || 0, audio.duration),
    });
  } catch (e) { /* 忽略 */ }
}
function setupMediaSessionHandlers() {
  if (!('mediaSession' in navigator)) return;
  const ms = navigator.mediaSession;
  const set = (action, fn) => { try { ms.setActionHandler(action, fn); } catch (e) { /* 不支持则忽略 */ } };
  set('play', () => { if (audio.src) audio.play().catch(() => {}); else playCurrent(true); });
  set('pause', () => audio.pause());
  set('previoustrack', () => prev());
  set('nexttrack', () => next(false));
  set('seekbackward', d => { audio.currentTime = Math.max(0, audio.currentTime - ((d && d.seekOffset) || 10)); updatePositionState(); });
  set('seekforward', d => {
    const t = audio.currentTime + ((d && d.seekOffset) || 10);
    audio.currentTime = isFinite(audio.duration) ? Math.min(t, audio.duration) : t;
    updatePositionState();
  });
  set('seekto', d => {
    if (d && d.seekTime != null) {
      if (d.fastSeek && audio.fastSeek) audio.fastSeek(d.seekTime); else audio.currentTime = d.seekTime;
      updatePositionState();
    }
  });
  set('stop', () => { audio.pause(); audio.currentTime = 0; });
}

/* ---------- 播放状态持久化 ---------- */
let persistTimer = null;
function persist() {
  clearTimeout(persistTimer);
  persistTimer = setTimeout(() => {
    try {
      localStorage.setItem(LS_KEY, JSON.stringify({
        queue: state.queue, index: state.index, mode: state.mode,
        volume: audio.volume, currentTime: audio.currentTime || 0,
      }));
    } catch (e) { /* 存储满/禁用时忽略 */ }
  }, 250);
}
function restoreState() {
  let saved = null;
  try { saved = JSON.parse(localStorage.getItem(LS_KEY) || 'null'); } catch (e) { saved = null; }
  if (!saved) { audio.volume = 0.8; $('#volume').value = 80; updateModeUI(); return; }
  if (Array.isArray(saved.queue)) state.queue = saved.queue.map(s => norm(s, s && s.source));
  state.index = (typeof saved.index === 'number' && saved.index >= 0 && saved.index < state.queue.length) ? saved.index : (state.queue.length ? 0 : -1);
  if (MODE_LABEL[saved.mode]) state.mode = saved.mode;
  audio.volume = (typeof saved.volume === 'number') ? Math.min(1, Math.max(0, saved.volume)) : 0.8;
  $('#volume').value = Math.round(audio.volume * 100);
  updateModeUI();
  const song = state.queue[state.index];
  if (song) {
    updatePlayerUI(); updateMediaSession();
    // 恢复进度但不自动播放（浏览器策略）：仅对已有直链的歌曲预载 src 并定位
    if (song.stream) {
      audio.src = song.stream; audio.dataset.src = song.stream;
      const seekTo = Number(saved.currentTime) || 0;
      if (seekTo > 0) {
        const onMeta = () => {
          audio.removeEventListener('loadedmetadata', onMeta);
          if (isFinite(audio.duration) && seekTo < audio.duration) audio.currentTime = seekTo;
          syncProgress();
        };
        audio.addEventListener('loadedmetadata', onMeta);
      }
    } else if (saved.currentTime) {
      $('#time-current').textContent = fmt(saved.currentTime);
    }
    if (song.duration) $('#time-duration').textContent = fmt(song.duration);
  }
}

/* ---------- audio 事件 ---------- */
function syncProgress() {
  const d = audio.duration, t = audio.currentTime || 0;
  $('#time-current').textContent = fmt(t);
  $('#time-duration').textContent = fmt(isFinite(d) && d > 0 ? d : ((state.queue[state.index] || {}).duration || 0));
  if (!syncProgress.dragging && isFinite(d) && d > 0) $('#progress').value = Math.round(t / d * 1000);
}
audio.addEventListener('timeupdate', () => { syncProgress(); updatePositionState(); persist(); });
audio.addEventListener('loadedmetadata', () => { syncProgress(); updatePositionState(); });
audio.addEventListener('durationchange', () => { syncProgress(); updatePositionState(); });
audio.addEventListener('play', () => { updatePlayerUI(); updateMediaSession(); persist(); });
audio.addEventListener('pause', () => { updatePlayerUI(); updateMediaSession(); persist(); });
audio.addEventListener('ended', () => next(true));
audio.addEventListener('error', () => { if (audio.src) toast('播放出错，无法加载音频'); });

$('#play-btn').addEventListener('click', togglePlay);
$('#next-btn').addEventListener('click', () => next(false));
$('#prev-btn').addEventListener('click', prev);
$('#mode-btn').addEventListener('click', cycleMode);
$('#player-song').addEventListener('click', () => { document.querySelector('#view-now').hidden = false; });
$('#now-close').addEventListener('click', () => { document.querySelector('#view-now').hidden = true; });
const progressEl = $('#progress');
progressEl.addEventListener('pointerdown', () => { syncProgress.dragging = true; });
progressEl.addEventListener('input', () => {
  if (isFinite(audio.duration) && audio.duration > 0) {
    $('#time-current').textContent = fmt(progressEl.value / 1000 * audio.duration);
  }
});
progressEl.addEventListener('change', () => {
  syncProgress.dragging = false;
  if (isFinite(audio.duration) && audio.duration > 0) {
    audio.currentTime = progressEl.value / 1000 * audio.duration;
    updatePositionState(); persist();
  }
});
$('#volume').addEventListener('input', e => { audio.volume = e.target.value / 100; persist(); });

/* ---------- 视图切换（不触碰 audio） ---------- */
function switchView(view) {
  state.view = view;
  $$('.view').forEach(v => v.classList.toggle('active', v.id === 'view-' + view));
  $$('.nav-item').forEach(b => b.classList.toggle('active', b.dataset.view === view));
  $$('.tab-item').forEach(b => b.classList.toggle('active', b.dataset.view === view));
  window.scrollTo(0, 0);
  if (view === 'discover' && !state.loaded.discover) loadDiscover();
  if (view === 'local' && !state.loaded.local) loadLocal('');
  if (view === 'openlist' && !state.loaded.openlist) loadOpenList(state.openlistPath);
  if (view === 'playlists' && !state.loaded.playlists) loadPlaylists();
  if (view === 'settings' && !state.loaded.settings) loadSettings();
  if (view === 'now') renderQueue();
}
$$('.nav-item,.tab-item').forEach(b => b.addEventListener('click', () => switchView(b.dataset.view)));

/* ---------- 发现 ---------- */
async function loadDiscover(chart) {
  chart = chart || 'hot';
  const grid = $('#album-grid'), list = $('#discover-songs');
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const [plsData, songsData] = await Promise.all([
      api('/api/discover/playlists').catch(() => ({ playlists: [] })),
      api('/api/discover?chart=' + chart),
    ]);
    state.loaded.discover = true;
    const pls = plsData.playlists || [];
    grid.innerHTML = pls.length ? '' : '<div class="empty">暂无推荐歌单</div>';
    pls.forEach(pl => {
      const card = document.createElement('div');
      card.className = 'album-card';
      card.innerHTML = coverHTML({ cover: pl.cover }, 'album-cover')
        + '<div class="album-name">' + esc(pl.name || '') + '</div>'
        + '<div class="album-meta">' + (pl.play_count ? Math.round(pl.play_count / 10000) + '万播放' : '') + '</div>';
      card.addEventListener('click', async () => {
        $('#discover-list-title').textContent = pl.name;
        list.innerHTML = '<div class="empty">加载中…</div>';
        try {
          const d = await api('/api/discover/playlist?id=' + encodeURIComponent(pl.id));
          renderSongs(list, (d.results || []).map(s => norm(s, 'netease')), { empty: '歌单暂无歌曲' });
          list.scrollIntoView({ behavior: 'smooth', block: 'start' });
        } catch (e) { toast(e.message); }
      });
      grid.appendChild(card);
    });
    renderSongs(list, (songsData.results || []).map(s => norm(s, 'netease')), { empty: '暂无歌曲' });
  } catch (e) {
    list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>';
  }
}
$$('.chart-tab').forEach(b => b.addEventListener('click', () => {
  $$('.chart-tab').forEach(x => x.classList.toggle('active', x === b));
  $('#discover-list-title').textContent = b.textContent + '榜';
  loadDiscover(b.dataset.chart);
}));
$('#discover-refresh').addEventListener('click', () => { state.loaded.discover = false; loadDiscover(); });

/* ---------- 本地音乐 ---------- */
let localTimer = null;
async function loadLocal(q) {
  const list = $('#local-songs');
  try {
    const d = await api('/api/songs' + (q ? '?q=' + encodeURIComponent(q) : ''));
    state.loaded.local = true;
    renderSongs(list, (d.songs || []).map(s => norm(s, 'local')), { empty: q ? '没有匹配的本地歌曲' : '暂无本地歌曲，点「扫描音乐库」' });
  } catch (e) { list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
}
$('#local-filter').addEventListener('input', e => {
  clearTimeout(localTimer);
  const q = e.target.value.trim();
  localTimer = setTimeout(() => loadLocal(q), 300);
});
$('#scan-btn').addEventListener('click', async e => {
  const btn = e.currentTarget; btn.disabled = true; btn.textContent = '扫描中…';
  try {
    const d = await api('/api/scan', { method: 'POST' });
    toast('扫描完成，共 ' + (d.scanned != null ? d.scanned : 0) + ' 首');
    state.loaded.discover = false;
    await loadLocal($('#local-filter').value.trim());
  } catch (err) { toast(err.message); }
  btn.disabled = false; btn.textContent = '扫描音乐库';
});

/* ---------- 聚合搜索 ---------- */
$('#search-form').addEventListener('submit', async e => {
  e.preventDefault();
  const q = $('#search-input').value.trim();
  if (!q) { toast('请输入搜索关键词'); return; }
  const list = $('#search-results');
  list.innerHTML = '<div class="empty">聚合搜索中…</div>';
  try {
    const d = await api('/api/search?q=' + encodeURIComponent(q));
    try { localStorage.setItem('musichub-search', JSON.stringify({ q, results: d.results || [] })); } catch (e) {}
    renderSongs(list, (d.results || []).map(s => norm(s, s.source)), { empty: '没有搜到相关歌曲' });
  } catch (err) { list.innerHTML = '<div class="empty">' + esc(err.message) + '</div>'; toast(err.message); }
});

/* ---------- OpenList ---------- */
const AUDIO_EXT = /\.(mp3|flac|wav|m4a|aac|ogg|opus|wma|ape|alac)$/i;
function renderBreadcrumb() {
  const el = $('#openlist-breadcrumb');
  const parts = state.openlistPath.split('/').filter(Boolean);
  let html = '<button class="crumb" data-path="/">根目录</button>';
  let acc = '';
  parts.forEach(p => { acc += '/' + p; html += '<span class="crumb-sep">›</span><button class="crumb" data-path="' + esc(acc) + '">' + esc(p) + '</button>'; });
  el.innerHTML = html;
  $$('.crumb', el).forEach(b => b.addEventListener('click', () => loadOpenList(b.dataset.path)));
  $('#openlist-path-label').textContent = state.openlistPath;
}
async function loadOpenList(path) {
  state.openlistPath = path || '/';
  renderBreadcrumb();
  const list = $('#openlist-list');
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const d = await api('/api/openlist/list?path=' + encodeURIComponent(state.openlistPath));
    state.loaded.openlist = true;
    const items = d.items || [];
    list.innerHTML = items.length ? '' : '<div class="empty">此目录为空（或尚未在设置中配置 OpenList）</div>';
    // 音乐文件组成播放队列
    const musicSongs = items.filter(it => !it.is_dir && AUDIO_EXT.test(it.name)).map(it => norm({
      title: it.name.replace(AUDIO_EXT, ''), artist: 'OpenList', album: state.openlistPath,
      source: 'openlist', ref_id: it.path,
      stream: '/api/openlist/stream?path=' + encodeURIComponent(it.path),
    }, 'openlist'));
    items.forEach(it => {
      if (it.is_dir) {
        const row = document.createElement('div');
        row.className = 'song-row';
        row.innerHTML = '<div class="song-cover folder"><span>📁</span></div>'
          + '<div class="song-info"><div class="song-title">' + esc(it.name) + '</div><div class="song-sub">文件夹</div></div>'
          + badge('openlist') + '<span class="song-dur">›</span>';
        row.addEventListener('click', () => loadOpenList(it.path));
        list.appendChild(row);
      } else if (AUDIO_EXT.test(it.name)) {
        const song = musicSongs.find(s => s.ref_id === it.path);
        const row = songRow(song, { onPlay: () => playFromList(musicSongs, musicSongs.indexOf(song)) });
        const sub = $('.song-sub', row);
        if (sub) sub.textContent = 'OpenList' + (it.size ? ' · ' + fmtSize(it.size) : '');
        list.appendChild(row);
      } else {
        const row = document.createElement('div');
        row.className = 'song-row';
        row.innerHTML = '<div class="song-cover"><span>♪</span></div>'
          + '<div class="song-info"><div class="song-title">' + esc(it.name) + '</div>'
          + '<div class="song-sub">非音乐文件' + (it.size ? ' · ' + fmtSize(it.size) : '') + '</div></div>' + badge('openlist');
        row.addEventListener('click', () => toast('该文件不是音乐文件'));
        list.appendChild(row);
      }
    });
  } catch (e) { list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
}
$('#openlist-up').addEventListener('click', () => {
  const parts = state.openlistPath.split('/').filter(Boolean);
  parts.pop();
  loadOpenList('/' + parts.join('/'));
});
$('#openlist-refresh').addEventListener('click', () => loadOpenList(state.openlistPath));

/* ---------- 歌单 ---------- */
async function loadPlaylists() {
  const grid = $('#playlist-list');
  try {
    const d = await api('/api/playlists');
    state.loaded.playlists = true;
    const pls = d.playlists || [];
    grid.innerHTML = '';
    const favCard = document.createElement('div');
    favCard.className = 'playlist-card';
    favCard.innerHTML = '<div class="playlist-ico" style="color:#fa2d48">♥</div>'
      + '<div class="playlist-name">我的收藏</div>'
      + '<div class="playlist-count" id="fav-count">… 首歌曲</div>';
    favCard.addEventListener('click', () => openFavorites());
    grid.appendChild(favCard);
    api('/api/favorites').then(fd => {
      const el = document.querySelector('#fav-count');
      if (el) el.textContent = (fd.items || []).length + ' 首歌曲';
    }).catch(() => {});
    if (!pls.length) {
      const empty = document.createElement('div');
      empty.className = 'empty'; empty.textContent = '还没有歌单，在上方新建一个';
      grid.appendChild(empty);
    }
    pls.forEach(pl => {
      const card = document.createElement('div');
      card.className = 'playlist-card';
      card.innerHTML = '<div class="playlist-ico">☰</div>'
        + '<div class="playlist-name">' + esc(pl.name) + '</div>'
        + '<div class="playlist-count">' + (pl.count != null ? pl.count : 0) + ' 首歌曲</div>'
        + '<button class="mini-btn danger playlist-del" title="删除歌单" aria-label="删除歌单">✕</button>';
      card.addEventListener('click', () => openPlaylist(pl.id, pl.name));
      $('.playlist-del', card).addEventListener('click', async e => {
        e.stopPropagation();
        if (!confirm('删除歌单「' + pl.name + '」？')) return;
        try {
          await api('/api/playlists/' + encodeURIComponent(pl.id), { method: 'DELETE' });
          toast('歌单已删除');
          if (state.playlistId === pl.id) closePlaylistDetail();
          loadPlaylists();
        } catch (err) { toast(err.message); }
      });
      grid.appendChild(card);
    });
  } catch (e) { grid.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
}
$('#playlist-create-form').addEventListener('submit', async e => {
  e.preventDefault();
  const input = $('#playlist-name-input');
  const name = input.value.trim();
  if (!name) { toast('请输入歌单名称'); return; }
  try {
    await api('/api/playlists', { method: 'POST', body: JSON.stringify({ name }) });
    input.value = ''; toast('歌单已创建'); loadPlaylists();
  } catch (err) { toast(err.message); }
});
async function openPlaylist(id, name) {
  state.playlistId = id;
  $('#playlist-detail').hidden = false;
  $('#playlist-detail-title').textContent = name || '歌单';
  const list = $('#playlist-detail-songs');
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const d = await api('/api/playlists/' + encodeURIComponent(id));
    $('#playlist-detail-title').textContent = d.name || name || '歌单';
    const songs = (d.items || []).map(s => norm(s, s.source));
    renderSongs(list, songs, {
      empty: '歌单里还没有歌曲，在任意歌曲旁点 ＋ 加入',
      removable: true,
      onRemove: async song => {
        try {
          await api('/api/playlists/' + encodeURIComponent(id) + '/items/' + encodeURIComponent(song.item_id), { method: 'DELETE' });
          toast('已从歌单移除');
          openPlaylist(id, d.name); loadPlaylists();
        } catch (err) { toast(err.message); }
      },
    });
    $('#playlist-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
  } catch (e) { list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
}
function closePlaylistDetail() { state.playlistId = null; $('#playlist-detail').hidden = true; }
$('#playlist-detail-close').addEventListener('click', closePlaylistDetail);

/* ---------- 加入歌单弹窗 ---------- */
async function addSongToPlaylist(playlistId, song) {
  await api('/api/playlists/' + encodeURIComponent(playlistId) + '/items', {
    method: 'POST',
    body: JSON.stringify({
      title: song.title, artist: song.artist, album: song.album, source: song.source,
      cover: song.cover || '', stream: song.stream || '', ref_id: String(song.ref_id || song.id || ''),
    }),
  });
}
async function openAddModal(song) {
  state.pendingAdd = song;
  $('#modal-song').textContent = song.title + ' · ' + song.artist;
  $('#modal-mask').hidden = false;
  const list = $('#modal-playlists');
  list.innerHTML = '<div class="empty">加载歌单…</div>';
  try {
    const d = await api('/api/playlists');
    const pls = d.playlists || [];
    list.innerHTML = pls.length ? '' : '<div class="empty">还没有歌单，在下方新建</div>';
    pls.forEach(pl => {
      const btn = document.createElement('button');
      btn.className = 'modal-item';
      btn.innerHTML = '<span>' + esc(pl.name) + '</span><span class="muted">' + (pl.count != null ? pl.count : 0) + ' 首</span>';
      btn.addEventListener('click', async () => {
        try {
          await addSongToPlaylist(pl.id, song);
          toast('已加入歌单「' + pl.name + '」');
          closeModal(); state.loaded.playlists = false;
          if (state.view === 'playlists') loadPlaylists();
        } catch (err) { toast(err.message); }
      });
      list.appendChild(btn);
    });
  } catch (e) { list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
}
function closeModal() { $('#modal-mask').hidden = true; state.pendingAdd = null; }
$('#modal-close').addEventListener('click', closeModal);
$('#modal-mask').addEventListener('click', e => { if (e.target === e.currentTarget) closeModal(); });
document.addEventListener('keydown', e => { if (e.key === 'Escape') closeModal(); });
$('#modal-create-form').addEventListener('submit', async e => {
  e.preventDefault();
  const input = $('#modal-new-name');
  const name = input.value.trim();
  if (!name || !state.pendingAdd) { toast('请输入歌单名称'); return; }
  const song = state.pendingAdd;
  try {
    const created = await api('/api/playlists', { method: 'POST', body: JSON.stringify({ name }) });
    let pid = created.id;
    if (pid == null) { // 后端未返回 id 时按名称找回
      const d = await api('/api/playlists');
      const found = (d.playlists || []).filter(p => p.name === name).pop();
      pid = found && found.id;
    }
    if (pid == null) throw new Error('歌单已创建，但未找到其编号');
    await addSongToPlaylist(pid, song);
    input.value = ''; toast('已新建歌单并加入歌曲'); closeModal();
    state.loaded.playlists = false;
    if (state.view === 'playlists') loadPlaylists();
  } catch (err) { toast(err.message); }
});

/* ---------- 设置 ---------- */
async function loadSettings() {
  try {
    const d = await api('/api/settings');
    state.loaded.settings = true;
    const f = $('#settings-form');
    f.music_dir.value = d.music_dir || '';
    f.openlist_url.value = d.openlist_url || '';
    f.openlist_username.value = d.openlist_username || '';
    f.openlist_root.value = d.openlist_root || '/';
    f.openlist_exts.value = d.openlist_exts || '';
    f.openlist_password.value = '';
    f.openlist_password.placeholder = d.openlist_password_set ? '已设置，留空表示不修改' : '未设置';
    f.subsonic_username.value = d.subsonic_username || '';
    f.subsonic_password.value = '';
    f.subsonic_password.placeholder = d.subsonic_password_set ? '已设置，留空表示不修改' : '未设置';
    f.resolve_url_template.value = d.resolve_url_template || '';
    f.lx_source_url.value = d.lx_source_url || '';
    document.querySelector('#lx-file-state').textContent = d.lx_source_file_set ? '已上传音源文件（优先于 URL）' : '';
  } catch (e) { toast(e.message); }
}
$('#settings-form').addEventListener('submit', async e => {
  e.preventDefault();
  const f = e.currentTarget;
  const btn = $('#settings-save'); btn.disabled = true; btn.textContent = '保存中…';
  try {
    await api('/api/settings', {
      method: 'POST',
      body: JSON.stringify({
        music_dir: f.music_dir.value.trim(),
        openlist_url: f.openlist_url.value.trim(),
        openlist_username: f.openlist_username.value.trim(),
        openlist_root: f.openlist_root.value.trim() || '/',
        openlist_exts: f.openlist_exts.value.trim(),
        openlist_password: f.openlist_password.value, // 空 = 不改
        subsonic_username: f.subsonic_username.value.trim(),
        subsonic_password: f.subsonic_password.value, // 空 = 不改
        resolve_url_template: f.resolve_url_template.value.trim(),
        lx_source_url: f.lx_source_url.value.trim(),
        lx_source_script: f.lx_source_file.files[0] ? await f.lx_source_file.files[0].text() : undefined,
      }),
    });
    toast('设置已保存'); f.lx_source_file.value='';
    state.loaded.openlist = false; state.loaded.discover = false; state.loaded.local = false;
    loadSettings();
  } catch (err) { toast(err.message); }
  btn.disabled = false; btn.textContent = '保存设置';
});

/* ---------- PWA：注册 Service Worker ---------- */
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => {
    navigator.serviceWorker.register('sw.js').catch(() => { /* 注册失败不影响播放 */ });
  });
}

/* ---------- 初始化 ---------- */
setupMediaSessionHandlers();
restoreState();
renderQueue();
loadDiscover();

/* ---------- 下载 / 上传云盘 ---------- */
function songParams(song) {
  return 'source=' + encodeURIComponent(song.source)
    + '&id=' + encodeURIComponent(song.ref_id || song.id || '')
    + '&name=' + encodeURIComponent(song.title || '')
    + '&singer=' + encodeURIComponent(song.artist || '')
    + (song.stream && !song.stream.startsWith('/') ? '&stream=' + encodeURIComponent(song.stream) : '');
}
function downloadSong(song) {
  if (song.stream && song.stream.startsWith('/')) { toast('本地/OpenList 歌曲请在原位置下载'); return; }
  toast('正在准备下载…');
  const a = document.createElement('a');
  a.href = '/api/download?' + songParams(song);
  a.download = '';
  document.body.appendChild(a); a.click(); a.remove();
}
async function uploadSong(song) {
  if (song.stream && song.stream.startsWith('/')) { toast('本地/OpenList 歌曲无需上传'); return; }
  toast('正在上传到云盘…');
  try {
    const d = await api('/api/upload-cloud', { method: 'POST', body: JSON.stringify({
      source: song.source, id: String(song.ref_id || song.id || ''),
      name: song.title, singer: song.artist,
      stream: song.stream && !song.stream.startsWith('/') ? song.stream : '',
    })});
    toast('已上传：' + d.path);
  } catch (e) { toast('上传失败：' + e.message); }
}

/* ---------- 收藏 ---------- */
function favKey(song) { return song.source + '|' + (song.ref_id || song.id || '') + '|' + song.title; }
function isFav(song) { return favKeys.has(favKey(song)); }
async function refreshFavKeys() {
  try {
    const d = await api('/api/favorites');
    favKeys.clear();
    (d.items || []).forEach(it => favKeys.add(favKey(norm(it))));
  } catch (e) { /* 忽略 */ }
}
async function toggleFav(song, btn) {
  try {
    const d = await api('/api/favorites', { method: 'POST', body: JSON.stringify({
      title: song.title, artist: song.artist, album: song.album || '',
      source: song.source, cover: song.cover || '',
      stream: song.stream && !ONLINE.includes(song.source) ? song.stream : '',
      ref_id: String(song.ref_id || song.id || ''),
    })});
    if (d.favorite) { favKeys.add(favKey(song)); btn.classList.add('fav-on'); toast('已收藏'); }
    else { favKeys.delete(favKey(song)); btn.classList.remove('fav-on'); toast('已取消收藏'); }
    state.loaded.favorites = false;
  } catch (e) { toast(e.message); }
}
async function openFavorites() {
  state.playlistId = 'favorites';
  $('#playlist-detail').hidden = false;
  $('#playlist-detail-title').textContent = '♥ 我的收藏';
  const list = $('#playlist-detail-songs');
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const d = await api('/api/favorites');
    favKeys.clear();
    const songs = (d.items || []).map(it => norm(it));
    songs.forEach(s => favKeys.add(favKey(s)));
    renderSongs(list, songs, { empty: '还没有收藏，点歌曲行的 ♡ 收藏' });
  } catch (e) { list.innerHTML = '<div class="empty">' + esc(e.message) + '</div>'; }
}
refreshFavKeys();

/* ---------- MV ---------- */
async function playMV(song) {
  toast('正在加载 MV…');
  try {
    const d = await api('/api/mv?source=' + encodeURIComponent(song.source) + '&mvid=' + encodeURIComponent(song.mvid));
    let mask = document.querySelector('#mv-mask');
    if (!mask) {
      mask = document.createElement('div');
      mask.id = 'mv-mask';
      mask.innerHTML = '<div class="mv-box"><div class="mv-head"><span id="mv-title"></span><button class="icon-btn" id="mv-close" aria-label="关闭">✕</button></div><video id="mv-video" controls autoplay playsinline></video></div>';
      document.body.appendChild(mask);
      mask.addEventListener('click', e => { if (e.target === mask) closeMV(); });
      mask.querySelector('#mv-close').addEventListener('click', closeMV);
    }
    mask.querySelector('#mv-title').textContent = song.title + ' - ' + song.artist;
    const v = mask.querySelector('#mv-video');
    v.src = d.url;
    mask.hidden = false;
    audio.pause();
    v.play().catch(() => {});
  } catch (e) { toast('MV 加载失败：' + e.message); }
}
function closeMV() {
  const mask = document.querySelector('#mv-mask');
  if (!mask) return;
  const v = mask.querySelector('#mv-video');
  v.pause(); v.removeAttribute('src'); v.load();
  mask.hidden = true;
}

/* ---------- 歌词（LRC 同步滚动） ---------- */
let lyricLines = [];
let lyricSongKey = '';
async function loadLyrics(song) {
  const key = song.source + '|' + (song.ref_id || song.id) + '|' + song.title;
  if (key === lyricSongKey) return;
  lyricSongKey = key;
  lyricLines = [];
  const box = $('#lyrics-body');
  if (box) box.innerHTML = '<p class="lyric-line dim">歌词加载中…</p>';
  try {
    const d = await api('/api/lyrics?source=' + encodeURIComponent(song.source)
      + '&id=' + encodeURIComponent(song.ref_id || song.id || '')
      + '&name=' + encodeURIComponent(song.title || '')
      + '&singer=' + encodeURIComponent(song.artist || ''));
    if (key !== lyricSongKey) return;
    lyricLines = parseLRC(d.lrc || '');
    renderLyrics(0);
  } catch (e) {
    if (box) box.innerHTML = '<p class="lyric-line dim">暂无歌词</p>';
  }
}
function parseLRC(lrc) {
  const out = [];
  lrc.split('\n').forEach(line => {
    const m = line.match(/\[(\d+):(\d+(?:\.\d+)?)\](.*)/);
    if (m) {
      const t = parseInt(m[1]) * 60 + parseFloat(m[2]);
      const text = m[3].trim();
      if (text) out.push({ t, text });
    }
  });
  return out.sort((x, y) => x.t - y.t);
}
function renderLyrics(curIdx) {
  const box = $('#lyrics-body');
  if (!box) return;
  if (!lyricLines.length) { box.innerHTML = '<p class="lyric-line dim">暂无歌词</p>'; return; }
  const start = Math.max(0, curIdx - 2);
  const slice = lyricLines.slice(start, start + 5);
  box.innerHTML = slice.map((l, i) =>
    '<p class="lyric-line' + (start + i === curIdx ? '' : ' dim') + '">' + esc(l.text) + '</p>').join('');
}
let lastLyricIdx = -1;
audio.addEventListener('timeupdate', () => {
  if (!lyricLines.length) return;
  const t = audio.currentTime;
  let idx = 0;
  for (let i = 0; i < lyricLines.length; i++) {
    if (lyricLines[i].t <= t) idx = i; else break;
  }
  if (idx !== lastLyricIdx) { lastLyricIdx = idx; renderLyrics(idx); }
});

/* 底部播放栏收藏 */
function syncPlayerFav() {
  const song = state.queue[state.index];
  const btn = document.querySelector('#player-fav');
  if (!btn) return;
  const on = song && isFav(song);
  btn.textContent = on ? '♥' : '♡';
  btn.style.color = on ? '#fa2d48' : '';
}
document.querySelector('#player-fav').addEventListener('click', async e => {
  e.stopPropagation();
  const song = state.queue[state.index];
  if (!song) { toast('未在播放'); return; }
  await toggleFav(song, e.currentTarget);
  syncPlayerFav();
});

/* 刷新恢复上次搜索 */
(function restoreSearch() {
  try {
    const saved = JSON.parse(localStorage.getItem('musichub-search') || 'null');
    if (saved && saved.q && Array.isArray(saved.results) && saved.results.length) {
      $('#search-input').value = saved.q;
      renderSongs($('#search-results'), saved.results.map(s => norm(s, s.source)), { empty: '没有搜到相关歌曲' });
    }
  } catch (e) { /* 忽略 */ }
})();

/* ---------- 发现分类 ---------- */
const CATEGORIES = ['经典老歌','80年代','90年代','00年代','粤语','国语','英文','日语','韩语','民谣','摇滚','说唱','电子','古风','轻音乐','儿歌','戏曲','爵士','流行','情歌','治愈','影视原声','DJ舞曲','广场舞'];
function renderCategories() {
  const grid = document.querySelector('#category-grid');
  if (!grid || grid.children.length) return;
  CATEGORIES.forEach(cat => {
    const b = document.createElement('button');
    b.className = 'category-chip';
    b.textContent = cat;
    b.addEventListener('click', async () => {
      document.querySelector('#discover-list-title').textContent = cat;
      const list = $('#discover-songs');
      list.innerHTML = '<div class="empty">加载中…</div>';
      try {
        const d = await api('/api/search?q=' + encodeURIComponent(cat));
        renderSongs(list, (d.results || []).map(s => norm(s, s.source)), { empty: '暂无歌曲' });
        list.scrollIntoView({ behavior: 'smooth', block: 'start' });
      } catch (e) { toast(e.message); }
    });
    grid.appendChild(b);
  });
}
renderCategories();

/* ---------- 为你推荐：按收藏歌手/歌名智能推荐 ---------- */
async function loadForYou() {
  const list = document.querySelector('#foryou-songs');
  if (!list) return;
  try {
    const d = await api('/api/favorites');
    const favs = d.items || [];
    if (!favs.length) return;
    const artists = [...new Set(favs.map(f => f.artist).filter(x => x && x !== '未知歌手'))].slice(0, 3);
    const queries = artists.length ? artists : favs.slice(0, 2).map(f => f.title);
    const seen = new Set(favs.map(f => f.source + '|' + f.ref_id + '|' + f.title));
    let results = [];
    for (const q of queries) {
      try {
        const r = await api('/api/search?q=' + encodeURIComponent(q));
        results = results.concat(r.results || []);
      } catch (e) {}
    }
    const uniq = [];
    const keys = new Set();
    results.forEach(s => {
      const k = s.source + '|' + s.id + '|' + s.title;
      if (!seen.has(k) && !keys.has(k)) { keys.add(k); uniq.push(s); }
    });
    // 打乱取 20 首
    uniq.sort(() => Math.random() - 0.5);
    renderSongs(list, uniq.slice(0, 20).map(s => norm(s, s.source)), { empty: '暂无推荐' });
  } catch (e) { /* 忽略 */ }
}
loadForYou();
