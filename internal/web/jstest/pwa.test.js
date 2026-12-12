// Tests of static/js/pwa.js with node --test: the module runs at import,
// against small fakes of the page and the browser. Without indexedDB nor
// caches, the offline copy (snapshot.js) is off.
import assert from "node:assert/strict";
import { beforeEach, describe, it } from "node:test";

const ORIGIN = "https://kartenn.example.org";
const OWNER = "kartenn.push.user";

let log;
let state;
let listeners;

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

class HTMLFormElement {
  constructor(action) {
    this.method = "post";
    this.action = action;
    this.dataset = {};
  }
  submit() {
    log.push(`submit ${new URL(this.action).pathname}`);
  }
}

beforeEach(() => {
  log = [];
  listeners = {};
  state = {
    subscription: {
      endpoint: "https://push.example.com/a",
      toJSON: () => ({ endpoint: "https://push.example.com/a", keys: { p256dh: "p", auth: "a" } }),
      unsubscribe: async () => {
        log.push("unsubscribe");
        return true;
      },
    },
  };
  const registration = { pushManager: { getSubscription: async () => state.subscription } };
  Object.defineProperty(globalThis, "navigator", {
    configurable: true,
    value: {
      serviceWorker: {
        register: async () => registration,
        ready: new Promise(() => {}),
        getRegistration: async () => registration,
      },
    },
  });
  globalThis.window = globalThis;
  globalThis.addEventListener = () => {};
  globalThis.PushManager = class {};
  globalThis.Notification = { permission: "granted" };
  globalThis.HTMLFormElement = HTMLFormElement;
  globalThis.localStorage = new Storage();
  globalThis.fetch = async (path, init) => {
    log.push(`POST ${path} ${JSON.parse(init.body).endpoint}`);
    return new Response(null, { status: 204 });
  };
});

// page imports pwa.js again in a page with the data attributes of body.
let pages = 0;
async function page(dataset) {
  globalThis.document = {
    documentElement: { lang: "fr" },
    body: { dataset },
    addEventListener: (type, listener) => (listeners[type] = listener),
    querySelectorAll: () => [],
  };
  await import(`../static/js/pwa.js?page=${++pages}`);
}

// until waits for the log to hold entry.
async function until(entry) {
  for (let i = 0; i < 100 && !log.includes(entry); i++) {
    await new Promise((resolve) => setImmediate(resolve));
  }
  assert.ok(log.includes(entry), `${entry} not in ${log}`);
}

describe("pwa.js", () => {
  it("records the subscription again on a page of its user", async () => {
    localStorage.setItem(OWNER, "7");
    await page({ user: "7" });
    await until("POST /push/subscriptions https://push.example.com/a");
  });
  it("deletes the subscription before logging out", async () => {
    localStorage.setItem(OWNER, "7");
    await page({ user: "7" });
    const form = new HTMLFormElement(`${ORIGIN}/auth/logout`);
    let prevented = false;
    listeners.submit({ target: form, defaultPrevented: false, preventDefault: () => (prevented = true) });
    assert.equal(prevented, true);
    await until("submit /auth/logout");
    const logout = log.slice(log.indexOf("POST /push/subscriptions/delete https://push.example.com/a"));
    assert.deepEqual(logout, ["POST /push/subscriptions/delete https://push.example.com/a", "unsubscribe", "submit /auth/logout"]);
    assert.equal(localStorage.getItem(OWNER), null);
  });
  it("drops the subscription on the login page", async () => {
    localStorage.setItem(OWNER, "7");
    await page({ signedOut: "" });
    await until("unsubscribe");
    assert.equal(localStorage.getItem(OWNER), null);
  });
});
