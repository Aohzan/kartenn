// Service worker of Kartenn, served at /sw.js after the constants VERSION,
// ASSETS (the URLs of the static files) and OFFLINE_URL.
//
// - The static files are cached at install, one cache per version, and
//   served from it: their URLs change with their content.
// - Pages always come from the network; without network, or behind a proxy
//   that cannot reach Kartenn, the offline page is shown instead. It is
//   cached again in the language of the pages (message offlineLang). With
//   an offline copy of the cards, the home page and the checkout screens
//   do not wait for a slow network more than NETWORK_TIMEOUT.
// - The barcode images of the offline copy of the cards (js/snapshot.js),
//   cached by the pages, are served from their cache without network.
// - Nothing else is cached: the pages of a logged in user are no-store.
"use strict";

const STATIC_CACHE = `kartenn-static-${VERSION}`;
// SNAPSHOT_CACHE is the CACHE of js/snapshot.js, which fills and clears it.
const SNAPSHOT_CACHE = "kartenn-snapshot";
const BARCODE = /^\/cards\/\d+\/barcode$/;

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

// QUICK are the pages the offline copy stands in for: with a copy on the
// device, a network still silent after NETWORK_TIMEOUT shows the copy, so
// that a card comes up at the checkout of a shop without signal.
const QUICK = /^\/$|^\/cards\/\d+\/checkout$/;
const NETWORK_TIMEOUT = 4000;

// page answers a navigation.
const page = (request, url) => {
  const network = fromNetwork(request);
  if (!QUICK.test(url.pathname)) {
    return network;
  }
  return caches.has(SNAPSHOT_CACHE).then((copy) => {
    if (!copy) {
      return network;
    }
    let timer;
    const late = new Promise((resolve) => {
      timer = setTimeout(() => resolve(offlinePage()), NETWORK_TIMEOUT);
    });
    return Promise.race([network.finally(() => clearTimeout(timer)), late]);
  });
};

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
    return;
  }
  if (BARCODE.test(url.pathname)) {
    event.respondWith(
      fetch(request).catch(() =>
        caches.match(request, { cacheName: SNAPSHOT_CACHE }).then((cached) => cached || Response.error()),
      ),
    );
  }
});
