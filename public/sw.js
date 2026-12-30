'use strict';
/* MusicHub Service Worker：仅缓存应用外壳，API 与音频流一律走网络、不缓存。
   以 registration.scope 为基准判断，部署在子路径（如 /music/）时同样正确。 */
const CACHE = 'musichub-shell-v11';
const SHELL = ['', 'index.html', 'app.js', 'style.css', 'manifest.webmanifest', 'icon.svg'];
const SHELL_SET = new Set(SHELL);

function scopeUrl() {
  return new URL(self.registration.scope);
}
/* 请求 URL 相对 scope 的路径；不在 scope 内返回 null */
function relPath(url) {
  const scope = scopeUrl();
  if (url.origin !== scope.origin) return null;
  if (!url.pathname.startsWith(scope.pathname)) return null;
  return url.pathname.slice(scope.pathname.length);
}
function isApiOrStream(rel) {
  return rel.startsWith('api/')
    || rel.includes('/stream')
    || rel.startsWith('stream/')
    || rel.includes('/cover/')
    || rel.startsWith('cover/');
}

self.addEventListener('install', event => {
  const scope = self.registration.scope;
  event.waitUntil(
    caches.open(CACHE)
      .then(cache => cache.addAll(SHELL.map(p => new URL(p || './', scope).href)))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', event => {
  event.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys.filter(k => k !== CACHE && k !== 'musichub-audio').map(k => caches.delete(k))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('fetch', event => {
  const req = event.request;
  if (req.method !== 'GET') return; // 写请求不拦截
  const url = new URL(req.url);
  const rel = relPath(url);
  // 跨源、scope 外、API/封面/音频流：网络直达，不缓存
  if (rel === null || isApiOrStream(rel)) return;
  // Range 请求（音频拖动）不拦截
  if (req.headers.has('range')) return;

  const scope = self.registration.scope;
  if (req.mode === 'navigate') {
    // 页面导航：网络优先，离线回退缓存外壳（防 undefined）
    event.respondWith(
      fetch(req).catch(async () => {
        const cached = await caches.match(new URL('index.html', scope).href)
          || await caches.match(scope);
        return cached || new Response('离线且无缓存，请联网后重试', {
          status: 503, headers: { 'Content-Type': 'text/plain; charset=utf-8' },
        });
      })
    );
    return;
  }
  // 只缓存 shell 清单内的静态文件；其余同源 GET 不拦截
  if (!SHELL_SET.has(rel)) return;
  event.respondWith(
    fetch(req).then(res => {
      if (res && res.ok) {
        const copy = res.clone();
        caches.open(CACHE).then(cache => cache.put(req, copy));
      }
      return res;
    }).catch(async () => {
      const cached = await caches.match(req);
      return cached || new Response('离线且无缓存', {
        status: 504, headers: { 'Content-Type': 'text/plain; charset=utf-8' },
      });
    })
  );
});
