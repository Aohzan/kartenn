// Spending forms, on the spending page and the card page: the balance after
// the spending shows below the amount once it is typed, and a button fills
// in the whole balance. The keypad of the spending page types cents, as at a
// cash register ("1", "7", "6", "0" is 17.60). A form is sent once: a second
// tap does not record the spending twice. Without JavaScript the amount
// field is a plain decimal input.
"use strict";

document.addEventListener("DOMContentLoaded", () => {
  const form = document.querySelector("form[data-keypad]");
  if (!form) {
    return;
  }
  const input = form.querySelector("#amount");
  const after = form.querySelector("#spend-after");
  const keypad = form.querySelector(".keypad");
  const fill = form.querySelector("button[data-fill]");
  const balance = Number(form.dataset.balance);
  const money = new Intl.NumberFormat(form.dataset.lang, { style: "currency", currency: "EUR" });
  const decimal = form.dataset.decimal;
  const max = 99999999;

  // cents reads the amount typed: "17,6" or "17.60" is 1760.
  const cents = () => {
    const m = input.value.replace(/[\s  €]/g, "").replace(",", ".").match(/^(\d*)(?:\.(\d{0,2}))?$/);
    if (!m || (m[1] === "" && !m[2])) {
      return 0;
    }
    return Number(m[1] || "0") * 100 + Number(((m[2] || "") + "00").slice(0, 2));
  };

  const show = (c) => {
    input.value = c === 0 ? "" : (c / 100).toFixed(2).replace(".", decimal);
    update();
  };

  const update = () => {
    const c = cents();
    if (c > balance) {
      after.textContent = form.dataset.over.replace("%s", money.format((c - balance) / 100));
      after.classList.add("spend-over");
    } else {
      after.textContent = form.dataset.after.replace("%s", money.format((balance - c) / 100));
      after.classList.remove("spend-over");
    }
  };

  fill.hidden = false;
  if (keypad) {
    keypad.hidden = false;
    // The keypad replaces the keyboard of the phone.
    input.setAttribute("inputmode", "none");
    keypad.addEventListener("click", (event) => {
      const key = event.target.closest("button[data-key]");
      if (!key) {
        return;
      }
      const c = cents();
      if (key.dataset.key === "back") {
        show(Math.floor(c / 10));
      } else {
        show(Math.min(c * 10 ** key.dataset.key.length + Number(key.dataset.key), max));
      }
    });
  }
  fill.addEventListener("click", () => show(balance));
  input.addEventListener("input", update);
  // No update on load: the balance the server wrote stays, and the live
  // region says nothing until the amount changes.

  const submit = form.querySelector('button[type="submit"]');
  let sent = false;
  form.addEventListener("submit", (event) => {
    if (sent) {
      event.preventDefault();
      return;
    }
    sent = true;
    submit.disabled = true;
  });
  // Back to this page from the history: the form can be sent again.
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) {
      sent = false;
      submit.disabled = false;
    }
  });
});
