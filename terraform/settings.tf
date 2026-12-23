# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later

# Settings derived from the variables, shared by the files shipped to the server.
locals {
  acme_enabled  = var.acme_email != ""
  dns01_enabled = local.acme_enabled && var.acme_dns_provider != ""

  # Traefik's resolver of the platform's sites (and of the apps' names when
  # the control plane doesn't get their wildcard: files.tf apps_resolver).
  # Custom domains get their certificates from the control plane.
  default_resolver = local.dns01_enabled ? "dns" : (local.acme_enabled ? "tls" : "")

  traefik_apps_ip = cidrhost(var.apps_subnet, 2)
  apps_db_ip      = cidrhost(var.apps_subnet, 3) # apps-postgres; apps get the upper half
  apps_ip_range   = cidrsubnet(var.apps_subnet, 1, 1)

  # Where each server's bundle is uploaded (its SSH user's home: the bundle
  # holds secrets), and how it's run as root.
  ssh_users   = merge({ primary = var.ssh_user }, { for k, n in var.nodes : k => n.ssh_user })
  remote_home = { for k, u in local.ssh_users : k => u == "root" ? "/root" : "/home/${u}" }
  sudo        = { for k, u in local.ssh_users : k => u == "root" ? "" : "sudo " }
  public_ip   = var.public_ip != "" ? var.public_ip : var.host
  sshd_port   = coalesce(var.server_ssh_port, var.ssh_port)

  restic_password = var.restic_password != "" ? var.restic_password : random_password.restic[0].result
  secrets_key     = var.secrets_key != "" ? var.secrets_key : random_bytes.secrets_key[0].base64
  # Test fixtures: Mailpit catches email, SeaweedFS stands in for S3.
  smtp_host         = var.test_fixtures ? "mailpit" : var.smtp_host
  smtp_port         = var.test_fixtures ? 1025 : var.smtp_port
  test_s3_port      = 8333 # SeaweedFS's S3 port, published for the nodes
  backup_s3_url     = var.test_fixtures ? "http://seaweedfs:${local.test_s3_port}" : var.backup_s3_endpoint
  backup_bucket     = var.test_fixtures ? "fodycloud-backups/test" : var.backup_s3_bucket
  backup_enabled    = local.backup_s3_url != "" && local.backup_bucket != ""
  backup_access_key = var.test_fixtures ? "test" : var.backup_s3_access_key
  backup_secret_key = var.test_fixtures ? "test" : var.backup_s3_secret_key

  # Off-site backups per server: each in its own restic repository with its
  # own password. Nodes use their node_backup_s3 entry, else a folder of the
  # main storage (restic ignores it in the main repository). With the test
  # fixtures, nodes reach SeaweedFS on the main server's public IP.
  node_backup = {
    for k in keys(var.nodes) : k => (
      contains(keys(var.node_backup_s3), k) ? {
        enabled    = true
        repository = "s3:${var.node_backup_s3[k].endpoint}/${var.node_backup_s3[k].bucket}"
        access_key = var.node_backup_s3[k].access_key != "" ? var.node_backup_s3[k].access_key : local.backup_access_key
        secret_key = var.node_backup_s3[k].secret_key != "" ? var.node_backup_s3[k].secret_key : local.backup_secret_key
        } : {
        enabled    = local.backup_enabled
        repository = "s3:${var.test_fixtures ? "http://${local.public_ip}:${local.test_s3_port}" : local.backup_s3_url}/${local.backup_bucket}/nodes/${k}"
        access_key = local.backup_access_key
        secret_key = local.backup_secret_key
      }
    )
  }

  # ACME CA: Let's Encrypt (prod or staging), a private CA, or the local test
  # CA (step-ca in the VM, root from qemu/ca-init.sh) when test_ca_dir is set.
  test_ca = var.test_fixtures && var.test_ca_dir != ""
  acme_ca_server = (
    local.test_ca ? "https://ca.${var.base_domain}:9000/acme/acme/directory" :
    var.acme_ca_server != "" ? var.acme_ca_server :
    var.acme_staging ? "https://acme-staging-v02.api.letsencrypt.org/directory" :
    "" # Let's Encrypt production (Traefik's default)
  )
  acme_ca_pem = local.test_ca ? file("${var.test_ca_dir}/root.crt") : var.acme_ca_root_pem
  test_ca_files = local.test_ca ? {
    "/opt/fodycloud/test-ca/root_ca.crt" = { mode = "0644", content = file("${var.test_ca_dir}/root.crt") }
    # Test-only key, readable by step-ca's unprivileged user in the container.
    "/opt/fodycloud/test-ca/root_ca_key" = { mode = "0644", content = file("${var.test_ca_dir}/root.key") }
  } : {}
}
