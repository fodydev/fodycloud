# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later

output "dashboard_url" {
  description = "URL of the FodyCloud dashboard."
  value       = "https://dashboard.${var.base_domain}"
}

output "site_urls" {
  description = "The platform's addresses, one role each."
  value = {
    home      = "https://${var.base_domain}"
    dashboard = "https://dashboard.${var.base_domain}"
    admin     = "https://admin.${var.base_domain}"
    docs      = "https://${var.base_domain}/docs"
    api       = "https://api.${var.base_domain}/v1"
    mcp       = "https://mcp.${var.base_domain}/mcp"
    status    = var.status_page ? "https://status.${var.base_domain}" : null
  }
}

output "apps_domain" {
  description = "Domain under which student apps get free subdomains (<app>.apps.<base_domain>)."
  value       = "apps.${var.base_domain}"
}

output "dns_records" {
  description = "DNS records to create at your DNS provider. With apps_dns, apps.<base_domain> is delegated to the servers (NS, plus an A record for each name server) instead of a *.apps wildcard."
  value = concat([
    { type = "A", name = var.base_domain, value = local.public_ip },
    { type = "A", name = "dashboard.${var.base_domain}", value = local.public_ip },
    { type = "A", name = "admin.${var.base_domain}", value = local.public_ip },
    { type = "A", name = "api.${var.base_domain}", value = local.public_ip },
    { type = "A", name = "mcp.${var.base_domain}", value = local.public_ip },
    ], local.apps_dns ? concat(
    # Each server answers for apps.<base_domain> (internal/appsdns).
    [for ns in local.dns_nameservers : { type = "NS", name = "apps.${var.base_domain}", value = ns }],
    [for k, srv in local.servers : { type = "A", name = "ns-${srv.node_name}.${var.base_domain}", value = srv.public_ip }],
    ) : [
    { type = "A", name = "*.apps.${var.base_domain}", value = local.public_ip },
    ], local.has_nodes ? [
    # The nodes' agents connect to the control plane here.
    { type = "A", name = "nodes.${var.base_domain}", value = local.public_ip },
    ] : [], var.status_page ? [
    { type = "A", name = "status.${var.base_domain}", value = local.public_ip },
  ] : [])
}

output "nodes" {
  description = "The servers running apps, by node name: region and public IP (the control plane's own server included)."
  value       = { for k, srv in local.servers : srv.node_name => { region = srv.region, region_label = srv.region_label, public_ip = srv.public_ip, role = srv.role } }
}

output "tls_mode" {
  description = "How certificates are obtained."
  value = (local.dns01_enabled ? "Let's Encrypt DNS-01 (${var.acme_dns_provider}), wildcard *.apps.${var.base_domain}; custom domains by the control plane" :
    local.apps_wildcard ? "the control plane: wildcard *.apps.${var.base_domain} (DNS-01 through the apps DNS) and custom domains (HTTP-01); Traefik: the platform's sites (TLS-ALPN-01)" :
  local.acme_enabled ? "Traefik TLS-ALPN-01 per hostname; custom domains by the control plane (HTTP-01)" : "self-signed (ACME disabled)")
}

output "ssh_command" {
  description = "Command to log in to the server."
  value       = "ssh -p ${var.ssh_port} ${var.ssh_user}@${var.host}"
}

output "postgres_password" {
  description = "Password of the `fodycloud` PostgreSQL user (internal network only)."
  value       = random_password.postgres.result
  sensitive   = true
}

output "valkey_password" {
  description = "Password of the Valkey (Redis-compatible) instance (internal network only)."
  value       = random_password.valkey.result
  sensitive   = true
}

output "mcp_url" {
  description = "MCP endpoint for AI agents (Streamable HTTP, Bearer API token)."
  value       = "https://mcp.${var.base_domain}/mcp"
}

output "control_plane_version" {
  description = "Content hash of the control-plane source deployed."
  value       = local.control_plane_version
}

output "admin_password" {
  description = "Initial password of admin_email (change it after first login)."
  value       = var.admin_email != "" ? random_password.admin[0].result : null
  sensitive   = true
}

output "restic_password" {
  description = "Encryption password of the off-site restic repository. Store it somewhere safe: backups are useless without it."
  value       = local.restic_password
  sensitive   = true
}

output "secrets_key" {
  description = "Key of the students' secrets in the platform's database. Store it with restic_password: a restored database's environment variables and database passwords can't be read without it."
  value       = local.secrets_key
  sensitive   = true
}

output "node_restic_passwords" {
  description = "Per node: the encryption password of its own off-site restic repository. Store them with restic_password: a node's backups are useless without its password."
  value       = { for k, p in random_password.node_restic : k => p.result }
  sensitive   = true
}

output "backups" {
  description = "Where each server's backups go."
  value = merge(
    { (local.primary_node) = local.backup_enabled ? "local + restic s3:${local.backup_s3_url}/${local.backup_bucket}" : "local only (/var/backups/fodycloud); set backup_s3_* for off-site copies" },
    # node_backup_s3 is sensitive as a whole; the endpoints and buckets aren't secrets.
    { for k in keys(var.nodes) : k => nonsensitive(local.node_backup[k].enabled ? "local + restic ${local.node_backup[k].repository}" : "local only (/var/backups/fodycloud)") },
  )
}
