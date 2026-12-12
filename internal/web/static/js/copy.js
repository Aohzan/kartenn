// Copy buttons: <button data-copy="<id>" data-copied="<done text>" hidden>,
// where the id is an input or a <data> element, whose value is copied.
// They stay hidden where the clipboard is not available.
//
// Also the logos of the brands, loaded on the same pages: <img
// data-logo="<id>"> in a .logo-chip, where the id is the element of the
// brand's name, hidden from assistive technologies while the logo names
// the brand. A logo that does not load goes, and the name is read again,
// as without a logo.
"use strict";

function dropLogo(image) {
  document.getElementById(image.dataset.logo)?.removeAttribute("aria-hidden");
  (image.closest(".logo-chip") ?? image).remove();
}

// Errors do not bubble: caught on the way down, for the logos that fail
// from now on (lazy ones included).
document.addEventListener(
  "error",
  (event) => {
    if (event.target instanceof HTMLImageElement && event.target.dataset.logo !== undefined) {
      dropLogo(event.target);
    }
  },
  true,
);

document.addEventListener("DOMContentLoaded", () => {
  // The logos that failed before this script ran.
  for (const image of document.querySelectorAll("img[data-logo]")) {
    if (image.complete && image.naturalWidth === 0) {
      dropLogo(image);
    }
  }
});

document.addEventListener("DOMContentLoaded", () => {
  if (!navigator.clipboard) {
    return;
  }
  for (const button of document.querySelectorAll("button[data-copy]")) {
    const input = document.getElementById(button.dataset.copy);
    if (!input) {
      continue;
    }
    button.hidden = false;
    button.addEventListener("click", () => {
      navigator.clipboard.writeText(input.value).then(() => {
        button.textContent = button.dataset.copied;
      });
    });
  }
});
