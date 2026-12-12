// Every page: registers the service worker of /sw.js, which keeps the
// static files and the offline page, and keeps the offline copy of the
// cards of this device (snapshot.js): refreshed while a user who opted in
// browses, erased with the opt-in at logout and on the login page, where
// the session is over. The subscription of the device to the
// notifications (push.js) is recorded again with the session of the user
// who made it, and deleted at logout and on the login page.
import { refresh, unsubscribe } from "./push.js";
import { clear, keep, markStale } from "./snapshot.js";

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js", { scope: "/", updateViaCache: "none" }).catch(() => {
    // Not a secure context, or refused by the browser: the site works without it.
  });
  // The offline page follows the language of the pages (sw.js).
  navigator.serviceWorker.ready.then((registration) => {
    registration.active?.postMessage({ offlineLang: document.documentElement.lang });
  });
}

// RETRY is the delay before the login page tries again to erase a copy
// whose database another page kept open.
const RETRY = 2000;
// SUBMIT_TIMEOUT is how long a logout may take before it can be sent again.
const SUBMIT_TIMEOUT = 10000;

async function eraseAll() {
  while (!(await clear())) {
    await new Promise((resolve) => setTimeout(resolve, RETRY));
  }
}

const { user, signedOut } = document.body.dataset;
if (signedOut !== undefined) {
  eraseAll();
  unsubscribe().catch(() => {
    // No service worker: no subscription.
  });
} else if (user) {
  keep(user).catch(() => {
    // Network or storage error: the previous copy stays.
  });
  refresh(user).catch(() => {
    // Network error: the next page tries again.
  });
}

// Logging out erases the copy and the subscription first; any other form
// may change a card.
document.addEventListener("submit", (event) => {
  const form = event.target;
  if (!(form instanceof HTMLFormElement) || form.method !== "post" || event.defaultPrevented) {
    return;
  }
  if (new URL(form.action).pathname !== "/auth/logout") {
    markStale();
    return;
  }
  event.preventDefault();
  if (form.dataset.erasing) {
    return;
  }
  form.dataset.erasing = "1";
  Promise.allSettled([clear(), unsubscribe()]).finally(() => {
    try {
      form.submit();
    } catch {
      delete form.dataset.erasing;
      return;
    }
    // Still here after a while: the logout did not go through (no network).
    setTimeout(() => delete form.dataset.erasing, SUBMIT_TIMEOUT);
  });
});

// A page back from the history (back-forward cache) may log out again.
window.addEventListener("pageshow", () => {
  for (const form of document.querySelectorAll("form[data-erasing]")) {
    delete form.dataset.erasing;
  }
});
