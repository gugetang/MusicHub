'use strict';
/* MusicHub 前端：原生 JS，无构建。audio 常驻 DOM，切视图不销毁、不中断播放。 */
const favKeys = new Set();
const svgIco = p => '<svg viewBox="0 0 24 24" width="19" height="19" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">' + p + '</svg>';
const icoHeart = svgIco('<path d="M12 20.5C7 16.5 3.5 13.3 3.5 9.6 3.5 7 5.5 5 8 5c1.6 0 3.1.8 4 2.1C12.9 5.8 14.4 5 16 5c2.5 0 4.5 2 4.5 4.6 0 3.7-3.5 6.9-8.5 10.9z"/>');
const icoDownload = svgIco('<path d="M12 4v11m0 0l-4.5-4.5M12 15l4.5-4.5M4.5 19.5h15"/>');
const icoUpload = svgIco('<path d="M7 18.5a4.5 4.5 0 1 1 .6-8.96A6 6 0 0 1 19.3 11 3.8 3.8 0 0 1 18.5 18.5H7z"/><path d="M12 12v7m0-7L9.5 14.5M12 12l2.5 2.5"/>');
const icoPlus = svgIco('<path d="M12 5v14M5 12h14"/>');
const icoShare = svgIco('<circle cx="6" cy="12" r="2.5"/><circle cx="17" cy="5.5" r="2.5"/><circle cx="17" cy="18.5" r="2.5"/><path d="M8.2 10.8l6.6-4M8.2 13.2l6.6 4"/>');
const icoMore = svgIco('<circle cx="5" cy="12" r="1.6" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.6" fill="currentColor" stroke="none"/><circle cx="19" cy="12" r="1.6" fill="currentColor" stroke="none"/>');
const icoMV = svgIco('<rect x="3" y="5" width="18" height="14" rx="3"/><path d="M10.5 9.5l5 2.5-5 2.5z" fill="currentColor" stroke="none"/>');
const icoRemove = svgIco('<path d="M6 6l12 12M18 6L6 18"/>');
const $ = (s, r) => (r || document).querySelector(s);
const $$ = (s, r) => Array.from((r || document).querySelectorAll(s));
const audio = $('#audio'); // 全局唯一，常驻
const SOURCE_LABEL = { local: '本地', openlist: '云端', netease: '网易云', qq: 'QQ', kugou: '酷狗', kuwo: '酷我', migu: '咪咕' };
const ONLINE = ['netease', 'qq', 'kugou', 'kuwo', 'migu'];
const LS_KEY = 'musichub-player-v1';
const CHART_LABEL = { hot: '热歌榜', new: '新歌榜', rising: '飙升榜' };

const state = {
  view: 'discover',
  queue: [], index: -1, mode: 'sequential', // sequential（列表循环）| shuffle | repeat
  openlistPath: '/', playlistId: null, pendingAdd: null,
  currentChart: 'hot', openlistExts: null,
  loaded: { discover: false, local: false, library: false, playlists: false, settings: false, favorites: false, categories: false, admin: false },
};
const MODE_LABEL = { sequential: '顺序', shuffle: '随机', repeat: '单曲循环' };
const MODE_ICON = { sequential: '⇄', shuffle: '🔀', repeat: '🔂' };

/* 竞态序号：每个列表/请求域只渲染最后一次请求的结果 */
const seq = { search: 0, discoverSongs: 0, local: 0, cloud: 0, playlists: 0, detail: 0, modal: 0, settings: 0, lyrics: 0, favorites: 0, categories: 0, categorySongs: 0, adminUsers: 0, mine: 0 };
let playSeq = 0;                 // 切歌序号：旧 resolve 不得覆盖新歌
let mvSeq = 0, mvOpen = false, mvWasPlaying = false, mvSongKey = '', mvSuppressedAutoplay = false;
let mvSong = null, mvUrl = ''; // 当前 MV 歌曲与已解析地址（歌词/MV 页签切换复用）
let consecutiveFailures = 0;     // 自动跳歌防无限跳
const errorRetriedKeys = new Set(); // 每首歌坏链只自动重新解析一次（成功播放后清）
let pendingSeek = null;          // {key, time} 恢复进度，metadata 回调校验当前歌
let shuffleBag = [], playHistory = [];
const favPending = new Set(), playlistWritePending = new Set();
let settingsDirty = false;
const clearFlags = { lx: false, openlistToken: false, subsonicPassword: false };

/* ---------- 工具 ---------- */
function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}
function errText(v) {
  if (v == null || v === '') return '';
  if (typeof v === 'string') return v;
  if (v.message) return String(v.message);
  try { return JSON.stringify(v); } catch (e) { return String(v); }
}
/* URL 协议白名单：http/https/blob/相对路径，其余（javascript:、data: 等）一律丢弃 */
function safeUrl(u) {
  u = String(u || '').trim();
  if (!u) return '';
  if (u.startsWith('//')) return location.protocol + u;
  if (/^(https?:|blob:)/i.test(u)) return u;
  if (/^[a-z][a-z0-9+.-]*:/i.test(u)) return '';
  return u;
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
  const t = $('#toast'); t.textContent = errText(msg); t.hidden = false;
  clearTimeout(toastTimer); toastTimer = setTimeout(() => { t.hidden = true; }, 2800);
}
/* api：超时 + headers 正确合并 + 错误信息字符串化；支持外部 signal */
async function api(path, opts) {
  opts = opts || {};
  const timeout = opts.timeout == null ? 30000 : opts.timeout;
  const headers = new Headers(opts.headers || {});
  if (!headers.has('Content-Type')) headers.set('Content-Type', 'application/json');
  const ctrl = new AbortController();
  let timedOut = false;
  const timer = timeout > 0 ? setTimeout(() => { timedOut = true; ctrl.abort(); }, timeout) : null;
  let onExternal = null;
  if (opts.signal) {
    if (opts.signal.aborted) ctrl.abort();
    else { onExternal = () => ctrl.abort(); opts.signal.addEventListener('abort', onExternal, { once: true }); }
  }
  try {
    const fetchOpts = Object.assign({}, opts, { headers, signal: ctrl.signal });
    delete fetchOpts.timeout;
    const res = await fetch(path, fetchOpts);
    let data = null;
    try { data = await res.json(); } catch (e) { /* 非 JSON */ }
    if (!res.ok) {
      const err = new Error(errText(data && data.error) || ('请求失败 (' + res.status + ')'));
      err.status = res.status;
      if (res.status === 401 && !opts.silent401 && !String(path).startsWith('/api/auth/')) {
        currentUser = null; renderAuthUI();
        openAuth('login', '登录后继续');
      }
      throw err;
    }
    return data || {};
  } catch (e) {
    if (timedOut) throw new Error('请求超时，请稍后重试');
    if (e && e.name === 'AbortError') throw e;
    throw new Error(errText(e) || '请求失败');
  } finally {
    if (timer) clearTimeout(timer);
    if (onExternal && opts.signal) opts.signal.removeEventListener('abort', onExternal);
  }
}
function badge(source) {
  const label = SOURCE_LABEL[source] || source || '未知';
  const cls = SOURCE_LABEL[source] ? 'badge-' + source : 'badge-default';
  return '<span class="badge ' + cls + '">' + esc(label) + '</span>';
}
function coverHTML(song, cls) {
  const cover = safeUrl(song && song.cover);
  const img = cover ? '<img src="' + esc(cover) + '" alt="" loading="lazy" onerror="this.remove()">' : '';
  return '<div class="' + (cls || 'song-cover') + '"><span>♪</span>' + img + '</div>';
}
function isOnline(song) { return !!song && ONLINE.includes(song.source); }
function songKey(song) {
  if (!song) return '';
  return song.source + '|' + (song.ref_id || song.id || '') + '|' + song.title;
}
/* 统一歌曲结构。在线歌曲的 stream 是会过期的直链：不进 norm 结果（不持久化、不进歌单/收藏），
   播放时现解析；本地/OpenList 的 stream 是稳定地址，保留。 */
function norm(raw, fallbackSource) {
  raw = raw || {};
  const source = raw.source || fallbackSource || 'local';
  const duration = Number(raw.duration != null ? raw.duration : raw.dt) || 0;
  return {
    id: raw.id != null ? raw.id : (raw.ref_id != null ? raw.ref_id : ''),
    ref_id: raw.ref_id != null ? String(raw.ref_id) : (raw.id != null ? String(raw.id) : ''),
    item_id: raw.item_id != null ? raw.item_id : null,
    title: raw.title || raw.name || '未知歌曲',
    artist: raw.artist || '未知歌手',
    album: (raw.album && !String(raw.album).startsWith('/')) ? raw.album : '',
    duration,
    source,
    cover: safeUrl(raw.cover || raw.pic || raw.picUrl || raw.image || raw.thumbnail),
    mvid: raw.mvid != null ? String(raw.mvid) : (raw.mv_id != null ? String(raw.mv_id) : (raw.vid != null ? String(raw.vid) : '')),
    stream: ONLINE.includes(source) ? '' : safeUrl(raw.stream),
  };
}
/* 持久化/歌单/收藏用的稳定元数据：在线歌只存 mvid/duration 等，不存直链 */
function stableSong(song) {
  return {
    id: song.id, ref_id: String(song.ref_id || song.id || ''), item_id: song.item_id != null ? song.item_id : null,
    title: song.title, artist: song.artist, album: song.album || '', duration: Number(song.duration) || 0,
    source: song.source, cover: safeUrl(song.cover), mvid: song.mvid || '',
    stream: isOnline(song) ? '' : safeUrl(song.stream),
  };
}
function isCurrent(song) {
  const cur = state.queue[state.index];
  return !!cur && !!song && songKey(cur) === songKey(song);
}

/* ---------- 歌曲行渲染：行内只留收藏 + ··· 菜单 ---------- */
let songMenuEl = null, songMenuBtn = null, songMenuOpenedAt = 0;
function closeSongMenu() {
  if (songMenuEl) { songMenuEl.remove(); songMenuEl = null; }
  if (songMenuBtn) { songMenuBtn.setAttribute('aria-expanded', 'false'); songMenuBtn = null; }
}
function openSongMenu(song, opts, btn) {
  if (songMenuBtn === btn) { closeSongMenu(); return; }
  closeSongMenu();
  const items = [];
  if (song.mvid) items.push({ icon: icoMV, label: '播放 MV', run: () => playMV(song) });
  items.push({ icon: icoDownload, label: '下载', run: () => downloadSong(song, null) });
  items.push({ icon: icoUpload, label: '上传云盘', run: () => uploadSong(song, null) });
  items.push({ icon: icoPlus, label: '加入歌单', run: () => openAddModal(song) });
  items.push({ icon: icoShare, label: '分享', run: () => openShareModal({ kind: 'song', song }) });
  if (opts.removable) items.push({ icon: icoRemove, label: '从歌单移除', danger: true, run: () => { if (opts.onRemove) opts.onRemove(btn); } });
  const menu = document.createElement('div');
  menu.className = 'song-menu';
  menu.setAttribute('role', 'menu');
  items.forEach(it => {
    const b = document.createElement('button');
    b.type = 'button';
    b.className = 'song-menu-item' + (it.danger ? ' danger' : '');
    b.setAttribute('role', 'menuitem');
    b.innerHTML = it.icon + '<span>' + esc(it.label) + '</span>';
    b.addEventListener('click', e => { e.stopPropagation(); closeSongMenu(); it.run(); });
    menu.appendChild(b);
  });
  document.body.appendChild(menu);
  songMenuEl = menu; songMenuBtn = btn; songMenuOpenedAt = Date.now();
  btn.setAttribute('aria-expanded', 'true');
  const r = btn.getBoundingClientRect();
  const mw = menu.offsetWidth, mh = menu.offsetHeight;
  let x = Math.min(r.right - mw, window.innerWidth - mw - 8);
  x = Math.max(8, x);
  let y = r.bottom + 6;
  if (y + mh > window.innerHeight - 8) y = Math.max(8, r.top - mh - 6);
  menu.style.left = x + 'px';
  menu.style.top = y + 'px';
}
document.addEventListener('click', e => {
  if (songMenuEl && !songMenuEl.contains(e.target) && e.target !== songMenuBtn && !(songMenuBtn && songMenuBtn.contains(e.target))) closeSongMenu();
});
document.addEventListener('keydown', e => { if (e.key === 'Escape' && songMenuEl) { e.stopPropagation(); closeSongMenu(); } }, true);
window.addEventListener('resize', closeSongMenu);
document.addEventListener('scroll', e => { if (songMenuEl && Date.now() - songMenuOpenedAt > 350 && !(songMenuEl.contains(e.target))) closeSongMenu(); }, true);
function songRow(song, opts) {
  opts = opts || {};
  const row = document.createElement('div');
  row.className = 'song-row' + (isCurrent(song) ? ' playing' : '');
  row.dataset.songKey = songKey(song);
  row.dataset.favKey = songKey(song);
  row.innerHTML = (opts.rank != null ? '<span class="song-rank">' + (opts.rank + 1) + '</span>' : '') + coverHTML(song)
    + '<div class="song-info"><div class="song-title">' + esc(song.title) + '</div>'
    + '<div class="song-sub">' + badge(song.source) + '<span>' + esc(song.artist) + (song.album && opts.rank == null ? ' · ' + esc(song.album) : '') + '</span></div></div>'
    + (opts.rank != null ? '<span class="song-album">' + esc(song.album || '') + '</span>' : '')
    + '<span class="song-dur">' + (song.duration ? fmt(song.duration) : '') + '</span>'
    + '<span class="row-actions">'
    + '<button class="mini-btn fav-btn" title="收藏" aria-label="收藏">' + icoHeart + '</button>'
    + '<button class="mini-btn more-btn" title="更多" aria-label="更多操作" aria-haspopup="menu" aria-expanded="false">' + icoMore + '</button>'
    + '</span>';
  row.addEventListener('click', () => { if (opts.onPlay) opts.onPlay(); });
  const favBtn = $('.fav-btn', row);
  if (isFav(song)) favBtn.classList.add('fav-on');
  favBtn.addEventListener('click', e => { e.stopPropagation(); toggleFav(song, favBtn); });
  $('.more-btn', row).addEventListener('click', e => { e.stopPropagation(); openSongMenu(song, opts, e.currentTarget); });
  return row;
}
function renderSongs(el, songs, opts) {
  opts = opts || {};
  el.innerHTML = '';
  if (!songs.length) { el.innerHTML = '<div class="empty">' + esc(opts.empty || '暂无歌曲') + '</div>'; return; }
  songs.forEach((song, i) => {
    el.appendChild(songRow(song, {
      rank: opts.ranked ? i : null,
      removable: opts.removable,
      onPlay: () => playFromList(songs, i),
      onRemove: opts.onRemove ? btn => opts.onRemove(song, btn) : null,
    }));
  });
}
function markPlayingRows() {
  const cur = state.queue[state.index];
  const key = cur ? songKey(cur) : '';
  $$('.song-row[data-song-key]').forEach(r => r.classList.toggle('playing', !!key && r.dataset.songKey === key));
}

/* ---------- 播放核心 ---------- */
async function resolveRawURL(song) {
  const data = await api('/api/resolve?source=' + encodeURIComponent(song.source) + '&id=' + encodeURIComponent(song.ref_id || song.id) + '&name=' + encodeURIComponent(song.title || '') + '&singer=' + encodeURIComponent(song.artist || '') + '&quality=' + encodeURIComponent(prefs.quality || 'high'));
  if (data.error) throw new Error(errText(data.error));
  const url = safeUrl(data.url);
  if (!url) throw new Error(data.url ? '解析到的播放地址不合法' : '未配置 LX 音源');
  return url;
}
async function resolveStream(song) {
  if (song.stream && safeUrl(song.stream)) return song.stream;
  if (isOnline(song)) {
    const url = await resolveRawURL(song);
    // http 直链防混合内容走代理；均衡器图已接管/开启时也走代理（同源，防跨域无声）
    song.stream = (url.startsWith('http://') || eqActive()) ? '/api/proxy?url=' + encodeURIComponent(url) : url;
    return song.stream;
  }
  throw new Error('该歌曲没有可播放的地址');
}
function stopAudioForFailure() {
  audio.pause();
  audio.removeAttribute('src');
  delete audio.dataset.src;
  delete audio.dataset.songKey;
  audio.load();
  syncProgress();
}
/* 解析/播放失败：停掉旧音频、标题与状态只对应新歌（不混杂）；自动流程才跳下一首且防无限跳 */
function handlePlayFailure(song, e, opts) {
  opts = opts || {};
  consecutiveFailures++;
  if (isOnline(song)) song.stream = '';
  stopAudioForFailure();
  updatePlayerUI(); updateMediaSession(); persist(); syncPlayerFav(); markPlayingRows();
  if (opts.fromAuto && state.mode !== 'repeat' && state.queue.length > 1 && consecutiveFailures < state.queue.length) {
    toast('「' + song.title + '」播放失败，跳到下一首');
    advanceIndex(1);
    playCurrent(true, { fromAuto: true });
    return;
  }
  toast(errText(e) || '播放失败');
}
async function playCurrent(autoplay, opts) {
  opts = opts || {};
  const song = state.queue[state.index];
  if (!song) return;
  const seqNo = ++playSeq;
  const key = songKey(song);
  if (mvOpen && key !== mvSongKey) teardownMV(false); // 切到别的歌：停视频回歌词，新歌正常出声
  if (pendingSeek && pendingSeek.key !== key) pendingSeek = null;
  updatePlayerUI(); syncPlayerFav(); loadLyrics(song);
  let url;
  try {
    url = await offlineBlobURL(song).catch(() => '');
    if (!url) url = await resolveStream(song);
  }
  catch (e) {
    if (seqNo !== playSeq) return; // 已切到别的歌，旧失败不干扰
    handlePlayFailure(song, e, opts);
    return;
  }
  if (seqNo !== playSeq) return; // 快速切歌：旧 resolve 不覆盖
  if (audio.dataset.songKey !== key || audio.dataset.src !== url || audio.error || opts.forceReload) {
    // 坏链重试可能解析回同一 URL：必须强制重载，否则 audio 停在 error 状态
    if (opts.forceReload || audio.error) { audio.removeAttribute('src'); audio.load(); }
    audio.src = url; audio.dataset.src = url; audio.dataset.songKey = key;
  }
  applyPendingSeek();
  if (autoplay !== false) {
    if (mvOpen) { mvSuppressedAutoplay = true; audio.pause(); } // MV 打开时不突然出声
    else {
      try { await audio.play(); } catch (e) { if (seqNo !== playSeq) return; /* 浏览器策略拦截：保留 src 与标题 */ }
    }
  }
  if (seqNo !== playSeq) return;
  updatePlayerUI(); updateMediaSession(); persist(); syncPlayerFav(); markPlayingRows();
}
function resetPlaybackGuards() { consecutiveFailures = 0; errorRetriedKeys.clear(); }
function playFromList(list, i) {
  if (!shareMode && !requireLogin('登录后播放')) return;
  state.queue = list.slice(); state.index = i;
  playHistory = []; shuffleBag = []; resetPlaybackGuards();
  const song = state.queue[state.index];
  if (!pendingSeek || !song || pendingSeek.key !== songKey(song)) pendingSeek = null;
  playCurrent(true);
}
function selectQueueIndex(i) {
  if (!shareMode && !requireLogin('登录后播放')) return;
  if (i === state.index) { playCurrent(true); return; }
  if (state.index >= 0) playHistory.push(state.index);
  state.index = i; shuffleBag = []; resetPlaybackGuards(); pendingSeek = null;
  playCurrent(true);
}
function togglePlay() {
  if (audio.paused && !shareMode && !requireLogin('登录后播放')) return;
  const song = state.queue[state.index];
  if (state.index < 0 || !song) { toast('先选一首歌播放'); return; }
  if (!audio.getAttribute('src') || audio.dataset.songKey !== songKey(song)) { playCurrent(true); return; }
  if (audio.paused) { applyPendingSeek(); audio.play().catch(() => {}); } else audio.pause();
}
/* 随机：洗牌袋（一轮内不重复）+ 历史（上一首按实际听过的顺序回退） */
function advanceIndex(dir) {
  const n = state.queue.length;
  if (!n) return;
  if (state.index >= 0) playHistory.push(state.index);
  if (playHistory.length > 200) playHistory.splice(0, playHistory.length - 200);
  if (dir > 0 && state.mode === 'shuffle' && n > 1) {
    shuffleBag = shuffleBag.filter(i => i >= 0 && i < n && i !== state.index);
    if (!shuffleBag.length) {
      shuffleBag = state.queue.map((_, i) => i).filter(i => i !== state.index);
      for (let i = shuffleBag.length - 1; i > 0; i--) {
        const j = Math.floor(Math.random() * (i + 1));
        [shuffleBag[i], shuffleBag[j]] = [shuffleBag[j], shuffleBag[i]];
      }
    }
    state.index = shuffleBag.pop();
  } else {
    state.index = (state.index + dir + n) % n;
  }
}
function next(auto) {
  if (!auto && !shareMode && !requireLogin('登录后播放')) return;
  if (!state.queue.length) return;
  if (auto && state.mode === 'repeat') {
    const song = state.queue[state.index];
    if (audio.getAttribute('src') && song && audio.dataset.songKey === songKey(song)) {
      audio.currentTime = 0; audio.play().catch(() => {});
    } else playCurrent(true, { fromAuto: true }); // 坏链已清 stream 时重新解析自愈
    return;
  }
  if (!auto) resetPlaybackGuards();
  advanceIndex(1);
  pendingSeek = null;
  playCurrent(true, { fromAuto: !!auto });
}
function prev() {
  if (!shareMode && !requireLogin('登录后播放')) return;
  if (!state.queue.length) return;
  if (audio.currentTime > 3 && audio.dataset.songKey === songKey(state.queue[state.index])) { audio.currentTime = 0; return; }
  resetPlaybackGuards();
  if (state.mode === 'shuffle') {
    let target = -1;
    while (playHistory.length) {
      const cand = playHistory.pop();
      if (cand >= 0 && cand < state.queue.length && cand !== state.index) { target = cand; break; }
    }
    if (target >= 0) { state.index = target; pendingSeek = null; playCurrent(true); return; }
  }
  advanceIndex(-1);
  pendingSeek = null;
  playCurrent(true);
}
function cycleMode() {
  const order = ['sequential', 'shuffle', 'repeat'];
  state.mode = order[(order.indexOf(state.mode) + 1) % order.length];
  shuffleBag = [];
  updateModeUI(); toast('播放模式：' + MODE_LABEL[state.mode] + (state.mode === 'sequential' ? '（列表循环）' : '')); persist(); savePrefs({ mode: state.mode }); syncPrefControls();
}
function updateModeUI() {
  const title = '播放模式：' + MODE_LABEL[state.mode] + (state.mode === 'sequential' ? '播放（列表循环）' : '播放');
  [['#mode-btn', '#mode-label'], ['#now-mode-btn', '#now-mode-label']].forEach(([b, l]) => {
    const btn = $(b), label = $(l);
    if (btn) { btn.textContent = MODE_ICON[state.mode]; btn.title = title; btn.classList.toggle('on', state.mode !== 'sequential'); }
    if (label) label.textContent = MODE_LABEL[state.mode];
  });
}
function setCover(imgEl, cover) {
  const url = safeUrl(cover);
  if (url) { imgEl.src = url; imgEl.hidden = false; imgEl.onerror = () => { imgEl.hidden = true; }; }
  else { imgEl.hidden = true; imgEl.removeAttribute('src'); }
}
function updatePlayerUI() {
  const playing = !audio.paused && !audio.ended;
  $('#play-btn').textContent = playing ? '⏸' : '▶';
  const nowPlay = $('#now-play-btn');
  if (nowPlay) nowPlay.textContent = playing ? '⏸' : '▶';
  const song = state.queue[state.index];
  if (!song) return;
  $('#player-title').textContent = song.title;
  $('#player-artist').textContent = song.artist + (song.album ? ' · ' + song.album : '');
  $('#player-badge').innerHTML = badge(song.source);
  setCover($('#player-cover-img'), song.cover);
  $('#now-title').textContent = song.title;
  $('#now-artist').textContent = song.artist + (song.album ? ' · ' + song.album : '');
  $('#now-badge').innerHTML = badge(song.source);
  setCover($('#now-cover-img'), song.cover);
  $('#now-cover-fallback').style.display = safeUrl(song.cover) ? 'none' : '';
  document.title = song.title + ' · ' + song.artist + ' — MusicHub';
  syncMVTab();
  renderQueue();
}
function renderQueue() {
  const el = $('#queue-list');
  $('#queue-count').textContent = state.queue.length ? state.queue.length + ' 首' : '';
  if (!state.queue.length) { el.innerHTML = '<div class="empty">队列为空，播放任意歌曲后将显示在这里</div>'; return; }
  el.innerHTML = '';
  state.queue.forEach((song, i) => {
    const row = songRow(song, { onPlay: () => selectQueueIndex(i) });
    if (i === state.index) row.classList.add('playing');
    el.appendChild(row);
  });
}

/* ---------- Media Session（后台/锁屏播放控制） ---------- */
function updateMediaSession() {
  if (!('mediaSession' in navigator)) return;
  try {
    const song = state.queue[state.index];
    if (song) {
      const artwork = [];
      const cover = safeUrl(song.cover);
      let coverHref = '';
      if (cover) { try { coverHref = new URL(cover, location.href).href; } catch (e) { coverHref = ''; } }
      if (coverHref && /^https?:/i.test(coverHref)) {
        const ext = (coverHref.split('?')[0].match(/\.(png|webp|svg|gif|jpe?g)$/i) || [])[1];
        const type = ext ? 'image/' + (ext.toLowerCase() === 'jpg' ? 'jpeg' : ext.toLowerCase() === 'svg' ? 'svg+xml' : ext.toLowerCase()) : 'image/jpeg';
        [96, 128, 192, 256, 384, 512].forEach(sz => artwork.push({ src: coverHref, sizes: sz + 'x' + sz, type }));
      } else {
        try {
          const icon = new URL('icon.svg', location.href).href;
          [192, 512].forEach(sz => artwork.push({ src: icon, sizes: sz + 'x' + sz, type: 'image/svg+xml' }));
        } catch (e) { /* 忽略 */ }
      }
      navigator.mediaSession.metadata = new MediaMetadata({
        title: song.title, artist: song.artist, album: song.album || 'MusicHub', artwork,
      });
    }
    navigator.mediaSession.playbackState = audio.paused ? 'paused' : 'playing';
  } catch (e) { /* 旧浏览器/非法封面忽略 */ }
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
  set('play', () => togglePlay());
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
function writePersist() {
  try {
    const cur = state.queue[state.index];
    let t = 0;
    if (cur && pendingSeek && pendingSeek.key === songKey(cur)) t = pendingSeek.time;
    else if (cur && audio.dataset.songKey === songKey(cur)) t = audio.currentTime || 0;
    localStorage.setItem(LS_KEY, JSON.stringify({
      queue: state.queue.map(stableSong), index: state.index, mode: state.mode,
      volume: audio.volume, currentTime: t,
    }));
  } catch (e) { /* 存储满/禁用时忽略 */ }
}
function persist(immediate) {
  if (immediate) { clearTimeout(persistTimer); writePersist(); return; }
  clearTimeout(persistTimer);
  persistTimer = setTimeout(writePersist, 250);
}
window.addEventListener('pagehide', () => persist(true));
document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden') persist(true); });
function applyPendingSeek() {
  if (!pendingSeek) return;
  const cur = state.queue[state.index];
  if (!cur || pendingSeek.key !== songKey(cur)) { pendingSeek = null; return; }
  if (audio.dataset.songKey !== pendingSeek.key) return; // 还没加载到这首，等 metadata
  if (audio.readyState < 1 || !isFinite(audio.duration) || audio.duration <= 0) return;
  const t = pendingSeek.time;
  pendingSeek = null;
  if (t > 0 && t < audio.duration) audio.currentTime = t;
  syncProgress();
}
function restoreState() {
  let saved = null;
  try { saved = JSON.parse(localStorage.getItem(LS_KEY) || 'null'); } catch (e) { saved = null; }
  if (!saved) { audio.volume = 0.8; $('#volume').value = 80; updateModeUI(); return; }
  if (Array.isArray(saved.queue)) state.queue = saved.queue.map(s => norm(s, s && s.source));
  const indexValid = typeof saved.index === 'number' && saved.index >= 0 && saved.index < state.queue.length;
  state.index = indexValid ? saved.index : (state.queue.length ? 0 : -1);
  if (MODE_LABEL[saved.mode]) state.mode = saved.mode;
  audio.volume = (typeof saved.volume === 'number') ? Math.min(1, Math.max(0, saved.volume)) : 0.8;
  $('#volume').value = Math.round(audio.volume * 100);
  updateModeUI();
  const song = state.queue[state.index];
  if (!song) return;
  // 索引失效时进度清零；有效时挂 pendingSeek，播放（含在线歌重新解析后）再定位
  const seekTo = indexValid ? (Number(saved.currentTime) || 0) : 0;
  pendingSeek = seekTo > 0 ? { key: songKey(song), time: seekTo } : null;
  updatePlayerUI(); updateMediaSession(); loadLyrics(song); syncPlayerFav();
  if (!isOnline(song) && song.stream) {
    audio.src = song.stream; audio.dataset.src = song.stream; audio.dataset.songKey = songKey(song);
  }
  syncProgress();
  if (seekTo > 0) {
    $('#time-current').textContent = fmt(seekTo);
    const nc = $('#now-time-current'); if (nc) nc.textContent = fmt(seekTo);
    if (song.duration > 0) {
      const v = Math.round(Math.min(seekTo, song.duration) / song.duration * 1000);
      $('#progress').value = v;
      const np = $('#now-progress'); if (np) np.value = v;
    }
  }
}

/* ---------- audio 事件 ---------- */
function syncProgress() {
  const d = audio.duration, t = audio.currentTime || 0;
  const cur = state.queue[state.index];
  const dur = isFinite(d) && d > 0 ? d : ((cur || {}).duration || 0);
  const showT = (cur && audio.dataset.songKey === songKey(cur)) ? t : (pendingSeek && cur && pendingSeek.key === songKey(cur) ? pendingSeek.time : 0);
  $('#time-current').textContent = fmt(showT);
  $('#time-duration').textContent = fmt(dur);
  const nc = $('#now-time-current'), nd = $('#now-time-duration');
  if (nc) nc.textContent = fmt(showT);
  if (nd) nd.textContent = fmt(dur);
  if (!syncProgress.dragging && dur > 0) {
    const v = Math.round(Math.min(showT, dur) / dur * 1000);
    $('#progress').value = v;
    const np = $('#now-progress'); if (np) np.value = v;
  }
}
audio.addEventListener('timeupdate', () => { syncProgress(); updatePositionState(); persist(); updateLyricByTime(); });
audio.addEventListener('loadedmetadata', () => { applyPendingSeek(); syncProgress(); updatePositionState(); });
audio.addEventListener('canplay', () => applyPendingSeek());
audio.addEventListener('durationchange', () => { syncProgress(); updatePositionState(); });
audio.addEventListener('playing', () => {
  consecutiveFailures = 0;
  document.body.classList.add('is-playing');
  const cur = state.queue[state.index];
  if (cur) { errorRetriedKeys.delete(songKey(cur)); recordHistory(cur); }
});
audio.addEventListener('play', () => { updatePlayerUI(); updateMediaSession(); persist(); });
audio.addEventListener('pause', () => { document.body.classList.remove('is-playing'); updatePlayerUI(); updateMediaSession(); persist(); });
audio.addEventListener('ended', () => next(true));
audio.addEventListener('error', () => {
  if (!audio.getAttribute('src')) return; // 主动清空 src 时的 error 不处理
  const song = state.queue[state.index];
  if (!song) return;
  const key = songKey(song);
  if (audio.dataset.songKey && audio.dataset.songKey !== key) return;
  if (isOnline(song) && !errorRetriedKeys.has(key)) {
    // 在线直链过期：清 stream 重新解析重试一次
    errorRetriedKeys.add(key);
    song.stream = '';
    toast('链接可能已过期，正在重新解析…');
    playCurrent(true, { fromAuto: true, forceReload: true });
    return;
  }
  handlePlayFailure(song, new Error(state.mode === 'repeat' ? '播放出错，单曲循环已停止' : '播放出错，无法加载音频'), { fromAuto: true });
});

$('#play-btn').addEventListener('click', togglePlay);
$('#next-btn').addEventListener('click', () => next(false));
$('#prev-btn').addEventListener('click', prev);
$('#mode-btn').addEventListener('click', cycleMode);
function openNow() { $('#view-now').hidden = false; renderQueue(); syncProgress(); updatePlayerUI(); syncPlayerFav(); }
function closeNow() { if (mvOpen) closeMV(); $('#view-now').hidden = true; }
$('#player-song').addEventListener('click', openNow);
$('#now-close').addEventListener('click', closeNow);
const nowPlayBtn = $('#now-play-btn');
if (nowPlayBtn) nowPlayBtn.addEventListener('click', togglePlay);
const nowNextBtn = $('#now-next-btn');
if (nowNextBtn) nowNextBtn.addEventListener('click', () => next(false));
const nowPrevBtn = $('#now-prev-btn');
if (nowPrevBtn) nowPrevBtn.addEventListener('click', prev);
const nowModeBtn = $('#now-mode-btn');
if (nowModeBtn) nowModeBtn.addEventListener('click', cycleMode);
const nowFavBtn = $('#now-fav-btn');
if (nowFavBtn) nowFavBtn.addEventListener('click', async e => {
  const song = state.queue[state.index];
  if (!song) { toast('未在播放'); return; }
  await toggleFav(song, e.currentTarget);
  syncPlayerFav();
});
const nowAddBtn = $('#now-add-btn');
if (nowAddBtn) nowAddBtn.addEventListener('click', () => {
  const song = state.queue[state.index];
  if (!song) { toast('未在播放'); return; }
  openAddModal(song);
});
function bindProgress(el) {
  if (!el) return;
  const endDrag = () => { syncProgress.dragging = false; syncProgress(); };
  el.addEventListener('pointerdown', () => { syncProgress.dragging = true; });
  el.addEventListener('pointercancel', endDrag);
  el.addEventListener('lostpointercapture', endDrag);
  el.addEventListener('input', () => {
    if (isFinite(audio.duration) && audio.duration > 0) {
      const t = el.value / 1000 * audio.duration;
      $('#time-current').textContent = fmt(t);
      const nc = $('#now-time-current'); if (nc) nc.textContent = fmt(t);
    }
  });
  el.addEventListener('change', () => {
    syncProgress.dragging = false;
    if (isFinite(audio.duration) && audio.duration > 0 && audio.getAttribute('src')) {
      pendingSeek = null;
      audio.currentTime = el.value / 1000 * audio.duration;
      updatePositionState(); persist(); syncProgress();
    }
  });
}
bindProgress($('#progress'));
bindProgress($('#now-progress'));
$('#volume').addEventListener('input', e => { audio.volume = e.target.value / 100; persist(); savePrefs({ volume: audio.volume }); const pv = $('#pref-volume'); if (pv) pv.value = e.target.value; });
document.addEventListener('keydown', e => {
  if (e.key !== 'Escape') return;
  if (!$('#auth-mask').hidden) { closeAuth(); return; }
  if (!$('#modal-mask').hidden) { closeModal(); return; }
  if (mvOpen) { closeMV(); return; } // 先关 MV 回歌词，再按一次关现在播放
  if (!$('#view-now').hidden) closeNow();
});

/* ---------- 视图切换（不触碰 audio） ---------- */
function switchView(view) {
  if (view === 'admin' && !isAdmin()) { toast(currentUser ? '仅管理员可进入后台' : '请先登录'); if (!currentUser) openAuth('login'); return; }
  state.view = view;
  $$('.view').forEach(v => v.classList.toggle('active', v.id === 'view-' + view));
  const navView = view === 'search' ? 'discover' : view; // 搜索无导航项，归发现高亮
  $$('.nav-item').forEach(b => b.classList.toggle('active', b.dataset.view === navView));
  $$('.tab-item').forEach(b => b.classList.toggle('active', b.dataset.view === navView || (view === 'library' && b.dataset.view === 'playlists')));
  window.scrollTo(0, 0);
  if (view === 'discover' && !state.loaded.discover) loadDiscover(state.currentChart);
  if (view === 'library') loadLibrary();
  if (view === 'playlists') { renderPlaylistsView(); if (currentUser && !state.loaded.playlists) loadPlaylists(); }
  if (view === 'mine') renderMine();
  if (view === 'admin') loadAdmin();
  if (view === 'now') renderQueue();
}
$$('.nav-item,.tab-item').forEach(b => b.addEventListener('click', () => switchView(b.dataset.view)));

/* ---------- 发现 ---------- */
let hotSongsCache = [], discoverSongsCache = [], heroSong = null;
async function loadDiscover(chart) {
  chart = chart || state.currentChart || 'hot';
  state.currentChart = chart;
  $$('.chart-tab').forEach(x => x.classList.toggle('active', x.dataset.chart === chart));
  const listTitle = $('#discover-list-title');
  if (listTitle) listTitle.textContent = chart === 'hot' ? '热门单曲' : (CHART_LABEL[chart] || '热门单曲');
  const list = $('#discover-songs');
  const songsSeq = ++seq.discoverSongs;
  list.innerHTML = '<div class="empty">加载中…</div>';
  const songsData = await api('/api/discover?chart=' + encodeURIComponent(chart), { silent401: true })
    .then(d => ({ results: d.results || [] })).catch(e => ({ error: e }));
  if (songsSeq !== seq.discoverSongs) return;
  if (songsData.error) {
    state.loaded.discover = false;
    const msg = '<div class="empty">加载失败：' + esc(errText(songsData.error)) + '</div>';
    list.innerHTML = msg;
    return;
  }
  state.loaded.discover = true;
  const songs = (songsData.results || []).map(x => norm(x, 'netease'));
  if (chart === 'hot') { hotSongsCache = songs; renderArtists(); }
  discoverSongsCache = songs;
  renderHero(songs[0]);
  renderSongs(list, songs, { empty: '暂无歌曲', ranked: true });
}
function renderHero(song) {
  if (!song) return;
  heroSong = song;
  const t = $('#hero-song-title'), sub = $('#hero-song-sub'), art = $('#hero-art');
  if (t) t.textContent = song.title;
  if (sub) sub.textContent = song.artist + (song.album ? ' · ' + song.album : '');
  if (art) art.innerHTML = '<span>♪</span>' + (song.cover ? '<img src="' + esc(song.cover) + '" alt="" onerror="this.remove()">' : '');
  const fav = $('#hero-fav');
  if (fav) fav.classList.toggle('fav-on', isFav(song));
}
$$('.chart-tab').forEach(b => b.addEventListener('click', () => loadDiscover(b.dataset.chart)));
/* 快捷入口/横幅：切到首页对应榜单并滚动到列表 */
function gotoChart(chart) {
  switchView('discover');
  switchDiscoverTab('recommend');
  loadDiscover(chart);
  const head = $('#discover-list-head');
  if (head) setTimeout(() => head.scrollIntoView({ behavior: 'smooth', block: 'start' }), 60);
}

/* ---------- 曲库：本地 + 云端扁平歌曲（不显示文件夹/路径） ---------- */
let localSongsCache = [], cloudSongsCache = [], libraryTimer = null;
function renderLibraryLists() {
  const q = ($('#local-filter').value || '').trim().toLowerCase();
  const match = x => !q || (x.title + ' ' + x.artist + ' ' + (x.album || '')).toLowerCase().includes(q);
  const local = localSongsCache.filter(match), cloud = cloudSongsCache.filter(match);
  $('#local-count').textContent = local.length ? local.length + ' 首' : '';
  $('#cloud-count').textContent = cloud.length ? cloud.length + ' 首' : '';
  renderSongs($('#local-songs'), local, { empty: q ? '没有匹配的本地歌曲' : '暂无本地歌曲' });
  renderSongs($('#cloud-songs'), cloud, { empty: q ? '没有匹配的云端歌曲' : '暂无云端歌曲' });
}
async function loadLibrary(force) {
  const guest = !currentUser;
  $('#library-guest').hidden = !guest;
  $('#library-body').hidden = guest;
  if (guest) return;
  if (state.loaded.library && !force) { renderLibraryLists(); return; }
  const localSeq = ++seq.local, cloudSeq = ++seq.cloud;
  $('#local-songs').innerHTML = '<div class="empty">加载中…</div>';
  $('#cloud-songs').innerHTML = '<div class="empty">加载中…</div>';
  const localP = api('/api/songs').then(d => ({ songs: (d.songs || d.results || []).map(x => norm(x, 'local')) })).catch(e => ({ error: e }));
  const cloudP = api('/api/cloud/songs').then(d => ({ songs: (d.songs || d.results || d.items || []).map(x => norm(x, x.source || 'openlist')) })).catch(e => ({ error: e }));
  const [l, c] = await Promise.all([localP, cloudP]);
  if (localSeq !== seq.local || cloudSeq !== seq.cloud) return;
  if (l.error) $('#local-songs').innerHTML = '<div class="empty">' + esc(errText(l.error)) + '</div>';
  else localSongsCache = l.songs;
  if (c.error) $('#cloud-songs').innerHTML = '<div class="empty">' + esc(errText(c.error)) + '</div>';
  else cloudSongsCache = c.songs;
  if (!l.error || !c.error) state.loaded.library = true;
  if (!l.error && !c.error) renderLibraryLists();
  else if (!l.error || !c.error) { /* 一边失败时只渲染成功边，失败边保留错误 */
    const q = ($('#local-filter').value || '').trim().toLowerCase();
    const match = x => !q || (x.title + ' ' + x.artist).toLowerCase().includes(q);
    if (!l.error) renderSongs($('#local-songs'), localSongsCache.filter(match), { empty: '暂无本地歌曲' });
    if (!c.error) renderSongs($('#cloud-songs'), cloudSongsCache.filter(match), { empty: '暂无云端歌曲' });
  }
}
function loadLocal() { return loadLibrary(true); }
$('#local-filter').addEventListener('input', () => {
  clearTimeout(libraryTimer);
  libraryTimer = setTimeout(renderLibraryLists, 200);
});
$('#library-refresh').addEventListener('click', () => loadLibrary(true));
$('#library-login-btn').addEventListener('click', () => openAuth('login', '登录后查看曲库'));
$('#scan-btn').addEventListener('click', async e => {
  if (!isAdmin()) { toast('仅管理员可扫描音乐库'); return; }
  const btn = e.currentTarget; if (btn.disabled) return;
  btn.disabled = true; btn.textContent = '扫描中…';
  try {
    const d = await api('/api/scan', { method: 'POST', timeout: 120000 });
    toast('扫描完成，共 ' + (Number(d.scanned) || 0) + ' 首');
    state.loaded.discover = false; state.loaded.library = false;
    if (state.view === 'library') loadLibrary(true);
  } catch (err) { toast(errText(err)); }
  btn.disabled = false; btn.textContent = '扫描音乐库';
});

/* ---------- 聚合搜索：歌曲 / MV 分开 ---------- */
let searchType = 'song', lastSearchQuery = '';
/* 源切换：全部/网易云/QQ/酷狗/酷我/咪咕，前端过滤不重新请求 */
const SEARCH_SOURCES = ['netease', 'qq', 'kugou', 'kuwo', 'migu'];
let searchSongs = [], searchSource = 'netease';
function renderSearchSourceTabs() {
  const wrap = $('#search-source-tabs');
  if (!wrap) return;
  wrap.hidden = searchType !== 'song' || !searchSongs.length;
  if (wrap.hidden) { wrap.innerHTML = ''; return; }
  const counts = {};
  searchSongs.forEach(x => { counts[x.source] = (counts[x.source] || 0) + 1; });
  const tabs = SEARCH_SOURCES.map(src => [src, SOURCE_LABEL[src] || src, counts[src] || 0])
    .concat([['all', '全部', searchSongs.length]]);
  wrap.innerHTML = '';
  tabs.forEach(([src, label, n]) => {
    const b = document.createElement('button');
    b.className = 'src-tab' + (searchSource === src ? ' active' : '');
    b.dataset.source = src;
    b.innerHTML = esc(label) + '<span class="src-count">' + n + '</span>';
    b.addEventListener('click', () => { searchSource = src; renderSearchSourceTabs(); renderSearchResults(); });
    wrap.appendChild(b);
  });
}
function renderSearchResults() {
  const list = searchSource === 'all' ? searchSongs : searchSongs.filter(x => x.source === searchSource);
  renderSongs($('#search-results'), list, { empty: '该源没有搜到相关歌曲' });
}
function switchSearchTab(type) {
  searchType = type === 'mv' ? 'mv' : 'song';
  $$('.stab[data-stab]').forEach(b => b.classList.toggle('active', b.dataset.stab === searchType));
  $('#search-results').hidden = searchType !== 'song';
  $('#mv-results').hidden = searchType !== 'mv';
  renderSearchSourceTabs();
}
$$('.stab[data-stab]').forEach(b => b.addEventListener('click', () => {
  switchSearchTab(b.dataset.stab);
  const q = $('#search-input').value.trim();
  if (q && q !== lastSearchQuery + '|' + searchType) doSearch(q, searchType);
}));
function renderMVResults(items) {
  const grid = $('#mv-results');
  grid.innerHTML = items.length ? '' : '<div class="empty">没有搜到相关 MV</div>';
  items.forEach(raw => {
    const song = norm(raw, raw.source);
    if (!song.mvid && raw.id != null) song.mvid = String(raw.id);
    const card = document.createElement('button');
    card.className = 'mv-card';
    const cover = safeUrl(song.cover);
    card.innerHTML = '<span class="mv-thumb">' + (cover ? '<img src="' + esc(cover) + '" alt="" loading="lazy" onerror="this.remove()">' : '<span class="mv-thumb-fallback">♪</span>')
      + '<span class="mv-play">▶</span>'
      + (song.duration ? '<span class="mv-dur">' + fmt(song.duration) + '</span>' : '') + '</span>'
      + '<span class="mv-name">' + esc(song.title) + '</span>'
      + '<span class="mv-artist">' + esc(song.artist) + '</span>';
    card.addEventListener('click', () => playMV(song));
    grid.appendChild(card);
  });
}
async function doSearch(q, type) {
  q = String(q || '').trim(); type = type === 'mv' ? 'mv' : 'song';
  if (!q) { toast('请输入搜索关键词'); return; }
  switchSearchTab(type);
  lastSearchQuery = q + '|' + type;
  addSearchHistory(q);
  const mySeq = ++seq.search;
  if (type === 'mv') $('#mv-results').innerHTML = '<div class="empty">搜索 MV 中…</div>';
  else $('#search-results').innerHTML = '<div class="empty">聚合搜索中…</div>';
  try {
    const d = await api('/api/search?q=' + encodeURIComponent(q) + '&type=' + type, { timeout: 60000, silent401: true });
    if (mySeq !== seq.search) return;
    const results = d.results || d.items || [];
    if (type === 'mv') {
      renderMVResults(results);
    } else {
      const songs = results.map(x => norm(x, x.source));
      if (prefs.search_history) {
        try { localStorage.setItem('musichub-search', JSON.stringify({ q, results: songs.map(stableSong) })); } catch (err) { /* 忽略 */ }
      }
      searchSongs = songs; searchSource = 'netease';
      renderSearchSourceTabs(); renderSearchResults();
    }
  } catch (err) {
    if (mySeq !== seq.search) return;
    const html = '<div class="empty">' + esc(errText(err)) + '</div>';
    if (type === 'mv') $('#mv-results').innerHTML = html; else $('#search-results').innerHTML = html;
    toast(errText(err));
  }
}
$('#search-form').addEventListener('submit', e => {
  e.preventDefault();
  clearTimeout(searchDebounce);
  doSearch($('#search-input').value, searchType);
});
/* 输入即搜：防抖 500ms，中文输入法组字期间不搜 */
let searchDebounce = null, searchComposing = false;
$('#search-input').addEventListener('compositionstart', () => { searchComposing = true; });
$('#search-input').addEventListener('compositionend', e => { searchComposing = false; e.currentTarget.dispatchEvent(new Event('input')); });
$('#search-input').addEventListener('input', e => {
  const top = $('#topbar-search-input'); if (top) top.value = e.currentTarget.value;
  clearTimeout(searchDebounce);
  if (searchComposing) return;
  const q = e.currentTarget.value.trim();
  if (!q) return;
  searchDebounce = setTimeout(() => { if (q + '|' + searchType !== lastSearchQuery) doSearch(q, searchType); }, 500);
});
$('#search-cancel').addEventListener('click', () => {
  clearTimeout(searchDebounce);
  $('#search-input').value = '';
  const top = $('#topbar-search-input'); if (top) top.value = '';
  switchView('discover');
});
$('#search-back').addEventListener('click', () => switchView('discover'));

/* ---------- 歌单 ---------- */
function renderSidebarPlaylists(pls) {
  const box = $('#sidebar-pl-list');
  if (!box) return;
  if (!currentUser) { box.innerHTML = '<div class="sidebar-pl-empty">登录后显示你的歌单</div>'; return; }
  if (!pls || !pls.length) { box.innerHTML = '<div class="sidebar-pl-empty">还没有歌单，点 ＋ 新建</div>'; return; }
  box.innerHTML = '';
  pls.slice(0, 6).forEach(pl => {
    const b = document.createElement('button');
    b.className = 'sidebar-pl-item';
    b.innerHTML = coverHTML({ cover: pl.cover }, 'sidebar-pl-cover')
      + '<span class="sidebar-pl-meta"><span class="sidebar-pl-name">' + esc(pl.name) + '</span>'
      + '<span class="sidebar-pl-count">' + (Number(pl.count) || 0) + ' 首</span></span>';
    b.addEventListener('click', () => { switchView('playlists'); openPlaylist(pl.id, pl.name); });
    box.appendChild(b);
  });
}
async function loadPlaylists() {
  if (!currentUser) { renderPlaylistsView(); return; }
  const grid = $('#playlist-list');
  const mySeq = ++seq.playlists;
  try {
    const d = await api('/api/playlists');
    if (mySeq !== seq.playlists) return;
    state.loaded.playlists = true;
    const pls = d.playlists || [];
    renderSidebarPlaylists(pls);
    grid.innerHTML = '';
    const favCard = document.createElement('div');
    favCard.className = 'playlist-card';
    favCard.innerHTML = '<div class="playlist-ico" style="color:#fa2d48">♥</div>'
      + '<div class="playlist-name">我的收藏</div>'
      + '<div class="playlist-count" id="fav-count">… 首歌曲</div>';
    favCard.addEventListener('click', () => openFavorites());
    grid.appendChild(favCard);
    api('/api/favorites').then(fd => {
      if (mySeq !== seq.playlists) return;
      const el = document.querySelector('#fav-count');
      if (el && el.isConnected) el.textContent = (fd.items || []).length + ' 首歌曲';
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
        + '<div class="playlist-count">' + (Number(pl.count) || 0) + ' 首歌曲</div>'
        + '<button class="mini-btn danger playlist-del" title="删除歌单" aria-label="删除歌单">✕</button>';
      card.addEventListener('click', () => openPlaylist(pl.id, pl.name));
      $('.playlist-del', card).addEventListener('click', async e => {
        e.stopPropagation();
        const btn = e.currentTarget;
        if (btn.disabled) return;
        if (!confirm('删除歌单「' + pl.name + '」？')) return;
        btn.disabled = true;
        try {
          await api('/api/playlists/' + encodeURIComponent(pl.id), { method: 'DELETE' });
          toast('歌单已删除');
          if (state.playlistId === pl.id) closePlaylistDetail();
          loadPlaylists();
        } catch (err) { toast(errText(err)); btn.disabled = false; }
      });
      grid.appendChild(card);
    });
  } catch (e) {
    if (mySeq !== seq.playlists) return;
    grid.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>';
  }
}
$('#playlist-create-form').addEventListener('submit', async e => {
  e.preventDefault();
  if (!requireLogin('登录后创建歌单')) return;
  const input = $('#playlist-name-input');
  const btn = e.currentTarget.querySelector('button[type="submit"]');
  const name = input.value.trim();
  if (!name) { toast('请输入歌单名称'); return; }
  if (btn && btn.disabled) return;
  if (btn) btn.disabled = true;
  try {
    await api('/api/playlists', { method: 'POST', body: JSON.stringify({ name }) });
    input.value = ''; toast('歌单已创建'); loadPlaylists();
  } catch (err) { toast(errText(err)); }
  if (btn) btn.disabled = false;
});
async function openPlaylist(id, name) {
  if (!requireLogin('登录后查看歌单')) return;
  state.playlistId = id;
  $('#playlist-detail').hidden = false;
  $('#playlist-detail-title').textContent = name || '歌单';
  const list = $('#playlist-detail-songs');
  const mySeq = ++seq.detail;
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const d = await api('/api/playlists/' + encodeURIComponent(id));
    if (mySeq !== seq.detail) return;
    $('#playlist-detail-title').textContent = d.name || name || '歌单';
    const songs = (d.items || []).map(s => norm(s, s.source));
    state.playlistSongs = songs;
    renderSongs(list, songs, {
      empty: '歌单里还没有歌曲，在任意歌曲旁点 ＋ 加入',
      removable: true,
      onRemove: async (song, btn) => {
        if (song.item_id == null || song.item_id === '') { toast('该歌曲缺少编号，无法移除'); return; }
        const wkey = 'remove:' + id + ':' + song.item_id;
        if (playlistWritePending.has(wkey)) return;
        playlistWritePending.add(wkey);
        if (btn) btn.disabled = true;
        try {
          await api('/api/playlists/' + encodeURIComponent(id) + '/items/' + encodeURIComponent(song.item_id), { method: 'DELETE' });
          toast('已从歌单移除');
          openPlaylist(id, d.name); loadPlaylists();
        } catch (err) { toast(errText(err)); if (btn && btn.isConnected) btn.disabled = false; }
        finally { playlistWritePending.delete(wkey); }
      },
    });
    $('#playlist-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
  } catch (e) {
    if (mySeq !== seq.detail) return;
    list.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>';
  }
}
function closePlaylistDetail() { seq.detail++; state.playlistId = null; $('#playlist-detail').hidden = true; }
$('#playlist-detail-close').addEventListener('click', closePlaylistDetail);

/* ---------- 加入歌单弹窗 ---------- */
async function addSongToPlaylist(playlistId, song) {
  await api('/api/playlists/' + encodeURIComponent(playlistId) + '/items', {
    method: 'POST',
    body: JSON.stringify({
      title: song.title, artist: song.artist, album: song.album || '', source: song.source,
      cover: safeUrl(song.cover), stream: isOnline(song) ? '' : safeUrl(song.stream),
      ref_id: String(song.ref_id || song.id || ''),
      mvid: song.mvid || '', duration: Number(song.duration) || 0,
    }),
  });
}
function afterPlaylistAdd(playlistId) {
  const wasLoaded = state.loaded.playlists;
  state.loaded.playlists = false;
  if (state.view === 'playlists' || wasLoaded) loadPlaylists(); // 刷新计数
  if (state.playlistId != null && String(state.playlistId) === String(playlistId)) {
    const title = $('#playlist-detail-title').textContent;
    openPlaylist(playlistId, title);
  }
}
async function openAddModal(song) {
  if (!requireLogin('登录后加入歌单')) return;
  state.pendingAdd = song;
  $('#modal-song').textContent = song.title + ' · ' + song.artist;
  $('#modal-mask').hidden = false;
  const list = $('#modal-playlists');
  const mySeq = ++seq.modal;
  list.innerHTML = '<div class="empty">加载歌单…</div>';
  try {
    const d = await api('/api/playlists');
    if (mySeq !== seq.modal) return;
    const pls = d.playlists || [];
    list.innerHTML = pls.length ? '' : '<div class="empty">还没有歌单，在下方新建</div>';
    pls.forEach(pl => {
      const btn = document.createElement('button');
      btn.className = 'modal-item';
      btn.innerHTML = '<span>' + esc(pl.name) + '</span><span class="muted">' + (Number(pl.count) || 0) + ' 首</span>';
      btn.addEventListener('click', async () => {
        if (btn.disabled) return;
        $$('.modal-item', list).forEach(b => { b.disabled = true; });
        try {
          await addSongToPlaylist(pl.id, song);
          toast('已加入歌单「' + pl.name + '」');
          closeModal();
          afterPlaylistAdd(pl.id);
        } catch (err) {
          toast(errText(err));
          $$('.modal-item', list).forEach(b => { b.disabled = false; });
        }
      });
      list.appendChild(btn);
    });
  } catch (e) {
    if (mySeq !== seq.modal) return;
    list.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>';
  }
}
function closeModal() { seq.modal++; $('#modal-mask').hidden = true; state.pendingAdd = null; }
$('#modal-close').addEventListener('click', closeModal);
$('#modal-mask').addEventListener('click', e => { if (e.target === e.currentTarget) closeModal(); });
$('#modal-create-form').addEventListener('submit', async e => {
  e.preventDefault();
  const input = $('#modal-new-name');
  const btn = e.currentTarget.querySelector('button[type="submit"]');
  const name = input.value.trim();
  if (!name || !state.pendingAdd) { toast('请输入歌单名称'); return; }
  if (btn && btn.disabled) return;
  if (btn) btn.disabled = true;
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
    afterPlaylistAdd(pid);
  } catch (err) { toast(errText(err)); }
  if (btn) btn.disabled = false;
});

/* ---------- 设置 ---------- */
function parseExts(s) {
  if (!s) return null;
  const list = String(s).split(/[,，\s]+/).map(x => x.trim().replace(/^\./, '').toLowerCase()).filter(Boolean);
  return list.length ? list : null;
}
async function loadSettings(force) {
  const f = $('#settings-form');
  const snapshot = {};
  const fields = ['music_dir', 'openlist_url', 'openlist_root', 'openlist_exts', 'subsonic_username', 'lx_source_url'];
  fields.forEach(k => { snapshot[k] = f[k].value; });
  const mySeq = ++seq.settings;
  try {
    const d = await api('/api/settings');
    if (mySeq !== seq.settings) return;
    state.loaded.settings = true;
    // 加载慢时不覆盖用户已输入的字段（逐字段比对加载前快照）
    const apply = (k, v) => { if (force || f[k].value === snapshot[k]) f[k].value = v; };
    apply('music_dir', d.music_dir || '');
    apply('openlist_url', d.openlist_url || '');
    apply('openlist_root', d.openlist_root || '/');
    apply('openlist_exts', d.openlist_exts || '');
    apply('subsonic_username', d.subsonic_username || '');
    apply('lx_source_url', d.lx_source_url || '');
    if (force || !settingsDirty) {
      f.openlist_token.value = '';
      f.subsonic_password.value = '';
    }
    f.openlist_token.placeholder = d.openlist_token_set ? '已设置，留空表示不修改' : '未设置';
    f.subsonic_password.placeholder = d.subsonic_password_set ? '已设置，留空表示不修改' : '未设置';
    document.querySelector('#lx-file-state').textContent = d.lx_source_file_set ? '已上传音源文件（优先于 URL）' : '';
    if (d.openlist_exts != null && (force || f.openlist_exts.value === (d.openlist_exts || ''))) {
      state.openlistExts = parseExts(d.openlist_exts);
    }
    if (force) settingsDirty = false;
  } catch (e) {
    if (mySeq !== seq.settings) return;
    toast(errText(e));
  }
}
$('#settings-form').addEventListener('input', () => { settingsDirty = true; });
$('#settings-form').addEventListener('change', () => { settingsDirty = true; });
function bindClearButton(id, flag, label) {
  const btn = document.querySelector(id);
  if (!btn) return;
  btn.addEventListener('click', () => {
    clearFlags[flag] = !clearFlags[flag];
    btn.textContent = clearFlags[flag] ? '已标记清除（保存后生效，再点取消）' : label;
    btn.classList.toggle('on', clearFlags[flag]);
    settingsDirty = true;
  });
}
bindClearButton('#clear-lx-btn', 'lx', '清除已上传的 LX 音源脚本');
bindClearButton('#clear-openlist-token-btn', 'openlistToken', '清除已保存的 OpenList Token');
bindClearButton('#clear-subsonic-password-btn', 'subsonicPassword', '清除已保存的 Subsonic 密码');
function resetClearButtons() {
  clearFlags.lx = clearFlags.openlistToken = clearFlags.subsonicPassword = false;
  [['#clear-lx-btn', '清除已上传的 LX 音源脚本'],
   ['#clear-openlist-token-btn', '清除已保存的 OpenList Token'],
   ['#clear-subsonic-password-btn', '清除已保存的 Subsonic 密码']].forEach(([id, label]) => {
    const btn = document.querySelector(id);
    if (btn) { btn.textContent = label; btn.classList.remove('on'); }
  });
}
$('#settings-form').addEventListener('submit', async e => {
  e.preventDefault();
  const f = e.currentTarget;
  const btn = $('#settings-save'); if (btn.disabled) return;
  btn.disabled = true; btn.textContent = '保存中…';
  try {
    await api('/api/settings', {
      method: 'POST',
      body: JSON.stringify({
        music_dir: f.music_dir.value.trim(),
        openlist_url: f.openlist_url.value.trim(),
        openlist_root: f.openlist_root.value.trim() || '/',
        openlist_exts: f.openlist_exts.value.trim(),
        openlist_token: f.openlist_token.value.trim(), // 空 = 不改
        subsonic_username: f.subsonic_username.value.trim(),
        subsonic_password: f.subsonic_password.value, // 空 = 不改
        lx_source_url: f.lx_source_url.value.trim(),
        lx_source_script: f.lx_source_file.files[0] ? await f.lx_source_file.files[0].text() : undefined,
        // 明确清除（新密码/新脚本优先于清除标记）
        clear_lx_source_script: clearFlags.lx && !f.lx_source_file.files[0],
        clear_openlist_token: clearFlags.openlistToken && !f.openlist_token.value,
        clear_subsonic_password: clearFlags.subsonicPassword && !f.subsonic_password.value,
      }),
    });
    toast('设置已保存'); f.lx_source_file.value = '';
    resetClearButtons();
    state.openlistExts = parseExts(f.openlist_exts.value.trim());
    state.loaded.library = false; state.loaded.discover = false; state.loaded.local = false;
    settingsDirty = false;
    loadSettings(true);
  } catch (err) { toast(errText(err)); }
  btn.disabled = false; btn.textContent = '保存设置';
});

/* ---------- PWA：注册 Service Worker ---------- */
if ('serviceWorker' in navigator) {
  window.addEventListener('load', () => {
    navigator.serviceWorker.register('sw.js').catch(() => { /* 注册失败不影响播放 */ });
  });
}

/* ---------- 下载 / 上传云盘（按 source 判断，在线歌含 http 直链都可下载/上传） ---------- */
function songParams(song) {
  let p = 'source=' + encodeURIComponent(song.source)
    + '&id=' + encodeURIComponent(song.ref_id || song.id || '')
    + '&name=' + encodeURIComponent(song.title || '')
    + '&singer=' + encodeURIComponent(song.artist || '')
    + '&quality=' + encodeURIComponent(prefs.quality || 'high');
  // 在线歌不传可能过期的 stream，后端按 id 重新解析；无 id 时才传 http(s) 直链
  const stream = safeUrl(song.stream);
  if (!(song.ref_id || song.id) && /^https?:/i.test(stream)) p += '&stream=' + encodeURIComponent(stream);
  return p;
}
function filenameFromDisposition(cd) {
  if (!cd) return '';
  const m = cd.match(/filename\*=UTF-8''([^;]+)/i);
  if (m) { try { return decodeURIComponent(m[1]); } catch (e) { return m[1]; } }
  const m2 = cd.match(/filename="?([^";]+)"?/i);
  return m2 ? m2[1] : '';
}
async function downloadSong(song, btn) {
  if (!requireLogin('登录后下载')) return;
  if (!isOnline(song)) { toast(song.source === 'openlist' ? '云端歌曲已在云端，无需下载' : '本地歌曲已在本地，无需下载'); return; }
  if (btn && btn.disabled) return;
  if (btn) btn.disabled = true;
  toast('正在准备下载…');
  try {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 180000);
    let res;
    try { res = await fetch('/api/download?' + songParams(song), { signal: ctrl.signal }); }
    finally { clearTimeout(timer); }
    if (!res.ok) {
      let msg = '下载失败 (' + res.status + ')';
      try { const d = await res.json(); if (d && d.error) msg = errText(d.error); } catch (e) { /* 非 JSON */ }
      throw new Error(msg);
    }
    const blob = await res.blob();
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filenameFromDisposition(res.headers.get('Content-Disposition')) || (song.title + '.mp3');
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
    recordDownload(song, a.download); toast('下载已开始');
  } catch (e) {
    toast(e && e.name === 'AbortError' ? '下载超时' : errText(e));
  } finally {
    if (btn && btn.isConnected) btn.disabled = false;
  }
}
const cloudUploading = new Set();
async function uploadSong(song, btn, opts) {
  opts = opts || {};
  if (!isOnline(song)) { if (!opts.auto) toast(song.source === 'openlist' ? '云端歌曲无需上传' : '本地歌曲无需上传'); return false; }
  if (!isAdmin()) { if (!opts.auto) toast('仅管理员可上传到云盘'); return false; }
  const key = songKey(song);
  if (cloudUploading.has(key)) return false;
  if (btn && btn.disabled) return false;
  cloudUploading.add(key);
  if (btn) btn.disabled = true;
  toast(opts.auto ? '收藏已保存，正在上传云端…' : '正在上传到云盘…');
  try {
    const stream = safeUrl(song.stream);
    await api('/api/upload-cloud', {
      method: 'POST', timeout: 180000,
      body: JSON.stringify({
        source: song.source, id: String(song.ref_id || song.id || ''),
        name: song.title, singer: song.artist, quality: prefs.quality || 'high',
        stream: !(song.ref_id || song.id) && /^https?:/i.test(stream) ? stream : '',
      }),
    });
    toast('已上传到云盘'); state.loaded.library = false;
    return true;
  } catch (e) { toast((opts.auto ? '自动上传云端失败（收藏已保存）：' : '上传失败：') + errText(e)); return false; }
  finally { cloudUploading.delete(key); if (btn && btn.isConnected) btn.disabled = false; }
}

/* ---------- 收藏 ---------- */
function favKey(song) { return songKey(song); }
function isFav(song) { return favKeys.has(favKey(song)); }
function refreshAllFavButtons() {
  $$('.song-row[data-fav-key] .fav-btn').forEach(btn => {
    const row = btn.closest('.song-row');
    btn.classList.toggle('fav-on', !!row && favKeys.has(row.dataset.favKey));
  });
  syncPlayerFav();
}
async function refreshFavKeys() {
  if (!currentUser) { favKeys.clear(); refreshAllFavButtons(); return; }
  const mySeq = ++seq.favorites;
  try {
    const d = await api('/api/favorites');
    if (mySeq !== seq.favorites) return;
    favKeys.clear();
    (d.items || []).forEach(it => favKeys.add(favKey(norm(it, it.source))));
    refreshAllFavButtons();
  } catch (e) { /* 忽略 */ }
}
function adjustFavCount(delta) {
  const el = document.querySelector('#fav-count');
  if (!el) return;
  const n = parseInt(el.textContent, 10);
  if (isFinite(n)) el.textContent = Math.max(0, n + delta) + ' 首歌曲';
}
async function toggleFav(song, btn) {
  if (!requireLogin('登录后收藏')) return;
  const key = favKey(song);
  if (favPending.has(key)) return;
  favPending.add(key);
  if (btn) btn.disabled = true;
  try {
    const d = await api('/api/favorites', { method: 'POST', body: JSON.stringify({
      title: song.title, artist: song.artist, album: song.album || '',
      source: song.source, cover: safeUrl(song.cover),
      stream: isOnline(song) ? '' : safeUrl(song.stream),
      ref_id: String(song.ref_id || song.id || ''),
      mvid: song.mvid || '', duration: Number(song.duration) || 0,
    })});
    if (d.favorite) {
      favKeys.add(key); toast('已收藏'); adjustFavCount(1);
      cacheFavoriteOffline(song); // 后台自动离线缓存，不阻塞收藏；失败只提示不影响收藏状态
      uploadSong(song, null, { auto: true }); // 收藏自动上传云端（在线歌；云端/本地跳过；取消收藏不删云端）
    } else {
      favKeys.delete(key); toast('已取消收藏'); adjustFavCount(-1);
      await removeOfflineCache(song); // 取消收藏同步删离线缓存（缓存下载中则标记取消，不落盘）
      if (state.playlistId === 'favorites') {
        const list = $('#playlist-detail-songs');
        const row = list.querySelector('.song-row[data-fav-key="' + CSS.escape(key) + '"]');
        if (row) row.remove();
        const remain = list.querySelectorAll('.song-row').length;
        $('#playlist-detail-title').textContent = '♥ 我的收藏' + (remain ? '（' + remain + '）' : '');
        if (!remain) list.innerHTML = '<div class="empty">还没有收藏，点歌曲行的 ♡ 收藏</div>';
      }
    }
    refreshAllFavButtons();
    state.loaded.favorites = false;
  } catch (e) { toast(errText(e)); }
  finally {
    favPending.delete(key);
    if (btn && btn.isConnected) btn.disabled = false;
  }
}
async function openFavorites() {
  if (!requireLogin('登录后查看收藏')) return;
  state.playlistId = 'favorites';
  $('#playlist-detail').hidden = false;
  $('#playlist-detail-title').textContent = '♥ 我的收藏';
  const list = $('#playlist-detail-songs');
  const mySeq = ++seq.detail;
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const d = await api('/api/favorites');
    if (mySeq !== seq.detail) return;
    favKeys.clear();
    const songs = (d.items || []).map(it => norm(it, it.source));
    songs.forEach(s => favKeys.add(favKey(s)));
    $('#playlist-detail-title').textContent = '♥ 我的收藏' + (songs.length ? '（' + songs.length + '）' : '');
    renderSongs(list, songs, { empty: '还没有收藏，点歌曲行的 ♡ 收藏' });
    refreshAllFavButtons();
  } catch (e) {
    if (mySeq !== seq.detail) return;
    list.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>';
  }
}

/* ---------- MV（画面占现在播放页歌词框位置，歌词/MV 页签切换） ---------- */
function syncMVTab() {
  const tab = $('#tab-mv'); if (!tab) return;
  const cur = state.queue[state.index];
  tab.disabled = !(mvSong || (cur && cur.mvid));
  tab.classList.toggle('active', mvOpen);
  const lt = $('#tab-lyrics'); if (lt) lt.classList.toggle('active', !mvOpen);
}
function showMVStage() {
  $('#mv-stage').hidden = false;
  $('#lyrics-body').hidden = true;
  syncMVTab();
}
function showLyricsStage() {
  $('#mv-stage').hidden = true;
  $('#lyrics-body').hidden = false;
  syncMVTab();
}
function captureAudioForMV() {
  mvWasPlaying = !audio.paused && !!audio.getAttribute('src');
  const cur = state.queue[state.index];
  mvSongKey = cur ? songKey(cur) : '';
  mvSuppressedAutoplay = false;
}
function restoreAudioAfterMV() {
  const cur = state.queue[state.index];
  if (mvSuppressedAutoplay) {
    mvSuppressedAutoplay = false;
    playCurrent(true);
  } else if (mvWasPlaying && cur && songKey(cur) === mvSongKey && audio.getAttribute('src') && audio.dataset.songKey === mvSongKey) {
    audio.play().catch(() => {});
  }
  mvWasPlaying = false;
}
async function playMV(song) {
  if (!requireLogin('登录后播放 MV')) return;
  if (!song.mvid) { toast('该歌曲没有 MV'); return; }
  const mySeq = ++mvSeq;
  if (!mvOpen) captureAudioForMV();
  mvOpen = true; // 加载期间也算打开：旧音频 resolve 不突然播放
  mvSong = song;
  openNow();
  showMVStage();
  const v = $('#mv-video');
  $('#mv-title').textContent = song.title + ' - ' + song.artist;
  if (mvUrl && v.getAttribute('src') === mvUrl && v.dataset.mvid === song.source + ':' + song.mvid) {
    audio.pause(); v.play().catch(() => {}); return;
  }
  toast('正在加载 MV…');
  try {
    const d = await api('/api/mv?source=' + encodeURIComponent(song.source) + '&mvid=' + encodeURIComponent(song.mvid), { timeout: 60000 });
    if (mySeq !== mvSeq) return;
    const url = safeUrl(d.url);
    if (!url) throw new Error(d.url ? 'MV 地址不合法' : '未获取到 MV 地址');
    mvUrl = url;
    v.dataset.mvid = song.source + ':' + song.mvid;
    v.src = url;
    audio.pause();
    v.play().catch(() => {});
  } catch (e) {
    if (mySeq !== mvSeq) return;
    mvOpen = false; mvSong = null; mvUrl = '';
    $('#mv-title').textContent = '';
    showLyricsStage();
    restoreAudioAfterMV();
    toast('MV 加载失败：' + errText(e));
  }
}
/* 切回歌词：停视频、恢复原音频状态，保留已解析地址供页签再切回 */
function closeMV() {
  mvSeq++; // 作废在途 MV 请求
  const v = $('#mv-video');
  if (v) v.pause();
  const wasOpen = mvOpen;
  mvOpen = false;
  showLyricsStage();
  if (!wasOpen) return;
  restoreAudioAfterMV();
}
/* 彻底停 MV（切歌/关页）：清视频与缓存，恢复歌词；restore=false 时不恢复音频（新歌接管） */
function teardownMV(restore) {
  mvSeq++;
  const v = $('#mv-video');
  if (v) { v.pause(); v.removeAttribute('src'); delete v.dataset.mvid; v.load(); }
  const wasOpen = mvOpen;
  mvOpen = false; mvSong = null; mvUrl = '';
  const t = $('#mv-title'); if (t) t.textContent = '';
  showLyricsStage();
  if (wasOpen && restore) restoreAudioAfterMV();
  else { mvWasPlaying = false; mvSuppressedAutoplay = false; }
}
$('#tab-lyrics').addEventListener('click', () => { if (mvOpen) closeMV(); });
$('#tab-mv').addEventListener('click', () => {
  if (mvOpen) return;
  if (mvSong) { playMV(mvSong); return; }
  const cur = state.queue[state.index];
  if (cur && cur.mvid) playMV(cur);
});
$('#mv-video').addEventListener('error', () => {
  if (!mvOpen || !$('#mv-video').getAttribute('src')) return;
  toast('MV 播放出错');
  teardownMV(true);
});
/* MV 播完：自动回歌词并恢复打开前的音频状态 */
$('#mv-video').addEventListener('ended', () => { if (mvOpen) closeMV(); });
/* 全屏：优先整个舞台（保留按钮），iOS Safari 用 video 原生全屏 */
$('#mv-fullscreen-btn').addEventListener('click', () => {
  const stage = $('#mv-stage'), v = $('#mv-video');
  if (document.fullscreenElement || document.webkitFullscreenElement) {
    (document.exitFullscreen || document.webkitExitFullscreen).call(document);
    return;
  }
  if (stage.requestFullscreen) stage.requestFullscreen().catch(() => { if (v.webkitEnterFullscreen) v.webkitEnterFullscreen(); });
  else if (stage.webkitRequestFullscreen) stage.webkitRequestFullscreen();
  else if (v.webkitEnterFullscreen) v.webkitEnterFullscreen();
  else toast('当前浏览器不支持全屏');
});
/* 倍速：0.5/0.75/1/1.25/1.5/2 循环切换 */
const MV_SPEEDS = [0.5, 0.75, 1, 1.25, 1.5, 2];
let mvSpeedIdx = 2;
$('#mv-speed-btn').addEventListener('click', () => {
  mvSpeedIdx = (mvSpeedIdx + 1) % MV_SPEEDS.length;
  $('#mv-video').playbackRate = MV_SPEEDS[mvSpeedIdx];
  $('#mv-speed-btn').textContent = MV_SPEEDS[mvSpeedIdx] + 'x';
});
/* 循环播放开关 */
$('#mv-loop-btn').addEventListener('click', () => {
  const v = $('#mv-video');
  v.loop = !v.loop;
  $('#mv-loop-btn').classList.toggle('on', v.loop);
  $('#mv-loop-btn').setAttribute('aria-pressed', String(v.loop));
});
/* 截图：canvas 截当前帧下载 PNG；跨域污染时明确提示 */
$('#mv-shot-btn').addEventListener('click', () => {
  const v = $('#mv-video');
  if (!v.videoWidth) { toast('MV 画面未就绪'); return; }
  try {
    const c = document.createElement('canvas');
    c.width = v.videoWidth; c.height = v.videoHeight;
    c.getContext('2d').drawImage(v, 0, 0);
    c.toBlob(b => {
      if (!b) { toast('截图失败'); return; }
      const a = document.createElement('a');
      a.href = URL.createObjectURL(b);
      a.download = 'mv-' + Date.now() + '.png';
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 5000);
      toast('截图已保存');
    }, 'image/png');
  } catch (e) {
    toast('截图失败：视频源跨域限制');
  }
});
/* 画中画：支持才显示按钮 */
if (document.pictureInPictureEnabled && !$('#mv-video').disablePictureInPicture) {
  $('#mv-pip-btn').hidden = false;
  $('#mv-pip-btn').addEventListener('click', async () => {
    const v = $('#mv-video');
    try {
      if (document.pictureInPictureElement) await document.exitPictureInPicture();
      else await v.requestPictureInPicture();
    } catch (e) { toast('画中画不可用'); }
  });
}
/* 投屏：Remote Playback API 可用才显示 */
if ('remote' in HTMLMediaElement.prototype) {
  const v = $('#mv-video');
  const castBtn = $('#mv-cast-btn');
  if (v.remote && typeof v.remote.watchAvailability === 'function') {
    v.remote.watchAvailability(avail => { castBtn.hidden = !avail; }).catch(() => { castBtn.hidden = true; });
  } else if (v.remote) {
    castBtn.hidden = false;
  }
  castBtn.addEventListener('click', () => {
    v.remote.prompt().catch(() => toast('投屏不可用或已取消'));
  });
}

/* ---------- 歌词（LRC 同步滚动） ---------- */
let lyricLines = [];
let lyricSongKey = '';
let lastLyricIdx = -1;
async function loadLyrics(song) {
  const key = songKey(song);
  if (key === lyricSongKey && lyricLines.length) { lastLyricIdx = lyricIndexAt(audio.currentTime); renderLyrics(lastLyricIdx); return; }
  if (key === lyricSongKey && loadLyrics.loadingKey === key) return;
  lyricSongKey = key;
  loadLyrics.loadingKey = key;
  const mySeq = ++seq.lyrics;
  lyricLines = [];
  lastLyricIdx = -1;
  const box = $('#lyrics-body');
  if (box) box.innerHTML = '<p class="lyric-line dim">歌词加载中…</p>';
  try {
    const d = await api('/api/lyrics?source=' + encodeURIComponent(song.source)
      + '&id=' + encodeURIComponent(song.ref_id || song.id || '')
      + '&name=' + encodeURIComponent(song.title || '')
      + '&singer=' + encodeURIComponent(song.artist || ''));
    if (mySeq !== seq.lyrics || key !== lyricSongKey) return;
    lyricLines = parseLRC(d.lrc || '');
    lastLyricIdx = lyricIndexAt(audio.currentTime || 0); // 加载后按当前进度渲染
    renderLyrics(lastLyricIdx);
  } catch (e) {
    if (mySeq !== seq.lyrics || key !== lyricSongKey) return; // 旧请求失败不覆盖新歌
    lyricLines = [];
    if (box) box.innerHTML = '<p class="lyric-line dim">暂无歌词</p>';
  } finally {
    if (loadLyrics.loadingKey === key) loadLyrics.loadingKey = '';
  }
}
/* LRC：多时间戳一行、[offset:ms]、同时间多行保持顺序 */
function parseLRC(lrc) {
  const out = [];
  let offsetMs = 0;
  const offsetMatch = String(lrc || '').match(/\[offset:\s*([+-]?\d+)\s*\]/i);
  if (offsetMatch) offsetMs = parseInt(offsetMatch[1], 10) || 0;
  let order = 0;
  String(lrc || '').split('\n').forEach(line => {
    const tagRe = /\[(\d+):(\d{1,2})(?:[.:](\d{1,3}))?\]/g;
    const times = [];
    let m, lastEnd = 0;
    while ((m = tagRe.exec(line)) !== null) {
      if (m.index !== lastEnd && times.length) break; // 只认行首连续时间戳
      const frac = m[3] ? parseInt(m[3].padEnd(3, '0'), 10) / 1000 : 0;
      times.push(parseInt(m[1], 10) * 60 + parseInt(m[2], 10) + frac);
      lastEnd = tagRe.lastIndex;
    }
    if (!times.length) return;
    const text = line.slice(lastEnd).trim();
    if (!text) return;
    times.forEach(t => {
      out.push({ t: Math.max(0, t - offsetMs / 1000), text, order: order++ });
    });
  });
  return out.sort((x, y) => (x.t - y.t) || (x.order - y.order));
}
function lyricIndexAt(t) {
  let idx = -1;
  for (let i = 0; i < lyricLines.length; i++) {
    if (lyricLines[i].t <= t) idx = i; else break;
  }
  return idx;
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
function updateLyricByTime() {
  if (!lyricLines.length) return;
  const cur = state.queue[state.index];
  if (!cur || lyricSongKey !== songKey(cur)) return;
  const idx = lyricIndexAt(audio.currentTime);
  if (idx !== lastLyricIdx) { lastLyricIdx = idx; renderLyrics(idx); }
}

/* 底部播放栏 / now 页收藏 */
function syncPlayerFav() {
  const song = state.queue[state.index];
  const on = !!(song && isFav(song));
  const btn = document.querySelector('#player-fav');
  if (btn) { btn.textContent = on ? '♥' : '♡'; btn.style.color = on ? '#fa2d48' : ''; }
  const nowBtn = document.querySelector('#now-fav-btn');
  if (nowBtn) { nowBtn.textContent = on ? '♥' : '♡'; nowBtn.style.color = on ? '#fa2d48' : ''; }
}
document.querySelector('#player-fav').addEventListener('click', async e => {
  e.stopPropagation();
  const song = state.queue[state.index];
  if (!song) { toast('未在播放'); return; }
  await toggleFav(song, e.currentTarget);
  syncPlayerFav();
});

/* 刷新恢复上次搜索（在线歌不恢复直链） */
function restoreSearch() {
  if (!prefs.search_history) return;
  try {
    const saved = JSON.parse(localStorage.getItem('musichub-search') || 'null');
    if (saved && saved.q && Array.isArray(saved.results) && saved.results.length) {
      $('#search-input').value = saved.q; const top = $('#topbar-search-input'); if (top) top.value = saved.q;
      searchSongs = saved.results.map(s => norm(s, s.source)); searchSource = 'netease';
      renderSearchSourceTabs(); renderSearchResults();
    }
  } catch (e) { /* 忽略 */ }
}

/* ---------- 发现分类 ---------- */
const CATEGORIES = ['经典老歌','80年代','90年代','00年代','粤语','国语','英文','日语','韩语','民谣','摇滚','说唱','电子','古风','轻音乐','儿歌','戏曲','爵士','流行','情歌','治愈','影视原声','DJ舞曲','广场舞'];
function renderCategories() { loadCategories(); }

/* ============================================================
   多用户：账号 / 个人设置（游客本机、登录同步）/ 管理员后台
   ============================================================ */
let currentUser = null, registrationOpen = true, firstUser = false;
let authMode = 'login';
function isAdmin() { return !!currentUser && currentUser.role === 'admin' && !currentUser.disabled; }
function requireLogin(hint) {
  if (currentUser) return true;
  openAuth('login', hint || '登录后继续');
  return false;
}
function displayName(u) { return (u && (u.nickname || (u.email || u.username || '').split('@')[0])) || '游客'; }

/* ---------- 个人偏好：游客只存本机，登录后与 /api/me/settings 同步 ---------- */
const PREFS_KEY = 'musichub-prefs-v1';
const PREF_DEFAULTS = {
  theme: 'system', language: 'zh', volume: 0.8, mode: 'sequential',
  sleep_minutes: 0, lyric_size: 17, cover_anim: true,
  search_history: true, category_pref: '',
  quality: 'high', eq_preset: 'flat', eq_bands: [0, 0, 0, 0, 0],
};
let prefs = Object.assign({}, PREF_DEFAULTS);
try { prefs = Object.assign({}, PREF_DEFAULTS, JSON.parse(localStorage.getItem(PREFS_KEY) || '{}')); } catch (e) { /* 忽略 */ }
let prefsSyncTimer = null, sleepTimer = null, sleepDeadline = 0, appliedSleepMinutes = -1;
function savePrefs(patch) {
  prefs = Object.assign({}, prefs, patch || {});
  try { localStorage.setItem(PREFS_KEY, JSON.stringify(prefs)); } catch (e) { /* 忽略 */ }
  applyPrefs();
  if (currentUser) {
    clearTimeout(prefsSyncTimer);
    prefsSyncTimer = setTimeout(() => {
      api('/api/me/settings', { method: 'PUT', body: JSON.stringify({ settings: prefs }), silent401: true }).catch(() => {});
    }, 500);
  }
}
async function loadUserPrefs() {
  if (!currentUser) return;
  try {
    const d = await api('/api/me/settings', { silent401: true });
    const remote = (d && d.settings) || {};
    if (remote && Object.keys(remote).length) {
      prefs = Object.assign({}, PREF_DEFAULTS, prefs, remote);
      try { localStorage.setItem(PREFS_KEY, JSON.stringify(prefs)); } catch (e) { /* 忽略 */ }
    } else {
      // 云端还没有设置：把本机设置同步上去
      api('/api/me/settings', { method: 'PUT', body: JSON.stringify({ settings: prefs }), silent401: true }).catch(() => {});
    }
  } catch (e) { /* 同步失败不影响使用本机设置 */ }
  applyPrefs(); syncPrefControls();
}
function applyTheme() {
  const t = prefs.theme === 'system'
    ? (window.matchMedia && matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light')
    : prefs.theme;
  document.documentElement.dataset.theme = t;
}
if (window.matchMedia) {
  const mq = matchMedia('(prefers-color-scheme: dark)');
  if (mq.addEventListener) mq.addEventListener('change', () => { if (prefs.theme === 'system') applyTheme(); });
}
function applySleepTimer() {
  const mins = Number(prefs.sleep_minutes) || 0;
  if (mins === appliedSleepMinutes && (mins === 0 || sleepTimer)) return; // 其它设置保存不重置倒计时
  appliedSleepMinutes = mins;
  clearTimeout(sleepTimer); sleepTimer = null; sleepDeadline = 0;
  if (mins > 0) {
    sleepDeadline = Date.now() + mins * 60000;
    sleepTimer = setTimeout(() => {
      audio.pause(); toast('定时关闭：已停止播放');
      prefs.sleep_minutes = 0; appliedSleepMinutes = 0; sleepTimer = null; syncPrefControls();
      try { localStorage.setItem(PREFS_KEY, JSON.stringify(prefs)); } catch (e) { /* 忽略 */ }
    }, mins * 60000);
  }
}
function applyPrefs() {
  applyTheme();
  document.documentElement.style.setProperty('--lyric-size', (Number(prefs.lyric_size) || 17) + 'px');
  document.body.classList.toggle('cover-anim', !!prefs.cover_anim);
  if (MODE_LABEL[prefs.mode] && state.mode !== prefs.mode) { state.mode = prefs.mode; updateModeUI(); }
  const vol = Math.min(1, Math.max(0, Number(prefs.volume)));
  if (isFinite(vol) && Math.abs(audio.volume - vol) > 0.001) {
    audio.volume = vol;
    const v = $('#volume'); if (v) v.value = Math.round(vol * 100);
  }
  applySleepTimer();
  applyLanguage();
  renderSearchHistory();
}
function syncPrefControls() {
  const set = (sel, val) => { const el = $(sel); if (el) el.value = val; };
  set('#pref-theme', prefs.theme);
  set('#pref-language', prefs.language);
  set('#pref-volume', Math.round((Number(prefs.volume) || 0) * 100));
  set('#pref-mode', prefs.mode);
  set('#pref-sleep', String(Number(prefs.sleep_minutes) || 0));
  set('#pref-lyric-size', Number(prefs.lyric_size) || 17);
  const ca = $('#pref-cover-anim'); if (ca) ca.checked = !!prefs.cover_anim;
  const sh = $('#pref-search-history'); if (sh) sh.checked = !!prefs.search_history;
  const cp = $('#pref-category'); if (cp && prefs.category_pref) cp.value = prefs.category_pref;
  set('#pref-quality', prefs.quality || 'high');
  set('#pref-eq-preset', prefs.eq_preset || 'flat');
  syncEQSliders();
  const scope = $('#prefs-scope');
  if (scope) scope.textContent = currentUser ? '（已同步到账号）' : '（游客设置，只存本机）';
}
function bindPrefControls() {
  const on = (sel, ev, fn) => { const el = $(sel); if (el) el.addEventListener(ev, fn); };
  on('#pref-theme', 'change', e => savePrefs({ theme: e.target.value }));
  on('#pref-language', 'change', e => savePrefs({ language: e.target.value }));
  on('#pref-volume', 'input', e => { audio.volume = e.target.value / 100; const v = $('#volume'); if (v) v.value = e.target.value; savePrefs({ volume: audio.volume }); });
  on('#pref-mode', 'change', e => { state.mode = e.target.value; updateModeUI(); persist(); savePrefs({ mode: state.mode }); });
  on('#pref-sleep', 'change', e => { savePrefs({ sleep_minutes: Number(e.target.value) || 0 }); toast(Number(e.target.value) ? '将在 ' + e.target.value + ' 分钟后停止播放' : '定时关闭已取消'); });
  on('#pref-lyric-size', 'input', e => savePrefs({ lyric_size: Number(e.target.value) || 17 }));
  on('#pref-cover-anim', 'change', e => savePrefs({ cover_anim: e.target.checked }));
  on('#pref-search-history', 'change', e => {
    savePrefs({ search_history: e.target.checked });
    if (!e.target.checked) clearSearchHistory(false);
  });
  on('#pref-history-clear', 'click', () => clearSearchHistory(true));
  on('#pref-quality', 'change', e => {
    savePrefs({ quality: e.target.value });
    state.queue.forEach(sg => { if (isOnline(sg)) sg.stream = ''; });
    const cur = state.queue[state.index];
    if (cur && isOnline(cur) && !audio.paused) {
      pendingSeek = { key: songKey(cur), time: audio.currentTime || 0 };
      playCurrent(true, { forceReload: true });
    }
    toast('音质：' + e.target.selectedOptions[0].textContent + '（源不支持时自动降档）');
  });
  on('#pref-eq-preset', 'change', e => {
    const preset = e.target.value;
    if (EQ_PRESETS[preset]) savePrefs({ eq_preset: preset, eq_bands: EQ_PRESETS[preset].slice() });
    else savePrefs({ eq_preset: 'custom' });
    applyEQ(true);
  });
  $$('.eq-slider').forEach(sl => sl.addEventListener('input', () => {
    const bands = eqBands();
    bands[Number(sl.dataset.band)] = Number(sl.value) || 0;
    savePrefs({ eq_preset: 'custom', eq_bands: bands });
    const sel = $('#pref-eq-preset'); if (sel) sel.value = 'custom';
    applyEQ(true);
  }));
  on('#pref-category', 'change', e => {
    savePrefs({ category_pref: e.target.value });
    if (e.target.value) toast('分类偏好：' + e.target.value + '（发现页分类将优先展开）');
    state.loaded.categories = false;
    if (state.view === 'discover') loadCategories(true);
  });
}

/* ---------- 语言：主要导航/标题中英切换 ---------- */
const I18N = {
  zh: { discover:'发现', search:'搜索', library:'曲库', playlists:'歌单', mine:'我的', admin:'管理员后台', nowPlaying:'现在播放', lyrics:'歌词', queue:'播放队列', searchHint:'搜索歌曲、歌手、歌单', recommend:'推荐', rank:'排行', artists:'歌手', categories:'分类', newRelease:'新歌首发', heroTitle:'新歌推荐', heroSub:'本周必听 · 热门新歌', charts:'排行榜', newSongs:'新歌', refresh:'刷新', hotArtists:'热门歌手', artistsNote:'按当前热门歌曲中出现的歌手聚合，点歌手搜索其歌曲。', cancel:'取消', searchHistory:'搜索历史', clear:'清除', songs:'歌曲', libraryGuest:'登录后查看本地与云端歌曲', login:'登录', register:'注册', localSongs:'本地歌曲', cloudSongs:'云端歌曲', playlistsGuest:'登录后创建自己的歌单、收藏歌曲', newPlaylist:'新建歌单', backToPlaylists:'返回歌单列表', accountSettings:'账号设置', nickname:'昵称', save:'保存', currentPassword:'当前密码', newPassword:'新密码', changePassword:'修改密码', playbackSettings:'播放设置', theme:'主题', language:'语言', volume:'音量', playMode:'播放模式', sleepTimer:'定时关闭', lyricSize:'歌词字号', coverAnim:'封面动画', searchHistoryToggle:'记录搜索历史', clearHistory:'清除历史', categoryPref:'分类偏好', adminSettings:'后台设置（管理员）', adminHint:'音源、云盘、音乐目录只在后台配置，前台不显示云端文件夹', logout:'退出登录', registration:'注册开关', registrationOpen:'开放新用户注册', scanLibrary:'扫描音乐库', userManagement:'用户管理', serverSettings:'服务器设置', email:'邮箱', password:'密码', close:'关闭', myPlaylists:'我的歌单', settings:'设置', help:'帮助与反馈', weeklyPick:'本周精选', play:'播放', favorite:'收藏', playAll:'播放全部', heroTitle2:'新歌推荐' },
  en: { discover:'Discover', search:'Search', library:'Library', playlists:'Playlists', mine:'Me', admin:'Admin', nowPlaying:'Now Playing', lyrics:'Lyrics', queue:'Queue', searchHint:'Search songs, artists, playlists', recommend:'For You', rank:'Charts', artists:'Artists', categories:'Categories', newRelease:'New Release', heroTitle:'New Songs', heroSub:'Must-hear this week', charts:'Charts', newSongs:'New', refresh:'Refresh', hotArtists:'Hot Artists', artistsNote:'Grouped from current hot songs. Tap an artist to search.', cancel:'Cancel', searchHistory:'Search history', clear:'Clear', songs:'Songs', libraryGuest:'Log in to see local & cloud songs', login:'Log in', register:'Sign up', localSongs:'Local', cloudSongs:'Cloud', playlistsGuest:'Log in to create playlists and favorites', newPlaylist:'New playlist', backToPlaylists:'Back to playlists', accountSettings:'Account', nickname:'Nickname', save:'Save', currentPassword:'Current password', newPassword:'New password', changePassword:'Change password', playbackSettings:'Playback', theme:'Theme', language:'Language', volume:'Volume', playMode:'Play mode', sleepTimer:'Sleep timer', lyricSize:'Lyric size', coverAnim:'Cover animation', searchHistoryToggle:'Save search history', clearHistory:'Clear history', categoryPref:'Category preference', adminSettings:'Admin settings', adminHint:'Sources & cloud are configured in admin only', logout:'Log out', registration:'Registration', registrationOpen:'Allow new sign-ups', scanLibrary:'Scan library', userManagement:'Users', serverSettings:'Server settings', email:'Email', password:'Password', close:'Close', myPlaylists:'My Playlists', settings:'Settings', help:'Help & feedback', weeklyPick:'Weekly Pick', play:'Play', favorite:'Favorite', playAll:'Play all', heroTitle2:'New Songs' },
};
function applyLanguage() {
  const dict = I18N[prefs.language] || I18N.zh;
  document.documentElement.lang = prefs.language === 'en' ? 'en' : 'zh-CN';
  $$('[data-i18n]').forEach(el => { const k = el.dataset.i18n; if (dict[k]) el.textContent = dict[k]; });
  const si = $('#search-input'); if (si) si.placeholder = dict.searchHint;
  const ti = $('#topbar-search-input'); if (ti) ti.placeholder = dict.searchHint;
  const av = $('#discover-avatar');
  if (av && !currentUser) av.textContent = dict.login;
}

/* ---------- 搜索历史（本机） ---------- */
const SEARCH_HISTORY_KEY = 'musichub-search-history-v1';
function getSearchHistory() {
  try { const a = JSON.parse(localStorage.getItem(SEARCH_HISTORY_KEY) || '[]'); return Array.isArray(a) ? a : []; }
  catch (e) { return []; }
}
function addSearchHistory(q) {
  if (!prefs.search_history || !q) return;
  const list = [q].concat(getSearchHistory().filter(x => x !== q)).slice(0, 12);
  try { localStorage.setItem(SEARCH_HISTORY_KEY, JSON.stringify(list)); } catch (e) { /* 忽略 */ }
  renderSearchHistory();
}
function clearSearchHistory(notify) {
  try { localStorage.removeItem(SEARCH_HISTORY_KEY); localStorage.removeItem('musichub-search'); } catch (e) { /* 忽略 */ }
  renderSearchHistory();
  if (notify) toast('搜索历史已清除');
}
function renderSearchHistory() {
  const wrap = $('#search-history-wrap'), box = $('#search-history');
  if (!wrap || !box) return;
  const list = prefs.search_history ? getSearchHistory() : [];
  wrap.hidden = !list.length;
  box.innerHTML = '';
  list.forEach(q => {
    const b = document.createElement('button');
    b.className = 'category-chip'; b.textContent = q;
    b.addEventListener('click', () => { $('#search-input').value = q; const top = $('#topbar-search-input'); if (top) top.value = q; doSearch(q, searchType); });
    box.appendChild(b);
  });
}
$('#search-history-clear').addEventListener('click', () => clearSearchHistory(true));

/* ---------- 下载记录（本机真实记录） ---------- */
const DOWNLOADS_KEY = 'musichub-downloads-v1';
function getDownloads() {
  try { const a = JSON.parse(localStorage.getItem(DOWNLOADS_KEY) || '[]'); return Array.isArray(a) ? a : []; }
  catch (e) { return []; }
}
function recordDownload(song, filename) {
  const list = [{ title: song.title, artist: song.artist, source: song.source, filename: filename || '', time: Date.now() }]
    .concat(getDownloads()).slice(0, 100);
  try { localStorage.setItem(DOWNLOADS_KEY, JSON.stringify(list)); } catch (e) { /* 忽略 */ }
}

/* ---------- 播放历史（登录同步） ---------- */
let lastHistoryKey = '';
function recordHistory(song) {
  if (!currentUser || !song) return;
  const key = songKey(song);
  if (key === lastHistoryKey) return;
  lastHistoryKey = key;
  api('/api/me/history', {
    method: 'POST', silent401: true,
    body: JSON.stringify({
      title: song.title, artist: song.artist, album: song.album || '', source: song.source,
      cover: safeUrl(song.cover), stream: isOnline(song) ? '' : safeUrl(song.stream),
      ref_id: String(song.ref_id || song.id || ''), mvid: song.mvid || '', duration: Number(song.duration) || 0,
    }),
  }).catch(() => { lastHistoryKey = ''; });
}

/* ---------- 登录 / 注册 ---------- */
function openAuth(mode, hint) {
  authMode = mode === 'register' ? 'register' : 'login';
  if (authMode === 'register' && !registrationOpen && !firstUser) authMode = 'login';
  $('#auth-mask').hidden = false;
  $('#auth-hint').textContent = hint || (firstUser ? '首个注册用户将成为管理员' : '');
  $('#auth-error').hidden = true;
  syncAuthTabs();
  setTimeout(() => { const u = $('#auth-email'); if (u) u.focus(); }, 50);
}
function closeAuth() { $('#auth-mask').hidden = true; }
function syncAuthTabs() {
  $$('[data-auth-tab]').forEach(b => {
    b.classList.toggle('active', b.dataset.authTab === authMode);
    if (b.dataset.authTab === 'register') b.disabled = !registrationOpen && !firstUser;
  });
  $('#auth-nickname-row').hidden = authMode !== 'register';
  $('#auth-submit').textContent = authMode === 'register'
    ? (firstUser ? '注册并成为管理员' : '注册') : '登录';
  $('#auth-password').autocomplete = authMode === 'register' ? 'new-password' : 'current-password';
  if (!registrationOpen && !firstUser && authMode === 'login') {
    $('#auth-hint').textContent = $('#auth-hint').textContent || '注册已关闭，请登录已有账号';
  }
}
$$('[data-auth-tab]').forEach(b => b.addEventListener('click', () => {
  if (b.disabled) { toast('注册已关闭'); return; }
  authMode = b.dataset.authTab; syncAuthTabs();
}));
$('#auth-close').addEventListener('click', closeAuth);
$('#auth-mask').addEventListener('click', e => { if (e.target === e.currentTarget) closeAuth(); });
$('#auth-form').addEventListener('submit', async e => {
  e.preventDefault();
  const email = $('#auth-email').value.trim().toLowerCase();
  const password = $('#auth-password').value;
  const nickname = $('#auth-nickname').value.trim();
  const btn = $('#auth-submit'), err = $('#auth-error');
  if (!email || !password) return;
  btn.disabled = true; err.hidden = true;
  try {
    const path = authMode === 'register' ? '/api/auth/register' : '/api/auth/login';
    const body = authMode === 'register' ? { email, password, nickname } : { email, password };
    const d = await api(path, { method: 'POST', body: JSON.stringify(body), silent401: true });
    if (d && d.user) currentUser = d.user;
    else await loadAuth();
    closeAuth();
    $('#auth-password').value = '';
    toast('欢迎，' + displayName(currentUser));
    await afterAuthChange();
  } catch (ex) {
    err.textContent = errText(ex); err.hidden = false;
  }
  btn.disabled = false;
});
async function loadAuth() {
  try {
    const d = await api('/api/auth/me', { silent401: true });
    currentUser = d.user || null;
    registrationOpen = d.registration_open !== false;
    firstUser = !!d.first_user;
  } catch (e) {
    currentUser = null; // 后端未就绪时按游客浏览公开内容
  }
  renderAuthUI();
}
async function afterAuthChange() {
  renderAuthUI();
  state.loaded.library = false; state.loaded.playlists = false; state.loaded.admin = false;
  lastHistoryKey = '';
  if (currentUser) { await loadUserPrefs(); refreshFavKeys(); }
  else { favKeys.clear(); refreshAllFavButtons(); }
  renderPlaylistsView();
  if (state.view === 'mine') renderMine();
  if (state.view === 'library') loadLibrary(true);
  if (currentUser) loadPlaylists(); else renderSidebarPlaylists([]);
  if (state.view === 'admin' && !isAdmin()) switchView('mine');
}
function renderAuthUI() {
  document.body.classList.toggle('is-admin', isAdmin());
  document.body.classList.toggle('is-user', !!currentUser);
  $$('.admin-only').forEach(el => { el.hidden = !isAdmin(); });
  const av = $('#discover-avatar');
  if (av) {
    if (currentUser) av.innerHTML = '<span class="avatar-dot">' + esc(displayName(currentUser).slice(0, 1).toUpperCase()) + '</span><span class="avatar-name">' + esc(displayName(currentUser)) + '</span><span class="avatar-caret">▾</span>';
    else av.textContent = (I18N[prefs.language] || I18N.zh).login;
    av.classList.toggle('logged', !!currentUser);
    av.title = currentUser ? displayName(currentUser) : '登录';
  }
  const su = $('#sidebar-user');
  if (su) su.innerHTML = currentUser
    ? '<span class="avatar-dot">' + esc(displayName(currentUser).slice(0, 1).toUpperCase()) + '</span><span>' + esc(displayName(currentUser)) + (isAdmin() ? ' · 管理员' : '') + '</span>'
    : '<button class="text-btn" id="sidebar-login">登录 / 注册</button>';
  const sl = $('#sidebar-login');
  if (sl) sl.addEventListener('click', () => openAuth(firstUser ? 'register' : 'login'));
  syncPrefControls();
}
$('#discover-avatar').addEventListener('click', () => {
  if (currentUser) switchView('mine');
  else openAuth(firstUser ? 'register' : 'login');
});
$('#logout-btn').addEventListener('click', async () => {
  try { await api('/api/auth/logout', { method: 'POST', silent401: true }); } catch (e) { /* 忽略 */ }
  currentUser = null;
  toast('已退出登录');
  await afterAuthChange();
  switchView('mine');
});

/* ---------- 发现页签 / 快捷入口 ---------- */
function switchDiscoverTab(tab) {
  $$('.dtab').forEach(b => b.classList.toggle('active', b.dataset.dtab === tab));
  $$('.dpanel').forEach(p => p.classList.toggle('active', p.id === 'dpanel-' + tab));
  if (tab === 'categories') loadCategories();
  if (tab === 'artists') renderArtists();
}
$$('.dtab').forEach(b => b.addEventListener('click', () => switchDiscoverTab(b.dataset.dtab)));
/* 顶部搜索框取代搜索导航：聚焦进搜索页，输入接续到搜索页输入框 */
function enterSearch() {
  const top = $('#topbar-search-input'), input = $('#search-input');
  if (top && input) input.value = top.value;
  switchView('search');
  setTimeout(() => { input.focus(); const n = input.value.length; try { input.setSelectionRange(n, n); } catch (e) { /* 忽略 */ } }, 50);
}
$('#topbar-search-input').addEventListener('focus', enterSearch);
$('#discover-search-entry').addEventListener('submit', e => {
  e.preventDefault();
  enterSearch();
  const q = $('#topbar-search-input').value.trim();
  if (q) doSearch(q, searchType);
});
document.addEventListener('keydown', e => {
  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); enterSearch(); }
});
$('#hero-banner').addEventListener('click', () => gotoChart('new'));
$('#hero-play').addEventListener('click', e => {
  e.stopPropagation();
  if (heroSong) playFromList(discoverSongsCache.length ? discoverSongsCache : [heroSong], Math.max(0, discoverSongsCache.indexOf(heroSong)));
  else gotoChart('new');
});
$('#hero-fav').addEventListener('click', e => {
  e.stopPropagation();
  if (heroSong) { toggleFav(heroSong, e.currentTarget); setTimeout(() => renderHero(heroSong), 350); }
});
$('#play-all-btn').addEventListener('click', () => {
  if (!discoverSongsCache.length) { toast('热门歌曲加载中…'); loadDiscover('hot'); return; }
  playFromList(discoverSongsCache, 0);
});
$('#sidebar-pl-add').addEventListener('click', () => {
  if (!requireLogin('登录后创建歌单')) return;
  switchView('playlists');
  setTimeout(() => { const i = $('#playlist-name-input'); if (i) i.focus(); }, 60);
});
$('#sidebar-settings').addEventListener('click', () => switchView('mine'));
$('#sidebar-help').addEventListener('click', () => toast('MusicHub · 聚合播放，有问题在「我的」里查看账号与播放设置'));

/* ---------- 歌手：由热门歌曲聚合（真实计数） ---------- */
function renderArtists() {
  const grid = $('#artist-grid');
  if (!grid) return;
  if (!hotSongsCache.length) { grid.innerHTML = '<div class="empty">热门歌曲加载后显示歌手</div>'; return; }
  const counts = new Map();
  hotSongsCache.forEach(x => {
    const name = (x.artist || '').split(/[/、&]/)[0].trim();
    if (!name || name === '未知歌手') return;
    const cur = counts.get(name) || { name, count: 0, cover: x.cover };
    cur.count++; if (!cur.cover && x.cover) cur.cover = x.cover;
    counts.set(name, cur);
  });
  const artists = Array.from(counts.values()).sort((a, b) => b.count - a.count);
  grid.innerHTML = artists.length ? '' : '<div class="empty">暂无歌手数据</div>';
  artists.forEach(a => {
    const card = document.createElement('button');
    card.className = 'artist-card';
    card.innerHTML = coverHTML({ cover: a.cover }, 'artist-cover')
      + '<span class="artist-name">' + esc(a.name) + '</span>'
      + '<span class="artist-meta">热门歌曲中 ' + a.count + ' 首</span>';
    card.addEventListener('click', () => {
      switchView('search');
      $('#search-input').value = a.name; const top = $('#topbar-search-input'); if (top) top.value = a.name;
      doSearch(a.name, 'song');
    });
    grid.appendChild(card);
  });
}

/* ---------- 分类：两级树展开/折叠 ---------- */
const FALLBACK_CATEGORIES = [
  { name: '语种', children: ['国语', '粤语', '英文', '日语', '韩语'] },
  { name: '风格', children: ['流行', '摇滚', '民谣', '电子', '说唱', '爵士', '古风', '轻音乐'] },
  { name: '年代', children: ['经典老歌', '80年代', '90年代', '00年代'] },
  { name: '情感', children: ['情歌', '治愈'] },
  { name: '场景', children: ['影视原声', 'DJ舞曲', '广场舞', '儿歌', '戏曲'] },
];
let categoryTreeCache = null;
function normalizeCategoryTree(raw) {
  const list = Array.isArray(raw) ? raw : (raw && (raw.categories || raw.items)) || [];
  return list.map(g => {
    if (typeof g === 'string') return { name: g, children: [] };
    const kids = g.children || g.sub || g.items || [];
    return {
      name: g.name || g.title || '',
      children: kids.map(c => (typeof c === 'string' ? c : (c.name || c.title || ''))).filter(Boolean),
    };
  }).filter(g => g.name);
}
async function loadCategories(force) {
  const tree = $('#category-tree');
  if (!tree) return;
  if (state.loaded.categories && categoryTreeCache && !force) { renderCategoryTree(categoryTreeCache); return; }
  const mySeq = ++seq.categories;
  tree.innerHTML = '<div class="empty">加载中…</div>';
  let groups = null;
  try {
    const d = await api('/api/discover/categories', { silent401: true });
    groups = normalizeCategoryTree(d);
    if (!groups.length) groups = null;
  } catch (e) { groups = null; }
  if (mySeq !== seq.categories) return;
  if (!groups) groups = FALLBACK_CATEGORIES;
  categoryTreeCache = groups;
  state.loaded.categories = true;
  renderCategoryTree(groups);
  syncCategoryPrefOptions(groups);
}
function syncCategoryPrefOptions(groups) {
  const sel = $('#pref-category');
  if (!sel) return;
  const names = [];
  (groups || []).forEach(g => (g.children.length ? g.children : [g.name]).forEach(n => { if (!names.includes(n)) names.push(n); }));
  const cur = prefs.category_pref || '';
  sel.innerHTML = '<option value="">无偏好</option>' + names.map(n => '<option value="' + esc(n) + '">' + esc(n) + '</option>').join('');
  sel.value = names.includes(cur) ? cur : '';
}
function renderCategoryTree(groups) {
  const tree = $('#category-tree');
  tree.innerHTML = '';
  const pref = prefs.category_pref || '';
  // 分类偏好所在组优先排前并默认展开
  const sorted = groups.slice().sort((a, b) => {
    const ah = a.children.includes(pref) || a.name === pref ? 0 : 1;
    const bh = b.children.includes(pref) || b.name === pref ? 0 : 1;
    return ah - bh;
  });
  sorted.forEach((g, gi) => {
    const wrap = document.createElement('div');
    wrap.className = 'cat-group';
    const hasPref = g.children.includes(pref) || g.name === pref;
    const open = hasPref || gi === 0;
    wrap.innerHTML = '<button class="cat-head" aria-expanded="' + open + '"><span>' + esc(g.name) + '</span><span class="cat-arrow">' + (open ? '⌃' : '›') + '</span></button>'
      + '<div class="cat-children"' + (open ? '' : ' hidden') + '></div>';
    const kids = $('.cat-children', wrap);
    const names = g.children.length ? g.children : [g.name];
    names.slice().sort((a, b) => (a === pref ? -1 : b === pref ? 1 : 0)).forEach(name => {
      const chip = document.createElement('button');
      chip.className = 'category-chip' + (name === pref ? ' active' : '');
      chip.textContent = name;
      chip.addEventListener('click', () => {
        $$('.category-chip', tree).forEach(c => c.classList.toggle('active', c === chip));
        loadCategorySongs(name);
      });
      kids.appendChild(chip);
    });
    $('.cat-head', wrap).addEventListener('click', e => {
      const btn = e.currentTarget;
      const nowOpen = kids.hidden;
      kids.hidden = !nowOpen;
      btn.setAttribute('aria-expanded', String(nowOpen));
      $('.cat-arrow', btn).textContent = nowOpen ? '⌃' : '›';
    });
    tree.appendChild(wrap);
  });
  if (pref && !$('#category-title').textContent) loadCategorySongs(pref);
}
async function loadCategorySongs(name) {
  const head = $('#category-detail-head'), list = $('#category-songs');
  head.hidden = false; list.hidden = false;
  $('#category-title').textContent = name;
  $('#category-count').textContent = '';
  const mySeq = ++seq.categorySongs;
  list.innerHTML = '<div class="empty">加载中…</div>';
  try {
    let results;
    try {
      const d = await api('/api/discover/category?name=' + encodeURIComponent(name), { silent401: true });
      results = d.results || d.songs || d.items || [];
    } catch (e) {
      const d = await api('/api/search?q=' + encodeURIComponent(name) + '&type=song', { timeout: 60000, silent401: true });
      results = d.results || [];
    }
    if (mySeq !== seq.categorySongs) return;
    const songs = results.map(x => norm(x, x.source || 'netease'));
    $('#category-count').textContent = songs.length ? '共 ' + songs.length + ' 首' : '';
    renderSongs(list, songs, { empty: '该分类暂无歌曲' });
  } catch (e) {
    if (mySeq !== seq.categorySongs) return;
    list.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>';
  }
}

/* ---------- 歌单页：游客登录提示，登录看我的歌单 ---------- */
function renderPlaylistsView() {
  $('#playlists-guest').hidden = !!currentUser;
  $('#playlists-mine').hidden = !currentUser;
}
$('#playlists-login-btn').addEventListener('click', () => openAuth('login', '登录后创建自己的歌单'));

/* ---------- 我的 ---------- */
async function renderMine() {
  const head = $('#mine-head'), stats = $('#mine-stats');
  $('#account-card').hidden = !currentUser;
  $('#logout-btn').hidden = !currentUser;
  $('#mine-admin-entry').hidden = !isAdmin();
  syncPrefControls();
  renderOfflineList();
  loadShares();
  if (!currentUser) {
    head.innerHTML = '<div class="mine-avatar">♪</div><div class="mine-id"><div class="mine-name">游客</div>'
      + '<div class="mine-sub">登录后同步收藏、歌单、历史与设置</div>'
      + '<div class="mine-auth-btns"><button class="primary-btn" id="mine-login">登录</button>'
      + '<button class="ghost-btn" id="mine-register"' + ((!registrationOpen && !firstUser) ? ' disabled' : '') + '>注册</button></div></div>';
    $('#mine-login').addEventListener('click', () => openAuth('login'));
    const reg = $('#mine-register');
    if (reg) reg.addEventListener('click', () => openAuth('register'));
  } else {
    head.innerHTML = '<div class="mine-avatar">' + esc(displayName(currentUser).slice(0, 1).toUpperCase()) + '</div>'
      + '<div class="mine-id"><div class="mine-name">' + esc(displayName(currentUser)) + '</div>'
      + '<div class="mine-sub">' + esc(currentUser.email || currentUser.username || '') + (isAdmin() ? ' <span class="role-badge">管理员</span>' : '') + '</div>'
      + '<div class="mine-sub">● 已登录</div></div>';
    $('#profile-nickname').value = currentUser.nickname || '';
  }
  const dlCount = getDownloads().length;
  stats.innerHTML = [
    ['♥', '我的收藏', 'fav', 'stat-fav'],
    ['♫', '我的歌单', 'playlists', 'stat-playlists'],
    ['◷', '最近播放', 'history', 'stat-history'],
    ['⬇', '下载管理', 'downloads', 'stat-downloads'],
  ].map(([ico, label, key, id]) =>
    '<button class="mine-stat" data-stat="' + key + '"><span class="mine-stat-ico">' + ico + '</span>'
    + '<span class="mine-stat-label">' + label + '</span><span class="mine-stat-count" id="' + id + '">'
    + (key === 'downloads' ? (dlCount ? '已下载 ' + dlCount + ' 首' : '暂无下载记录') : (currentUser ? '…' : '登录后查看')) + '</span></button>').join('');
  $$('.mine-stat', stats).forEach(b => b.addEventListener('click', () => openMineStat(b.dataset.stat)));
  if (!currentUser) return;
  const mySeq = ++seq.mine;
  const [fav, pls, hist] = await Promise.all([
    api('/api/favorites', { silent401: true }).catch(() => null),
    api('/api/playlists', { silent401: true }).catch(() => null),
    api('/api/me/history', { silent401: true }).catch(() => null),
  ]);
  if (mySeq !== seq.mine || state.view !== 'mine') return;
  const setCount = (id, text) => { const el = document.getElementById(id); if (el) el.textContent = text; };
  if (fav) setCount('stat-fav', (fav.items || []).length + ' 首');
  if (pls) setCount('stat-playlists', (pls.playlists || []).length + ' 个');
  if (hist) setCount('stat-history', historyItems(hist).length + ' 首');
}
function historyItems(d) {
  const items = (d && (d.items || d.history || d.results)) || [];
  return items.map(it => norm(it.song || it, (it.song || it).source));
}
function showMineDetail(title, canClear) {
  $('#mine-detail-card').hidden = false;
  $('#mine-detail-title').textContent = title;
  $('#mine-detail-clear').hidden = !canClear;
  $('#mine-detail-card').scrollIntoView({ behavior: 'smooth', block: 'start' });
  return $('#mine-detail-list');
}
async function openMineStat(key) {
  if (key === 'downloads') {
    const list = showMineDetail('下载管理', getDownloads().length > 0);
    const items = getDownloads();
    list.innerHTML = items.length ? '' : '<div class="empty">暂无下载记录，下载歌曲后显示在这里</div>';
    items.forEach(it => {
      const row = document.createElement('div');
      row.className = 'song-row';
      row.innerHTML = '<div class="song-cover"><span>⬇</span></div><div class="song-info"><div class="song-title">'
        + esc(it.title) + '</div><div class="song-sub"><span>' + esc(it.artist || '')
        + (it.time ? ' · ' + new Date(it.time).toLocaleString() : '') + '</span></div></div>';
      list.appendChild(row);
    });
    $('#mine-detail-clear').onclick = () => {
      try { localStorage.removeItem(DOWNLOADS_KEY); } catch (e) { /* 忽略 */ }
      openMineStat('downloads'); renderMine();
    };
    return;
  }
  if (!requireLogin('登录后查看')) return;
  if (key === 'fav') { switchView('playlists'); if (!state.loaded.playlists) await loadPlaylists(); openFavorites(); return; }
  if (key === 'playlists') { switchView('playlists'); return; }
  if (key === 'history') {
    const list = showMineDetail('最近播放', true);
    list.innerHTML = '<div class="empty">加载中…</div>';
    try {
      const d = await api('/api/me/history');
      const songs = historyItems(d);
      renderSongs(list, songs, { empty: '还没有播放记录' });
    } catch (e) { list.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>'; }
    $('#mine-detail-clear').onclick = async () => {
      try { await api('/api/me/history', { method: 'DELETE' }); toast('播放历史已清除'); openMineStat('history'); renderMine(); }
      catch (e) { toast(errText(e)); }
    };
  }
}
$('#mine-detail-close').addEventListener('click', () => { $('#mine-detail-card').hidden = true; });
$('#mine-admin-entry').addEventListener('click', () => switchView('admin'));
$('#profile-form').addEventListener('submit', async e => {
  e.preventDefault();
  if (!requireLogin()) return;
  try {
    const d = await api('/api/auth/profile', { method: 'PATCH', body: JSON.stringify({ nickname: $('#profile-nickname').value.trim() }) });
    if (d && d.user) currentUser = d.user;
    else if (currentUser) currentUser.nickname = $('#profile-nickname').value.trim();
    toast('昵称已保存');
    renderAuthUI(); renderMine();
  } catch (ex) { toast(errText(ex)); }
});
$('#password-form').addEventListener('submit', async e => {
  e.preventDefault();
  if (!requireLogin()) return;
  const cur = $('#password-current').value, next = $('#password-new').value;
  if (!cur || !next) { toast('请填写当前密码和新密码'); return; }
  try {
    await api('/api/auth/password', { method: 'POST', body: JSON.stringify({ current_password: cur, new_password: next }) });
    $('#password-current').value = ''; $('#password-new').value = '';
    toast('密码已修改');
  } catch (ex) { toast(errText(ex)); }
});

/* ---------- 管理员后台 ---------- */
async function loadAdmin() {
  if (!isAdmin()) return;
  if (!state.loaded.settings) loadSettings().catch(() => {});
  try {
    const d = await api('/api/admin/registration', { silent401: true });
    $('#admin-registration').checked = d.open !== false;
    registrationOpen = d.open !== false;
  } catch (e) { /* 忽略 */ }
  await loadAdminUsers();
}
$('#admin-registration').addEventListener('change', async e => {
  const open = e.target.checked;
  try {
    const d = await api('/api/admin/registration', { method: 'PUT', body: JSON.stringify({ open }) });
    registrationOpen = (d && d.open != null) ? !!d.open : open;
    e.target.checked = registrationOpen;
    toast(registrationOpen ? '已开放注册' : '已关闭注册');
  } catch (ex) { e.target.checked = !open; toast(errText(ex)); }
});
async function loadAdminUsers() {
  const box = $('#admin-users');
  const mySeq = ++seq.adminUsers;
  box.innerHTML = '<div class="empty">加载中…</div>';
  try {
    const d = await api('/api/admin/users');
    if (mySeq !== seq.adminUsers) return;
    const users = d.users || d.items || [];
    box.innerHTML = users.length ? '' : '<div class="empty">暂无用户</div>';
    users.forEach(u => {
      const row = document.createElement('div');
      row.className = 'admin-user-row';
      const isSelf = currentUser && String(u.id) === String(currentUser.id);
      row.innerHTML = '<span class="avatar-dot">' + esc(displayName(u).slice(0, 1).toUpperCase()) + '</span>'
        + '<span class="admin-user-info"><strong>' + esc(displayName(u)) + '</strong>'
        + '<small>' + esc(u.email || u.username || '') + (u.created_at ? ' · ' + esc(String(u.created_at).slice(0, 10)) : '') + (isSelf ? ' · 本人' : '') + '</small></span>'
        + '<select class="admin-role" ' + (isSelf ? 'disabled' : '') + '><option value="user">用户</option><option value="admin">管理员</option></select>'
        + '<label class="admin-disable"><input type="checkbox" class="admin-disabled" ' + (isSelf ? 'disabled' : '') + '> 禁用</label>';
      const roleSel = $('.admin-role', row), dis = $('.admin-disabled', row);
      roleSel.value = u.role === 'admin' ? 'admin' : 'user';
      dis.checked = !!u.disabled;
      const patch = async body => {
        try {
          await api('/api/admin/users/' + encodeURIComponent(u.id), { method: 'PATCH', body: JSON.stringify(body) });
          toast('已更新用户 ' + displayName(u));
        } catch (ex) { toast(errText(ex)); loadAdminUsers(); }
      };
      roleSel.addEventListener('change', () => patch({ role: roleSel.value }));
      dis.addEventListener('change', () => patch({ disabled: dis.checked }));
      box.appendChild(row);
    });
  } catch (e) {
    if (mySeq !== seq.adminUsers) return;
    box.innerHTML = '<div class="empty">' + esc(errText(e)) + '</div>';
  }
}


/* ============================================================
   音质 / 均衡器 / 离线缓存 / 歌单导入 / 分享
   ============================================================ */

/* ---------- 均衡器：WebAudio 5 段。跨域直链经 MediaElementSource 会静音，
   因此开启后在线歌一律走同源 /api/proxy（resolveStream 已处理），
   建图前若当前是跨域直链先切代理重载；建图失败回退直通并提示，绝不无声。 ---------- */
const EQ_PRESETS = {
  flat: [0, 0, 0, 0, 0],
  pop: [3, 2, 0, 2, 4],
  bass: [7, 5, 1, 0, 0],
  vocal: [-2, 0, 4, 4, 1],
  classical: [4, 2, 0, 2, 4],
};
const EQ_FREQS = [60, 230, 910, 3600, 14000];
let eqCtx = null, eqFilters = null, eqGraphReady = false, eqBuilding = false;
function eqBands() {
  const b = Array.isArray(prefs.eq_bands) ? prefs.eq_bands : [0, 0, 0, 0, 0];
  return EQ_FREQS.map((_, i) => Math.min(12, Math.max(-12, Number(b[i]) || 0)));
}
function eqActive() { return eqGraphReady || eqBands().some(v => v !== 0); }
function syncEQSliders() {
  const bands = eqBands();
  $$('.eq-slider').forEach(sl => {
    const v = bands[Number(sl.dataset.band)] || 0;
    sl.value = v;
    const em = sl.parentElement && sl.parentElement.querySelector('em');
    if (em) em.textContent = (v > 0 ? '+' : '') + v;
  });
}
function currentSrcIsSafeForEQ() {
  const src = audio.dataset.src || audio.getAttribute('src') || '';
  if (!src) return true;
  if (src.startsWith('blob:')) return true;
  try { return new URL(src, location.href).origin === location.origin; } catch (e) { return false; }
}
async function ensureEQGraph() {
  if (eqGraphReady) { if (eqCtx && eqCtx.state === 'suspended') eqCtx.resume().catch(() => {}); return true; }
  if (eqBuilding) return false;
  const AC = window.AudioContext || window.webkitAudioContext;
  if (!AC) { toast('当前浏览器不支持均衡器，已直通播放'); return false; }
  if (!currentSrcIsSafeForEQ()) {
    // 当前跨域直链：先切同源代理重载（保进度），再建图，避免静音
    const cur = state.queue[state.index];
    if (cur && isOnline(cur)) {
      pendingSeek = { key: songKey(cur), time: audio.currentTime || 0 };
      cur.stream = '';
      await playCurrent(!audio.paused, { forceReload: true });
    }
    if (!currentSrcIsSafeForEQ()) { toast('均衡器暂未启用：当前歌曲无法走代理，已直通播放'); return false; }
  }
  eqBuilding = true;
  try {
    eqCtx = new AC();
    const srcNode = eqCtx.createMediaElementSource(audio);
    eqFilters = EQ_FREQS.map((f, i) => {
      const flt = eqCtx.createBiquadFilter();
      flt.type = i === 0 ? 'lowshelf' : (i === EQ_FREQS.length - 1 ? 'highshelf' : 'peaking');
      flt.frequency.value = f; flt.Q.value = 1;
      return flt;
    });
    let node = srcNode;
    eqFilters.forEach(f => { node.connect(f); node = f; });
    node.connect(eqCtx.destination);
    eqGraphReady = true;
    if (eqCtx.state === 'suspended') await eqCtx.resume().catch(() => {});
    return true;
  } catch (e) {
    eqCtx = null; eqFilters = null; eqGraphReady = false;
    toast('均衡器启用失败，已直通播放');
    return false;
  } finally { eqBuilding = false; }
}
async function applyEQ(userGesture) {
  syncEQSliders();
  const bands = eqBands();
  if (!bands.some(v => v !== 0) && !eqGraphReady) return; // 原声且未建图：完全直通
  if (!userGesture && !eqGraphReady) return; // 无手势不建图（自动播放策略），用户调 EQ 时再建
  const ok = await ensureEQGraph();
  if (!ok || !eqFilters) return;
  bands.forEach((v, i) => { eqFilters[i].gain.value = v; });
}
audio.addEventListener('play', () => { if (eqGraphReady && eqCtx && eqCtx.state === 'suspended') eqCtx.resume().catch(() => {}); });

/* ---------- 离线缓存：收藏后自动缓存到 IndexedDB（存音频 blob 本身，直链过期不影响）；
   取消收藏同步删除。无单独缓存按钮，播放优先离线。 ---------- */
const offlineKeys = new Set();
const offlineBlobURLs = new Map();
let offlineDBPromise = null;
function offlineDB() {
  if (!offlineDBPromise) {
    offlineDBPromise = new Promise((resolve, reject) => {
      if (!window.indexedDB) { reject(new Error('当前浏览器不支持离线缓存')); return; }
      const req = indexedDB.open('musichub-offline', 1);
      req.onupgradeneeded = () => { req.result.createObjectStore('songs', { keyPath: 'key' }); };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error || new Error('离线缓存打开失败'));
    });
  }
  return offlineDBPromise;
}
function idbReq(req) {
  return new Promise((resolve, reject) => {
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error || new Error('离线缓存读写失败'));
  });
}
async function offlineStore(mode) {
  const db = await offlineDB();
  return db.transaction('songs', mode).objectStore('songs');
}
async function initOffline() {
  try {
    const store = await offlineStore('readonly');
    const keys = await idbReq(store.getAllKeys());
    offlineKeys.clear();
    (keys || []).forEach(k => offlineKeys.add(k));
  } catch (e) { /* 不支持时静默，播放走网络 */ }
  renderOfflineList();
}
async function offlineBlobURL(song) {
  const key = songKey(song);
  if (!offlineKeys.has(key)) return '';
  if (offlineBlobURLs.has(key)) return offlineBlobURLs.get(key);
  const store = await offlineStore('readonly');
  const rec = await idbReq(store.get(key));
  if (!rec || !rec.blob) { offlineKeys.delete(key); return ''; }
  const url = URL.createObjectURL(rec.blob);
  offlineBlobURLs.set(key, url);
  return url;
}
async function fetchSongBlob(song) {
  let url;
  if (isOnline(song)) url = '/api/download?' + songParams(song);
  else if (song.stream && safeUrl(song.stream)) url = song.stream;
  else throw new Error('该歌曲没有可缓存的地址');
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 180000);
  let res;
  try { res = await fetch(url, { signal: ctrl.signal }); }
  finally { clearTimeout(timer); }
  if (!res.ok) {
    let msg = '缓存失败 (' + res.status + ')';
    try { const d = await res.json(); if (d && d.error) msg = errText(d.error); } catch (e) { /* 非 JSON */ }
    throw new Error(msg);
  }
  const blob = await res.blob();
  if (!blob.size) throw new Error('缓存失败：音频为空');
  if (/json|html/.test(blob.type || '')) throw new Error('缓存失败：上游未返回音频');
  return blob;
}
const offlinePending = new Set();
/* 期望状态：收藏=true / 取消收藏=false。下载途中取消收藏只改期望，下载完不落盘；
   途中再收藏则照常落盘，避免收藏/取消竞态留下孤儿缓存或误删。 */
const offlineDesired = new Map();
async function deleteOfflineRecord(key) {
  const store = await offlineStore('readwrite');
  await idbReq(store.delete(key));
  offlineKeys.delete(key);
  if (offlineBlobURLs.has(key)) { URL.revokeObjectURL(offlineBlobURLs.get(key)); offlineBlobURLs.delete(key); }
}
/* 收藏成功后后台自动缓存：不阻塞、不抛错，失败如实提示但不影响收藏状态 */
async function cacheFavoriteOffline(song) {
  const key = songKey(song);
  offlineDesired.set(key, true);
  if (offlineKeys.has(key) || offlinePending.has(key)) return;
  offlinePending.add(key);
  try {
    toast('正在离线缓存「' + song.title + '」…');
    const blob = await fetchSongBlob(song);
    if (offlineDesired.get(key) !== true) return; // 已取消收藏：不落盘
    const store = await offlineStore('readwrite');
    await idbReq(store.put({ key, song: stableSong(song), blob, size: blob.size, time: Date.now() }));
    offlineKeys.add(key);
    if (offlineDesired.get(key) !== true) { await deleteOfflineRecord(key); return; } // 落盘瞬间取消收藏
    toast('已离线缓存「' + song.title + '」（' + fmtSize(blob.size) + '）');
  } catch (e) {
    if (offlineDesired.get(key) === true) {
      const quota = e && (e.name === 'QuotaExceededError' || /quota/i.test(errText(e)));
      toast(quota ? '离线缓存空间不足，请在「我的」清除部分缓存（收藏已保存）'
        : '离线缓存失败：' + errText(e) + '（收藏已保存）');
    }
  } finally {
    offlinePending.delete(key);
    renderOfflineList();
  }
}
/* 取消收藏同步删除离线缓存；下载中只标记取消（下载完不落盘），不等待下载 */
async function removeOfflineCache(song) {
  const key = songKey(song);
  offlineDesired.set(key, false);
  if (offlinePending.has(key)) return;
  if (!offlineKeys.has(key)) return;
  try {
    await deleteOfflineRecord(key);
    renderOfflineList();
  } catch (e) {
    toast('离线缓存删除失败：' + errText(e));
  }
}
async function renderOfflineList() {
  const info = $('#offline-info'), list = $('#offline-list');
  if (!info || !list) return;
  let recs = [];
  try {
    const store = await offlineStore('readonly');
    recs = (await idbReq(store.getAll())) || [];
  } catch (e) { info.textContent = '当前浏览器不支持离线缓存'; return; }
  recs.sort((a, b) => (b.time || 0) - (a.time || 0));
  const total = recs.reduce((n, r) => n + (Number(r.size) || 0), 0);
  info.textContent = '收藏的歌自动离线缓存 · 已缓存 ' + recs.length + ' 首 · ' + (fmtSize(total) || '0 B');
  list.innerHTML = recs.length ? '' : '<div class="empty">暂无离线缓存，收藏歌曲后自动缓存</div>';
  const songs = recs.map(r => norm(r.song, r.song && r.song.source));
  songs.forEach((song, i) => {
    const row = songRow(song, { onPlay: () => playFromList(songs, i) });
    list.appendChild(row);
  });
}
const offlineClearBtn = $('#offline-clear-btn');
if (offlineClearBtn) offlineClearBtn.addEventListener('click', async () => {
  if (!offlineKeys.size) { toast('没有离线缓存'); return; }
  if (!confirm('清除全部 ' + offlineKeys.size + ' 首离线缓存？')) return;
  try {
    const store = await offlineStore('readwrite');
    await idbReq(store.clear());
    offlineKeys.clear();
    offlineBlobURLs.forEach(u => URL.revokeObjectURL(u));
    offlineBlobURLs.clear();
    renderOfflineList();
    toast('离线缓存已清除');
  } catch (e) { toast(errText(e)); }
});
/* ---------- 歌单导入 ---------- */
function openImportModal() {
  if (!requireLogin('登录后导入歌单')) return;
  $('#import-error').hidden = true;
  $('#import-mask').hidden = false;
  setTimeout(() => $('#import-input').focus(), 50);
}
function closeImportModal() { $('#import-mask').hidden = true; }
const importBtn = $('#playlist-import-btn');
if (importBtn) importBtn.addEventListener('click', openImportModal);
$('#import-close').addEventListener('click', closeImportModal);
$('#import-mask').addEventListener('click', e => { if (e.target === e.currentTarget) closeImportModal(); });
$('#import-form').addEventListener('submit', async e => {
  e.preventDefault();
  const input = $('#import-input').value.trim();
  const platform = $('#import-platform').value;
  const err = $('#import-error'), btn = $('#import-submit');
  if (!input) { err.textContent = '请粘贴歌单链接或 ID'; err.hidden = false; return; }
  if (btn.disabled) return;
  btn.disabled = true; btn.textContent = '导入中…'; err.hidden = true;
  try {
    const d = await api('/api/playlists/import', {
      method: 'POST', timeout: 120000,
      body: JSON.stringify({ input, platform }),
    });
    closeImportModal();
    $('#import-input').value = '';
    toast('已导入歌单「' + (d.name || '') + '」共 ' + (d.count || 0) + ' 首');
    state.loaded.playlists = false;
    await loadPlaylists();
    if (d.id) openPlaylist(d.id, d.name);
  } catch (ex) {
    err.textContent = errText(ex); err.hidden = false;
  } finally { btn.disabled = false; btn.textContent = '导入'; }
});

/* ---------- 分享 ---------- */
let shareTarget = null; // {kind:'song',song} | {kind:'playlist',playlistId,title}
function openShareModal(target) {
  if (!requireLogin('登录后分享')) return;
  shareTarget = target;
  $('#share-song').textContent = target.kind === 'song'
    ? target.song.title + ' · ' + target.song.artist
    : '歌单「' + (target.title || '') + '」';
  $('#share-result').hidden = true;
  $('#share-form').hidden = false;
  $('#share-mask').hidden = false;
}
function closeShareModal() { $('#share-mask').hidden = true; shareTarget = null; }
$('#share-close').addEventListener('click', closeShareModal);
$('#share-mask').addEventListener('click', e => { if (e.target === e.currentTarget) closeShareModal(); });
$('#share-form').addEventListener('submit', async e => {
  e.preventDefault();
  if (!shareTarget) return;
  const btn = $('#share-create-btn');
  if (btn.disabled) return;
  btn.disabled = true;
  try {
    const body = { kind: shareTarget.kind, expires_days: Number($('#share-expires').value) || 0 };
    if (shareTarget.kind === 'song') body.song = stableSong(shareTarget.song);
    else body.playlist_id = shareTarget.playlistId;
    const d = await api('/api/shares', { method: 'POST', body: JSON.stringify(body) });
    const link = location.origin + '/?share=' + encodeURIComponent(d.token);
    $('#share-link').value = link;
    $('#share-form').hidden = true;
    $('#share-result').hidden = false;
    loadShares();
  } catch (ex) { toast(errText(ex)); }
  finally { btn.disabled = false; }
});
$('#share-copy-btn').addEventListener('click', async () => {
  const input = $('#share-link');
  try { await navigator.clipboard.writeText(input.value); toast('分享链接已复制'); }
  catch (e) { input.select(); document.execCommand && document.execCommand('copy'); toast('分享链接已选中，可手动复制'); }
});
const playlistShareBtn = $('#playlist-share-btn');
if (playlistShareBtn) playlistShareBtn.addEventListener('click', () => {
  if (state.playlistId == null) { toast('先打开一个歌单'); return; }
  openShareModal({ kind: 'playlist', playlistId: state.playlistId, title: $('#playlist-detail-title').textContent });
});
async function loadShares() {
  const card = $('#shares-card'), list = $('#shares-list');
  if (!card || !list) return;
  if (!currentUser) { card.hidden = true; return; }
  try {
    const d = await api('/api/shares', { silent401: true });
    const shares = d.shares || [];
    card.hidden = false;
    list.innerHTML = shares.length ? '' : '<div class="empty">暂无分享</div>';
    shares.forEach(sh => {
      const row = document.createElement('div');
      row.className = 'share-row';
      const exp = sh.revoked ? '已撤销'
        : (sh.expires_at ? '至 ' + new Date(sh.expires_at * 1000).toLocaleDateString() : '永久');
      row.innerHTML = '<span class="share-row-info"><strong>' + esc(sh.title || (sh.kind === 'song' ? '歌曲' : '歌单')) + '</strong>'
        + '<small>' + (sh.kind === 'song' ? '歌曲' : '歌单') + ' · ' + esc(exp) + '</small></span>'
        + (sh.revoked ? '' : '<button class="ghost-btn clear-btn share-revoke">撤销</button>');
      const btn = $('.share-revoke', row);
      if (btn) btn.addEventListener('click', async () => {
        if (!confirm('撤销这个分享链接？游客将无法再打开。')) return;
        btn.disabled = true;
        try { await api('/api/shares/' + encodeURIComponent(sh.id), { method: 'DELETE' }); toast('分享已撤销'); loadShares(); }
        catch (ex) { toast(errText(ex)); btn.disabled = false; }
      });
      list.appendChild(row);
    });
  } catch (e) { card.hidden = true; }
}

/* ---------- 分享页（游客只看/播分享内容） ---------- */
let shareMode = false, shareSongsCache = [];
function shareTokenFromURL() {
  const q = new URLSearchParams(location.search).get('share');
  if (q) return q;
  const m = location.pathname.match(/\/share\/([^/]+)/);
  return m ? decodeURIComponent(m[1]) : '';
}
async function initSharePage(token) {
  shareMode = true;
  const page = $('#share-page');
  page.hidden = false;
  document.body.classList.add('share-mode');
  const list = $('#share-page-songs');
  try {
    const d = await api('/api/share/' + encodeURIComponent(token), { silent401: true });
    $('#share-page-title').textContent = d.title || '分享';
    $('#share-page-meta').textContent = (d.owner ? d.owner + ' 分享 · ' : '') + (d.songs || []).length + ' 首'
      + (d.expires_at ? ' · 至 ' + new Date(d.expires_at * 1000).toLocaleDateString() : '');
    document.title = (d.title || '分享') + ' · MusicHub';
    shareSongsCache = (d.songs || []).map((raw, i) => {
      const sg = norm(raw, raw.source);
      sg.stream = '/api/share/' + encodeURIComponent(token) + '/stream?index=' + i
        + '&quality=' + encodeURIComponent(prefs.quality || 'high');
      sg.mvid = '';
      return sg;
    });
    list.innerHTML = shareSongsCache.length ? '' : '<div class="empty">分享里没有歌曲</div>';
    shareSongsCache.forEach((song, i) => {
      const row = document.createElement('div');
      row.className = 'song-row';
      row.dataset.songKey = songKey(song);
      row.innerHTML = coverHTML(song)
        + '<div class="song-info"><div class="song-title">' + esc(song.title) + '</div>'
        + '<div class="song-sub">' + badge(song.source) + '<span>' + esc(song.artist) + '</span></div></div>'
        + '<span class="song-dur">' + (song.duration ? fmt(song.duration) : '') + '</span>';
      row.addEventListener('click', () => playFromList(shareSongsCache, i));
      list.appendChild(row);
    });
  } catch (e) {
    $('#share-page-title').textContent = '分享已失效';
    $('#share-page-meta').textContent = errText(e);
    $('#share-play-all').hidden = true;
    list.innerHTML = '<div class="empty">链接不存在、已撤销或已过期</div>';
  }
}
$('#share-play-all').addEventListener('click', () => {
  if (shareSongsCache.length) playFromList(shareSongsCache, 0);
});
document.addEventListener('keydown', e => {
  if (e.key !== 'Escape') return;
  if (!$('#import-mask').hidden) closeImportModal();
  else if (!$('#share-mask').hidden) closeShareModal();
});


/* ---------- 初始化 ---------- */
setupMediaSessionHandlers();
bindPrefControls();
restoreState();
if (!localStorage.getItem(PREFS_KEY)) { prefs.volume = audio.volume; prefs.mode = state.mode; }
applyPrefs();
syncPrefControls();
renderQueue();
restoreSearch();
renderSearchHistory();
initOffline();
const shareToken = shareTokenFromURL();
if (shareToken) initSharePage(shareToken);
loadAuth().then(async () => {
  if (currentUser) { await loadUserPrefs(); refreshFavKeys(); }
  renderPlaylistsView();
  if (currentUser) loadPlaylists();
  loadDiscover(state.currentChart);
  loadCategories();
 
  if (firstUser && !currentUser && !shareToken) openAuth('register', '首个注册用户将成为管理员');
});
