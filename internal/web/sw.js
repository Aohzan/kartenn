// Service worker of Kartenn, served at /sw.js after the constants VERSION,
// ASSETS (the URLs of the static files) and OFFLINE_URL.
//
// - The static files are cached at install, one cache per version, and
//   served from it: their URLs change with their content.
// - Pages always come from the network; without network, or behind a proxy
//   that cannot reach Kartenn, the offline page is shown instead. It is
//   cached again in the language of the pages (message offlineLang).
// - Nothing else is cached: the pages of a logged in user are no-store.
"use strict";

const STATIC_CACHE = `kartenn-static-${VERSION}`;

self.addEventListener("install", (event) => {
  event.waitUntil(
    caches
      .open(STATIC_CACHE)
      .then((cache) => cache.addAll([...ASSETS, OFFLINE_URL]))
      .then(() => self.skipWaiting()),
  );
});

// The new version takes over the open pages and drops the older caches.
self.addEventListener("activate", (event) => {
  event.waitUntil(
    caches
      .keys()
      .then((names) =>
        Promise.all(
          names
            .filter((name) => name.startsWith("kartenn-static-") && name !== STATIC_CACHE)
            .map((name) => caches.delete(name)),
        ),
      )
      .then(() => self.clients.claim()),
  );
});

// A page sends the language it is in: the offline page is cached again
// when its own differs, as the user's setting or browser changed. The
// request carries the session, so the page comes in the user's language.
self.addEventListener("message", (event) => {
  const lang = event.data?.offlineLang;
  if (typeof lang !== "string") {
    return;
  }
  event.waitUntil(
    caches.open(STATIC_CACHE).then(async (cache) => {
      const page = await cache.match(OFFLINE_URL, { ignoreVary: true });
      if (page?.headers.get("Content-Language") === lang) {
        return;
      }
      const fresh = await fetch(OFFLINE_URL, { credentials: "same-origin" });
      if (fresh.ok) {
        await cache.put(OFFLINE_URL, fresh);
      }
    }),
  );
});

// GATEWAY are the statuses of a proxy that cannot reach Kartenn.
const GATEWAY = new Set([502, 503, 504]);

// offlinePage is the cached offline page, whatever the language it was
// cached in (its Vary: Accept-Language), else fallback.
const offlinePage = (fallback) =>
  caches
    .match(OFFLINE_URL, { cacheName: STATIC_CACHE, ignoreVary: true })
    .then((page) => page || fallback || Response.error());

// fromNetwork fetches a page, or shows the offline page.
const fromNetwork = (request) =>
  fetch(request).then(
    (response) => (GATEWAY.has(response.status) ? offlinePage(response) : response),
    () => offlinePage(),
  );

// page answers a navigation.
const page = (request) => fromNetwork(request);

self.addEventListener("fetch", (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== "GET" || url.origin !== self.location.origin) {
    return;
  }
  if (request.mode === "navigate") {
    event.respondWith(page(request, url));
    return;
  }
  if (url.pathname.startsWith("/static/")) {
    event.respondWith(
      caches.match(request, { cacheName: STATIC_CACHE }).then((cached) => cached || fetch(request)),
    );
  }
});
