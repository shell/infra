# v4 → v5: cloudflare_record was renamed to cloudflare_dns_record. These tell
# Terraform the records are the same objects (the v5 provider converts their
# state), so nothing is destroyed or recreated. Safe to delete after the first
# successful v5 apply.

moved {
  from = cloudflare_record.terraform_managed_resource_04670919a4e64b2183f68f100a359073_0
  to   = cloudflare_dns_record.terraform_managed_resource_04670919a4e64b2183f68f100a359073_0
}

moved {
  from = cloudflare_record.terraform_managed_resource_c139fb84b0b209ac980d328b3ee11f44_4
  to   = cloudflare_dns_record.terraform_managed_resource_c139fb84b0b209ac980d328b3ee11f44_4
}

moved {
  from = cloudflare_record.terraform_managed_resource_f976558874d70ef469baa2bccb55752f_9
  to   = cloudflare_dns_record.terraform_managed_resource_f976558874d70ef469baa2bccb55752f_9
}

moved {
  from = cloudflare_record.terraform_managed_resource_d946111a9c89b0ec528ce8743ac57015_10
  to   = cloudflare_dns_record.terraform_managed_resource_d946111a9c89b0ec528ce8743ac57015_10
}

moved {
  from = cloudflare_record.terraform_managed_resource_d9b67b518c845f8a763a6e6b153ed9af_11
  to   = cloudflare_dns_record.terraform_managed_resource_d9b67b518c845f8a763a6e6b153ed9af_11
}

moved {
  from = cloudflare_record.terraform_managed_resource_e23cb3edbeda4f0aef771f5ac9eee48c_13
  to   = cloudflare_dns_record.terraform_managed_resource_e23cb3edbeda4f0aef771f5ac9eee48c_13
}

moved {
  from = cloudflare_record.terraform_managed_resource_bbf0e6e1756a8dd79d3676636615592f_14
  to   = cloudflare_dns_record.terraform_managed_resource_bbf0e6e1756a8dd79d3676636615592f_14
}

moved {
  from = cloudflare_record.terraform_managed_resource_1f90f4bf2c01b5bdbf92116d9f1aae3e_15
  to   = cloudflare_dns_record.terraform_managed_resource_1f90f4bf2c01b5bdbf92116d9f1aae3e_15
}

moved {
  from = cloudflare_record.terraform_managed_resource_bda2e6b5fe9488a1c858c74c8d5d9dbe_20
  to   = cloudflare_dns_record.terraform_managed_resource_bda2e6b5fe9488a1c858c74c8d5d9dbe_20
}

moved {
  from = cloudflare_record.terraform_managed_resource_1b770ee617f29d1a79ee35a3cc0c87ca_23
  to   = cloudflare_dns_record.terraform_managed_resource_1b770ee617f29d1a79ee35a3cc0c87ca_23
}

moved {
  from = cloudflare_record.meet_penkin
  to   = cloudflare_dns_record.meet_penkin
}

moved {
  from = cloudflare_record.umami_penkin
  to   = cloudflare_dns_record.umami_penkin
}

moved {
  from = cloudflare_record.france_guide_penkin
  to   = cloudflare_dns_record.france_guide_penkin
}

moved {
  from = cloudflare_record.penk_in_preview
  to   = cloudflare_dns_record.penk_in_preview
}

moved {
  from = cloudflare_record.headlamp_tunnel
  to   = cloudflare_dns_record.headlamp_tunnel
}

moved {
  from = cloudflare_record.maptoposter_tunnel
  to   = cloudflare_dns_record.maptoposter_tunnel
}

# maptoposter.penk.in: tunnel CNAME -> VPS A record. Moving the address keeps
# it one record (updated, or replaced destroy-first) instead of a create that
# would collide with the existing CNAME.
moved {
  from = cloudflare_dns_record.maptoposter_tunnel
  to   = cloudflare_dns_record.maptoposter_penkin
}
