# AGENTS.md

Kartenn (Breton for "card") is a small self-hosted web app to manage gift
cards, vouchers and loyalty cards bought at a discount (The Corner, HelloCSE,
Swile...), shared between users through wallets. Mobile-first PWA, usable
offline at the checkout, with an MCP server so that an AI assistant can record
cards from confirmation emails. Status: early development, nothing released.

## Stack

- Go, one static binary in one distroless container; the standard library
  first (`net/http` routing, `html/template`, `embed`). Every new dependency
  needs a reason: the goal is a handful of direct dependencies.
- SQLite through `database/sql` (`modernc.org/sqlite`, no CGO). Keep SQL
  portable: PostgreSQL (`pgx`) may come later, with one migrations folder per
  database.
- Planned libraries: `coreos/go-oidc` + `x/oauth2` (login), `go-webauthn`
  (passkeys, phase 2), `modelcontextprotocol/go-sdk` (MCP), `boombuler/barcode`
  (barcodes rendered on the server). Web Push uses the standard library
  (`internal/webpush`), not `SherClockHolmes/webpush-go`.
- UI: server-rendered pages, a few small JS files (service worker, wake lock),
  no npm in the application. `package.json` only holds the release tooling.

## Layout

| Path | Content |
| --- | --- |
| `cmd/kartenn/` | Entry point: `serve` (default), `healthcheck` (the image's HEALTHCHECK: no shell nor curl in it), `rotate-key` (seals the codes and the push keys again with `KARTENN_ENCRYPTION_KEY`, opening them with `KARTENN_ENCRYPTION_OLD_KEYS`), `version` |
| `internal/config/` | `KARTENN_*` environment variables, validated at startup |
| `internal/db/` | SQLite connection (WAL, foreign keys, UTC times) and the embedded migrations, `migrations/sqlite/NNNN_description.sql`, with the Go steps SQL cannot do (`steps.go`, run in the migration's transaction after its SQL) |
| `internal/naming/` | `Key`, the identity of a brand or provider name (NFC, Unicode lower case, inner spaces collapsed), the default colors and `LogoHash`, the name of a logo's content in its URL; a leaf package, used by the migrations |
| `internal/auth/` | OIDC login (`oidc.go`: discovery on first use, PKCE, state, nonce) and the users and sessions in the database (`store.go`); `authtest/` serves a fake provider for the tests |
| `internal/i18n/` | Message catalogs `locales/fr.json` and `locales/en.json`; language from the user's setting, then the `kartenn_lang` cookie (the choice of a browser without session), then `Accept-Language`, then French; the switch of the footer (`POST /language`, `language.go`) sets both, or clears both (`users.locale` NULL) for the browser's language, each catalog naming itself in `language.name`. `{{.L.N "key" n}}` picks `key.one` or `key.other`, `{{.L.Date (local t)}}` formats with `format.date` in `KARTENN_TIMEZONE` |
| `internal/wallet/` | Wallets, members and invite links (`Store`); every method takes the acting user and checks the membership in its transaction. `Lock` and `RoleIn` let other stores do the same |
| `internal/card/` | Cards (`Store`), with the same membership checks: a non-member gets `ErrNotFound`. Codes sealed by `internal/secret`, never logged; spending (`spend.go`), attachments (`attachment.go`), key rotation (`rotate.go`) |
| `internal/catalog/` | Instance-wide reference data, any logged in user edits it: brands (`brand.go`: color, default barcode format, logo in the database), providers (`provider.go`) and their offers (`offer.go`, one per provider and brand). `EnsureBrand` finds or creates a card's brand in the card's transaction |
| `internal/secret/` | `Keyring`: AES-256-GCM under keys derived with HKDF from `KARTENN_ENCRYPTION_KEY`, the key id first in every ciphertext, a purpose bound to each; the HMAC of the numbers |
| `internal/webpush/` | Web Push with the standard library: the payload encrypted for a subscription (RFC 8291), the VAPID header (RFC 8292), `Client.Send` (`ErrGone` for 404 and 410), `PublicClient`, which refuses the addresses that are not public (its errors never hold the endpoint); `webpushtest/` fakes the browsers and their push service for the tests, decrypting the payloads |
| `internal/notify/` | The VAPID key (created at first start, sealed) and the devices of the users, `push_subs` (`Store`: keys sealed under a purpose bound to the endpoint, bound to the session that subscribed them, at most `MaxDevices` per user, a device subscribed again by another user moves to them); `Push` sends a `Notification`, records the outcome and deletes the gone devices and those failing for `FailingFor`; the reminder settings, `notify_prefs` (`prefs.go`), and the daily expiry reminders (`reminder.go`: `Reminders.Run` in the serve process, `Send` claims each reminder in `notifications` before sending it) |
| `internal/apikey/` | API keys of the users (`Store`: `ktn_<prefix>_<secret>`, the SHA-256 of the secret only, read-only unless `CanWrite`, revoked keys keep their row), `api_call_log`, the log of their calls (tool, card, outcome, never the arguments), kept `LogRetention`, and `api_uploads`, the single-use upload URLs of the attachments and the brand logos (`upload.go`: `PrepareUpload`, `PrepareLogoUpload`, `ClaimUpload`, `ReleaseUpload`) |
| `internal/mcpserver/` | The MCP server (`modelcontextprotocol/go-sdk`), mounted by `internal/web` at `/mcp`: Streamable HTTP, stateless, JSON responses, behind `auth.RequireBearerToken` with the API keys. Tools registered with `addTool` (arguments decoded and checked by Kartenn, not by the SDK, so that no error repeats a value; errors mapped by `errorText`; every call logged), read tools (`read.go`), write tools (`write.go`), catalog write tools (`catalog.go`), the upload URLs (`upload.go`, `POST /mcp/upload/{token}`) the prompt (`prompt.go`) and the rate limits (`limit.go`: token buckets per key and per address of the failed attempts); `readOnly` hides the write tools and the prompt from a read-only key |
| `internal/money/` | `Parse`, the amounts typed in euros, into cents; `ParsePercent`, the discounts in percent, into thousandths |
| `internal/barcode/` | The formats drawn (`boombuler/barcode`), `Check` of a value, `PNG` black on white with a quiet zone. Its errors never repeat a value |
| `internal/web/` | Routes, security headers, web app manifest, service worker and offline page (`pwa.go`, `sw.js`), offline copy of the cards (`snapshot.go`), settings page (`settings.go`), API keys page (`apikeys.go`, the new key carried once to the page by a short-lived cookie, as invite links), push subscriptions of the devices (`push.go`, JSON, `requireSession`), login pages and session cookies (`auth.go`), wallet and invite pages (`wallets.go`), home and card pages (`cards.go`, `/cards/{id}/checkout`, the former checkout screen, redirects to the card page), spending pages (`spend.go`), attachment upload and download (`attachments.go`), barcode PNG (`barcode.go`), brand pages, logos and `/brands.css` (`brands.go`), provider and offer pages (`offers.go`), `templates/` (`layout.html` with the shared `brand-tile`, `catalog-tabs` and `offer-meta`, which takes `(args "L" $.L "Offer" .)`, one file per page defining `title` and `main`; `error.html` for the translated 403, 404, 405 and 500), `static/` (CSS, self-hosted fonts with their OFL licenses, icons, `js/` loaded with `defer` by the pages that need it, each page working without it but for the offline features; `pwa.js`, `snapshot.js`, `offline.js`, `push.js` and `settings.js` are ES modules) |
| `internal/web/jstest/` | `node --test` of `static/js/snapshot.js`, `static/js/push.js`, `static/js/pwa.js` (imported again per page, with a query string) and of `sw.js` (run in a `node:vm` context), browser APIs replaced by small fakes: no npm dependency, no DOM. `TestScriptsFindTheirElements` checks that the data attributes the page scripts look for are in their pages |
| `dev/` | Local development: `compose.yaml` runs Dex with `dex.yaml` (client `kartenn`, user `alice@example.org` / `password`); `icons/` draws the PNG icons of the manifest from the mark of `favicon.svg` (`mise run icons`) |
| `Dockerfile` | Static build, `distroless/static:nonroot`, data in `/data`. Podman drops `HEALTHCHECK` from OCI images: a compose file sets `healthcheck: test: ["CMD", "/usr/local/bin/kartenn", "healthcheck"]` itself |
| `.github/workflows/ci.yml` | Lint, tests (Go `oldstable` and `stable`), image build, release, image publication, Dependabot merge |
| `.github/workflows/image.yml` | Image build, called by the CI; publishes `ghcr.io/aohzan/kartenn` for a release |

## Database

- A schema change is a new migration file, never an edit of an applied one:
  `Migrate` applies the missing versions at startup, each in a transaction,
  and refuses a database newer than the binary.
- Keep the SQL of the Go code portable to PostgreSQL (no SQLite-only
  functions or `INSERT OR ...`); only the migrations are per database.
  Placeholders are numbered, `$1, $2...` (never `?`): the SQLite driver
  binds them by position, as pgx does.
- Times are stored in UTC in `TIMESTAMP` columns and scan into `time.Time`;
  pages show them in `KARTENN_TIMEZONE` (template function `local`).
- A transaction that changes the members of a wallet, its roles or its
  invites, or deletes it, starts with `UPDATE wallets SET id = id WHERE id =
  $1` (`lockWallet`): on PostgreSQL, the checks of concurrent transactions
  on the same wallet (at least one owner...) then see each other's changes.
- Deleting a user must delete their personal wallet explicitly:
  `wallets.created_by` is `ON DELETE SET NULL`, which would orphan it. Its
  cards first: `cards.wallet_id` is `ON DELETE RESTRICT`.
- Amounts are integer cents (`INTEGER`), in EUR; a calendar date such as
  an expiry is a `DATE` column at 00:00 UTC, shown without time zone
  conversion.

## Domain rules

- A card belongs to exactly one wallet. Every user has a personal wallet;
  shared wallets have owners and members. Every member views, spends, edits
  and archives the wallet's cards; deleting a card, or moving it to another
  wallet, is for its creator and the wallet owners.
- A user gets a personal wallet at first login (migration 0002 created
  those of the users before it). It is never shared, left nor deleted. A
  shared wallet keeps at least one owner: owners promote and demote owners,
  never the last one, who promotes a member before leaving.
- Owners delete a shared wallet (after a confirmation page), and its last
  member leaving deletes it. A wallet that holds cards can be neither
  deleted nor left by its last member: `deletable` in `internal/wallet` is
  the one function that decides, from the `cards` table.
- Invite links: a random token (`rand.Text`), stored as its SHA-256, valid
  `wallet.InviteTTL`, single use, revocable by the owners, shown once to the
  owner who creates it, and working only while that owner owns the wallet.
  Joining requires to log in; a member who opens a link leaves it unused.
  Logs name the route pattern, never the path of an invite.
- A user who is not a member of a wallet gets 404 on all its routes, as for
  a wallet that does not exist; a member gets 403 for the owners' actions.
- Card kinds: gift card (balance = face value minus its transactions), voucher
  (single use, no balance), loyalty card (number and barcode only). A card
  keeps its kind. Edits carry the card's `version`: an old one is a conflict.
- Brands are shared by the whole instance: any logged in user creates,
  edits and deletes them (a family instance; before the project is
  announced publicly, renaming, deleting and logos should move to
  admins). Every change records `updated_by`, and the web layer and the
  MCP tools log it with the user's id and the old -> new values. Names
  are unique by `naming.Key`, stored in `name_key` (computed by Go: SQL cannot
  normalize); a unique violation is `name.taken`, never a 500. A card
  names its brand; the card's transaction finds it by key or creates it
  implicit, in a palette color, and locks it: a brand with cards is not
  deleted (`catalog.ErrInUse`), and an implicit brand that nobody edited
  goes with its last card (`DropImplicitBrand`). Brand edits carry a
  `version` and lock the row. Logos are PNG or JPEG sniffed from the
  content (no SVG; no WebP, which the standard library does not decode),
  decoded whole, at most `catalog.MaxLogoSize` and `catalog.MaxLogoSide`
  pixels per side, served `private` and `immutable` under `?v=<hash>`
  (`logoURL`, template function `logo`): `brands.logo_hash`, the
  `naming.LogoHash` of the content, set with the logo. Never the brand's
  version in that URL: SQLite gives a deleted brand's id again and the
  version starts again at 1, so a cache kept a year would show the old
  logo. Deleting a logo asks first (`confirm.html`). A card shows its
  brand's logo (`card.Card.BrandLogo`, the logo's hash, empty without
  one; `cardView.LogoURL`) on the home stack, its hero and the offline
  views, in a white `logo-chip` whatever the brand color, with `width`
  and `height` (lazy in lists), its alt the brand's name; the name stays
  visible next to it, `aria-hidden` so that it is said once. The `img`
  names the name's element in `data-logo`: when the logo does not load,
  `js/copy.js` removes the chip and reads the name again (`logoChip` does
  the same offline). Without a logo, the name stands alone.
- Providers (name, site, fees and limits as free text) and offers are
  shared the same way (`updated_by`, logs of old -> new values, provider
  names unique by `naming.Key`). An offer's `checked_on` is at most
  tomorrow in UTC; deleting an offer asks first. An offer is a provider's discount on a brand (in
  thousandths, as `Card.Discount`), a fee per card, the face values sold
  and the day it was last checked; `Offer.Price` is what a card costs with
  it. A card may name the provider it was bought from (gift cards and
  vouchers); the card form lists the brand's offers, which `js/offers.js`
  turns into buttons filling the price paid (`brandOffers.OffersData`). A
  brand or a provider with offers or cards is not deleted: the
  transactions that add a reference lock the brand first, then the
  provider. `/brands` is the offers page: the best offer per brand, by
  `catalog.CompareOffers` (what a card costs relative to its value, fee
  included, at `ReferenceAmount` within the offer's bounds, or at the
  face value typed in the card form). Nothing
  real is seeded: tests use generic examples.
- A spending is a transaction (amount, day, note) of a gift card; one
  above the balance spends the balance, and the face value cannot go below
  what was spent. A voucher is marked used (`used_at`), and back. An
  archived card is not spent, and keeps its history and its voucher state
  (`card.ErrArchived`, 409) until unarchived; it can still be edited.
- The discount is computed (`1 - price paid / face value`), never stored;
  so is the money saved of the home page (`card.Store.Saved`: face value
  minus price paid over the cards of the wallets shown, archived ones
  included).
  Provider discounts are entered by hand: no scraping, the catalogs need a
  login.
- Card numbers, PINs, barcode values and attachments are encrypted with
  AES-256-GCM under `KARTENN_ENCRYPTION_KEY`, the ciphertext prefixed by a
  key id. Without the key no card is created, and with cards the server
  refuses to start. Duplicates are found with an HMAC of the normalized
  number (letters and digits, upper case) among the user's wallets only; the
  last 4 characters stay readable when the number has at least 8. Each
  ciphertext's purpose names its column and card id, so it opens in its row
  only. Pages show the codes only to the
  members, on the card page and the edit form.
- Attachments: PDF and images sniffed from the content (never the client's
  type), `card.MaxFileSize` and `card.MaxFiles` per card. The upload is
  read in memory (no `ParseMultipartForm`, which spills to temporary
  files); only the sealed content reaches the disk, in
  `KARTENN_DATA_DIR/attachments/<id>`, under a purpose bound to the id.
  Downloads are `Content-Disposition: attachment`, `no-store`, with a
  `sandbox` CSP. A file is synced (then its directory) before the commit of
  its row, and removed after the commit that deletes it; `SweepFiles`
  removes the strays older than 10 minutes at startup. A missing or damaged
  file is logged and skipped by `CheckKeys` and `rotate-key`.
- Notifications (`internal/notify`): Web Push only, implemented with the
  standard library (`internal/webpush`: SherClockHolmes/webpush-go had no
  release since January 2025 and needs golang-jwt and x/crypto for it).
  A device subscribes from the settings page (`js/push.js`, `POST
  /push/subscriptions`) for the session: `push_subs.session_hash`
  references `sessions` `ON DELETE CASCADE`, so a logout, even without
  JavaScript, deletes it, and `Devices` skips the devices of an expired
  session or a disabled user. localStorage keeps the id of the user who
  subscribed the device: every page of that user records the
  subscription again with the current session (`refresh`, once per page),
  a subscription of another user is dropped, and the login page drops it
  too. The service worker subscribes again with `VAPID_KEY`, a constant of
  `/sw.js`, when the browser drops a subscription. A user deletes or tests
  only their own devices (404 otherwise), at most `pushTestsPerHour` tests.
  The endpoint is a capability: never logged nor shown; it must be https
  on port 443 with a host name (no IP literal), and the client posts only
  to public addresses (NAT64 by its IPv4 address). The VAPID `aud` is the
  serialized origin of the endpoint. A device whose keys do not open is
  logged and skipped (also by `CheckKeys` and `rotate-key`). A payload
  holds a title, a body, the path of the page to open and a tag, never a
  code; the service worker shows it and opens only pages of the site.
- Expiry reminders: every day at `notify.RunHour` (09:00) in
  `KARTENN_TIMEZONE`, and at start-up after that hour when `notify_runs`
  has no completed run for the day, for the cards not archived, spent nor
  used of every wallet of a user who has a device of a lasting session.
  One per card, user, threshold (`notify.Thresholds`: 30, 7, 1, each on by
  default, `notify_prefs`) and expiry date: the due threshold is the
  nearest one at or above the days left that the user wants, skipped when
  it has passed and the next one is at most `catchUpDays` away, and never
  one above a threshold already claimed for the card (one reminder per
  card at a time, even after a change of the settings). The unique key of
  `notifications` makes a reminder go once: `INSERT ... ON CONFLICT DO
  NOTHING` claims it as a lease (`claimed_at`, `delivered_at` NULL until
  sent, taken again after `leaseTTL`), and a claim not delivered is
  deleted on every exit path, with `context.WithoutCancel`, to go again
  at the next run. A run lasts at most `runTimeout`, sends to `workers`
  users at a time, each send within `sendTimeout`, skips a device for the
  rest of the run after its first failure, and is retried once
  `retryAfter` later when reminders reached no device. The next run is
  computed from the start of a run: a long one skips no day. `serve`
  cancels the reminders after `srv.Shutdown`, not at the signal. The
  notification's URL is a path, `/cards/<id>`. Days are counted between
  calendar dates (`today` in the time zone, the expiry at 00:00 UTC),
  never with durations of local times, which DST would skew. Texts in the
  user's language, else in the device's (`push_subs.lang`).
- MCP (`internal/mcpserver`): a key acts as its user, through the same
  stores and membership checks as the pages. No tool result, error nor log
  line holds a full number, PIN or barcode value: the last 4 characters of
  the number only. `redact` hides a card's codes found in its label, notes,
  spending notes and file names (case, spaces, dashes, dots ignored; a
  PIN of 4 characters or more whole, any run of `minRun` characters of the
  number or barcode value), also in the text that `search_cards` matches.
  No tool takes a number to search: only `create_card` tells whether a
  number is among the user's cards, `maxNumberChecks` an hour per key,
  each check logged as `number_check`. Texts written by users reach the
  assistant as data: `userTextsNote` ends the description of the tools
  that return them, and the providers' fees and limits and the offers'
  notes are returned only when asked for. Tool errors are a `toolError`,
  a `card.Invalid` or a known store error mapped by `errorText`; any
  other error is logged and answered "internal error". `api_call_log`
  keeps the tool, the card once the store returned it (an unknown card is
  logged as none) and the outcome (`ok`, `preview`, `denied`, `error`),
  never the arguments; calls older than `apikey.LogRetention` go, every
  key's, at most once an hour. A read-only key neither lists nor calls
  the write tools nor the prompt. Destructive tools (`archive_card`, `delete_offer`, `remove_brand_logo`)
  describe what they would do and act only when called again with
  `confirm=true`; `create_card` creates nothing when a card of the user's
  wallets has the same number (HMAC), unless `allow_duplicate=true`.
  The catalog tools (`catalog.go`) go through the catalog store as the
  pages do: `catalog.Invalid` is mapped by `catalogInvalidText`, the
  updates merge the fields given into the current row and pass the
  `version` given (else the current one; one below 1 is a conflict), and
  `delete_offer` and `remove_brand_logo` are destructive, their
  confirmation checked against the `version` given (`DeleteOffer` and
  `DeleteLogo` take it, 0 for any). `catalogError` says "changed since the
  version given" or, without one, "changed meanwhile". Their results hold
  a provider's fees and limits and an offer's notes only when the call set
  them or asks (`details`, `show_notes`).
  Files go through `prepare_attachment_upload`, logos through
  `prepare_brand_logo_upload`: a URL valid `apikey.UploadTTL`, single use
  (claimed by one `UPDATE ... RETURNING` before the body is read, released
  when the file is refused with a 4xx, never after a 5xx nor once the file
  is stored), while the key can write. An `api_uploads` row
  names a card or a brand, never both (migration 0013); deleting either
  drops it. The file is stored as the user's by `card.Store.Attach`, the
  logo by `catalog.Store.SetLogo` (`receiveLogo`, logged as
  `upload_brand_logo`, the change logged as the brand pages do).
  Rate limits (`limit.go`, in memory): a token bucket per key on `/mcp` and
  the uploads, and one per address for the unknown keys and upload URLs,
  which answers 429 instead of 401 or 404 and logs once a minute; a valid
  key is never refused for the failures of its address. Amounts are euros
  as decimal strings, dates `YYYY-MM-DD`. The README documents the tools:
  keep it in step.
- Offline copy (`js/snapshot.js`, `/offline/cards`, settings page): opt-in
  per device and user (localStorage, off by default), it holds the active
  cards (not archived, expired, spent nor used, with a code) with their
  codes, unencrypted, in IndexedDB, and their barcode images and brand
  logos (`logoOf`, `/brands/{id}/logo?v=<hash>` only, at most
  `MAX_LOGOS`; a logo that fails to be fetched or stored is left out, a
  barcode fails the refresh) in the Cache Storage `kartenn-snapshot`,
  which the service worker serves without network, behind a 502, 503 or
  504, or after `NETWORK_TIMEOUT` of silence (`copied`); never an
  attachment. An image is fetched only when its URL is not in the cache:
  the barcode's (`barcodeURL`) carries the card's version, which every
  change of its codes bumps, and its creation time, since SQLite gives a
  deleted card's id again; never anything derived from the codes. `/offline/cards` requires the session (401
  for scripts, not a redirection), is `no-store`, logs one `offline copy
  sent` line (user, count, card ids), and writes its texts in the user's
  language. Pages refresh the copy at most every `MAX_AGE`, or after a
  POST form. Logout, the login page (`data-signed-out`, which retries while
  another page blocks the database), a 401 and opting out erase it with the
  opt-in; `clear` bumps a generation in localStorage, and a refresh running
  meanwhile in any page drops what it fetched. `/offline`, the same page for
  everyone, shows the list or the card of `/cards/{id}` (also under the
  former `/cards/{id}/checkout`) from it, in the layout of the card page,
  read only, in the brand colors set with `style.setProperty` (CSSOM, which
  the CSP allows; checked as `#rrggbb` first). With a copy, the worker
  shows it for `/` and the pages of the cards in the copy (their ids in
  the cache, `INDEX`) when the network is silent for `NETWORK_TIMEOUT`,
  but not for the page that follows a POST navigation. The README documents the trade-off: keep
  it in step.
- Barcodes are always drawn black on white, whatever the theme, by the
  server (`/cards/{id}/barcode`, `no-store`). Opening a card shows its
  codes under its hero, in the brand color: barcode, number, the PIN in a
  `<details>`, copy buttons, and keeps the screen awake (`js/wake.js`).
  This is wanted: the codes are what a card is opened for, so every open of
  a card page with codes logs "card codes shown" and takes the wake lock.
  The spending is entered on the page (`quick-spend`, posting to
  `/cards/{id}/transactions` without a day: the server takes today in
  `KARTENN_TIMEZONE` when the form has no `on` field; the keypad page
  `/cards/{id}/spend` adds a note or another day). Both spending forms are
  sent once (`js/keypad.js`). Showing the codes (card page, edit form,
  barcode PNG) is logged with the card and user ids, never the codes.
- In templates, no attribute name may start with `on` after an optional
  `data-` (`data-on`, `data-online`): `html/template` escapes its value as
  JavaScript.

## Login and sessions

- OIDC only until passkeys (phase 2): `KARTENN_OIDC_ISSUER`, `_CLIENT_ID` and
  `_CLIENT_SECRET` are required, scopes `openid email profile`, no group
  filtering in the app (the provider's policy decides). A user is the pair
  issuer + `sub`; email and name are refreshed at each login, from the ID
  token, else from UserInfo (Authelia 4.39+ keeps them out of the ID token),
  whose `sub` must match.
- Each login attempt has its own cookie, `kartenn_login_<state>`, so that
  logins started in two tabs both succeed, at most `maxAttempts` pending ones
  to keep the Cookie header small. A login ends the browser's previous
  session.
- Sessions are server-side: a random token in the cookie, its SHA-256 in
  `sessions`. The cookie is HttpOnly, SameSite=Lax, and `__Host-` + Secure
  when the base URL is https. A session ends after `auth.SessionTTL` without
  use; its expiry moves at most once a day. Pages of a logged in user are
  sent `Cache-Control: no-store`.
- Logout ends the Kartenn session, then the provider's through its
  `end_session_endpoint` when discovery announces one, else through
  `KARTENN_OIDC_LOGOUT_URL` when set (Authelia has no
  `end_session_endpoint`); otherwise the login page tells that the provider
  session stays open.
- Pages behind login are wrapped in `requireUser`, which sends the others to
  `/login?next=<page>` (`safeNext` keeps local paths only).
- CSRF: `http.CrossOriginProtection` refuses cross-site requests of every
  unsafe method (`Sec-Fetch-Site`, `Origin`), so forms carry no token. State
  changes only through POST, never GET.
- Tests log in end to end against `authtest.NewProvider`, an httptest
  provider (discovery, JWKS, authorization and token endpoints, checks PKCE
  and `client_secret_basic`); see `newApp` and `browser` in
  `internal/web/auth_test.go`.

## Conventions

- Code, comments, commit messages and this file in English. The UI is in
  French and English: every user-facing text goes through the message
  catalogs (French catalogs are excluded from codespell). A new key goes in
  both catalogs, with the same `fmt` verbs: the tests check it, and that
  every key used by a template exists.
- Visual design ("theme C"): paper `#f3efe8`, ink `#151515`, lime accent
  `#d4ff3a` (on ink or behind ink text only), each card in its brand's color
  (the `brand-id-N` classes of `/brands.css`, `{{brand .BrandID}}`: the
  CSP refuses style attributes; the text is white or ink, whichever
  contrasts more);
  Bricolage Grotesque for amounts and titles, Geist for text, Geist Mono for
  numbers and PINs. The mockup is the claude.ai design canvas
  <https://claude.ai/artifact/6CeE9xj13h6bwUWiRLhtVE> (page "Maquette C").
- Layout: the header holds the logo only, linking home; the navigation is
  the floating glass bar at the bottom on every screen; the footer of every
  page links the version (the tag page for a release, the repository for
  `dev`), offers the language switch (but on the offline page) and, when
  logged in, names the user (link to the settings) next to the logout
  button.
- Pages: no inline script, style or event attribute, no third-party origin:
  the CSP is `'self'` only. Static files are referenced with
  `{{asset "css/app.css"}}`, which adds the content hash of the static tree
  to the URL (served `immutable`); files inside `static/` refer to each
  other with relative URLs. Theme C tokens are the custom properties at the
  top of `static/css/app.css`.
- Installable web app: `/manifest.webmanifest` (in the browser's language:
  browsers fetch it without cookies) and the service worker `/sw.js`, at
  the root for the scope `/`, `no-cache`. `/sw.js` is `sw.js` after the
  constants of the build (release, hash of the offline page in every
  language, version and URLs of the static files), so a change of any of
  them installs a new worker, which caches the offline page again and
  drops the previous caches. It caches the static files and `/offline`,
  the page of the navigations without network or behind a 502, 503 or
  504, never a page of a user (they are `no-store`). `/offline` follows
  the language setting of the session's user but holds nothing of theirs;
  every page sends its language to the worker, which caches `/offline`
  again when its `Content-Language` differs.
- Configuration comes from `KARTENN_*` environment variables only, read and
  validated by `internal/config` (every error reported at once); a new
  variable also goes in the README table.

## Commands

Tools come from `mise.toml` (no version younger than 7 days).

- `mise run install`: npm tooling, Go modules, git hooks (pre-commit and
  commit-msg).
- `mise run lint`: prek (pre-commit-hooks, codespell, yamllint, markdownlint,
  zizmor, committed, golangci-lint, Go tests, JavaScript tests).
- `mise run test`: `go test -race ./...`, then `node --test
  internal/web/jstest/` (the CI runs the latter in its lint job).
  `mise run dev`: local server on
  <http://localhost:8080>, after `mise run oidc` has started Dex
  (`mise run oidc:stop` stops it). `mise run image`: local image
  (`mise.local.toml` sets `DOCKER_HOST` for Podman, also for Dex).

## Releases

Conventional Commits are required (checked by `committed`): `feat` releases a
minor, `fix` a patch, `feat!` or `BREAKING CHANGE:` a major; `build`, `ci`,
`chore` and `docs` do not release. The `release` job of the CI runs
semantic-release on `main` (changelog commit, tag, GitHub release), then the
`publish` job pushes the multi-arch image of the tag. The version reaches the
binary through `-ldflags -X main.version`.
