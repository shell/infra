# notify-bot

Telegram bot that turns Alertmanager alerts and media-stack webhooks (Sonarr/Radarr, Bazarr, Seerr, SABnzbd via Apprise) into forum-topic messages.
Alerts get a thread per alert with ack/silence buttons and log context from Loki; media events from all apps share one live message per burst: the first event posts at once, later ones are folded in by editing it, and the burst closes after `digest_window` without new events (or after 30 minutes).
It uses Telegram long polling only, with state in SQLite.

## Routes and auth

| Route | Purpose |
| --- | --- |
| `POST /alertmanager` | Alertmanager webhook |
| `POST /hooks/arr`, `/hooks/bazarr`, `/hooks/seerr`, `/hooks/apprise/sabnzbd` | Media webhooks |
| `GET /healthz`, `GET /metrics` | Health and Prometheus metrics (no auth) |

Every other route requires `Authorization: Bearer <WEBHOOK_SECRET>` or HTTP Basic with password `<WEBHOOK_SECRET>` (any username). Otherwise 401.

## Config

Settings live in a YAML file (default `/config/config.yml`, see `config.example.yml`). Secrets come only from the environment:

- `TELEGRAM_BOT_TOKEN`
- `TELEGRAM_CHAT_ID` (overrides the example YAML chat ID)
- `WEBHOOK_SECRET`

## Health and metrics

`/healthz` returns 200 only if the database answers and Telegram is ready, else 503 with a one-line reason. `notify-bot -healthcheck` probes it (`-addr`, default `127.0.0.1:8080`) and is used as the compose healthcheck.

Metrics: `notifybot_webhooks_total{route,code}` and `notifybot_telegram_ready` (1 when Telegram is connected).

## Develop

```sh
cd tools/notify-bot
go vet ./... && go test ./...
```

CI runs the same in `docker build --target test tools/notify-bot`.

## Release

1. One-time: add a repo secret `REGISTRY_TOKEN` in Forgejo, a token with `write:package`.
2. Tag and push:

   ```sh
   git tag notify-bot/vX.Y.Z && git push origin notify-bot/vX.Y.Z
   ```

3. The `notify-bot release` workflow builds and pushes `git.sf.penk.in/vlad/notify-bot:vX.Y.Z` and prints the digest.
4. Bump the image pin in `cluster/monitor/notify-bot/compose.yml` to the new tag and digest.
