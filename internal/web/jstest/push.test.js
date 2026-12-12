// Tests of static/js/push.js with node --test, browser APIs replaced by
// small fakes: no npm dependency.
import assert from "node:assert/strict";
import { beforeEach, describe, it } from "node:test";

import { current, subscribe, test, unsubscribe } from "../static/js/push.js";

const KEY = "BOWjbCwhKAwSemC3aAmFPLlHeaNDTLvXTzQ6chrJ2Am6iexPRqCmLLmB1iLCPdbjWzERuOXjXk4L3iAujBnqF7o";
const OTHER_KEY = "BMHcwAD9dI_ybH1fhKmhG_Kn0Hb6qkd2qKjQ0J9b1M1lrM0NKTgyEO7nC63QV1ugXZbGIYHmnd0xYiK6jLE-yC4";

// decode reads base64url, as the browser stores applicationServerKey.
const decode = (key) => Buffer.from(key, "base64url");

let log;
let state;

// storage is a fake of localStorage.
class Storage {
  #items = new Map();
  getItem(key) {
    return this.#items.has(key) ? this.#items.get(key) : null;
  }
  setItem(key, value) {
    this.#items.set(key, String(value));
  }
  removeItem(key) {
    this.#items.delete(key);
  }
}

// imports counts the fresh imports of push.js, whose refresh runs once.
let imports = 0;
const fresh = () => import(`../static/js/push.js?fresh=${++imports}`);

// subscriptionOf is a PushSubscription made with key.
function subscriptionOf(endpoint, key) {
  return {
    endpoint,
    options: { applicationServerKey: new Uint8Array(decode(key)).buffer },
    toJSON: () => ({ endpoint, expirationTime: null, keys: { p256dh: "p", auth: "a" } }),
    unsubscribe: async () => {
      log.push(`unsubscribe ${endpoint}`);
      state.subscription = null;
      return true;
    },
  };
}

beforeEach(() => {
  log = [];
  state = { subscription: null, permission: "granted", answer: "granted", status: 204 };
  const pushManager = {
    getSubscription: async () => state.subscription,
    subscribe: async (options) => {
      log.push(`subscribe ${Buffer.from(options.applicationServerKey).toString("base64url")}`);
      state.subscription = subscriptionOf("https://push.example.org/new", KEY);
      return state.subscription;
    },
  };
  const registration = { pushManager };
  Object.defineProperty(globalThis, "navigator", {
    configurable: true,
    value: { serviceWorker: { ready: Promise.resolve(registration), getRegistration: async () => registration } },
  });
  globalThis.window = globalThis;
  globalThis.PushManager = class {};
  globalThis.Notification = {
    get permission() {
      return state.permission;
    },
    requestPermission: async () => {
      log.push("requestPermission");
      state.permission = state.answer;
      return state.answer;
    },
  };
  globalThis.document = { documentElement: { lang: "fr" } };
  globalThis.localStorage = new Storage();
  globalThis.fetch = async (path, init) => {
    log.push(`POST ${path} ${init.body}`);
    return new Response(null, { status: state.status });
  };
});

describe("subscribe", () => {
  it("subscribes the device with the key and records it", async () => {
    assert.equal(await subscribe(KEY, 7), true);
    assert.equal(localStorage.getItem("kartenn.push.user"), "7");
    assert.deepEqual(log, [
      "requestPermission",
      `subscribe ${KEY}`,
      `POST /push/subscriptions {"endpoint":"https://push.example.org/new","expirationTime":null,"keys":{"p256dh":"p","auth":"a"},"lang":"fr"}`,
    ]);
  });
  it("keeps a subscription made with the key", async () => {
    state.subscription = subscriptionOf("https://push.example.org/old", KEY);
    await subscribe(KEY);
    assert.equal(log.length, 2);
    assert.match(log[1], /^POST \/push\/subscriptions \{"endpoint":"https:\/\/push.example.org\/old"/);
  });
  it("subscribes again when the key of the instance changed", async () => {
    state.subscription = subscriptionOf("https://push.example.org/old", OTHER_KEY);
    await subscribe(KEY);
    assert.deepEqual(log.slice(0, 3), ["requestPermission", "unsubscribe https://push.example.org/old", `subscribe ${KEY}`]);
  });
  it("stops when the user refuses", async () => {
    state.permission = "default";
    state.answer = "denied";
    assert.equal(await subscribe(KEY), false);
    assert.deepEqual(log, ["requestPermission"]);
  });
  it("fails when the server refuses", async () => {
    state.status = 400;
    await assert.rejects(subscribe(KEY), { status: 400 });
  });
});

describe("refresh", () => {
  it("records the subscription of the user who made it", async () => {
    const { refresh } = await fresh();
    state.subscription = subscriptionOf("https://push.example.org/a", KEY);
    localStorage.setItem("kartenn.push.user", "7");
    assert.equal((await refresh(7)).endpoint, "https://push.example.org/a");
    // Once per page.
    await refresh(7);
    assert.deepEqual(log, [
      `POST /push/subscriptions {"endpoint":"https://push.example.org/a","expirationTime":null,"keys":{"p256dh":"p","auth":"a"},"lang":"fr"}`,
    ]);
  });
  it("drops the subscription of another user", async () => {
    const { refresh } = await fresh();
    state.subscription = subscriptionOf("https://push.example.org/a", KEY);
    localStorage.setItem("kartenn.push.user", "8");
    assert.equal(await refresh(7), null);
    assert.deepEqual(log, ["unsubscribe https://push.example.org/a"]);
    assert.equal(localStorage.getItem("kartenn.push.user"), null);
  });
  it("does nothing without a subscription", async () => {
    const { refresh } = await fresh();
    assert.equal(await refresh(7), null);
    assert.deepEqual(log, []);
  });
});

describe("unsubscribe", () => {
  it("deletes the subscription on the server, then in the browser", async () => {
    state.subscription = subscriptionOf("https://push.example.org/a", KEY);
    localStorage.setItem("kartenn.push.user", "7");
    await unsubscribe();
    assert.deepEqual(log, [
      `POST /push/subscriptions/delete {"endpoint":"https://push.example.org/a"}`,
      "unsubscribe https://push.example.org/a",
    ]);
    assert.equal(localStorage.getItem("kartenn.push.user"), null);
  });
  it("unsubscribes in the browser when the server cannot", async () => {
    state.subscription = subscriptionOf("https://push.example.org/a", KEY);
    state.status = 404;
    await unsubscribe();
    assert.equal(log.at(-1), "unsubscribe https://push.example.org/a");
    globalThis.fetch = async () => Promise.reject(new TypeError("offline"));
    state.subscription = subscriptionOf("https://push.example.org/b", KEY);
    await unsubscribe();
    assert.equal(log.at(-1), "unsubscribe https://push.example.org/b");
  });
  it("does nothing without a subscription", async () => {
    await unsubscribe();
    assert.deepEqual(log, []);
  });
});

describe("current and test", () => {
  it("see no subscription without the permission", async () => {
    state.subscription = subscriptionOf("https://push.example.org/a", KEY);
    assert.equal((await current()).endpoint, "https://push.example.org/a");
    state.permission = "denied";
    assert.equal(await current(), null);
    await assert.rejects(test());
  });
  it("test asks for a notification to this device", async () => {
    state.subscription = subscriptionOf("https://push.example.org/a", KEY);
    await test();
    assert.deepEqual(log, [`POST /push/test {"endpoint":"https://push.example.org/a"}`]);
  });
});
