// Offline page, shown by the service worker for any page without network:
// from the copy of the cards of this device (snapshot.js), the list of the
// cards, or the checkout screen of /cards/{id}/checkout. Read only: no
// spending, no editing. Texts come from the page; the cards' own texts
// (amounts, dates) from the copy.
import { brandColors, checkoutCard, expired, localDay, read } from "./snapshot.js";

const root = document.querySelector("[data-offline]");
const id = checkoutCard(location.pathname);

// The view is chosen before copy.js and checkout.js look at the page.
const home = root.querySelector("[data-offline-home]");
const checkout = root.querySelector("[data-offline-checkout]");
if (id === null) {
  checkout.remove();
} else {
  home.remove();
  checkout.hidden = false;
  document.body.classList.add("checkout-body");
}

const field = (scope, name) => scope.querySelector(`[data-${name}]`);

function paint(element, card) {
  for (const [name, value] of Object.entries(brandColors(card) ?? {})) {
    element.style.setProperty(name, value);
  }
}

function showList(snapshot) {
  if (!snapshot) {
    return; // the page says that there is no copy
  }
  field(home, "offline-none").remove();
  field(home, "offline-cards").hidden = false;
  field(home, "offline-updated").textContent = `${snapshot.count} · ${snapshot.updated}`;
  const list = field(home, "offline-list");
  const template = root.querySelector("[data-offline-card]");
  const today = localDay(new Date());
  for (const card of snapshot.cards) {
    const item = template.content.cloneNode(true);
    const link = item.querySelector("a");
    link.href = `/cards/${card.id}/checkout`;
    paint(link, card);
    if (expired(card, today)) {
      link.classList.add("stack-card-off");
      const note = document.createElement("span");
      note.className = "visually-hidden";
      note.textContent = root.dataset.expired;
      item.querySelector('[data-field="sub"]').after(note);
    }
    const texts = {
      brand: card.brand,
      sub: card.sub,
      amount: card.amount ?? "",
      last4: card.last4 ? `•••• ${card.last4}` : "",
      wallet: card.wallet,
    };
    for (const [name, text] of Object.entries(texts)) {
      item.querySelector(`[data-field="${name}"]`).textContent = text;
    }
    list.append(item);
  }
}

function showCheckout(snapshot) {
  const card = snapshot?.cards.find((c) => c.id === id);
  if (!card) {
    field(checkout, "offline-missing").hidden = false;
    for (const name of ["offline-frame", "offline-copy", "offline-pin"]) {
      field(checkout, name).remove();
    }
    return;
  }
  paint(checkout, card);
  document.title = `${card.brand} · ${document.title}`;
  field(checkout, "offline-brand").textContent = card.brand;
  field(checkout, "offline-detail").textContent = card.detail;
  field(checkout, "offline-expired").hidden = !expired(card, localDay(new Date()));

  const code = field(checkout, "offline-code");
  const number = field(checkout, "offline-number");
  if (card.barcode) {
    const image = document.createElement("img");
    image.className = card.square ? "checkout-barcode checkout-barcode-square" : "checkout-barcode";
    image.src = card.barcode; // from the cache of the service worker
    image.alt = card.barcodeAlt;
    code.prepend(image);
  }
  if (card.number) {
    number.value = card.number;
    number.textContent = card.numberGroups;
  } else {
    number.remove();
    field(checkout, "offline-copy").remove();
  }
  if (card.barcode || card.number) {
    field(checkout, "offline-frame").hidden = false;
  } else {
    field(checkout, "offline-frame").remove();
  }
  if (card.pin) {
    field(checkout, "offline-pin-value").value = card.pin;
    field(checkout, "offline-pin-value").textContent = card.pin;
    field(checkout, "offline-pin").hidden = false;
  } else {
    field(checkout, "offline-pin").remove();
  }
}

read()
  .catch(() => null)
  .then((snapshot) => (id === null ? showList(snapshot) : showCheckout(snapshot)));
