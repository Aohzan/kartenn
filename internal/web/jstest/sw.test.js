// Tests of sw.js with node --test: the script runs in a node:vm context
// with fakes of the worker's globals, its timers run by hand.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { describe, it } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../sw.js", import.meta.url), "utf8");
const ORIGIN = "https://kartenn.example.org";

// worker loads sw.js. network answers fetch; copy tells whether the offline
// copy of the cards exists; offlineLang is the language of the cached
// offline page, none when undefined.
function worker({ network, copy = false, offlineLang = "fr" }) {
  const listeners = {};
  const timers = [];
  const fetched = [];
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
    ASSETS: [],
    OFFLINE_URL: "/offline",
    self: {
      location: new URL(ORIGIN),
      addEventListener: (type, listener) => (listeners[type] = listener),
    },
    caches: {
      match: async (url) => stored.get(url),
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
  });
  vm.runInContext(source, context);

  // navigate returns the answer of the worker to a navigation to path.
  const navigate = (path) => {
    let answer;
    listeners.fetch({
      request: { method: "GET", mode: "navigate", url: ORIGIN + path },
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
  return { navigate, message, timers, fetched, stored };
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
  it("show the copy when a checkout screen waits for the network", async () => {
    for (const path of ["/", "/cards/3/checkout"]) {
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
    w.navigate("/cards/3/checkout");
    await flush();
    assert.equal(w.timers.length, 0);
    w = worker({ network: never, copy: true });
    w.navigate("/cards/3");
    await flush();
    assert.equal(w.timers.length, 0);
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
