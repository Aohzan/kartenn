// Offers of the card form: the known offers of the brand typed become
// buttons, the cheapest first, that fill the price paid from the face
// value and pick the provider; without a face value, they are listed.
// A brand with a default barcode format selects it in a new card, until
// the format is chosen by hand. Without JavaScript the offers of the
// brand of the page are listed as text.
"use strict";

document.addEventListener("DOMContentLoaded", () => {
  const form = document.querySelector("form[data-offers]");
  if (!form) {
    return;
  }
  const brand = form.querySelector("#brand");
  const face = form.querySelector("#face_value");
  const paid = form.querySelector("#price_paid");
  const hints = form.querySelector("#offer-hints");
  const format = form.querySelector("#barcode_format");
  if (!brand || !hints) {
    return;
  }
  const isNew = !form.querySelector("input[name=version]");
  const lang = form.dataset.lang;
  const money = new Intl.NumberFormat(lang, { style: "currency", currency: "EUR" });
  const percent = new Intl.NumberFormat(lang, { style: "percent", maximumFractionDigits: 1 });
  let formatTouched = false;

  // key is the identity of a name, as naming.Key computes it: NFC, lower
  // case, inner spaces collapsed, trimmed.
  const key = (s) => s.normalize("NFC").toLowerCase().split(/\s+/).filter(Boolean).join(" ");

  // cents reads an amount typed as "47,50" or "47.50"; NaN when invalid.
  const cents = (s) => {
    const m = s.replace(/[\s  €]/g, "").replace(",", ".").match(/^(\d+)(?:\.(\d{1,2}))?$/);
    return m ? Number(m[1]) * 100 + Number(((m[2] || "") + "00").slice(0, 2)) : NaN;
  };

  // option is the datalist entry of the brand typed.
  const option = () => {
    const name = key(brand.value);
    return [...form.querySelectorAll("#brand-list option")].find((o) => key(o.value) === name);
  };

  // offers parses "provider:discount:fee:min:max ..." (see OffersData),
  // the cheapest at the reference amount first.
  const offers = (o) =>
    (o?.dataset.offers || "")
      .split(" ")
      .filter(Boolean)
      .map((s) => {
        const [provider, discount, fee, min, max] = s.split(":").map(Number);
        return { provider, discount, fee, min, max };
      });

  // price is what a card costs with the offer, as Offer.Price computes it.
  const price = (value, o) => value - Math.floor((value * o.discount + 500) / 1000) + o.fee;
  const sells = (value, o) => (!o.min || value >= o.min) && (!o.max || value <= o.max);

  const hint = (text) => {
    const item = document.createElement("span");
    item.className = "field-hint";
    item.textContent = text;
    hints.append(item);
  };

  const render = () => {
    const f = option()?.dataset.format;
    if (isNew && format && !formatTouched && f && f !== "none") {
      format.value = f;
    }
    const value = cents(face?.value || "");
    const known = offers(option()).filter((o) => form.querySelector(`#provider-${o.provider}`));
    hints.replaceChildren();
    if (!(value > 0)) {
      for (const o of known) {
        const label = form.querySelector(`label[for="provider-${o.provider}"]`);
        hint(`${label.textContent} −${percent.format(o.discount / 1000)}`);
      }
      return;
    }
    const list = known.filter((o) => sells(value, o)).sort((a, b) => price(value, a) - price(value, b));
    if (known.length > 0 && list.length === 0) {
      hint(form.dataset.none);
    }
    for (const o of list) {
      const label = form.querySelector(`label[for="provider-${o.provider}"]`);
      const radio = form.querySelector(`#provider-${o.provider}`);
      const cost = price(value, o);
      const button = document.createElement("button");
      button.type = "button";
      button.className = "choice";
      const parts = [label.textContent, percent.format(o.discount / 1000), money.format(cost / 100)];
      let i = 0;
      button.textContent = form.dataset.apply.replace(/%s/g, () => parts[i++]);
      button.addEventListener("click", () => {
        paid.value = (cost / 100).toFixed(2).replace(".", form.dataset.decimal);
        radio.checked = true;
      });
      hints.append(button);
    }
  };

  // The hints are a live region: updated once typing pauses, not at each
  // key.
  let timer;
  const later = () => {
    clearTimeout(timer);
    timer = setTimeout(render, 400);
  };

  format?.addEventListener("change", () => {
    formatTouched = true;
  });
  brand.addEventListener("input", later);
  const now = () => {
    clearTimeout(timer);
    render();
  };
  brand.addEventListener("change", now);
  face?.addEventListener("input", later);
  face?.addEventListener("change", now);
  render();
});
