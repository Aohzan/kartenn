// Tests of static/js/snapshot.js with node --test, browser APIs replaced by
// small fakes: no npm dependency.
import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, it, mock } from "node:test";

import {
  CACHE,
  INDEX,
  MAX_AGE,
  MAX_LOGOS,
  brandColors,
  cardOfPath,
  clear,
  expired,
  keep,
  localDay,
  logoChip,
  logoOf,
  markStale,
  optedIn,
  read,
  refresh,
  setOptIn,
  shouldRefresh,
} from "../static/js/snapshot.js";

const STORED = "kartenn.offline.stored";
const GENERATION = "kartenn.offline.generation";
const BARCODE = "https://kartenn.example.org/cards/7/barcode?v=2";
const INDEX_URL = new URL(INDEX, "https://kartenn.example.org/").href;

// fakeStorage is a localStorage.
function fakeStorage() {
  const items = new Map();
  return {
    getItem: (k) => (items.has(k) ? items.get(k) : null),
    setItem: (k, v) => items.set(k, String(v)),
    removeItem: (k) => items.delete(k),
    items,
  };
}

// fakeIndexedDB keeps one object store in data. A blocked database never
// answers its deletion until unblock() is called; onPut runs at each put.
function fakeIndexedDB(log, { blocked = false, onPut = () => {} } = {}) {
  const data = new Map();
  const pending = [];
  return {
    data,
    unblock() {
      data.clear();
      for (const request of pending.splice(0)) {
        request.onsuccess?.();
      }
    },
    deleteDatabase(name) {
      log.push(`deleteDatabase ${name}`);
      const request = {};
      if (blocked) {
        pending.push(request);
      } else {
        setTimeout(() => {
          data.clear();
          request.onsuccess?.();
        });
      }
      return request;
    },
    open() {
      const request = {};
      setTimeout(() => {
        request.result = {
          close() {},
          transaction() {
            const tx = {
              objectStore: () => ({
                get: (key) => ({ result: data.get(key) }),
                put: (value, key) => {
                  onPut();
                  log.push(`db.put ${key}`);
                  data.set(key, structuredClone(value));
                  return { result: key };
                },
              }),
            };
            setTimeout(() => tx.oncomplete?.());
            return tx;
          },
        };
        request.onsuccess?.();
      });
      return request;
    },
  };
}

// fakeCaches holds the one cache of the copy; onPut runs before each put.
function fakeCaches(log, onPut = () => {}) {
  const entries = new Map();
  const cache = {
    match: async (url) => entries.get(String(url)),
    put: async (url, response) => {
      onPut();
      log.push(`cache.put ${url}`);
      entries.set(String(url), response);
    },
    keys: async () => [...entries.keys()].map((url) => ({ url })),
    delete: async (request) => entries.delete(request.url),
  };
  return {
    entries,
    delete: async (name) => {
      log.push(`caches.delete ${name}`);
      entries.clear();
      return true;
    },
    open: async () => cache,
  };
}

const png = () => new Response("png", { headers: { "Content-Type": "image/png" } });

// serve answers the copy of user 3 with one barcode, and the barcode,
// running onBarcode when the barcode is asked for.
function serve(log, onBarcode = () => {}) {
  return async (url) => {
    log.push(`fetch ${url}`);
    if (url === "/offline/cards") {
      return Response.json({ user: 3, count: "1 carte", updated: "now", cards: [{ id: 7, barcode: "/cards/7/barcode?v=2" }] });
    }
    onBarcode();
    return png();
  };
}

let log;
beforeEach(() => {
  log = [];
  globalThis.localStorage = fakeStorage();
  globalThis.indexedDB = fakeIndexedDB(log);
  globalThis.caches = fakeCaches(log);
  globalThis.location = new URL("https://kartenn.example.org/");
  globalThis.fetch = async (url) => {
    log.push(`fetch ${url}`);
    return new Response("", { status: 500 });
  };
});

afterEach(() => mock.timers.reset());

// marks lists the keys of localStorage but the generation.
const marks = () => [...localStorage.items.keys()].filter((k) => k !== GENERATION).sort();

describe("shouldRefresh", () => {
  const now = 1_800_000_000_000;
  const fresh = { user: 3, fetchedAt: now - 1000 };
  it("keeps a fresh copy of the user", () => {
    assert.equal(shouldRefresh(fresh, "3", now, false), false);
  });
  it("refreshes without copy, an old one, or a stale one", () => {
    assert.equal(shouldRefresh(null, "3", now, false), true);
    assert.equal(shouldRefresh({ user: 3, fetchedAt: now - MAX_AGE }, "3", now, false), true);
    assert.equal(shouldRefresh(fresh, "3", now, true), true);
  });
  it("refreshes the copy of another user", () => {
    assert.equal(shouldRefresh(fresh, "4", now, false), true);
  });
  it("refreshes a copy from the future: the clock moved", () => {
    assert.equal(shouldRefresh({ user: 3, fetchedAt: now + 60_000 }, "3", now, false), true);
    assert.equal(shouldRefresh({ user: 3 }, "3", now, false), true);
  });
});

describe("dates", () => {
  it("formats the day of the device", () => {
    assert.equal(localDay(new Date(2026, 0, 5, 23, 59)), "2026-01-05");
  });
  it("expires after the last valid day", () => {
    assert.equal(expired({ expiresOn: "2026-12-11" }, "2026-12-12"), true);
    assert.equal(expired({ expiresOn: "2026-12-12" }, "2026-12-12"), false);
    assert.equal(expired({}, "2026-12-12"), false);
  });
});

describe("brandColors", () => {
  it("takes #rrggbb colors only", () => {
    assert.deepEqual(brandColors({ color: "#0058A3", onColor: "#ffffff" }), {
      "--brand": "#0058A3",
      "--on-brand": "#ffffff",
    });
    assert.equal(brandColors({ color: "red", onColor: "#ffffff" }), null);
    assert.equal(brandColors({ color: "#000000;background:url(x)", onColor: "#ffffff" }), null);
    assert.equal(brandColors({}), null);
  });
});

describe("logoOf", () => {
  it("takes the URL of a brand's logo only", () => {
    assert.equal(logoOf({ logo: "/brands/5/logo?v=3fa9c2e01b7d4e58" }), "/brands/5/logo?v=3fa9c2e01b7d4e58");
    assert.equal(logoOf({}), null);
    assert.equal(logoOf({ logo: "" }), null);
    assert.equal(logoOf({ logo: "https://example.org/brands/5/logo?v=3fa9c2e01b7d4e58" }), null);
    assert.equal(logoOf({ logo: "/brands/5/logo" }), null);
    assert.equal(logoOf({ logo: "/brands/5/logo?v=3fa9c2e01b7d4e58&x=1" }), null);
    assert.equal(logoOf({ logo: "/cards/5/barcode?v=3" }), null);
  });
});

// fakeElement is an element of tag, with what logoChip uses of the DOM.
function fakeElement(tag) {
  const attributes = new Map();
  const listeners = {};
  const element = {
    tag,
    children: [],
    removed: false,
    setAttribute: (k, v) => attributes.set(k, String(v)),
    removeAttribute: (k) => attributes.delete(k),
    getAttribute: (k) => (attributes.has(k) ? attributes.get(k) : null),
    addEventListener: (type, fn) => (listeners[type] = fn),
    dispatch: (type) => listeners[type]?.(),
    append: (...nodes) => element.children.push(...nodes),
    remove: () => (element.removed = true),
  };
  return element;
}

describe("logoChip", () => {
  beforeEach(() => {
    globalThis.document = { createElement: fakeElement };
  });
  afterEach(() => delete globalThis.document);
  it("shows the logo of the brand, named by its alternative text", () => {
    const name = fakeElement("span");
    const chip = logoChip({ brand: "Ikea", logo: "/brands/5/logo?v=3fa9c2e01b7d4e58" }, name, 32, true);
    assert.equal(chip.className, "logo-chip");
    const [image] = chip.children;
    assert.equal(image.tag, "img");
    assert.equal(image.src, "/brands/5/logo?v=3fa9c2e01b7d4e58");
    assert.equal(image.alt, "Ikea");
    assert.deepEqual([image.width, image.height, image.loading], [32, 32, "lazy"]);
    // The name stays visible, said once.
    assert.equal(name.getAttribute("aria-hidden"), "true");
  });
  it("loads the logo of a card shown alone at once", () => {
    const chip = logoChip({ brand: "Ikea", logo: "/brands/5/logo?v=3fa9c2e01b7d4e58" }, fakeElement("span"), 28, false);
    assert.equal(chip.children[0].loading, undefined);
    assert.equal(chip.children[0].width, 28);
  });
  it("leaves the name alone without a logo, or when it does not load", () => {
    const name = fakeElement("span");
    assert.equal(logoChip({ brand: "Ikea" }, name, 32, true), null);
    assert.equal(logoChip({ brand: "Ikea", logo: "https://example.org/logo.png" }, name, 32, true), null);
    assert.equal(name.getAttribute("aria-hidden"), null);
    const chip = logoChip({ brand: "Ikea", logo: "/brands/5/logo?v=3fa9c2e01b7d4e58" }, name, 32, true);
    chip.children[0].dispatch("error"); // not in the cache
    assert.ok(chip.removed);
    assert.equal(name.getAttribute("aria-hidden"), null);
  });
});

describe("cardOfPath", () => {
  it("finds the card of a card page, or of a former checkout screen", () => {
    assert.equal(cardOfPath("/cards/42"), 42);
    assert.equal(cardOfPath("/cards/42/checkout"), 42);
    assert.equal(cardOfPath("/cards/42/edit"), null);
    assert.equal(cardOfPath("/cards/42/checkout/x"), null);
    assert.equal(cardOfPath("/cards/new"), null);
    assert.equal(cardOfPath("/"), null);
  });
});

describe("opt-in", () => {
  it("belongs to one user of the device", async () => {
    assert.equal(optedIn(3), false);
    await setOptIn(3, true);
    assert.equal(optedIn("3"), true);
    assert.equal(optedIn(4), false);
    assert.equal(localStorage.getItem("kartenn.offline.stale"), "1");
  });
  it("erases the copy and itself when turned off", async () => {
    await setOptIn(3, true);
    localStorage.setItem(STORED, "3");
    await setOptIn(3, false);
    assert.equal(optedIn(3), false);
    assert.deepEqual(marks(), []);
    assert.deepEqual(log, ["deleteDatabase kartenn", `caches.delete ${CACHE}`]);
  });
});

describe("clear", () => {
  it("erases the database, the images, the marks and the opt-in", async () => {
    await setOptIn(3, true);
    localStorage.setItem(STORED, "3");
    markStale();
    assert.equal(await clear(), true);
    assert.deepEqual(marks(), []);
    assert.deepEqual(log, ["deleteDatabase kartenn", `caches.delete ${CACHE}`]);
  });
  it("counts the erasures", async () => {
    await clear();
    await clear();
    assert.equal(localStorage.getItem(GENERATION), "2");
  });
  it("does not make a logout wait for a blocked database, nor says it is erased", async () => {
    mock.timers.enable({ apis: ["setTimeout"] });
    globalThis.indexedDB = fakeIndexedDB(log, { blocked: true });
    localStorage.setItem(STORED, "3");
    const done = clear();
    await new Promise((resolve) => setImmediate(resolve));
    mock.timers.tick(2000);
    assert.equal(await done, false);
    // The mark stays, so that the login page tries again.
    assert.equal(localStorage.getItem(STORED), "3");
    // The deletion goes through later: the mark goes with it.
    indexedDB.unblock();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(localStorage.getItem(STORED), null);
  });
  it("keeps the mark of a copy stored after it", async () => {
    mock.timers.enable({ apis: ["setTimeout"] });
    globalThis.indexedDB = fakeIndexedDB(log, { blocked: true });
    localStorage.setItem(STORED, "3");
    const done = clear();
    await new Promise((resolve) => setImmediate(resolve));
    mock.timers.tick(2000);
    await done;
    localStorage.setItem(STORED, "4"); // a refresh after the erasure
    indexedDB.unblock();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(localStorage.getItem(STORED), "4");
  });
});

describe("refresh", () => {
  it("stores the copy and its barcode images", async () => {
    await setOptIn(3, true);
    globalThis.fetch = serve(log);
    caches.entries.set("https://kartenn.example.org/cards/9/barcode?v=1", png()); // a card gone since
    const snapshot = await refresh("3");
    assert.equal(snapshot.count, "1 carte");
    assert.ok(snapshot.fetchedAt > 0);
    // The barcode, and the ids of the cards for the service worker.
    assert.deepEqual([...caches.entries.keys()], [BARCODE, INDEX_URL]);
    assert.deepEqual(await caches.entries.get(INDEX_URL).json(), [7]);
    assert.equal(localStorage.getItem(STORED), "3");
    assert.equal(localStorage.getItem("kartenn.offline.stale"), null);
    assert.equal((await read()).count, "1 carte");
  });
  it("stores the logos of the brands, once each", async () => {
    await setOptIn(3, true);
    const logo = "/brands/5/logo?v=3fa9c2e01b7d4e58";
    globalThis.fetch = async (url) => {
      log.push(`fetch ${url}`);
      if (url === "/offline/cards") {
        return Response.json({
          user: 3,
          cards: [
            { id: 7, logo },
            { id: 8, logo },
            { id: 9, logo: "/brands/6/logo?v=0c1d2e3f40516273" }, // not an image: the login page
            { id: 10, logo: "https://elsewhere.example.org/logo.png" },
          ],
        });
      }
      if (url.endsWith("/brands/6/logo?v=0c1d2e3f40516273")) {
        return new Response("<html>", { headers: { "Content-Type": "text/html" } });
      }
      return new Response("jpeg", { headers: { "Content-Type": "image/jpeg" } });
    };
    caches.entries.set("https://kartenn.example.org/brands/5/logo?v=99aa00bb11cc22dd", png()); // the brand changed since
    await refresh("3");
    const url = `https://kartenn.example.org${logo}`;
    assert.deepEqual([...caches.entries.keys()], [url, INDEX_URL]);
    assert.equal(await caches.entries.get(url).text(), "jpeg");
    assert.equal(log.filter((line) => line.startsWith("fetch")).length, 3, log.join("\n"));
    assert.ok(!log.some((line) => line.includes("elsewhere")), log.join("\n"));
  });
  it("goes without a logo it cannot fetch nor store", async () => {
    await setOptIn(3, true);
    const cards = [
      { id: 7, logo: "/brands/5/logo?v=aa", barcode: "/cards/7/barcode?v=1" },
      { id: 8, logo: "/brands/6/logo?v=bb" },
    ];
    globalThis.fetch = async (url) => {
      log.push(`fetch ${url}`);
      if (url === "/offline/cards") {
        return Response.json({ user: 3, cards });
      }
      if (url.includes("/brands/5/")) {
        throw new TypeError("network error");
      }
      return png();
    };
    globalThis.caches = fakeCaches(log);
    const put = (await caches.open(CACHE)).put;
    (await caches.open(CACHE)).put = async (url, response) => {
      if (String(url).includes("/brands/6/")) {
        throw new DOMException("quota", "QuotaExceededError");
      }
      return put(url, response);
    };
    const snapshot = await refresh("3");
    assert.equal(snapshot.cards.length, 2);
    assert.deepEqual([...caches.entries.keys()], ["https://kartenn.example.org/cards/7/barcode?v=1", INDEX_URL]);
    assert.equal(localStorage.getItem(STORED), "3");
  });
  it("keeps the previous copy when a barcode fails", async () => {
    await setOptIn(3, true);
    localStorage.setItem(STORED, "3");
    globalThis.fetch = async (url) => {
      if (url === "/offline/cards") {
        return Response.json({ user: 3, cards: [{ id: 7, barcode: "/cards/7/barcode?v=1" }] });
      }
      throw new TypeError("network error");
    };
    await assert.rejects(refresh("3"), TypeError);
    assert.ok(!log.includes("db.put current"), log.join("\n"));
  });
  it(`caches at most ${MAX_LOGOS} logos`, async () => {
    await setOptIn(3, true);
    const cards = Array.from({ length: MAX_LOGOS + 5 }, (_, i) => ({ id: i + 1, logo: `/brands/${i + 1}/logo?v=ab` }));
    globalThis.fetch = async (url) => (url === "/offline/cards" ? Response.json({ user: 3, cards }) : png());
    await refresh("3");
    const logos = [...caches.entries.keys()].filter((url) => url.includes("/logo"));
    assert.equal(logos.length, MAX_LOGOS);
  });
  it("fetches only the barcode images it misses", async () => {
    await setOptIn(3, true);
    globalThis.fetch = serve(log);
    caches.entries.set(BARCODE, png());
    await refresh("3");
    assert.deepEqual(log, ["fetch /offline/cards", "db.put current", `cache.put ${INDEX_URL}`]);
  });
  it("drops what it fetched when the copy is erased meanwhile", async () => {
    await setOptIn(3, true);
    globalThis.fetch = serve(log, () => clear()); // a logout in another page
    assert.equal(await refresh("3"), null);
    assert.ok(!log.some((line) => line.startsWith("cache.put") || line.startsWith("db.put")), log.join("\n"));
    assert.equal(localStorage.getItem(STORED), null);
  });
  it("stores nothing when the copy is erased while it caches the images", async () => {
    await setOptIn(3, true);
    globalThis.fetch = serve(log);
    globalThis.caches = fakeCaches(log, () => clear());
    assert.equal(await refresh("3"), null);
    assert.ok(!log.includes("db.put current"), log.join("\n"));
    assert.equal(localStorage.getItem(STORED), null);
  });
  it("does not mark as stored a copy erased while it was written", async () => {
    await setOptIn(3, true);
    globalThis.fetch = serve(log);
    globalThis.indexedDB = fakeIndexedDB(log, { onPut: () => clear() });
    assert.equal(await refresh("3"), null);
    assert.equal(localStorage.getItem(STORED), null);
  });
  it("erases the copy and the opt-in when the session is over", async () => {
    await setOptIn(3, true);
    localStorage.setItem(STORED, "3");
    globalThis.fetch = async (url) => {
      log.push(`fetch ${url}`);
      return new Response("Unauthorized", { status: 401 });
    };
    assert.equal(await refresh("3"), null);
    assert.deepEqual(log, ["fetch /offline/cards", "deleteDatabase kartenn", `caches.delete ${CACHE}`]);
    assert.deepEqual(marks(), []);
  });
  it("keeps the previous copy on a server error", async () => {
    await setOptIn(3, true);
    localStorage.setItem(STORED, "3");
    await assert.rejects(refresh("3"), /offline copy: 500/);
    assert.equal(localStorage.getItem(STORED), "3");
    assert.deepEqual(log, ["fetch /offline/cards"]);
  });
  it("erases the copy of another user first, keeping the opt-in", async () => {
    await setOptIn(3, true);
    localStorage.setItem(STORED, "4");
    await assert.rejects(refresh("3"));
    assert.deepEqual(log, ["deleteDatabase kartenn", `caches.delete ${CACHE}`, "fetch /offline/cards"]);
    assert.equal(optedIn(3), true);
  });
  it("stores nothing of a session of someone else", async () => {
    await setOptIn(3, true);
    globalThis.fetch = async () => Response.json({ user: 4, cards: [] });
    assert.equal(await refresh("3"), null);
    assert.deepEqual(log, ["deleteDatabase kartenn", `caches.delete ${CACHE}`]);
  });
  it("runs once at a time", async () => {
    let calls = 0;
    globalThis.fetch = async () => {
      calls++;
      return new Response("", { status: 503 });
    };
    const results = await Promise.allSettled([refresh("3"), refresh("3")]);
    assert.equal(calls, 1);
    assert.deepEqual(
      results.map((r) => r.status),
      ["rejected", "rejected"],
    );
  });
});

describe("keep", () => {
  it("fetches nothing for a user who did not opt in", async () => {
    assert.equal(await keep("3"), null);
    assert.deepEqual(log, []);
  });
  it("erases a copy left without opt-in", async () => {
    localStorage.setItem(STORED, "4");
    assert.equal(await keep("3"), null);
    assert.deepEqual(log, ["deleteDatabase kartenn", `caches.delete ${CACHE}`]);
  });
  it("fetches the copy of a user who opted in", async () => {
    await setOptIn(3, true);
    await assert.rejects(keep("3"), /offline copy: 500/);
    assert.deepEqual(log, ["fetch /offline/cards"]);
  });
  it("keeps a fresh copy without fetching it", async () => {
    await setOptIn(3, true);
    globalThis.fetch = serve(log);
    await refresh("3");
    log.length = 0;
    assert.equal((await keep("3")).count, "1 carte");
    assert.deepEqual(log, []);
  });
});
