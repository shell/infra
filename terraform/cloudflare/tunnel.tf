resource "cloudflare_zero_trust_tunnel_cloudflared" "k8s_dashboards" {
  account_id    = local.cloudflare_account_id
  name          = "dell-optiplex-k8s"
  tunnel_secret = local.tunnel_secret
  config_src    = "cloudflare"
}

resource "cloudflare_zero_trust_tunnel_cloudflared_config" "k8s_dashboards" {
  account_id = local.cloudflare_account_id
  tunnel_id  = cloudflare_zero_trust_tunnel_cloudflared.k8s_dashboards.id

  config = {
    ingress = [
      {
        hostname = "headlamp.penk.in"
        service  = "http://my-headlamp.kube-system.svc.cluster.local:80"
      },
      {
        hostname = "maptoposter.penk.in"
        service  = "http://maptoposter-web.apps.svc.cluster.local:5000"
      },
      {
        service = "http_status:404"
      },
    ]
  }
}

resource "cloudflare_dns_record" "headlamp_tunnel" {
  zone_id = var.zone_id
  name    = "headlamp.penk.in"
  type    = "CNAME"
  content = "${cloudflare_zero_trust_tunnel_cloudflared.k8s_dashboards.id}.cfargotunnel.com"
  proxied = true
  ttl     = 1 # automatic; required in v5
}

resource "cloudflare_dns_record" "maptoposter_tunnel" {
  zone_id = var.zone_id
  name    = "maptoposter.penk.in"
  type    = "CNAME"
  content = "${cloudflare_zero_trust_tunnel_cloudflared.k8s_dashboards.id}.cfargotunnel.com"
  proxied = true
  ttl     = 1 # automatic; required in v5
}

# v5 no longer exposes the token on the tunnel resource
data "cloudflare_zero_trust_tunnel_cloudflared_token" "k8s_dashboards" {
  account_id = local.cloudflare_account_id
  tunnel_id  = cloudflare_zero_trust_tunnel_cloudflared.k8s_dashboards.id
}

output "tunnel_token" {
  value     = data.cloudflare_zero_trust_tunnel_cloudflared_token.k8s_dashboards.token
  sensitive = true
}
