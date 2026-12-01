// Live TV Home DVR: lets the page install as an app, and shows a friendly page when the DVR can't be
// reached. Live data (/api, /live, the playlist and guide) is never cached: it always comes from the DVR.
const SHELL = 'dvr-shell-1';
const FILES = ['/offline.html', '/manifest.webmanifest', '/icon-192.png', '/icon-512.png', '/apple-touch-icon.png'];

self.addEventListener('install', e => {
  e.waitUntil(caches.open(SHELL).then(c => c.addAll(FILES)).then(() => self.skipWaiting()));
});

self.addEventListener('activate', e => {
  e.waitUntil(caches.keys()
    .then(keys => Promise.all(keys.filter(k => k !== SHELL).map(k => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener('fetch', e => {
  const url = new URL(e.request.url);
  if (url.origin !== location.origin || e.request.method !== 'GET') return;
  // The page itself: always the DVR's latest; the offline page when it can't be reached.
  if (e.request.mode === 'navigate') {
    e.respondWith(fetch(e.request).catch(() => caches.match('/offline.html')));
    return;
  }
  // Icons and the manifest: from the cache, refreshed in the background.
  if (FILES.includes(url.pathname)) {
    e.respondWith(caches.match(e.request).then(hit => {
      const fresh = fetch(e.request).then(r => {
        if (r.ok) { const copy = r.clone(); caches.open(SHELL).then(c => c.put(e.request, copy)); }
        return r;
      });
      return hit || fresh;
    }));
  }
  // Everything else (live data) goes straight to the DVR.
});
