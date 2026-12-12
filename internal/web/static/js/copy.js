// Copy buttons: <button data-copy="<id>" data-copied="<done text>" hidden>,
// where the id is an input or a <data> element, whose value is copied.
// They stay hidden where the clipboard is not available.
"use strict";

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
