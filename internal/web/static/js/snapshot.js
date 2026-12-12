// Offline copy of the cards, read only, opt-in per device and user (the
// settings page). While a user who opted in on this device browses online,
// the copy is refreshed from /offline/cards: the JSON goes to IndexedDB and
// the barcode images and the brand logos to the Cache Storage, where the
// service worker finds them without network. Logout, the end of the session (the login page,
// a 401) and opting out erase it, and the opt-in with it. The codes are
// stored unencrypted: see the README.
//
// The browser state lives in localStorage, shared by the pages:
// - OPT_IN: the id of the user who opted in on this device;
// - STORED: the id of the user whose copy is stored, absent without one;
// - STALE: set when a form changed something, so the next page refreshes;
// - GENERATION: counts the erasures, so that a refresh running in another
//   page meanwhile drops what it fetched instead of storing it.

const DB_NAME = "kartenn";
const DB_STORE = "snapshot";
const DB_KEY = "current";
// CACHE holds the barcode images and the brand logos; sw.js names it too.
export const CACHE = "kartenn-snapshot";
// INDEX is the key, in CACHE, of the ids of the cards of the copy: the
// service worker stands the copy in for those card pages only. sw.js names
// it too; nothing is served at this path.
export const INDEX = "/offline/copy.json";
const OPT_IN = "kartenn.offline.user";
const STORED = "kartenn.offline.stored";
const STALE = "kartenn.offline.stale";
const GENERATION = "kartenn.offline.generation";
// MAX_AGE is how long a copy is kept before a page refreshes it.
export const MAX_AGE = 5 * 60 * 1000;
// CLEAR_TIMEOUT bounds the wait of a logout for the copy to be erased.
const CLEAR_TIMEOUT = 2000;

// storage is localStorage, or null where the browser refuses it.
function storage() {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

// supported tells whether this browser can keep an offline copy.
export function supported() {
  return storage() !== null && "indexedDB" in globalThis && "caches" in globalThis;
}

// optedIn tells whether user opted in on this device.
export function optedIn(user) {
  return storage()?.getItem(OPT_IN) === String(user);
}

// setOptIn records the choice of user on this device. Opting out erases
// the copy.
export async function setOptIn(user, on) {
  if (!on) {
    await clear();
    return;
  }
  const store = storage();
  store?.setItem(OPT_IN, String(user));
  store?.setItem(STALE, "1");
}

// markStale makes the next page refresh the copy: a form changed something.
export function markStale() {
  storage()?.setItem(STALE, "1");
}

// shouldRefresh tells whether the copy of user must be fetched again, at
// now (ms since the epoch).
export function shouldRefresh(snapshot, user, now, stale) {
  return (
    stale ||
    !snapshot ||
    String(snapshot.user) !== String(user) ||
    !(now - snapshot.fetchedAt >= 0 && now - snapshot.fetchedAt < MAX_AGE)
  );
}

// localDay is the day of date on the device, YYYY-MM-DD.
export function localDay(date) {
  const pad = (n) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

// expired tells whether a card of the copy expired before day (YYYY-MM-DD):
// it may have since the copy was taken.
export function expired(card, day) {
  return Boolean(card.expiresOn) && card.expiresOn < day;
}

// brandColors are the CSS properties of a card's colors, or null when the
// copy holds no valid color: the card then stays ink.
export function brandColors(card) {
  const hex = /^#[0-9a-f]{6}$/i;
  if (!hex.test(card.color ?? "") || !hex.test(card.onColor ?? "")) {
    return null;
  }
  return { "--brand": card.color, "--on-brand": card.onColor };
}

// logoOf returns the URL of the logo of a card's brand in the copy, or null
// when the copy holds none: the card then shows its brand's name alone.
export function logoOf(card) {
  return /^\/brands\/\d+\/logo\?v=[0-9a-f]+$/.test(card.logo ?? "") ? card.logo : null;
}

// logoChip returns the logo of a card's brand, served from the cache of the
// service worker, in its chip, or null when the copy holds no logo. name is
// the element with the brand's name: it stays visible, hidden from
// assistive technologies while the logo's alternative text names the
// brand. A logo that does not load goes, and the name stands alone again,
// as on the pages without a logo.
export function logoChip(card, name, size, lazy) {
  const url = logoOf(card);
  if (url === null) {
    return null;
  }
  const chip = document.createElement("span");
  chip.className = "logo-chip";
  const image = document.createElement("img");
  image.alt = card.brand;
  image.width = size;
  image.height = size;
  image.decoding = "async";
  if (lazy) {
    image.loading = "lazy";
  }
  image.addEventListener("error", () => {
    chip.remove();
    name.removeAttribute("aria-hidden");
  });
  image.src = url;
  chip.append(image);
  name.setAttribute("aria-hidden", "true");
  return chip;
}

// cardOfPath returns the id of the card whose page path is, also under the
// path of the former checkout screen, or null for another page.
export function cardOfPath(path) {
  const m = /^\/cards\/(\d+)(?:\/checkout)?$/.exec(path);
  return m ? Number(m[1]) : null;
}

function openDB() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(DB_NAME, 1);
    request.onupgradeneeded = () => request.result.createObjectStore(DB_STORE);
    request.onsuccess = () => {
      const db = request.result;
      // Let another page delete the database (clear).
      db.onversionchange = () => db.close();
      resolve(db);
    };
    request.onerror = () => reject(request.error);
    request.onblocked = () => reject(new Error("offline copy: database blocked"));
  });
}

// withStore runs fn on the object store in a transaction of mode, and
// returns the result of the request fn returns.
async function withStore(mode, fn) {
  const db = await openDB();
  try {
    return await new Promise((resolve, reject) => {
      const tx = db.transaction(DB_STORE, mode);
      const request = fn(tx.objectStore(DB_STORE));
      tx.oncomplete = () => resolve(request.result);
      tx.onerror = () => reject(tx.error);
      tx.onabort = () => reject(tx.error);
    });
  } finally {
    db.close();
  }
}

// read returns the stored copy, or null. It opens no database when none
// was stored.
export async function read() {
  if (storage()?.getItem(STORED) == null) {
    return null;
  }
  return (await withStore("readonly", (s) => s.get(DB_KEY))) ?? null;
}

// generation counts the erasures of the copy, in every page.
function generation() {
  return Number(storage()?.getItem(GENERATION)) || 0;
}

// clear erases everything of the offline copy on the device: the opt-in,
// the database and the barcode images. It tells whether the copy is gone,
// never waiting more than CLEAR_TIMEOUT, for a logout: false when the
// database could not be deleted yet, which a later clear tries again.
export function clear() {
  return erase(false);
}

// erase erases the copy, and the opt-in unless keepOptIn.
async function erase(keepOptIn) {
  const store = storage();
  store?.setItem(GENERATION, String(generation() + 1));
  store?.removeItem(STALE);
  if (!keepOptIn) {
    store?.removeItem(OPT_IN);
  }
  const stored = store?.getItem(STORED);
  const database = !("indexedDB" in globalThis)
    ? Promise.resolve(true)
    : new Promise((resolve) => {
        const request = indexedDB.deleteDatabase(DB_NAME);
        // Blocked by a page that keeps it open: onsuccess comes later.
        request.onsuccess = () => resolve(true);
        request.onerror = () => resolve(false);
      }).then((deleted) => {
        // The mark goes with the data, even late, unless a refresh stored
        // another copy since.
        if (deleted && store?.getItem(STORED) === stored) {
          store?.removeItem(STORED);
        }
        return deleted;
      });
  const images = "caches" in globalThis ? caches.delete(CACHE).then(() => true, () => false) : true;
  let timer;
  const timeout = new Promise((resolve) => (timer = setTimeout(() => resolve(false), CLEAR_TIMEOUT)));
  const done = await Promise.race([Promise.all([database, images]).then(([d, i]) => d && i), timeout]);
  clearTimeout(timer);
  return done;
}

let inflight = null;

// IMAGE are the types of the images of the copy: PNG barcodes, PNG or JPEG
// logos.
const IMAGE = /^image\/(png|jpeg)$/;
// MAX_LOGOS bounds the logos of the copy; the cards of the others show the
// name of their brand alone without network.
export const MAX_LOGOS = 50;

// refresh fetches the copy of user and stores it, with the barcode images
// and the logos it misses. A logo it cannot fetch nor store is left out: the
// copy goes without it. It returns the new copy, or null when the session is over (the
// copy is then cleared). On another error the previous copy stays.
export function refresh(user) {
  inflight ??= fetchSnapshot(user).finally(() => {
    inflight = null;
  });
  return inflight;
}

async function fetchSnapshot(user) {
  const store = storage();
  if (store?.getItem(STORED) != null && store.getItem(STORED) !== String(user)) {
    await erase(true); // another user's copy, left by a blocked erasure
  }
  // An erasure from now on, in any page, drops what this refresh fetched.
  const start = generation();
  const current = () => generation() === start;
  const response = await fetch("/offline/cards", {
    cache: "no-store",
    credentials: "same-origin",
    headers: { Accept: "application/json" },
  });
  if (response.status === 401) {
    await clear();
    return null;
  }
  if (!response.ok) {
    throw new Error(`offline copy: ${response.status}`);
  }
  const snapshot = await response.json();
  if (String(snapshot.user) !== String(user)) {
    await clear(); // logged in as someone else meanwhile
    return null;
  }
  const cache = await caches.open(CACHE);
  const absolute = (url) => new URL(url, location.href).href;
  const logos = new Set([...new Set(snapshot.cards.map(logoOf).filter(Boolean))].slice(0, MAX_LOGOS).map(absolute));
  const wanted = new Set([...snapshot.cards.map((c) => c.barcode).filter(Boolean).map(absolute), ...logos]);
  for (const url of wanted) {
    if (await cache.match(url)) {
      continue; // its URL changes with the card's version, or the logo
    }
    try {
      const image = await fetch(url, { cache: "no-store", credentials: "same-origin" });
      // A redirection to the login page is no image.
      if (image.ok && IMAGE.test(image.headers.get("Content-Type") ?? "")) {
        if (!current()) {
          return null;
        }
        await cache.put(url, image);
      }
    } catch (err) {
      if (!logos.has(url)) {
        throw err; // a barcode: the previous copy stays
      }
    }
  }
  if (!current() || !optedIn(user)) {
    return null;
  }
  snapshot.fetchedAt = Date.now();
  await withStore("readwrite", (s) => s.put(snapshot, DB_KEY));
  if (!current()) {
    return null; // the erasure deletes the database once this page closes it
  }
  const index = new URL(INDEX, location.href).href;
  await cache.put(index, Response.json(snapshot.cards.map((c) => c.id)));
  store?.setItem(STORED, String(user));
  store?.removeItem(STALE);
  for (const request of await cache.keys()) {
    if (!wanted.has(request.url) && request.url !== index) {
      await cache.delete(request);
    }
  }
  return snapshot;
}

// keep keeps the copy of user as the device wants it: refreshed when user
// opted in and it is old or stale, cleared when user did not. It returns
// the current copy, or null.
export async function keep(user) {
  const store = storage();
  if (!supported()) {
    return null;
  }
  if (!optedIn(user)) {
    if (store.getItem(STORED) != null) {
      await clear();
    }
    return null;
  }
  const snapshot = store.getItem(STORED) === String(user) ? await read() : null;
  if (!shouldRefresh(snapshot, user, Date.now(), store.getItem(STALE) != null)) {
    return snapshot;
  }
  return refresh(user);
}
