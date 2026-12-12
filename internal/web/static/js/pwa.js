// Installable web app: registers the service worker of /sw.js, which keeps
// the static files and the offline page. Loaded by every page.

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js", { scope: "/", updateViaCache: "none" }).catch(() => {
    // Not a secure context, or refused by the browser: the site works without it.
  });
  // The offline page follows the language of the pages (sw.js).
  navigator.serviceWorker.ready.then((registration) => {
    registration.active?.postMessage({ offlineLang: document.documentElement.lang });
  });
}
