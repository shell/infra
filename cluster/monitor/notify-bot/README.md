# notify-bot runbook

Telegram notification bot on the monitor VM (source: `tools/notify-bot/`).
It receives Alertmanager webhooks (threaded alert messages with Loki log
context and silence buttons) and *arr/Seerr/Bazarr/SABnzbd media webhooks (digested),
and posts them into one Telegram supergroup with three topics: Alerts, Media,
Reports. Long polling only; no Telegram webhook.

Listens on `:8095` in the container, published as `192.168.10.230:8095`.
Keep both ports equal: Docker DNATs the published port to the container port
before UFW's route rules run, so a rule for 8095 would never match traffic
headed for container port 8080 (Sonarr's Test then just hangs).
UFW allows servarr only (`ansible/inventory/host_vars/monitor.yml`).
Alertmanager reaches it over the `monitoring` Docker network.

This file lives here and not in `docs/` because the repo's `/docs` is gitignored.

## One-time Telegram setup

1. Create a new Telegram supergroup and enable Topics (group settings).
2. Add the existing bot to the group as admin (manage topics, post, edit and
   delete messages).
3. Create three topics: Alerts, Media, Reports.
4. Find the chat ID and topic IDs: send a message in each topic, then call
   `getUpdates` **while the bot is stopped** (a running bot consumes the
   updates). `chat.id` is the supergroup ID (negative, `-100...`);
   `message_thread_id` is the topic ID.
5. Set `TELEGRAM_CHAT_ID` in `.env.enc` (see Secrets) and put the topic IDs
   into `config.yml` under `topics.alerts|media|reports`. The bot requires
   nonzero IDs.

Never paste the bot token into docs, chats, commits or shell history that is
shared. It lives only in `.env.enc`.

## Secrets

Set `TELEGRAM_BOT_TOKEN` (the existing bot), `TELEGRAM_CHAT_ID` (the
forum supergroup ID), `WEBHOOK_SECRET`, and `FORGEJO_REGISTRY_TOKEN` (see
Registry access below).

1. `cp cluster/monitor/notify-bot/.env.example cluster/monitor/notify-bot/.env`
2. Generate the secret with `openssl rand -hex 32` and fill in all values.
3. Run `scripts/encrypt-secrets.sh`. It finds every `.env` under `cluster/`
   and runs `sops --encrypt` into a sibling `.env.enc`, skipping any that
   already exist. To change one later, always pass the dotenv type, or sops
   rewrites numbers such as the chat ID in scientific notation:
   `EDITOR=vim sops --input-type dotenv --output-type dotenv cluster/monitor/notify-bot/.env.enc`
4. Commit `.env.enc` only. `.env` is gitignored.
5. The same `WEBHOOK_SECRET` value goes into `NOTIFY_BOT_SECRET` of the
   `prometheus` stack (`cluster/monitor/prometheus/.env.enc`).

Webhook auth: `Authorization: Bearer <WEBHOOK_SECRET>` or HTTP Basic with the
secret as password (any username). `/healthz` and `/metrics` are open.

## Media apps

Configure each app's UI by hand. Use `<WEBHOOK_SECRET>` as the placeholder
for the secret from the Secrets section.

- **Sonarr / Radarr**: Settings → Connect → + Webhook.
  - URL: `http://192.168.10.230:8095/hooks/arr`
  - Method: POST
  - Username: `arr`; password: `<WEBHOOK_SECRET>`
  - Triggers: On Grab, On Import/Upgrade, On Health Issue, On Health Restored,
    On Manual Interaction Required.
- **Bazarr**: Settings → Notifications → Apprise URL:
  `json://arr:<WEBHOOK_SECRET>@192.168.10.230:8095/hooks/bazarr`
- **SABnzbd**: Config → Notifications → Apprise → enable, URL:
  `json://arr:<WEBHOOK_SECRET>@192.168.10.230:8095/hooks/apprise/sabnzbd`.
  Enable only the problem types (Download failed, Warning, Error, Disk full,
  Queue paused); grabs and imports already come from Sonarr/Radarr. Failure
  and warning notifications are sent immediately, the rest are digested.
- **Prowlarr**: no connection. Its grab notifications duplicate the ones
  Sonarr/Radarr send (which already name the indexer and Prowlarr), and the bot
  does not parse Prowlarr's format.
- **Seerr**: Settings → Notifications → Webhook.
  - URL: `http://192.168.10.230:8095/hooks/seerr`
  - Authorization header: `Bearer <WEBHOOK_SECRET>`
  - Payload: default JSON.
  - Types: enable the same types as the current Telegram agent.

**How media messages behave**: all media apps share one message per burst.
The first event posts at once; every later event, from any app, is folded into
that message by editing it every few seconds, grouped by app and kind (e.g.
"Sonarr · 12 grabbed" with the episodes listed). The burst ends after
`digest_window` (3m) without a new event, or after 30 minutes; the next event
starts a new message. Telegram notifies only for the first post, not for
edits, so urgent events (health issues, manual interaction required, SABnzbd
failures, "now available") that join an open burst also get a short reply to
the burst message, which does notify.

**Verify and cut over**

1. Press each app's **Test** button. A message should land in 🎬 Media within
   a few seconds (a new message, or the open burst message updates).
2. If nothing arrives, run `docker logs notify-bot` on monitor and check the
   response code. A 401 means a wrong secret. A 400 means the payload shape
   differs from the parser fixtures: capture the body, fix
   `tools/notify-bot/internal/media` and its testdata, release a new
   `notify-bot/v*` tag, and bump the compose pin (see Releasing a new version).
3. Network: Sonarr, Radarr, Seerr and SABnzbd share the `piavpn` container's network.
   Their requests reach `192.168.10.230` only if `PIA_LOCAL_NETWORK` in
   `cluster/servarr/servarr/.env.enc` covers `192.168.10.0/24` (the example
   value `192.168.0.0/16` does). Traffic arrives from servarr
   (`192.168.10.142`), which the UFW rule allows. Bazarr is not behind the VPN.
4. Disable each app's old Telegram connection only after its Test passes.

## Rollout order

The alert route, the `NotifyBotDown` / `NotifyBotDeliveryFailing` fallback
route and the `logs:` annotations are already in this repo. What is left is
release, IDs, secrets, and applying, in this order. Nothing is deployed until
step 8, so steps 1-7 can be done at leisure.

1. **Telegram**: do the One-time Telegram setup above; record the supergroup
   chat ID and the Alerts, Media and Reports topic IDs.
2. **Release the image**: push tag `notify-bot/v0.1.0` (see Releasing a new
   version), then pin `image:` in `compose.yml` to `:v0.1.0@sha256:<digest>`.
3. **Registry access**: Forgejo sets `REQUIRE_SIGNIN_VIEW`, so there is no
   anonymous pull, and packages have no visibility switch of their own. Create
   a read-only token (avatar → Settings → Applications, permission
   **package: Read** only) and add it as `FORGEJO_REGISTRY_TOKEN` to
   `cluster/monitor/notify-bot/.env.enc`. Deploy logs in to `git.sf.penk.in`
   as `vlad` with it before `docker compose` pulls
   (`ansible/playbooks/deploy.yml`, "Log in to the Forgejo container
   registry").
4. **Bot config and secrets**: fill `topics.*` in `config.yml` and set
   `TELEGRAM_CHAT_ID` in `cluster/monitor/notify-bot/.env.enc` (see Secrets).
5. **Alertmanager secrets**: `sops --input-type dotenv --output-type dotenv cluster/monitor/prometheus/.env.enc` and
   - set `TELEGRAM_CHAT_ID` to the new supergroup ID. This one value drives
     both the Alertmanager fallback route (`NotifyBotDown`,
     `NotifyBotDeliveryFailing`) and the PVE backup-failure webhook;
   - add `NOTIFY_BOT_SECRET` = the bot's `WEBHOOK_SECRET`. The prometheus
     stack refuses to start without it.
6. **Reports**:
   - set `proxmox_backup.telegram_reports_topic_id` in
     `ansible/inventory/group_vars/proxmox.yml` to the Reports topic ID;
   - in Forgejo → repo Settings → Actions → Secrets, change
     `SF_TELEGRAM_CHAT_ID` to the new supergroup ID and add
     `SF_TELEGRAM_REPORTS_TOPIC_ID` = the Reports topic ID (Maintenance
     workflow reports).
7. Commit steps 2-6 and merge to main.
8. **Apply**, via Forgejo workflows only:
   1. **Provision -> firewall** (monitor UFW: servarr → 8095).
   2. **Provision -> proxmox-backup**: updates the existing PVE `telegram`
      webhook in place with the new chat and topic.
   3. **Deploy -> monitor -> notify-bot**; check
      `curl -s http://192.168.10.230:8095/healthz` (200) from the LAN.
   4. **Deploy -> monitor -> prometheus** (Alertmanager route + rules), then
      **Deploy -> monitor -> loki** (rules with `logs:` annotations).
9. **Verify**: a test alert (or the next real one) creates a thread in 🚨
   Alerts; the next Maintenance run reports into 📋 Reports;
   `NotifyBotDeliveryFailing` stays inactive in Prometheus.
10. **Media apps**: switch each app's notifications to the bot (Media apps
    section), then remove their Telegram connections.

## Releasing a new version

1. Push a tag `notify-bot/vX.Y.Z`; the `notify-bot-release` Forgejo workflow
   builds and pushes `git.sf.penk.in/vlad/notify-bot:vX.Y.Z` and prints the digest.
2. Update `image:` in `compose.yml` to `:vX.Y.Z@sha256:<digest>`.
3. Merge to main and run **Deploy -> monitor -> notify-bot**.
