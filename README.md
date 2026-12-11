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
one is invalid.

| Variable | Default | Content |
| --- | --- | --- |
| `KARTENN_ADDR` | `:8080` | Listen address, `host:port` |
| `KARTENN_DATA_DIR` | `data` (`/data` in the image) | SQLite database and attachments |
| `KARTENN_BASE_URL` | `http://localhost:<port>` | Public URL of the instance, `http` or `https`, at the root of its host |
| `KARTENN_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

## Development

Tools are managed by [mise](https://mise.jdx.dev):

```sh
mise install
mise run install   # npm release tooling, Go modules, git hooks
mise run dev       # http://localhost:8080
mise run lint
mise run test
```

## License

[AGPL-3.0](LICENSE)
