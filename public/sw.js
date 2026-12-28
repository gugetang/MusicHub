'use strict';
/* MusicHub Service Worker：仅缓存应用外壳，API 与音频流一律走网络、不缓存。 */
const CACHE = 'musichub-shell-v1';
const SHELL = ['./', 'index.html', 'app.js', 'style.css', 'manifest.webmanifest', 'icon.svg'];

self.addEventListener('install', event => {
  event.waitUntil(
    caches.open(CACHE)
      .then(cache => cache.addAll(SHELL))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', event => {
  event.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys.filter(k => k !== CACHE).map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

function isApiOrStream(url) {
  return url.pathname.startsWith('/api/')
    || url.pathname.includes('/stream')
    || url.pathname.includes('/cover/');
}

self.addEventListener('fetch', event => {
  const req = event.request;
  if (req.method !== 'GET') return; // 写请求不拦截
  const url = new URL(req.url);
  // API、封面、音频流（含跨源解析出的播放地址）：网络直达，不缓存
  if (url.origin !== self.location.origin || isApiOrStream(url)) return;
  // Range 请求（音频拖动）不拦截
  if (req.headers.has('range')) return;

  if (req.mode === 'navigate') {
    // 页面导航：网络优先，离线回退缓存外壳
    event.respondWith(
      fetch(req).catch(() => caches.match('index.html'))
    );
    return;
  }
  // 静态外壳：缓存优先，后台更新
  event.respondWith(
    caches.match(req).then(cached => {
      const network = fetch(req).then(res => {
        if (res && res.ok) {
          const copy = res.clone();
          caches.open(CACHE).then(cache => cache.put(req, copy));
        }
        return res;
      }).catch(() => cached);
      return cached || network;
    })
  );
});
