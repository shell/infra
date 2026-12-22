# Homelab infrastructure

Infrastructure as code for my homelab: Docker Compose stacks deployed with Ansible, a Talos Kubernetes cluster managed by Flux, and Cloudflare DNS via Terraform. Secrets are SOPS/age-encrypted.

## Repo hosting and CI

The primary repo lives on a self-hosted Forgejo instance at `https://git.sf.penk.in/vlad/infra` (`origin`). This GitHub repo is a read-only push mirror: issues and pull requests here aren't monitored, and pushes made directly here are overwritten by the next sync.

All CI/CD runs on Forgejo Actions inside the homelab (`.forgejo/workflows/`); GitHub Actions is disabled for this repo. Deployments are manual (`Deploy`, `Provision`, `Terraform` workflows), Renovate opens dependency PRs nightly (`renovate.json5`), and Flux reconciles the Kubernetes manifests under `k8s/` from git.

## Layout

| Path | What |
| --- | --- |
| `ansible/` | Playbooks, inventory, and roles for Docker hosts, Proxmox, and the VPS |
| `cluster/` | Docker Compose stacks per host (`ts-router`, `servarr`, `monitor`, `runner`, `tools`) and Talos machine configs |
| `k8s/` | Flux-managed Kubernetes resources (`infrastructure`, `networking`, `apps`) for the `dell-optiplex` cluster |
| `cloud/` | Hostinger VPS stacks |
| `terraform/` | Cloudflare, Tailscale, and Backblaze B2 roots |
| `tools/notify-bot/` | Go Telegram bot for alerts and media-stack webhooks |
| `scripts/` | SOPS, SSH CA, and Grafana dashboard helpers |
| `.forgejo/` | Forgejo Actions workflows |

See `SECURITY.md` for secret handling and rotation.
