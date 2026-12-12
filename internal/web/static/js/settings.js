// Settings page: the switch of the offline copy of this device, and the
// state of the copy. Texts come from the data attributes of the panel.
import { keep, optedIn, setOptIn, supported } from "./snapshot.js";

const panel = document.querySelector("[data-offline-setting]");
const user = document.body.dataset.user;
if (panel && user) {
  const button = panel.querySelector("[data-offline-switch]");
  const status = panel.querySelector("[data-offline-status]");
  const texts = panel.dataset;

  const show = async () => {
    const on = optedIn(user);
    button.setAttribute("aria-checked", String(on));
    if (!on) {
      status.textContent = texts.off;
      return;
    }
    status.textContent = texts.pending;
    try {
      const snapshot = await keep(user);
      status.textContent = snapshot ? `${snapshot.count} · ${snapshot.updated}` : texts.error;
    } catch {
      status.textContent = texts.error;
    }
  };

  if (supported()) {
    button.hidden = false;
    // aria-disabled, not disabled: the switch keeps the focus meanwhile.
    button.addEventListener("click", async () => {
      if (button.getAttribute("aria-disabled") === "true") {
        return;
      }
      button.setAttribute("aria-disabled", "true");
      try {
        await setOptIn(user, !optedIn(user));
        await show();
      } finally {
        button.removeAttribute("aria-disabled");
      }
    });
    show();
  } else {
    status.textContent = texts.unsupported;
  }
}
