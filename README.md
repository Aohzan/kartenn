# Kartenn

:uk: Kartenn is a small self-hosted web app to manage your gift cards,
vouchers and loyalty cards, and share them with your household
(kartenn is Breton for "card").

:fr: Kartenn est une petite application web auto-hébergée pour gérer ses
cartes cadeaux, bons et cartes de fidélité, et les partager avec son foyer.

> Early development: nothing is released yet.

## Planned features

- Gift cards with their balance and spending history, vouchers and loyalty
  cards; price paid and discount; card number, PIN, barcode or QR code shown
  full screen at the checkout; attached PDF; expiry date.
- Wallets shared between users (a household, parents...).
- Reference list of card providers and their discounts, entered by hand.
- Mobile-first installable web app, readable offline in the store.
- Expiry reminders through Web Push.
- Login with any OpenID Connect provider, passkeys for instances without one.
- MCP server, so that an AI assistant records cards from confirmation emails.
- One small container: a Go binary and SQLite, card codes encrypted at rest.

## Configuration

Kartenn reads `KARTENN_*` environment variables and refuses to start when
one is invalid or a required one is missing.

| Variable | Default | Content |
| --- | --- | --- |
| `KARTENN_ADDR` | `:8080` | Listen address, `host:port` |
| `KARTENN_DATA_DIR` | `data` (`/data` in the image) | SQLite database and attachments |
| `KARTENN_BASE_URL` | `http://localhost:<port>` | Public URL of the instance, `http` or `https`, at the root of its host |
| `KARTENN_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `KARTENN_TIMEZONE` | `Europe/Paris` | IANA time zone of the dates shown and of the reminders (09:00), such as `America/Montreal` or `UTC` |
| `KARTENN_OIDC_ISSUER` | required | Issuer URL of the OpenID Connect provider, `https` (`http` only on localhost) |
| `KARTENN_OIDC_CLIENT_ID` | required | Client registered at the provider |
| `KARTENN_OIDC_CLIENT_SECRET` | required | Its secret, sent with HTTP Basic (`client_secret_basic`) |
| `KARTENN_OIDC_LOGOUT_URL` | none | Logout page of the provider, used when it announces no `end_session_endpoint`, `https` (`http` only on localhost) |
| `KARTENN_ENCRYPTION_KEY` | required once cards exist | 32 random bytes in standard base64, which encrypt the card codes: `openssl rand -base64 32` |
| `KARTENN_ENCRYPTION_OLD_KEYS` | none | During a key rotation, the previous keys, comma-separated |

### Login

Users log in with an OpenID Connect provider (Authelia, Keycloak,
Authentik...): register a confidential client with the redirect URI
`<KARTENN_BASE_URL>/auth/callback`, the authorization code flow with PKCE
(S256), `client_secret_basic` and the scopes `openid email profile`. An account
is created at the first login; who may log in is the provider's decision.

`KARTENN_OIDC_ISSUER` must be exactly the `issuer` of the provider's
`/.well-known/openid-configuration`, trailing slash included or not: with any
difference, every login fails with a 502 and the log names both values.
Email and name come from the ID token, or from the UserInfo endpoint when the
ID token lacks them (Authelia 4.39 and later). When the provider announces an
`end_session_endpoint`, logging out of Kartenn logs out there too: register
`<KARTENN_BASE_URL>/login` as post-logout redirect URI. Otherwise logout sends
the browser to `KARTENN_OIDC_LOGOUT_URL` when set, such as Authelia's (4.39 has
no `end_session_endpoint`):
`https://auth.example.org/logout?rd=https%3A%2F%2Fkartenn.example.org%2Flogin`.
This ends the provider's single sign-on session, so it logs the user out of
every application that uses it, not only Kartenn. Without it, the session at
the provider stays open, and the logged out page says so.

### Encryption key

Card numbers, PINs and barcode values are encrypted in the database with
AES-256-GCM under `KARTENN_ENCRYPTION_KEY`; only the last 4 characters of a
number of 8 or more stay readable. Attachments (PDF, PNG, JPEG or WebP, 10
MB at most, 10 per card) are encrypted the same way in
`KARTENN_DATA_DIR/attachments`: back that directory up with the database.
The keys of the devices that receive notifications, and the
private VAPID key that signs them, are encrypted too.
Without the key, Kartenn starts but refuses to create
cards and to send notifications, and once cards exist it refuses to start. Losing the key loses every
code: keep it in a password manager, outside the data volume and its
backups.

To change the key:

1. Set `KARTENN_ENCRYPTION_KEY` to a new key and `KARTENN_ENCRYPTION_OLD_KEYS`
   to the current one, then restart: Kartenn reads with both keys and
   encrypts with the new one.
2. Run `kartenn rotate-key` with the same environment, such as
   `docker exec kartenn /usr/local/bin/kartenn rotate-key`: it encrypts
   every code, attachment and notification key again with the new key.
3. Remove `KARTENN_ENCRYPTION_OLD_KEYS` and restart.

Kartenn refuses to start when a code was encrypted by a key it was not
given, and logs a warning while codes wait for `rotate-key`. Until it has
run, a new card is not flagged as a duplicate of a card added before the
rotation: their numbers are compared under different keys. Backups taken
before the rotation still open with the old key: keep it as long as them,
or destroy both.

## Web app

Kartenn installs on a phone or a computer as a web app ("Add to Home
Screen", "Install"): browsers allow it over https only, or on `localhost`.
Its service worker keeps the static files and a page telling that the
network is missing.

### Offline cards

"Offline cards", in the settings, keeps a copy of the user's active cards
on the device: those not archived, expired, spent nor used, that have a
code. The copy holds what the checkout needs: brand, kind, balance, expiry,
number, PIN and barcode (value and image), never the attachments. Without
network, the home page lists these cards and their checkout screen shows
the codes, marked offline and read only: spending, editing and every other
page need the network.

The setting is off by default, and belongs to the device and the user who
turned it on. The copy is refreshed while the user browses online (at most
every 5 minutes, and after each change). Logging out, the end of the
session (the next visit online lands on the login page) and turning the
setting off erase the copy and the setting: after logging in again, turn
it on again. With a copy on the device, the home page and the checkout
screens show it when the network does not answer within 4 seconds.

**Security trade-off**: the server keeps the codes encrypted, but this copy
is stored unencrypted in the browser (IndexedDB and Cache Storage). Whoever
uses the unlocked device, reads its backups, or controls a browser extension
can read it. A session that ends while the device is offline (expiry,
logout elsewhere, account removed at the provider) leaves the copy on it
until its next visit online. Turn it on only on a personal device locked
with a screen lock. Each refresh is logged as `offline copy sent`, with the
user and the ids of the cards sent.

### Expiry reminders

Every day at 09:00 in `KARTENN_TIMEZONE`, Kartenn reminds the members of a
wallet of its cards that expire soon: 30, 7 and 1 days before the expiry,
each threshold on or off per user in the settings (all on by default). It
covers the cards that are not archived, spent nor used, one reminder per
card at a time: a card added 5 days before its expiry gets the reminder
of 7 days, then the one of 1 day, and a card added 8 days before gets
only the one of 7 days, the next day. A server stopped at 09:00 sends the
day's reminders when it starts, unless another instance did; a reminder
that reached no device goes again an hour later, once, then at the next
run. The reminder holds the brand, the label, the days left and the link
to the card. A table of the reminders sent keeps a restart, or two
instances on one database, from sending one twice.

The push service of a device sees the address of the instance (in the
VAPID token) and a topic per card (`card-<id>`), not the card. A device
that could not unsubscribe at logout (offline, no JavaScript) keeps
showing the reminders the push service still holds, at most 12 hours
old; they never hold a code.

"Notifications on this device", in the settings, subscribes the browser to
Web Push, and a button sends a test notification. Browsers deliver them
through their own push service (Google, Mozilla, Apple, Microsoft): the
server of Kartenn must reach it over https, and the instance needs
`KARTENN_ENCRYPTION_KEY`. On iPhone and iPad, Safari delivers them only to
the web app added to the home screen (iOS 16.4 or later), opened from its
icon, and Apple's push service requires an https `KARTENN_BASE_URL` (the
`sub` claim of the VAPID token).

Kartenn creates its VAPID key pair at the first start, in the database;
with an https `KARTENN_BASE_URL`, the push services may use it to contact
the operator. The payload is encrypted for the device (RFC 8291): the push
service sees when a message goes to which device, not what it says, and
it never holds a card number nor a PIN. A device receives notifications
while the session that subscribed it lasts: logging out, even without
JavaScript, or a session that ends deletes it, and the user turns them on
again after logging in. A device that its push service no longer knows is
deleted at the next message, and so is one whose push service refused
every message for 7 days. Kartenn posts only to an https endpoint on port
443, named by a host name that resolves to a public address. A user sends
at most 5 test notifications an hour.

## Development

Tools are managed by [mise](https://mise.jdx.dev):

```sh
mise install
mise run install   # npm release tooling, Go modules, git hooks
mise run dev       # http://localhost:8080, with Dex as login provider
mise run lint
mise run test
```

`mise run dev` first starts [Dex](https://dexidp.io) in a container
(`mise run oidc`, `dev/compose.yaml`) at <http://localhost:5556/dex>: log in as
`alice@example.org` with the password `password`. `mise run oidc:stop` stops
it. With Podman, set `DOCKER_HOST` in `mise.local.toml`, see
`mise.local.toml.example`.

The PNG icons of the web app are drawn by `dev/icons` from the mark of
`favicon.svg`: `mise run icons` draws them again.

## License

[AGPL-3.0](LICENSE)
