// Card codes, on the card page and its offline copy: keeps the screen on
// while the page is shown, with the Screen Wake Lock API, and says so in the
// pill that otherwise asks for full brightness (no web API sets it).
// Browsers release the lock when the page is hidden: it is requested again
// when the page comes back. offline.js loads it once the card is found.
"use strict";

const keepAwake = () => {
  const pill = document.querySelector("[data-wake]");
  if (!pill || !("wakeLock" in navigator)) {
    return;
  }
  const hint = pill.textContent;
  let lock = null;

  const request = async () => {
    try {
      lock = await navigator.wakeLock.request("screen");
      pill.textContent = pill.dataset.awake;
      lock.addEventListener("release", () => {
        pill.textContent = hint;
      });
    } catch {
      // Refused (battery saver, permissions policy): keep the hint.
      pill.textContent = hint;
    }
  };

  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible" && (lock === null || lock.released)) {
      request();
    }
  });
  request();
};

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", keepAwake);
} else {
  keepAwake();
}
