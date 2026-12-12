// Settings page: the switches of this device, for the offline copy and the
// notifications, and their state. Texts come from the data attributes of
// their panels.
import * as push from "./push.js";
import { keep, optedIn, setOptIn, supported } from "./snapshot.js";

const user = document.body.dataset.user;

// toggle runs action on a click of the switch, one at a time.
// aria-disabled, not disabled: the switch keeps the focus meanwhile.
function toggle(button, action) {
  button.addEventListener("click", async () => {
    if (button.getAttribute("aria-disabled") === "true") {
      return;
    }
    button.setAttribute("aria-disabled", "true");
    try {
      await action();
    } finally {
      button.removeAttribute("aria-disabled");
    }
  });
}

const offline = document.querySelector("[data-offline-setting]");
if (offline && user) {
  const button = offline.querySelector("[data-offline-switch]");
  const status = offline.querySelector("[data-offline-status]");
  const texts = offline.dataset;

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
    toggle(button, async () => {
      await setOptIn(user, !optedIn(user));
      await show();
    });
    show();
  } else {
    status.textContent = texts.unsupported;
  }
}

const notifications = document.querySelector("[data-push-setting]");
if (notifications && user) {
  const button = notifications.querySelector("[data-push-switch]");
  const status = notifications.querySelector("[data-push-status]");
  const testButton = notifications.querySelector("[data-push-test]");
  const texts = notifications.dataset;

  const show = (subscription) => {
    button.setAttribute("aria-checked", String(Boolean(subscription)));
    testButton.hidden = !subscription;
    if (subscription) {
      status.textContent = texts.enabled;
    } else {
      status.textContent = Notification.permission === "denied" ? texts.denied : texts.off;
    }
  };
  const failed = () => {
    status.textContent = texts.error;
  };

  if (push.supported()) {
    button.hidden = false;
    // The subscription of another user is dropped (pwa.js does the same).
    push.refresh(user).then(show, failed);
    toggle(button, async () => {
      const on = button.getAttribute("aria-checked") === "true";
      status.textContent = texts.pending;
      try {
        if (on) {
          await push.unsubscribe();
        } else {
          await push.subscribe(texts.key, user);
        }
        show(await push.current());
      } catch {
        failed();
      }
    });
    toggle(testButton, async () => {
      try {
        await push.test();
        status.textContent = texts.sent;
      } catch {
        failed();
      }
    });
  } else {
    status.textContent = texts.unsupported;
  }
}
