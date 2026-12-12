// Offline page, shown by the service worker for any page without network:
// from the copy of the cards of this device (snapshot.js), the list of the
// cards, or the card of /cards/{id} in the layout of its page: its codes
// first. Read only: no
// spending, no editing. Texts come from the page; the cards' own texts
// (amounts, dates) from the copy.
import { brandColors, cardOfPath, expired, localDay, logoChip, read } from "./snapshot.js";

const root = document.querySelector("[data-offline]");
const id = cardOfPath(location.pathname);

// The view is chosen before copy.js looks at the page.
const home = root.querySelector("[data-offline-home]");
const view = root.querySelector("[data-offline-card-view]");
if (id === null) {
  view.remove();
} else {
  home.remove();
  view.hidden = false;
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
    link.href = `/cards/${card.id}`;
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
    const brand = item.querySelector('[data-field="brand"]');
    const chip = logoChip(card, brand, 32, true);
    if (chip) {
      brand.parentElement.before(chip); // before the title, as on the home page
    }
    list.append(item);
  }
}

function showCard(snapshot) {
  const card = snapshot?.cards.find((c) => c.id === id);
  if (!card) {
    field(view, "offline-missing").hidden = false;
    for (const name of ["offline-frame", "offline-copy", "offline-pin", "offline-wake"]) {
      field(view, name).remove();
    }
    return;
  }
  paint(view, card);
  document.title = `${card.brand} · ${document.title}`;
  const brand = document.createElement("span");
  brand.textContent = card.brand;
  field(view, "offline-brand").replaceChildren(brand);
  const chip = logoChip(card, brand, 28, false);
  if (chip) {
    brand.before(chip, " "); // as on the card page
  }
  if (card.amount) {
    field(view, "offline-amount").textContent = card.amount;
    field(view, "offline-amount").hidden = false;
  }
  field(view, "offline-sub").textContent = card.sub;
  // The screen stays awake for a card to show only.
  field(view, "offline-wake").hidden = false;
  const wake = document.createElement("script");
  wake.src = root.dataset.wakeScript;
  document.head.append(wake);
  field(view, "offline-expired").hidden = !expired(card, localDay(new Date()));

  const code = field(view, "offline-code");
  const number = field(view, "offline-number");
  if (card.barcode) {
    const image = document.createElement("img");
    image.className = card.square ? "codes-barcode codes-barcode-square" : "codes-barcode";
    image.src = card.barcode; // from the cache of the service worker
    image.alt = card.barcodeAlt;
    code.prepend(image);
  }
  if (card.number) {
    number.value = card.number;
    number.textContent = card.numberGroups;
  } else {
    number.remove();
    field(view, "offline-copy").remove();
  }
  if (card.barcode || card.number) {
    field(view, "offline-frame").hidden = false;
  } else {
    field(view, "offline-frame").remove();
  }
  if (card.pin) {
    field(view, "offline-pin-value").value = card.pin;
    field(view, "offline-pin-value").textContent = card.pin;
    field(view, "offline-pin").hidden = false;
  } else {
    field(view, "offline-pin").remove();
  }
}

read()
  .catch(() => null)
  .then((snapshot) => (id === null ? showList(snapshot) : showCard(snapshot)));
