resource "cloudflare_dns_record" "terraform_managed_resource_04670919a4e64b2183f68f100a359073_0" {
  content = local.vps_ip
  name    = "penk.in"
  proxied = true
  ttl     = 1
  type    = "A"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_c139fb84b0b209ac980d328b3ee11f44_4" {
  comment = "SF Homelab"
  content = "192.168.10.141"
  name    = "*.sf.penk.in"
  proxied = false
  ttl     = 300
  type    = "A"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_f976558874d70ef469baa2bccb55752f_9" {
  content = "fm1.penk.in.dkim.fmhosted.com"
  name    = "fm1._domainkey.penk.in"
  proxied = false
  ttl     = 1
  type    = "CNAME"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_d946111a9c89b0ec528ce8743ac57015_10" {
  content = "fm2.penk.in.dkim.fmhosted.com"
  name    = "fm2._domainkey.penk.in"
  proxied = false
  ttl     = 1
  type    = "CNAME"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_d9b67b518c845f8a763a6e6b153ed9af_11" {
  content = "fm3.penk.in.dkim.fmhosted.com"
  name    = "fm3._domainkey.penk.in"
  proxied = false
  ttl     = 1
  type    = "CNAME"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_e23cb3edbeda4f0aef771f5ac9eee48c_13" {
  content = "penk.in"
  name    = "www.penk.in"
  proxied = true
  ttl     = 1
  type    = "CNAME"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_bbf0e6e1756a8dd79d3676636615592f_14" {
  content  = "in2-smtp.messagingengine.com"
  name     = "penk.in"
  priority = 20
  proxied  = false
  ttl      = 1
  type     = "MX"
  zone_id  = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_1f90f4bf2c01b5bdbf92116d9f1aae3e_15" {
  content  = "in1-smtp.messagingengine.com"
  name     = "penk.in"
  priority = 10
  proxied  = false
  ttl      = 1
  type     = "MX"
  zone_id  = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_bda2e6b5fe9488a1c858c74c8d5d9dbe_20" {
  content = "v=DMARC1; p=none; rua=mailto:penkinv@gmail.com"
  name    = "_dmarc.penk.in"
  proxied = false
  ttl     = 1
  type    = "TXT"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "terraform_managed_resource_1b770ee617f29d1a79ee35a3cc0c87ca_23" {
  content = "v=spf1 include:spf.messagingengine.com ?all"
  name    = "penk.in"
  proxied = false
  ttl     = 1
  type    = "TXT"
  zone_id = "58c9b190951f16693081984b12d63835"
}

resource "cloudflare_dns_record" "meet_penkin" {
  comment = "Jitsi Meet on Hostinger VPS"
  content = local.vps_ip
  name    = "meet.penk.in"
  proxied = false
  ttl     = 300
  type    = "A"
  zone_id = var.zone_id
}

resource "cloudflare_dns_record" "umami_penkin" {
  comment = "Umami analytics on Hostinger VPS"
  content = local.vps_ip
  name    = "umami.penk.in"
  proxied = true
  ttl     = 1
  type    = "A"
  zone_id = var.zone_id
}

# maptoposter API + job queue; render workers in the home cluster pull jobs
# from it. Was a CNAME to the k8s tunnel (see moved.tf).
resource "cloudflare_dns_record" "maptoposter_penkin" {
  comment = "maptoposter API on Hostinger VPS"
  content = local.vps_ip
  name    = "maptoposter.penk.in"
  proxied = true
  ttl     = 1
  type    = "A"
  zone_id = var.zone_id
}

resource "cloudflare_dns_record" "france_guide_penkin" {
  comment = "France guide on Hostinger VPS"
  content = local.vps_ip
  name    = "france-guide.penk.in"
  proxied = true
  ttl     = 1
  type    = "A"
  zone_id = var.zone_id
}

resource "cloudflare_dns_record" "penk_in_preview" {
  comment = "penk.in preview on Hostinger VPS"
  content = local.vps_ip
  name    = "new.penk.in"
  proxied = true
  ttl     = 1
  type    = "A"
  zone_id = var.zone_id
}

resource "cloudflare_dns_record" "loam_penkin" {
  comment = "Loam instance on second Hostinger VPS"
  content = local.vps_ip_2
  name    = "loam.penk.in"
  proxied = false
  ttl     = 300
  type    = "A"
  zone_id = var.zone_id
}

resource "cloudflare_dns_record" "loam_wildcard_penkin" {
  comment = "Loam instance subdomains on second Hostinger VPS"
  content = local.vps_ip_2
  name    = "*.loam.penk.in"
  proxied = false
  ttl     = 300
  type    = "A"
  zone_id = var.zone_id
}

# Static annamerkurova.com copy on Hostinger VPS: one proxied, one direct
resource "cloudflare_dns_record" "ann_penkin" {
  comment = "annamerkurova static site on Hostinger VPS (proxied)"
  content = local.vps_ip
  name    = "ann.penk.in"
  proxied = true
  ttl     = 1
  type    = "A"
  zone_id = var.zone_id
}

resource "cloudflare_dns_record" "ann2_penkin" {
  comment = "annamerkurova static site on Hostinger VPS (direct)"
  content = local.vps_ip
  name    = "ann2.penk.in"
  proxied = false
  ttl     = 300
  type    = "A"
  zone_id = var.zone_id
}
