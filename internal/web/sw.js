// Service worker of Kartenn, served at /sw.js after the constants VERSION,
// ASSETS (the URLs of the static files) and OFFLINE_URL.
//
// - The static files are cached at install, one cache per version, and
//   served from it: their URLs change with their content.
// - Pages always come from the network; without network, or behind a proxy
//   that cannot reach Kartenn, the offline page is shown instead. It is
//   cached again in the language of the pages (message offlineLang). With
//   an offline copy of the cards, the home page and the pages of the cards
//   in the copy do not wait for a slow network more than NETWORK_TIMEOUT,
//   but after a form: the page it leads to shows what the form changed.
// - The barcode images and the brand logos of the offline copy of the cards
//   (js/snapshot.js), cached by the pages, are served from their cache
//   without network, behind a proxy that cannot reach Kartenn, or when the
//   network is silent for NETWORK_TIMEOUT, as the pages of the copy.
// - Nothing else is cached: the pages of a logged in user are no-store.
// - Push messages (internal/notify) are shown as notifications; a click
//   opens their page of the site.
"use strict";

const STATIC_CACHE = `kartenn-static-${VERSION}`;
// SNAPSHOT_CACHE is the CACHE of js/snapshot.js, which fills and clears it.
const SNAPSHOT_CACHE = "kartenn-snapshot";
// COPIED are the paths of the images of the copy: barcodes and logos.
const COPIED = /^\/cards\/\d+\/barcode$|^\/brands\/\d+\/logo$/;
// INDEX is the INDEX of js/snapshot.js: the ids of the cards of the copy.
const INDEX = "/offline/copy.json";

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
// that a card comes up at the checkout of a shop without signal. The page
// of a card (also under the former checkout screen) only when the card is
// in the copy.
const QUICK = /^\/$|^\/cards\/(\d+)(?:\/checkout)?$/;
const NETWORK_TIMEOUT = 4000;

// postedAt is when a form was last posted by a navigation: the page it
// redirects to waits for the network, within AFTER_POST, once.
let postedAt = 0;
const AFTER_POST = 60000;

// inCopy tells whether the card id is in the offline copy.
const inCopy = (id) =>
  caches
    .match(INDEX, { cacheName: SNAPSHOT_CACHE })
    .then((index) => (index ? index.json() : []))
    .then(
      (ids) => Array.isArray(ids) && ids.includes(id),
      () => false,
    );

// standsIn tells whether the copy may stand in for the page of url.
const standsIn = (url) => {
  const m = QUICK.exec(url.pathname);
  if (!m) {
    return Promise.resolve(false);
  }
  if (Date.now() - postedAt < AFTER_POST) {
    postedAt = 0;
    return Promise.resolve(false);
  }
  return m[1] === undefined ? caches.has(SNAPSHOT_CACHE) : inCopy(Number(m[1]));
};

// page answers a navigation.
const page = (request, url) => {
  const network = fromNetwork(request);
  return standsIn(url).then((copy) => {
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

// fromCopy is the image of the copy for request, undefined without one.
const fromCopy = (request) => caches.match(request, { cacheName: SNAPSHOT_CACHE });

// copied answers an image of the copy (COPIED): from the network, else from
// the copy when the network fails, answers a GATEWAY status, or is silent
// for NETWORK_TIMEOUT.
const copied = (request) => {
  const network = fetch(request).then(
    (response) => (GATEWAY.has(response.status) ? fromCopy(request).then((cached) => cached || response) : response),
    () => fromCopy(request).then((cached) => cached || Response.error()),
  );
  let timer;
  const late = new Promise((resolve) => {
    timer = setTimeout(
      () =>
        fromCopy(request).then(
          (cached) => cached && resolve(cached), // else the network answers
          () => {},
        ),
      NETWORK_TIMEOUT,
    );
  });
  return Promise.race([network.finally(() => clearTimeout(timer)), late]);
};

self.addEventListener("fetch", (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.mode === "navigate" && request.method === "POST" && url.origin === self.location.origin) {
    postedAt = Date.now(); // the network answers, the next page waits for it
    return;
  }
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
  if (COPIED.test(url.pathname)) {
    event.respondWith(copied(request));
  }
});

// ICON is the icon of the notifications, a static file of this version.
const ICON = ASSETS.find((url) => url.endsWith("/icons/icon-192.png"));

// A push message is a notification of internal/notify: title, body, url,
// tag and lang. Browsers require a notification for every message.
self.addEventListener("push", (event) => {
  let data = {};
  try {
    data = event.data?.json() ?? {};
  } catch {
    // Not JSON: shown without its content.
  }
  const options = { body: data.body ?? "", icon: ICON, data: { url: data.url ?? "/" } };
  if (data.tag) {
    options.tag = data.tag;
  }
  if (data.lang) {
    options.lang = data.lang;
  }
  event.waitUntil(self.registration.showNotification(data.title || "Kartenn", options));
});

// A click opens the page of the notification, or shows the window already
// on it; never a page of another site.
self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  let url;
  try {
    url = new URL(event.notification.data?.url ?? "/", self.location.origin);
  } catch {
    url = new URL("/", self.location.origin);
  }
  if (url.origin !== self.location.origin) {
    url = new URL("/", self.location.origin);
  }
  event.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then((windows) => {
      const open = windows.find((client) => client.url === url.href);
      return open ? open.focus() : self.clients.openWindow(url.href);
    }),
  );
});

// decodeKey decodes a key in base64url.
const decodeKey = (key) =>
  Uint8Array.from(atob(key.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

// The push service renewed or dropped the subscription: the worker
// subscribes again when the browser did not, with the key of the instance
// (VAPID_KEY), and the server gets the new subscription for the user of
// the session. Without a session (401), the subscription stays: the next
// page of a logged in user records it (pwa.js). The old one gets 410 and
// is deleted.
self.addEventListener("pushsubscriptionchange", (event) => {
  event.waitUntil(
    (async () => {
      let subscription = event.newSubscription;
      if (!subscription && VAPID_KEY) {
        subscription = await self.registration.pushManager.subscribe({
          userVisibleOnly: true,
          applicationServerKey: decodeKey(VAPID_KEY),
        });
      }
      if (!subscription) {
        return;
      }
      const response = await fetch("/push/subscriptions", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ...subscription.toJSON(), lang: self.navigator.language }),
      });
      if (!response.ok && response.status !== 401) {
        throw new Error(`/push/subscriptions: ${response.status}`);
      }
    })(),
  );
});
