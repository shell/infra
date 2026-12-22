# Security Guide

This document covers security practices and credential management for the homelab infrastructure.

## Current State

- All secrets are **SOPS + age encrypted** and committed to git. Plaintext secrets never enter the repository.
- Encryption rules live in [`.sops.yaml`](.sops.yaml): `.env` files are committed as `.env.enc`, along with
  `*.secret.yml`, `*.secret.json`, `*.tfvars`, the SSH CA key (`ssh-ca/ca_key.enc`), Talos secrets/machine configs
  (secret fields only), and k8s GitOps secrets (`k8s/**/*.secret.yaml`, decrypted in-cluster by Flux).
- `.env.example` templates are tracked for documentation.
- The age private key is **not** in the repo. It lives at `~/.config/sops/age/keys.txt` on admin machines and is
  provided to CI as a Forgejo secret.

### Working with secrets

```bash
# One-time setup: install sops/age and create the age key
./scripts/setup-sops.sh

# Edit the plaintext of an encrypted file in place (decrypts, opens $EDITOR, re-encrypts)
sops cluster/ts-router/traefik/.env.enc

# Encrypt a newly created plaintext .env (writes <file>.enc)
./scripts/encrypt-secrets.sh

# View an encrypted file without editing
sops --decrypt cluster/ts-router/traefik/.env.enc
```

## Secret Locations

Secrets are grouped by owning stack rather than by service; every stack directory has a `.env.enc`
next to its `.env.example` (e.g. `cluster/ts-router/traefik/`, `cluster/servarr/servarr/`,
`cluster/monitor/notify-bot/`, `cloud/hostinger/srv1517572/...`). Larger configs are stored as
encrypted YAML/JSON:

| Secret | File |
|--------|------|
| Monitoring agent credentials | `ansible/secrets/monitoring.secret.yml` |
| Proxmox Backup Server credentials / encryption key | `ansible/secrets/pbs.secret.yml`, `ansible/secrets/pbs-encryption-key.secret.json` |
| pve-exporter credentials | `cluster/monitor/prometheus/pve-exporter/pve.secret.yml` |
| Authelia config secrets / user database | `cluster/ts-router/authelia/config/secrets.secret.yml`, `users_database.secret.yml` |
| SSH CA private key | `ansible/ssh-ca/ca_key.enc` |
| Talos secrets + machine configs | `cluster/dell-optiplex/secrets.yaml`, `controlplane.yaml`, `worker*.yaml` |
| Kubernetes app/infra secrets | `k8s/**/*.secret.yaml` |

## Credential Rotation Reference

Use this section when you need to rotate credentials (routine maintenance or suspected compromise).
In every case the flow is: edit the encrypted file with `sops <file>`, commit, then deploy/apply.

### Cloudflare API Token
```bash
sops cloud/hostinger/srv1517572/traefik/.env.enc   # CF_DNS_API_TOKEN
# Generate at: https://dash.cloudflare.com/profile/api-tokens (Zone:DNS:Edit)

# After updating:
ansible-playbook ansible/playbooks/deploy.yml -l srv1517572   # or restart traefik on the target host
```

### Telegram Bot Token (notify-bot / Alertmanager)
```bash
# Generate via @BotFather on Telegram
sops cluster/monitor/notify-bot/.env.enc          # TELEGRAM_BOT_TOKEN, WEBHOOK_SECRET
```
For Alertmanager notifications, also update the notification config used by the playbooks
(`ansible/inventory/group_vars/all.yml`) and deploy with Ansible.

### PIA VPN Credentials
```bash
sops cluster/servarr/servarr/.env.enc              # PIA_USER, PIA_PASS
# Manage at: https://www.privateinternetaccess.com/account/client-control-panel
```

### age key compromise
If the age key leaks, every secret in the repo must be considered compromised: rotate the credentials above,
generate a new age key with `./scripts/setup-sops.sh`, replace the recipient in `.sops.yaml`, run
`sops updatekeys` on every encrypted file, and update the key in Forgejo Actions secrets.

## Best Practices

### Before Committing
```bash
# Always check what you're about to commit
git status
git diff --staged

# Plaintext secrets paths are gitignored, but double-check
git diff --staged --name-only | grep -E '\.env$|\.secret\.(yml|json|yaml)$|\.tfvars$'

# Ensure no plaintext slipped into tracked files
git diff --staged | grep -iE "(password|secret|token|key|api)" | head
```

### Generating Strong Passwords
```bash
# 32-character password
openssl rand -base64 32

# 48-character password
openssl rand -base64 36

# URL-safe password (no special chars)
openssl rand -hex 24
```

### Rotation Schedule
| Frequency | What to Rotate |
|-----------|----------------|
| Quarterly | API tokens, service accounts |
| Annually | Database passwords, encryption keys |
| Immediately | After any suspected compromise |

## Security Architecture

### Network Security
- External traffic routes through Traefik reverse proxy (Docker on `ts-router` / VPS, ingress on k8s)
- HTTPS enforced with automatic Let's Encrypt certificates via Cloudflare DNS
- Authelia SSO protects sensitive services (*arr stack, monitoring); Cloudflare Access fronts public endpoints
- Internal services communicate over Docker networks; Tailscale provides private access to the LAN

### Docker / k8s Security
- Docker socket access via `docker-socket-proxy` (limited API exposure)
- Containers run with `no-new-privileges` where possible
- k8s secrets are decrypted in-cluster by Flux's kustomize-controller (SOPS)

### Access Control
- Authelia provides centralized authentication
- Forward auth middleware on Traefik routes
- Tailscale ACLs (Terraform-managed) restrict which devices reach which hosts
- SSH access to hosts via the SSH CA (`ansible/ssh-ca/`, short-lived signed certificates)

## Incident Response

If you suspect a security breach:

1. **Contain** - Disable external access via Cloudflare or firewall
2. **Assess** - Check logs in Authelia, Traefik, and affected services (Loki holds cluster logs)
3. **Rotate** - Change all potentially compromised credentials, including the age key if it may have leaked
4. **Monitor** - Watch for continued unauthorized activity
5. **Review** - Identify how the breach occurred and prevent recurrence
