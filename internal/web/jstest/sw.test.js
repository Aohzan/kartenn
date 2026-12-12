// Tests of sw.js with node --test: the script runs in a node:vm context
// with fakes of the worker's globals, its timers run by hand.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../sw.js", import.meta.url), "utf8");
const ORIGIN = "https://kartenn.example.org";

// worker loads sw.js. network answers fetch; copy tells whether the offline
// copy of the cards exists, ids are its cards; offlineLang is the language
// of the cached offline page, none when undefined; vapidKey is VAPID_KEY.
function worker({ network, copy = false, ids = [3], offlineLang = "fr", windows = [], vapidKey = "AQID" }) {
  const listeners = {};
  const timers = [];
  const fetched = [];
  const shown = [];
  const opened = [];
  const subscribed = [];
  const stored = new Map();
  if (offlineLang) {
    stored.set("/offline", new Response("offline page", { headers: { "Content-Language": offlineLang } }));
  }
  const cache = {
    match: async (url) => stored.get(url),
    put: async (url, response) => stored.set(url, response),
  };
  const context = vm.createContext({
    VERSION: "v1",
    ASSETS: ["/static/abc/css/app.css", "/static/abc/icons/icon-192.png"],
    OFFLINE_URL: "/offline",
    VAPID_KEY: vapidKey,
    self: {
      location: new URL(ORIGIN),
      navigator: { language: "en-GB" },
      addEventListener: (type, listener) => (listeners[type] = listener),
      registration: {
        showNotification: async (title, options) => shown.push({ title, options }),
        pushManager: {
          subscribe: async (options) => {
            subscribed.push(options);
            return { toJSON: () => ({ endpoint: "https://push.example.org/new", keys: { p256dh: "k", auth: "a" } }) };
          },
        },
      },
      clients: {
        matchAll: async () => windows,
        openWindow: async (url) => opened.push(url),
      },
    },
    caches: {
      match: async (url, options) => {
        if (url === "/offline/copy.json") {
          return copy && options?.cacheName === "kartenn-snapshot" ? Response.json(ids) : undefined;
        }
        return stored.get(typeof url === "string" ? url : url.url);
      },
      has: async (name) => name === "kartenn-snapshot" && copy,
      open: async () => cache,
    },
    fetch: async (request, init) => {
      fetched.push(typeof request === "string" ? request : request.url);
      return network(request, init);
    },
    setTimeout: (fn, ms) => timers.push({ fn, ms }),
    clearTimeout: () => {},
    Response,
    URL,
    Set,
    atob,
  });
  vm.runInContext(source, context);

  // navigate returns the answer of the worker to a navigation to path,
  // undefined when the worker leaves it to the browser.
  const navigate = (path, method = "GET") => {
    let answer;
    listeners.fetch({
      request: { method, mode: "navigate", url: ORIGIN + path },
      respondWith: (promise) => (answer = promise),
    });
    return answer;
  };
  // get returns the answer of the worker to a GET of path by a page,
  // undefined when the worker leaves it to the browser.
  const get = (path) => {
    let answer;
    listeners.fetch({
      request: { method: "GET", mode: "no-cors", url: ORIGIN + path },
      respondWith: (promise) => (answer = promise),
    });
    return answer;
  };
  // message sends data to the worker and waits for its work.
  const message = (data) => {
    let work = Promise.resolve();
    listeners.message({ data, waitUntil: (promise) => (work = promise) });
    return work;
  };
  // dispatch sends an event of type to the worker and waits for its work.
  const dispatch = (type, event) => {
    let work = Promise.resolve();
    listeners[type]({ ...event, waitUntil: (promise) => (work = promise) });
    return work;
  };
  return { navigate, get, message, dispatch, timers, fetched, stored, shown, opened, subscribed };
}

const flush = () => new Promise((resolve) => setImmediate(resolve));
const never = () => new Promise(() => {});

describe("navigations", () => {
  it("come from the network", async () => {
    const w = worker({ network: async () => new Response("home") });
    assert.equal(await (await w.navigate("/")).text(), "home");
  });
  it("show the offline page without network", async () => {
    const w = worker({ network: async () => Promise.reject(new TypeError("offline")) });
    assert.equal(await (await w.navigate("/cards/3")).text(), "offline page");
  });
  it("show the offline page behind a proxy that cannot reach Kartenn", async () => {
    for (const status of [502, 503, 504]) {
      const w = worker({ network: async () => new Response("bad gateway", { status }) });
      assert.equal(await (await w.navigate("/")).text(), "offline page", `status ${status}`);
    }
    const w = worker({ network: async () => new Response("error", { status: 500 }) });
    assert.equal((await w.navigate("/")).status, 500);
  });
  it("keep the proxy's error without a cached offline page", async () => {
    const w = worker({ network: async () => new Response("bad gateway", { status: 502 }), offlineLang: null });
    assert.equal((await w.navigate("/")).status, 502);
  });
  it("show the copy when a card page waits for the network", async () => {
    for (const path of ["/", "/cards/3", "/cards/3/checkout"]) {
      const w = worker({ network: never, copy: true });
      const answer = w.navigate(path);
      await flush();
      assert.equal(w.timers.length, 1, path);
      assert.equal(w.timers[0].ms, 4000);
      w.timers[0].fn();
      assert.equal(await (await answer).text(), "offline page");
    }
  });
  it("wait for the network without a copy, or for another page", async () => {
    let w = worker({ network: never });
    w.navigate("/cards/3");
    await flush();
    assert.equal(w.timers.length, 0);
    for (const path of ["/cards/3/edit", "/cards/3/spend", "/brands", "/cards/4", "/cards/4/checkout"]) {
      w = worker({ network: never, copy: true });
      w.navigate(path);
      await flush();
      assert.equal(w.timers.length, 0, path);
    }
  });
  it("wait for the network after a form, once", async () => {
    const w = worker({ network: never, copy: true });
    // The worker leaves the POST to the browser; the server redirects it.
    assert.equal(w.navigate("/cards/3/transactions", "POST"), undefined);
    w.navigate("/cards/3");
    await flush();
    assert.equal(w.timers.length, 0);
    w.navigate("/cards/3");
    await flush();
    assert.equal(w.timers.length, 1);
  });
});

describe("images of the offline copy", () => {
  const images = ["/cards/3/barcode?v=2", "/brands/5/logo?v=3fa9c2e01b7d4e58"];
  it("come from the network", async () => {
    const w = worker({ network: async () => new Response("live") });
    for (const path of images) {
      assert.equal(await (await w.get(path)).text(), "live", path);
    }
  });
  it("come from the copy without network", async () => {
    const w = worker({ network: async () => Promise.reject(new TypeError("offline")) });
    for (const path of images) {
      w.stored.set(ORIGIN + path, new Response(`copy of ${path}`));
      assert.equal(await (await w.get(path)).text(), `copy of ${path}`, path);
    }
    assert.equal((await w.get("/brands/6/logo?v=ab")).type, "error");
  });
  it("come from the copy behind a proxy that cannot reach Kartenn", async () => {
    for (const status of [502, 503, 504]) {
      const w = worker({ network: async () => new Response("bad gateway", { status }) });
      for (const path of images) {
        w.stored.set(ORIGIN + path, new Response("copy"));
        assert.equal(await (await w.get(path)).text(), "copy", `${path} ${status}`);
      }
      // Without a copy, the proxy's answer.
      assert.equal((await w.get("/brands/6/logo?v=ab")).status, status);
    }
    const w = worker({ network: async () => new Response("error", { status: 500 }) });
    w.stored.set(ORIGIN + images[1], new Response("copy"));
    assert.equal((await w.get(images[1])).status, 500);
  });
  it("come from the copy when the network is silent", async () => {
    for (const path of images) {
      const w = worker({ network: never });
      w.stored.set(ORIGIN + path, new Response("copy"));
      const answer = w.get(path);
      await flush();
      assert.equal(w.timers.length, 1, path);
      assert.equal(w.timers[0].ms, 4000);
      w.timers[0].fn();
      assert.equal(await (await answer).text(), "copy", path);
    }
  });
  it("wait for a silent network without a copy", async () => {
    let answer;
    const network = new Promise((resolve) => (answer = resolve));
    const w = worker({ network: () => network });
    const response = w.get(images[1]);
    await flush();
    w.timers[0].fn();
    await flush();
    answer(new Response("live"));
    assert.equal(await (await response).text(), "live");
  });
  it("are the barcodes and the logos only", async () => {
    const w = worker({ network: async () => new Response("live") });
    for (const path of ["/brands/5", "/brands.css", "/cards/3/attachments/1", "/brands/5/logo/delete"]) {
      assert.equal(w.get(path), undefined, path);
    }
  });
});

describe("offline page language", () => {
  it("caches the page again in the language of the pages", async () => {
    const w = worker({ network: async () => new Response("page en", { headers: { "Content-Language": "en" } }) });
    await w.message({ offlineLang: "en" });
    assert.deepEqual(w.fetched, ["/offline"]);
    assert.equal(await w.stored.get("/offline").text(), "page en");
  });
  it("keeps the page already in that language", async () => {
    const w = worker({ network: async () => new Response("unexpected") });
    await w.message({ offlineLang: "fr" });
    await w.message("something else");
    assert.deepEqual(w.fetched, []);
  });
});

// pushData is the data of a push message with body.
const pushData = (body) => ({ json: () => JSON.parse(body) });

describe("push messages", () => {
  it("show the notification of the message", async () => {
    const w = worker({ network: never });
    const message = { title: "Fnac", body: "Expire dans 7 jours", url: `${ORIGIN}/cards/3`, tag: "card-3", lang: "fr" };
    await w.dispatch("push", { data: pushData(JSON.stringify(message)) });
    assert.equal(w.shown.length, 1);
    const { title, options } = w.shown[0];
    assert.equal(title, "Fnac");
    assert.equal(options.body, "Expire dans 7 jours");
    assert.equal(options.tag, "card-3");
    assert.equal(options.lang, "fr");
    assert.equal(options.icon, "/static/abc/icons/icon-192.png");
    assert.equal(options.data.url, `${ORIGIN}/cards/3`);
  });
  it("show a notification for a message that is not JSON", async () => {
    const w = worker({ network: never });
    await w.dispatch("push", { data: pushData("not json") });
    await w.dispatch("push", { data: null });
    assert.deepEqual(
      w.shown.map((n) => n.title),
      ["Kartenn", "Kartenn"],
    );
  });
});

describe("notification clicks", () => {
  const click = (w, url) => {
    let closed = false;
    const work = w.dispatch("notificationclick", {
      notification: { data: { url }, close: () => (closed = true) },
    });
    return work.then(() => closed);
  };
  it("open the page of the notification", async () => {
    const w = worker({ network: never });
    assert.equal(await click(w, `${ORIGIN}/cards/3`), true);
    // The reminders name a path of the site.
    await click(w, "/cards/4");
    assert.deepEqual(w.opened, [`${ORIGIN}/cards/3`, `${ORIGIN}/cards/4`]);
  });
  it("show the window already on the page", async () => {
    let focused = false;
    const w = worker({ network: never, windows: [{ url: `${ORIGIN}/cards/3`, focus: async () => (focused = true) }] });
    await click(w, `${ORIGIN}/cards/3`);
    assert.equal(focused, true);
    assert.deepEqual(w.opened, []);
  });
  it("never open a page of another site", async () => {
    const w = worker({ network: never });
    await click(w, "https://evil.example.org/phishing");
    await click(w, "javascript:alert(1)");
    await click(w, undefined);
    assert.deepEqual(w.opened, [`${ORIGIN}/`, `${ORIGIN}/`, `${ORIGIN}/`]);
  });
});

describe("subscription changes", () => {
  // server answers the POST of the worker with status.
  const server = (status, posted) => async (request, init) => {
    posted.push({ request, init });
    return new Response(null, { status });
  };
  it("send the new subscription to the server", async () => {
    const posted = [];
    const w = worker({ network: server(204, posted) });
    const subscription = {
      toJSON: () => ({ endpoint: "https://push.example.org/renewed", keys: { p256dh: "k", auth: "a" } }),
    };
    await w.dispatch("pushsubscriptionchange", { oldSubscription: {}, newSubscription: subscription });
    assert.deepEqual(w.subscribed, []);
    assert.equal(posted.length, 1);
    assert.equal(posted[0].request, "/push/subscriptions");
    assert.equal(posted[0].init.method, "POST");
    assert.deepEqual(JSON.parse(posted[0].init.body), {
      endpoint: "https://push.example.org/renewed",
      keys: { p256dh: "k", auth: "a" },
      lang: "en-GB",
    });
  });
  it("subscribe again with the key of the instance", async () => {
    const posted = [];
    const w = worker({ network: server(204, posted) });
    // Neither the old subscription nor a new one: the browser dropped it.
    await w.dispatch("pushsubscriptionchange", {});
    assert.equal(w.subscribed.length, 1);
    assert.equal(w.subscribed[0].userVisibleOnly, true);
    assert.deepEqual([...w.subscribed[0].applicationServerKey], [1, 2, 3]);
    assert.equal(JSON.parse(posted[0].init.body).endpoint, "https://push.example.org/new");
  });
  it("keep the subscription without a session", async () => {
    const posted = [];
    const w = worker({ network: server(401, posted) });
    await w.dispatch("pushsubscriptionchange", {});
    assert.equal(posted.length, 1);
    assert.equal(w.subscribed.length, 1);
  });
  it("fail when the server refuses the subscription", async () => {
    const w = worker({ network: server(500, []) });
    await assert.rejects(w.dispatch("pushsubscriptionchange", {}));
  });
  it("do nothing without the key of the instance", async () => {
    const w = worker({ network: async () => assert.fail("fetched"), vapidKey: "" });
    await w.dispatch("pushsubscriptionchange", {});
    assert.deepEqual(w.subscribed, []);
  });
});
