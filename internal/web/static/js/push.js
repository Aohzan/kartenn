// Web Push of this device: subscribes it with the VAPID key of the
// instance (data-key of the settings page) and sends the subscription to
// the server, which sends the reminders to it while the session lasts.
// Every page of the user who subscribed records it again, with the
// current session (pwa.js); logging out deletes it, and the login page
// drops it from the browser.

// TIMEOUT bounds the wait for the service worker and the server.
const TIMEOUT = 10000;
// OWNER is the localStorage key of the id of the user who subscribed this
// device: a subscription left by another user is dropped, never recorded
// for the user logged in.
const OWNER = "kartenn.push.user";

// storage is localStorage, undefined when the browser refuses it.
function storage() {
  try {
    return globalThis.localStorage ?? undefined;
  } catch {
    return undefined;
  }
}

export const supported = () =>
  "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;

// registration is the service worker of the site, undefined when none.
const registration = () => (supported() ? navigator.serviceWorker.getRegistration("/") : Promise.resolve(undefined));

// active waits for the service worker to be active, at most TIMEOUT.
const active = () =>
  Promise.race([
    navigator.serviceWorker.ready,
    new Promise((_, reject) => setTimeout(() => reject(new Error("no service worker")), TIMEOUT)),
  ]);

// post sends a JSON body to the server; it fails with the status of an
// answer that is not ok.
async function post(path, body) {
  const response = await fetch(path, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(TIMEOUT),
  });
  if (!response.ok) {
    throw Object.assign(new Error(`${path}: ${response.status}`), { status: response.status });
  }
}

// decodeKey decodes a key in base64url.
const decodeKey = (key) =>
  Uint8Array.from(atob(key.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

// sameKey tells whether a subscription was made with the key.
const sameKey = (buffer, key) => {
  const bytes = buffer ? new Uint8Array(buffer) : new Uint8Array();
  return bytes.length === key.length && bytes.every((b, i) => b === key[i]);
};

// record sends the subscription and the language of the pages: the
// texts of a user without a language setting follow it.
const record = (subscription) =>
  post("/push/subscriptions", { ...subscription.toJSON(), lang: document.documentElement.lang });

// current returns the subscription of this device, null when there is
// none or when notifications are not allowed.
export async function current() {
  if (!supported() || Notification.permission !== "granted") {
    return null;
  }
  const reg = await registration();
  return (await reg?.pushManager.getSubscription()) ?? null;
}

// subscribe asks for the permission, subscribes the device with key and
// records it on the server for user. It returns false when the user
// refuses. Call it from a click: browsers ask only then.
export async function subscribe(key, user) {
  if ((await Notification.requestPermission()) !== "granted") {
    return false;
  }
  const reg = await active();
  const serverKey = decodeKey(key);
  let subscription = await reg.pushManager.getSubscription();
  // Subscribed with another key, as the instance's changed: subscribe again.
  if (subscription && !sameKey(subscription.options.applicationServerKey, serverKey)) {
    await subscription.unsubscribe();
    subscription = null;
  }
  subscription ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: serverKey });
  await record(subscription);
  storage()?.setItem(OWNER, String(user));
  return true;
}

let refreshing;

// refresh records the subscription of the device again, with its current
// keys and the session of user, who subscribed it, and returns it. A
// subscription of another user is dropped. null when there is none. Once
// per page: the next calls return the same promise.
export function refresh(user) {
  refreshing ??= (async () => {
    const subscription = await current();
    if (!subscription) {
      return null;
    }
    if (storage()?.getItem(OWNER) !== String(user)) {
      await drop(subscription);
      return null;
    }
    await record(subscription);
    return subscription;
  })();
  return refreshing;
}

// drop deletes the subscription in the browser only, and its owner.
async function drop(subscription) {
  storage()?.removeItem(OWNER);
  await subscription.unsubscribe();
}

// unsubscribe deletes the subscription of the device: on the server, then
// in the browser, whose push service then refuses the messages still sent
// to it.
export async function unsubscribe() {
  const reg = await registration();
  const subscription = await reg?.pushManager.getSubscription();
  if (!subscription) {
    return;
  }
  await post("/push/subscriptions/delete", { endpoint: subscription.endpoint }).catch(() => {
    // Offline, logged out, or another user's device: the push service
    // tells the server.
  });
  await drop(subscription);
}

// test asks the server to send a test notification to this device.
export async function test() {
  const subscription = await current();
  if (!subscription) {
    throw new Error("not subscribed");
  }
  await post("/push/test", { endpoint: subscription.endpoint });
}
