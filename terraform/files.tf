# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later

# Everything shipped to the servers: platform files (configuration, scripts,
# systemd units) and the control-plane source, which each server builds itself.
# To add a file: an entry in local.platform_files (the same on every server),
# or in local.server_files when it differs per server (see AGENTS.md).
locals {
  # The platform's whole source, shipped and built on the server (no registry
  # needed). The image also packs it into the archive served at
  # <domain>/source (AGPL-3.0 section 13), so this is an allow-list: never
  # add state files, terraform.tfvars, .terraform/ or qemu/.work/ (secrets).
  repo_root = abspath("${path.module}/..")
  source_list = sort(concat(
    [
      "go.mod", "go.sum", "Dockerfile", "LICENSE", "NOTICE", "REUSE.toml", ".gitignore", ".shellcheckrc",
      "README.md", "CONTRIBUTING.md", "TRADEMARKS.md", "AGENTS.md", "CLAUDE.md",
      "SECURITY.md", "CODE_OF_CONDUCT.md", "GOVERNANCE.md",
      "terraform/README.md", "terraform/terraform.tfvars.example", "terraform/.terraform.lock.hcl",
      "qemu/README.md", "qemu/test.tfvars", "qemu/test-usernet.tfvars", "qemu/test-cluster.tfvars",
    ],
    tolist(fileset(local.repo_root, "cmd/**")),
    tolist(fileset(local.repo_root, "internal/**")),
    tolist(fileset(local.repo_root, "docs/**")),
    tolist(fileset(local.repo_root, "LICENSES/**")),
    tolist(fileset(local.repo_root, "scripts/**")),
    tolist(fileset(local.repo_root, ".github/**")),
    tolist(fileset(local.repo_root, "terraform/*.tf")),
    tolist(fileset(local.repo_root, "terraform/files/**")),
    tolist(fileset(local.repo_root, "terraform/templates/**")),
    tolist(fileset(local.repo_root, "qemu/*.sh")),
    tolist(fileset(local.repo_root, "qemu/e2e/**")),
  ))
  source_files = {
    for f in local.source_list : "/opt/fodycloud/src/${f}" => { mode = "0644", content = file("${local.repo_root}/${f}") }
  }
  control_plane_version = substr(sha256(join("", [for f in local.source_list : filesha256("${local.repo_root}/${f}")])), 0, 12)

  # The servers: this one ("primary", the control plane's), and var.nodes,
  # which run the apps of their region through the node agent.
  primary_node = coalesce(var.region.node, "${var.region.name}-1")
  servers = merge(
    {
      primary = {
        role              = "control"
        is_control        = true
        node_name         = local.primary_node
        region            = var.region.name
        region_label      = coalesce(var.region.label, var.region.name)
        public_ip         = local.public_ip
        sshd_port         = local.sshd_port
        data_disk_device  = var.data_disk_device
        swap_size_gb      = var.swap_size_gb
        apps_pg_password  = random_password.apps_postgres.result
        build_concurrency = var.build_concurrency
        app_runtime       = var.app_runtime
      }
    },
    {
      for name, n in var.nodes : name => {
        role              = "node"
        is_control        = false
        node_name         = name
        region            = n.region
        region_label      = n.region_label != "" ? n.region_label : n.region
        public_ip         = n.public_ip != "" ? n.public_ip : n.host
        sshd_port         = coalesce(n.server_ssh_port, n.ssh_port)
        data_disk_device  = n.data_disk_device
        swap_size_gb      = coalesce(n.swap_size_gb, var.swap_size_gb)
        apps_pg_password  = random_password.node_apps_postgres[name].result
        build_concurrency = n.build_concurrency
        app_runtime       = coalesce(n.app_runtime, var.app_runtime)
      }
    },
  )
  has_nodes = length(var.nodes) > 0
  # The apps' DNS (internal/appsdns): every server answers for
  # apps.<base_domain>, under the name ns-<node>.<base_domain>.
  apps_dns = var.apps_dns == null ? local.has_nodes : var.apps_dns
  # The control plane gets the apps' certificates itself (ACME): custom
  # domains always, and the wildcard of the apps' names when every server
  # answers their DNS (DNS-01). Traefik's resolver then keeps only the
  # platform's own sites, and the apps' names without apps_dns.
  apps_wildcard = local.acme_enabled && local.apps_dns
  apps_resolver = local.apps_wildcard ? "" : local.default_resolver
  dns_nameservers = concat(["ns-${local.primary_node}.${var.base_domain}"],
  [for name in sort(keys(var.nodes)) : "ns-${name}.${var.base_domain}"])
  # The nodes' agents reach the control plane on nodes.<base_domain>.
  nodes_host_rule = local.has_nodes ? " || Host(`nodes.${var.base_domain}`)" : ""
  # The public status page (status.<base_domain>), served by the control plane.
  status_host_rule = var.status_page ? " || Host(`status.${var.base_domain}`)" : ""
  # Read by the control plane (FC_NODES_FILE): the nodes and the SHA-256 of
  # their agents' tokens.
  nodes_json = jsonencode([
    for name, n in local.servers : {
      name              = name
      region            = n.region
      region_label      = n.region_label
      public_ip         = n.public_ip
      token_sha256      = sha256(local.node_tokens[name])
      build_concurrency = n.build_concurrency
    } if !n.is_control
  ])
  # The agents' tokens (fcn_…).
  node_tokens = { for name in keys(var.nodes) : name => "fcn_${random_password.node_token[name].result}" }
  # With the local test CA, the nodes' Traefik reaches the primary's step-ca
  # through its port 443 (TLS passthrough on ca.<base_domain>, test-ca.yml).
  node_acme_ca_server = local.test_ca ? "https://ca.${var.base_domain}/acme/acme/directory" : local.acme_ca_server

  # Files that differ per server (they override platform_files).
  server_files = {
    for k, srv in local.servers : k => merge(
      {
        "/etc/docker/daemon.json" = {
          mode    = "0644"
          content = templatefile("${path.module}/templates/daemon.json.tftpl", { app_runtime = srv.app_runtime })
        }
        "/opt/fodycloud/config/host.env" = {
          mode = "0644"
          content = templatefile("${path.module}/templates/host.env.tftpl", {
            role                  = srv.role
            data_disk_device      = srv.data_disk_device
            swap_size_gb          = srv.swap_size_gb
            timezone              = var.timezone
            backup_retention_days = var.backup_retention_days
            restic_image          = var.images.restic
            restic_network        = var.test_fixtures && srv.is_control ? "fodycloud-s3" : ""
            restic_hostname       = srv.is_control ? "fodycloud" : k
            apps_subnet           = var.apps_subnet
            apps_ip_range         = local.apps_ip_range
            alert_disk_percent    = var.alert_disk_percent
            alert_memory_percent  = var.alert_memory_percent
            alert_cert_days       = var.alert_cert_days
            app_runtime           = srv.app_runtime
          })
        }
        "/opt/fodycloud/.env" = {
          mode = "0600"
          content = templatefile("${path.module}/templates/stack.env.tftpl", {
            role                   = srv.role
            base_domain            = var.base_domain
            tls_resolver           = local.default_resolver
            traefik_apps_ip        = local.traefik_apps_ip
            apps_db_ip             = local.apps_db_ip
            appsdb_subnet          = var.appsdb_subnet
            apps_db_memory         = var.apps_db_memory
            apps_db_temp_files     = var.apps_db_temp_file_limit
            apps_postgres_password = srv.apps_pg_password
            images                 = var.images
            # The platform's own secrets stay on the control plane's server.
            postgres_password        = srv.is_control ? random_password.postgres.result : ""
            valkey_password          = srv.is_control ? random_password.valkey.result : ""
            secrets_key              = srv.is_control ? local.secrets_key : ""
            control_plane_version    = local.control_plane_version
            public_ip                = srv.public_ip
            apps_tls_resolver        = local.apps_resolver
            acme_directory           = srv.is_control && local.acme_enabled ? coalesce(local.acme_ca_server, "https://acme-v02.api.letsencrypt.org/directory") : ""
            acme_email               = srv.is_control ? var.acme_email : ""
            acme_orders_per_3h       = var.acme_limits.orders_per_3h
            acme_certs_per_week      = var.acme_limits.certificates_per_domain_week
            disk_quota               = srv.data_disk_device != "" ? "true" : "false"
            build_concurrency        = srv.build_concurrency
            build_timeout            = var.build_timeout
            builder_cpus             = var.builder_cpus
            builder_memory           = var.builder_memory
            admin_email              = srv.is_control ? var.admin_email : ""
            smtp_host                = srv.is_control ? local.smtp_host : ""
            smtp_port                = local.smtp_port
            smtp_username            = srv.is_control && !var.test_fixtures ? var.smtp_username : ""
            smtp_password            = srv.is_control && !var.test_fixtures ? var.smtp_password : ""
            mail_from                = var.mail_from
            abuse_cpu_minutes        = var.abuse_cpu_minutes
            signup_limit_per_hour    = var.signup_limit_per_hour
            abandon_grace_days       = var.abandon_grace_days
            abandon_check_interval   = var.abandon_check_interval
            bandwidth_check_interval = var.bandwidth_check_interval
            log_level                = var.log_level
            log_format               = var.log_format
            log_retention_days       = var.log_retention_days
            cert_retry_after         = var.cert_retry_after
            operator_name            = var.operator_name
            operator_country         = var.operator_country
            operator_email           = var.operator_contact_email
            operator_data_location   = var.operator_data_location
            source_url               = var.source_url
            region                   = srv.region
            region_label             = srv.region_label
            control_plane_apps       = var.apps_on_control_plane ? "on" : "off"
            app_runtime              = srv.app_runtime
            node_name                = srv.node_name
            control_extra_hosts      = srv.is_control ? "${local.nodes_host_rule}${local.status_host_rule}" : ""
            status_page              = var.status_page ? "true" : "false"
            acme_ca_certs            = local.acme_ca_pem != "" ? "/etc/traefik/acme-ca.pem" : ""
            node_ca_file             = local.acme_ca_pem != "" ? "/etc/fodycloud/acme-ca.pem" : ""
            compose_file             = var.test_fixtures && srv.is_control ? "compose.yaml:compose.test.yaml" : "compose.yaml"
            compose_profiles         = local.apps_dns ? "${srv.role},apps-dns" : srv.role
            dns_nameservers          = join(",", local.dns_nameservers)
            dns_default_ip           = local.public_ip
            dns_zone_file            = local.apps_dns ? "/var/lib/fodycloud-dns/zone.json" : ""
          })
        }
        "/opt/fodycloud/traefik/dynamic/wake.yml" = {
          mode = "0644"
          content = templatefile("${path.module}/templates/traefik-wake.yml.tftpl", {
            apps_host_regex = "^[a-z0-9-]+\\.apps\\.${replace(var.base_domain, ".", "\\.")}$"
            role            = srv.role
            # Who answers on this server: the control plane, or the agent.
            wake_service = srv.is_control ? "control-plane@docker" : "node-wake"
            # The server's latency probe (the dashboard's closest-region hint).
            ping_host = local.apps_dns ? "${srv.node_name}.ping.apps.${var.base_domain}" : ""
            # Its copy of the status page (readable when the control plane is down).
            status_host   = local.apps_dns && var.status_page ? "${srv.node_name}.status.apps.${var.base_domain}" : ""
            cert_resolver = local.apps_resolver
          })
        }
        "/opt/fodycloud/traefik/traefik.yml" = {
          mode = "0644"
          content = templatefile("${path.module}/templates/traefik.yml.tftpl", {
            acme_enabled      = local.acme_enabled
            dns01_enabled     = local.dns01_enabled
            acme_email        = var.acme_email
            acme_ca_server    = srv.is_control ? local.acme_ca_server : local.node_acme_ca_server
            acme_cert_hours   = local.test_ca ? 24 : 0 # step-ca issues 24-hour certificates
            acme_dns_provider = var.acme_dns_provider
            base_domain       = var.base_domain
          })
        }
        "/etc/fodycloud/firewall.nft" = {
          mode = "0644"
          content = templatefile("${path.module}/templates/firewall.nft.tftpl", {
            ssh_port        = srv.sshd_port
            ssh_cidrs_v4    = [for c in var.admin_ssh_cidrs : c if !strcontains(c, ":")]
            ssh_cidrs_v6    = [for c in var.admin_ssh_cidrs : c if strcontains(c, ":")]
            apps_db_ip      = local.apps_db_ip
            traefik_apps_ip = local.traefik_apps_ip
            apps_dns        = local.apps_dns
            # The nodes reach the test SeaweedFS published on the main server.
            test_s3_from = var.test_fixtures && srv.is_control ? [for n in values(local.servers) : n.public_ip if !n.is_control] : []
            s3_port      = local.test_s3_port
          })
        }
        "/etc/fail2ban/jail.d/fodycloud.local" = {
          mode    = "0644"
          content = templatefile("${path.module}/templates/fail2ban.local.tftpl", { ssh_port = srv.sshd_port })
        }
      },
      srv.is_control ? local.control_files : {
        "/opt/fodycloud/config/node-token" = {
          mode    = "0600"
          content = "${local.node_tokens[k]}\n"
        }
        # Only the control plane's server uses these (nodes never use DNS-01:
        # it doesn't work with the apps' DNS).
        "/opt/fodycloud/traefik/dns.env"  = { mode = "0600", content = "" }
        "/opt/fodycloud/config/oauth.env" = { mode = "0600", content = "" }
        "/opt/fodycloud/config/admin.env" = { mode = "0600", content = "" }
        "/opt/fodycloud/config/backup.env" = {
          mode = "0600"
          content = local.node_backup[k].enabled ? join("", [
            "RESTIC_REPOSITORY=${local.node_backup[k].repository}\n",
            "RESTIC_PASSWORD=${random_password.node_restic[k].result}\n",
            "AWS_ACCESS_KEY_ID=${local.node_backup[k].access_key}\n",
            "AWS_SECRET_ACCESS_KEY=${local.node_backup[k].secret_key}\n",
          ]) : ""
        }
        "/opt/fodycloud/config/nodes.json" = { mode = "0644", content = "[]\n" }
        "/opt/fodycloud/compose.test.yaml" = { mode = "0644", content = "# test fixtures run on the control plane's server only\n" }
      },
    )
  }

  # Files of the control plane's server only.
  control_files = merge(local.test_ca_files, {
    "/opt/fodycloud/config/nodes.json" = {
      mode    = "0644"
      content = "${local.nodes_json}\n"
    }
    "/opt/fodycloud/traefik/dynamic/test-ca.yml" = {
      mode = "0644"
      content = local.test_ca && local.has_nodes ? join("\n", [
        "# Generated by OpenTofu (test CA only): the nodes' Traefik reaches step-ca",
        "# through this server's port 443, by SNI, with TLS passthrough.",
        "tcp:",
        "  routers:",
        "    test-ca:",
        "      rule: \"HostSNI(`ca.${var.base_domain}`)\"",
        "      entryPoints: [websecure]",
        "      service: test-ca",
        "      tls:",
        "        passthrough: true",
        "  services:",
        "    test-ca:",
        "      loadBalancer:",
        "        servers:",
        "          - address: \"ca.${var.base_domain}:9000\"",
        "",
      ]) : "# Generated by OpenTofu: nothing here without nodes and the test CA.\n"
    }
  })


  # Platform files shipped to every server (server_files override some of
  # them): destination path => { content, mode }.
  platform_files = {
    "/opt/fodycloud/bootstrap.sh" = {
      mode    = "0755"
      content = file("${path.module}/files/bootstrap.sh")
    }
    "/opt/fodycloud/config/plans.json" = {
      mode = "0644"
      content = jsonencode({
        plans        = var.plans
        apps_domain  = "apps.${var.base_domain}"
        apps_network = "fodycloud-apps"
      })
    }
    "/opt/fodycloud/config/apps-pg_hba.conf" = {
      mode = "0644"
      content = templatefile("${path.module}/templates/apps-pg_hba.conf.tftpl", {
        apps_subnet   = var.apps_subnet
        appsdb_subnet = var.appsdb_subnet
      })
    }
    "/opt/fodycloud/compose.yaml" = {
      mode    = "0644"
      content = file("${path.module}/files/compose.yaml")
    }
    # Sign-in with a forge: only the providers the operator configured
    # (an empty file = email and password only). Read by the control plane
    # through compose's env_file.
    "/opt/fodycloud/config/oauth.env" = {
      mode = "0600"
      content = join("", [
        for name, app in {
          GITHUB   = var.oauth_github == null ? null : merge(var.oauth_github, { url = "", label = "" })
          GITLAB   = var.oauth_gitlab
          CODEBERG = var.oauth_codeberg
          } : app == null ? "" : join("", [
            "FC_OAUTH_${name}_CLIENT_ID=${app.client_id}\n",
            "FC_OAUTH_${name}_CLIENT_SECRET=${app.client_secret}\n",
            app.url == "" ? "" : "FC_OAUTH_${name}_URL=${app.url}\n",
            app.label == "" ? "" : "FC_OAUTH_${name}_LABEL=${app.label}\n",
        ])
      ])
    }
    "/opt/fodycloud/config/admin.env" = {
      mode    = "0600"
      content = var.admin_email != "" ? "ADMIN_EMAIL=${var.admin_email}\nADMIN_PASSWORD=${random_password.admin[0].result}\n" : ""
    }
    "/opt/fodycloud/compose.test.yaml" = {
      mode    = "0644"
      content = var.test_fixtures ? templatefile("${path.module}/templates/compose.test.yaml.tftpl", { test_ca = local.test_ca, base_domain = var.base_domain, s3_published_ip = local.has_nodes ? local.public_ip : "", s3_port = local.test_s3_port }) : "# test fixtures disabled\n"
    }
    "/opt/fodycloud/traefik/acme-ca.pem" = {
      mode    = "0644"
      content = local.acme_ca_pem
    }
    "/opt/fodycloud/config/backup.env" = {
      mode = "0600"
      content = local.backup_enabled ? join("", [
        "RESTIC_REPOSITORY=s3:${local.backup_s3_url}/${local.backup_bucket}\n",
        "RESTIC_PASSWORD=${local.restic_password}\n",
        "AWS_ACCESS_KEY_ID=${local.backup_access_key}\n",
        "AWS_SECRET_ACCESS_KEY=${local.backup_secret_key}\n",
      ]) : ""
    }
    "/opt/fodycloud/restore.sh" = {
      mode    = "0755"
      content = file("${path.module}/files/restore.sh")
    }
    "/opt/fodycloud/traefik/dynamic/tls.yml" = {
      mode    = "0644"
      content = file("${path.module}/files/traefik-tls.yml")
    }
    "/opt/fodycloud/traefik/dns.env" = {
      mode    = "0600"
      content = join("", [for k, v in var.acme_dns_env : "${k}=${v}\n"])
    }
    "/opt/fodycloud/hostlib.sh" = {
      mode    = "0644"
      content = file("${path.module}/files/hostlib.sh")
    }
    "/opt/fodycloud/backup.sh" = {
      mode    = "0755"
      content = file("${path.module}/files/backup.sh")
    }
    "/opt/fodycloud/health.sh" = {
      mode    = "0755"
      content = file("${path.module}/files/health.sh")
    }
    "/etc/systemd/system/fodycloud-health.service" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-health.service")
    }
    "/etc/systemd/system/fodycloud-health.timer" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-health.timer")
    }
    "/etc/ssh/sshd_config.d/10-fodycloud.conf" = {
      mode    = "0644"
      content = file("${path.module}/files/sshd-fodycloud.conf")
    }
    "/etc/systemd/resolved.conf.d/90-fodycloud.conf" = {
      mode    = "0644"
      content = "# Managed by OpenTofu (FodyCloud): no LLMNR/mDNS listeners on public interfaces.\n[Resolve]\nLLMNR=no\nMulticastDNS=no\n"
    }
    "/etc/systemd/journald.conf.d/90-fodycloud.conf" = {
      mode = "0644"
      content = templatefile("${path.module}/templates/journald.conf.tftpl", {
        retention_days = var.log_retention_days
        max_size       = var.log_max_size
      })
    }
    "/etc/logrotate.d/fodycloud" = {
      mode    = "0644"
      content = file("${path.module}/files/logrotate.conf")
    }
    "/etc/sysctl.d/90-fodycloud.conf" = {
      mode    = "0644"
      content = file("${path.module}/files/sysctl.conf")
    }
    "/etc/apt/apt.conf.d/20auto-upgrades" = {
      mode    = "0644"
      content = "APT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n"
    }
    "/etc/systemd/system/fodycloud-firewall.service" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-firewall.service")
    }
    "/etc/systemd/system/docker.service.d/10-fodycloud.conf" = {
      mode    = "0644"
      content = file("${path.module}/files/docker-override.conf")
    }
    "/etc/systemd/system/fodycloud-backup.service" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-backup.service")
    }
    "/etc/systemd/system/fodycloud-prune.service" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-prune.service")
    }
    "/etc/systemd/system/fodycloud-prune.timer" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-prune.timer")
    }
    "/etc/systemd/system/fodycloud-backup.timer" = {
      mode    = "0644"
      content = file("${path.module}/files/fodycloud-backup.timer")
    }
  }

  # Self-extracting bundle per server: writes every file into a private
  # staging dir, then hands over to bootstrap.sh, which installs them and
  # converges the host.
  bundles = { for k, files in local.server_files : k => join("\n", concat(
    [
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      "umask 077",
      "STAGE=\"$(mktemp -d /root/.fodycloud-stage.XXXXXX)\"",
      "trap 'rm -rf \"$STAGE\"' EXIT",
      "put() { mkdir -p \"$STAGE$(dirname \"$1\")\"; base64 -d > \"$STAGE$1\"; chmod \"$2\" \"$STAGE$1\"; }",
    ],
    [for dest, f in merge(local.platform_files, files, local.source_files) : "put '${dest}' ${f.mode} <<'__FODYCLOUD_B64__'\n${base64encode(f.content)}\n__FODYCLOUD_B64__"],
    ["bash \"$STAGE/opt/fodycloud/bootstrap.sh\" \"$STAGE\"", ""],
  )) }
}
