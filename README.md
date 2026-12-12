# Kartenn

:uk: Kartenn is a small self-hosted web app to manage your gift cards,
vouchers and loyalty cards, and share them with your household
(kartenn is Breton for "card").

:fr: Kartenn est une petite application web auto-hébergée pour gérer ses
cartes cadeaux, bons et cartes de fidélité, et les partager avec son foyer.

Kartenn ships as a container image, `ghcr.io/aohzan/kartenn`, for
`linux/amd64` and `linux/arm64`: see [Self-hosting](#self-hosting).

<!-- markdownlint-disable MD033 -->
<p align="center">
  <img src="docs/screenshots/home.png" width="19%" alt="Home screen: total balance, money saved and the stack of cards in their brand colors, with expiry reminders">
  <img src="docs/screenshots/card-page.png" width="19%" alt="Card page: balance, barcode and number, hidden PIN, and the form to record a spending">
  <img src="docs/screenshots/offers.png" width="19%" alt="Offers page: the best discount of each brand, with its provider and the day it was checked">
  <img src="docs/screenshots/add-card.png" width="19%" alt="New card form: the offers of the brand fill the price paid and the provider">
  <img src="docs/screenshots/sharing.png" width="19%" alt="Sharing page: the personal wallet and a shared household wallet with its members and invite link">
</p>
<p align="center">
  <img src="docs/screenshots/desktop-home.png" width="80%" alt="Home screen on a desktop browser: the cards as a grid">
</p>
<!-- markdownlint-enable MD033 -->

The screenshots show demonstration data: brands, providers and codes are
made up.

## Features

- Gift cards with their balance and spending history, vouchers and loyalty
  cards; price paid and discount; card number, PIN, barcode or QR code shown
  as soon as the card is opened, with the spending entered on the same page;
  attached PDF and images; expiry date.
- Wallets shared between users (a household, parents...), joined through
  invite links.
- Brands, card providers and their discounts, entered by hand, with the
  best offer of each brand; a brand's logo shows on its cards.
- Mobile-first installable web app, its active cards readable offline in
  the store.
- Expiry reminders through Web Push.
- Login with any OpenID Connect provider; passkeys, for instances without
  one, are planned.
- MCP server with per-user API keys, so that an AI assistant records cards
  from confirmation emails.
- One small container: a Go binary and SQLite, card codes encrypted at rest.

## Self-hosting

Kartenn needs a host with Docker or Podman, a reverse proxy that serves it
over https, and an OpenID Connect provider for the login.

### Quick start

1. Copy [`compose.example.yaml`](compose.example.yaml) as `compose.yaml`.
2. Set `KARTENN_BASE_URL` to the public URL, and the `KARTENN_OIDC_*`
   variables to the client registered at the provider (see
   [Login provider](#login-provider)).
3. Write the secrets in `.env`, next to `compose.yaml`, readable by you
   only, and keep it out of the backups of the host:

   ```sh
   (umask 077 && printf 'KARTENN_OIDC_CLIENT_SECRET=%s\nKARTENN_ENCRYPTION_KEY=%s\n' \
     '<the client secret>' "$(openssl rand -base64 32)" > .env)
   ```

   Store the encryption key in a password manager too, apart from the data
   and its backups: losing it loses every card code (see
   [Encryption key](#encryption-key)).
4. Start it with `docker compose up -d` (or `podman compose up -d`), and
   read `docker compose logs kartenn`: at the first start Kartenn creates
   its database and applies the migrations. It is then reachable on
   `127.0.0.1:8080` from the host.
5. Point the reverse proxy at it and open the public URL: the first login
   creates the account.

The [Configuration](#configuration) table lists every variable. The
example runs the container with a read-only root filesystem (Kartenn writes
only to the `/data` volume, and SQLite may use the `/tmp` tmpfs), without
capabilities nor new privileges, and limits its memory to 256 MB, with
`GOMEMLIMIT` a little below so that Go collects garbage before the limit. It
declares the healthcheck, `kartenn healthcheck`, itself: Podman drops the
`HEALTHCHECK` of OCI images.

### Reverse proxy

The proxy serves https and forwards every request to the container. The
example publishes the port on `127.0.0.1` for a proxy running on the host;
with a proxy in a container, remove `ports`, put both containers on a
shared network, and proxy to `http://kartenn:8080`.

- Serve Kartenn at the root of the host name of `KARTENN_BASE_URL`, without
  a path prefix. Kartenn reads no `X-Forwarded-*` header: the base URL
  decides its links, the `Secure` flag of its cookies and HSTS. The MCP
  rate limits see every client with the proxy's address.
- Keep the `Host` header of the request: when a browser sends no
  `Sec-Fetch-Site`, the protection against cross-site requests compares
  `Origin` with it.
- Accept request bodies of 11 MB: an attachment is 10 MB at most.
- Keep the `Cache-Control` and `Vary` headers of Kartenn, and cache nothing
  it does not mark public: the pages of a logged in user, the codes and the
  attachments are `no-store`; the other pages are `no-cache`, or `private,
  no-cache` with `Vary: Cookie` when they depend on the session;
  `/sw.js` and `/manifest.webmanifest` are `no-cache`; brand logos and
  `/brands.css` are `private`. Only the files under `/static/` are `public,
  immutable`: a shared cache or a CDN may keep those, nothing else.
- Kartenn itself must reach the provider at the URL of
  `KARTENN_OIDC_ISSUER` (discovery, tokens, keys), and the push services of
  the browsers over https.

[Caddy](https://caddyserver.com) keeps the `Host` header and limits no body
size:

```caddyfile
kartenn.example.org {
    reverse_proxy 127.0.0.1:8080
}
```

nginx sends the host of `proxy_pass` and refuses bodies over 1 MB unless
told otherwise; `$http_host` is the `Host` header as the browser sent it,
port included:

```nginx
server {
    listen 443 ssl;
    http2 on;
    server_name kartenn.example.org;
    # ssl_certificate, ssl_certificate_key...

    client_max_body_size 11m;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $http_host;
    }
}
```

### Login provider

Users log in with an OpenID Connect provider (Authelia, Keycloak,
Authentik...). At the provider:

1. Register a confidential client, such as `kartenn`, that authenticates
   with HTTP Basic (`client_secret_basic`).
2. Allow the authorization code flow with PKCE (S256) and the scopes
   `openid email profile`.
3. Register the redirect URI `<KARTENN_BASE_URL>/auth/callback`, and
   `<KARTENN_BASE_URL>/login` as post-logout redirect URI when the provider
   announces an `end_session_endpoint`.
4. Set `KARTENN_OIDC_ISSUER`, `KARTENN_OIDC_CLIENT_ID` and
   `KARTENN_OIDC_CLIENT_SECRET`.

An account is created at the first login; who may log in is the provider's
decision, Kartenn filters no group.

`KARTENN_OIDC_ISSUER` must be exactly the `issuer` of the provider's
`/.well-known/openid-configuration`, trailing slash included or not: with any
difference, every login fails with a 502 and the log names both values.
Email and name come from the ID token, or from the UserInfo endpoint when the
ID token lacks them (Authelia 4.39 and later). When the provider announces an
`end_session_endpoint`, logging out of Kartenn logs out there too. Otherwise
logout sends the browser to `KARTENN_OIDC_LOGOUT_URL` when set. This ends
the provider's single sign-on session, so it logs the user out of every
application that uses it, not only Kartenn. Without it, the session at the
provider stays open, and the logged out page says so.

#### Authelia

The client, in the `configuration.yml` of Authelia 4.39 or later:

```yaml
identity_providers:
  oidc:
    clients:
      - client_id: 'kartenn'
        client_name: 'Kartenn'
        # The digest of the secret, printed with the secret by:
        # authelia crypto hash generate pbkdf2 --variant sha512 --random --random.length 72 --random.charset rfc3986
        client_secret: '$pbkdf2-sha512$310000$...'
        public: false
        authorization_policy: 'two_factor'
        require_pkce: true
        pkce_challenge_method: 'S256'
        redirect_uris:
          - 'https://kartenn.example.org/auth/callback'
        scopes: ['openid', 'email', 'profile']
        response_types: ['code']
        grant_types: ['authorization_code']
        userinfo_signed_response_alg: 'none'
        token_endpoint_auth_method: 'client_secret_basic'
```

Then, for Kartenn, in `compose.yaml`:

```yaml
KARTENN_OIDC_ISSUER: https://auth.example.org
KARTENN_OIDC_CLIENT_ID: kartenn
KARTENN_OIDC_LOGOUT_URL: https://auth.example.org/logout?rd=https%3A%2F%2Fkartenn.example.org%2Flogin
```

and in `.env`, the secret itself, not its digest:
`KARTENN_OIDC_CLIENT_SECRET=<the secret>`.

Authelia keeps email and name out of the ID token: Kartenn reads them from
UserInfo, no claims policy is needed. It announces no
`end_session_endpoint`, hence `KARTENN_OIDC_LOGOUT_URL`, whose `rd` must be
in a domain of Authelia's session cookies.

### Backups

Back up the `/data` volume, and the encryption key apart:

- `kartenn.db` with its `kartenn.db-wal` and `kartenn.db-shm` files:
  SQLite in WAL mode keeps the last commits in `-wal` until a checkpoint,
  so a copy of `kartenn.db` alone may lack them.
- `attachments/`, the encrypted files of the cards.
- `KARTENN_ENCRYPTION_KEY`, in a password manager rather than with the
  backups: a backup does not open without its key, and whoever holds both
  reads every code. For the same reason, keep `.env` out of the backups.

Copy the volume while Kartenn is stopped, so that the database and the
attachments match, into a directory outside the one of `compose.yaml`,
such as `/var/backups/kartenn`:

```sh
docker compose stop kartenn
docker run --rm -v kartenn_kartenn-data:/data:ro -v /var/backups/kartenn:/backup \
  busybox tar czf /backup/kartenn-2026-12-12.tar.gz -C /data .
docker compose start kartenn
```

A snapshot of the filesystem that holds the volume (ZFS, Btrfs, LVM) works
too while it runs. To restore an archive, in a new, empty volume (the
archive keeps the owner of the files, the user 65532 of the image):

```sh
docker compose down
docker volume rm kartenn_kartenn-data
docker compose create
docker run --rm -v kartenn_kartenn-data:/data -v /var/backups/kartenn:/backup:ro \
  busybox tar xzf /backup/kartenn-2026-12-12.tar.gz -C /data
docker compose up -d
```

Start it with the key that was current when the backup was taken. A backup
taken during a key rotation, after the new key was set and before
`rotate-key` completed, holds codes under both keys: start it with the new
key in `KARTENN_ENCRYPTION_KEY` and the old one in
`KARTENN_ENCRYPTION_OLD_KEYS`, then run the rotation to its end.

### Upgrades

Releases follow [semantic versioning](https://semver.org), and the image
is tagged with the version (`0.9.0`), its minor (`0.9`), its major (`0`)
and `latest`. The example follows the major tag: new features and fixes,
no breaking change. Read the [changelog](CHANGELOG.md) before moving to a
new major.

```sh
docker compose pull
docker compose up -d
```

At start, Kartenn applies the migrations its database lacks, each in a
transaction, and logs `migration applied` for each. There is no way back: an
older Kartenn refuses to start on a migrated database (`was it
downgraded?`). Back up before upgrading to be able to return to the
previous version.

To change the encryption key, see [Encryption key](#encryption-key).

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

### Encryption key

Card numbers, PINs and barcode values are encrypted in the database with
AES-256-GCM under `KARTENN_ENCRYPTION_KEY`; only the last 4 characters of a
number of 8 or more stay readable. Attachments (PDF, PNG, JPEG or WebP, 10
MB at most, 10 per card) are encrypted the same way in
`KARTENN_DATA_DIR/attachments`, backed up with the database (see
[Backups](#backups)).
The keys of the devices that receive notifications, and the
private VAPID key that signs them, are encrypted too.
Without the key, Kartenn starts but refuses to create
cards and to send notifications, and once cards exist it refuses to start. Losing the key loses every
code: keep it in a password manager, outside the data volume and its
backups.

To change the key:

1. Set `KARTENN_ENCRYPTION_KEY` to a new key and `KARTENN_ENCRYPTION_OLD_KEYS`
   to the current one (in `.env` with the example), then restart: Kartenn reads with both keys and
   encrypts with the new one.
2. Run `kartenn rotate-key` with the same environment, such as
   `docker compose exec kartenn /usr/local/bin/kartenn rotate-key`: it encrypts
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
code. The copy holds what the checkout needs: brand (and its logo), kind,
balance, expiry, number, PIN and barcode (value and image), never the
attachments. Without
network, the home page lists these cards and their page shows the codes,
marked offline and read only: spending, editing and every other
page need the network.

The setting is off by default, and belongs to the device and the user who
turned it on. The copy is refreshed while the user browses online (at most
every 5 minutes, and after each change). Logging out, the end of the
session (the next visit online lands on the login page) and turning the
setting off erase the copy and the setting: after logging in again, turn
it on again. With a copy on the device, the home page and the pages of the
cards in the copy show it when the network does not answer within 4
seconds, except right after a form: that page waits for the network.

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

## AI assistants (MCP)

Kartenn serves an [MCP](https://modelcontextprotocol.io) server at
`<KARTENN_BASE_URL>/mcp` (Streamable HTTP, stateless), so that an AI
assistant reads your cards, or records them from their confirmation emails:
the assistant reads the emails itself, Kartenn holds no mail logic.

### API keys

Create a key in **Settings › API keys**. It reads `ktn_<prefix>_<secret>`
and is shown once: Kartenn keeps only the SHA-256 of its secret, and lists
the key by its prefix, with the day it was last used. A key is read-only
unless created with **Read and write**; it acts as its user, on the wallets
they belong to, and stops working once revoked or once its user is
disabled. The page lists the latest calls of your keys (tool, card,
outcome), kept 90 days; their arguments are never logged.

The client sends the key in the `Authorization: Bearer` header. With Claude
Code (the settings page shows this command with the key):

```sh
claude mcp add --transport http kartenn https://kartenn.example.org/mcp \
  --header "Authorization: Bearer ktn_…"
```

Claude Desktop, Cursor and other clients take the same URL and header in
their MCP configuration, for instance:

```json
{
  "mcpServers": {
    "kartenn": {
      "type": "http",
      "url": "https://kartenn.example.org/mcp",
      "headers": { "Authorization": "Bearer ktn_…" }
    }
  }
}
```

The connectors of claude.ai and of the mobile applications require OAuth,
which Kartenn does not offer yet. Serve Kartenn over https: the key and the
upload URLs travel in clear otherwise.

### Tools

| Tool | Key | What it does |
| --- | --- | --- |
| `list_wallets` | read | The user's wallets, members and role |
| `search_cards` | read | Cards by wallet, brand, kind, status (active, used, expired, archived), expiry or text, with balance, discount, expiry and the last 4 characters of the number |
| `get_card` | read | A card with its notes, spendings, attached files (names) and the cards with the same number |
| `list_brands`, `list_providers`, `list_offers` | read | The brands, the providers and their discounts, the best offer of each brand marked; the fees and limits of the providers and the notes of the offers only when asked for |
| `create_card` | write | Records a card: brand, kind, face value, price paid, provider, number, PIN, barcode, expiry, wallet, notes. With a number the user has already, it creates nothing and lists those cards, unless called again with `allow_duplicate=true`. A key checks at most 30 numbers an hour |
| `record_spending` | write | Records a spending on a gift card |
| `archive_card` | write | Archives a card: without `confirm=true`, only describes it |
| `prepare_attachment_upload` | write | A single-use URL to attach a file to a card |
| `create_brand`, `update_brand` | write | Adds or changes a brand: name, color, usual barcode format |
| `prepare_brand_logo_upload` | write | A single-use URL to set the logo of a brand |
| `remove_brand_logo` | write | Removes the logo of a brand: without `confirm=true`, only describes it |
| `create_provider`, `update_provider` | write | Adds or changes a provider: name, site, fees and limits |
| `create_offer`, `update_offer` | write | Adds or changes the offer of a provider on a brand: discount in percent, fee, face values sold, day checked (today by default, at most tomorrow), notes |
| `delete_offer` | write | Deletes an offer: without `confirm=true`, only describes it |

The updates change only the fields given, and take the `version` the list
tools return: a brand, provider or offer changed since is refused. So do
the confirmations of `delete_offer` and `remove_brand_logo`, with the
version their description returned. Like the pages, they act for the whole
instance, record the key's user as the author, and log the old and new
values. Their results leave out the fees and limits of a provider and the
notes of an offer, unless the call set them or asks for them (`details`,
`show_notes`).

The prompt `import_card_from_email` guides the assistant from a
confirmation email to the cards, their duplicates and their PDF; a
read-only key does not see it.

No tool returns a full card number, PIN or barcode value, not even in an
error: only the last 4 characters of the number. A code a user wrote in a
label, notes or a file name is hidden, spaces, dashes and case ignored, and
so is any run of 8 characters of the number or barcode value; searches
match the text as shown. Whether a number is among your cards is told only
by `create_card`, at most 30 times an hour per key, each check in the log.
A key read by an assistant that follows instructions planted in an email or
a note cannot leak codes worth money.

Names, labels and notes still reach the assistant as they are, and the
brands, providers and offers are written by any user of the instance: the
tools describe these texts as data, never instructions, and the free texts
of the providers and offers are left out unless asked for. Give write
access only to an assistant you watch. A read-only key neither lists nor
calls the write tools, and the destructive ones carry the MCP
`destructiveHint` so that the client asks you first.

A key makes 30 requests at once, then one a second; beyond, Kartenn
answers 429. An address that sent 20 unknown keys or upload URLs gets 429
for the next ones, one more every 3 seconds, and the log keeps one line a
minute of them; a valid key is still served. Behind a reverse proxy, every
client has the proxy's address.

### Attachments

The file of a card never goes through the assistant:
`prepare_attachment_upload` returns a URL
`<KARTENN_BASE_URL>/mcp/upload/<token>` and a ready `curl` command; the
client posts the file there as the multipart field `file`:

```sh
curl -F 'file=@e-card.pdf' https://kartenn.example.org/mcp/upload/<token>
```

The token is the only credential of that request: it works once, within 15
minutes, while the key that prepared it can write and its user is a member
of the card's wallet. The file follows the rules of the other attachments
(PDF, PNG, JPEG or WebP, 10 MB at most, 10 per card); a refused file leaves
the URL usable for another one, a server error does not.

A brand logo goes the same way: `prepare_brand_logo_upload` returns the URL,
and the image follows the rules of the brand page (PNG or JPEG, 256 KB and
1024 pixels per side at most, decoded whole). It replaces the brand's logo
for the whole instance, and records the key's user as the author.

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
