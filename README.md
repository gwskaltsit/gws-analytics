# GWS Analytics

**Self-hosted, multi-tenant profit analytics for CS2 marketplace trading.**

Pulls a trader's order history from five marketplaces (CSFloat, DMarket, CS.Money, Buff163, YouPin), matches buys against sells to compute real, fee-adjusted profit, and surfaces forecasts and a portfolio overview. Every user's data is encrypted with their own key — the server never sees a raw key.

It started as a tool I built for my own trading (and a partner's) because there was no good self-hosted option, and is open-sourced because the engineering — the encryption model, the FIFO matching, the marketplace adapters — is broadly useful.

---

## What's interesting

**Per-user envelope encryption — the server is not trusted with plaintext.** Each user gets a random 256-bit data key (DEK) that encrypts their trades, accounts, and credentials with AES-256-GCM. The DEK is wrapped by a key derived from the user's secret key via Argon2id (m=64 MiB, t=3, p=4). The server stores only wrapped keys and hashes — never a raw DEK. An attacker who dumps the database cannot read a single user's data without that user's key.

**Credentials never transit the server.** Importing marketplace history needs the user's session cookies. Rather than sending those to the backend, a companion **browser extension** reads them in the user's own browser and pushes only normalized trade data through a short-lived import token. The cookies stay client-side. This was the hardest design problem and the most security-sensitive — the extension exists specifically to keep credentials off the server.

**Deliberately small stack.** Go standard library plus a single dependency (`golang.org/x/crypto`). The frontend is vanilla JS/CSS with no build step. ~17k LOC, no framework, auditable end to end.

**Real P&L, not a sum of sales.** FIFO matching pairs each sale with the specific purchase lots it drew from (by item float), applies per-platform fee schedules, and reports actual realized profit — plus price forecasts and a live portfolio valuation.

**Multi-tenant from the ground up.** Per-user stores, isolation enforced at the data layer, Telegram-based auth and notifications, and an admin path bootstrapped by a one-time key on first run.

## Stack

- **Go 1.25** — stdlib + `golang.org/x/crypto` only.
- **Frontend** — vanilla JS / CSS, no build step.
- **Crypto** — Argon2id (key derivation) + AES-256-GCM (envelope encryption).
- **Ops** — Docker, Caddy reverse proxy.
- Three binaries: `bot` (the server), `generate-master-secrets`, `secrets-backup`.

## Layout

```
cmd/            bot (server) · generate-master-secrets · secrets-backup
internal/
  crypto/       envelope encryption, Argon2id key derivation
  auth/         users, sessions, admin bootstrap, audit log
  accounts/     per-user trading accounts + encrypted credential store
  platforms/    marketplace adapters: csfloat · dmarket · csmoney · buff163 · youpin
  analytics/    FIFO profit matching, forecasts, counterparties, heatmaps
  sync/         orchestrated history ingestion across platforms
  importtoken/  short-lived tokens for the browser-extension import flow
  sda/          Steam auth (TOTP, login, trade confirmations)
  telegram/     auth + notifications bot
extension/      companion Chrome extension (client-side data import)
web/            dashboard (vanilla JS)
```

See [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) for the encryption and data-flow design, and [`SECURITY.md`](SECURITY.md) for the security policy.

## Running

Requires Go 1.25+.

```bash
# 1. Generate the master secret (protects server-side wrapped keys).
go run ./cmd/generate-master-secrets

# 2. Start the server (prints a one-time admin key on first run).
go run ./cmd/bot

# or with Docker:
docker compose up -d
```

The first-run admin key is written to `data/INITIAL_ADMIN_KEY.txt` — use it to create the first account, then delete it.

## License

[AGPL-3.0](LICENSE) — self-hosting and modification are welcome; network use must share source.
