// VPN이 꺼져 있어도 앱이 열리도록 화면 파일만 보관한다. 늘 서버 것을 먼저 쓴다.
const SHELL = ['/', '/app.js', '/manifest.webmanifest', '/icon-192.png'];

self.addEventListener('install', event => {
  event.waitUntil(caches.open('shell').then(cache => cache.addAll(SHELL)).then(() => self.skipWaiting()));
});
self.addEventListener('activate', event => event.waitUntil(self.clients.claim()));

self.addEventListener('fetch', event => {
  const { request } = event, { origin, pathname } = new URL(request.url);
  if (request.method !== 'GET' || origin !== location.origin || !SHELL.includes(pathname)) return;
  event.respondWith((async () => {
    const cache = await caches.open('shell');
    try {
      const fresh = await fetch(request);
      if (fresh.ok) event.waitUntil(cache.put(pathname, fresh.clone()));
      return fresh;
    } catch (error) {
      const saved = await cache.match(pathname);
      if (saved) return saved;
      throw error;
    }
  })());
});

// 서버의 message(internal/app)를 그대로 띄운다. 같은 배송의 알림은 새것이 앞의 것을 대신한다.
self.addEventListener('push', event => {
  const { title, body, url, tag } = event.data.json();
  event.waitUntil(self.registration.showNotification(title, { body, tag, renotify: true, icon: '/icon-192.png', badge: '/badge-96.png', lang: 'ko', data: { url } }));
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  const url = new URL(event.notification.data.url, location.origin).href;
  event.waitUntil((async () => {
    const [open] = await self.clients.matchAll({ type: 'window' });
    if (!open) return self.clients.openWindow(url);
    await open.focus();
    return open.navigate(url);
  })());
});
