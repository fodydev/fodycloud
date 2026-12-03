# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later

# The control plane's server.
resource "terraform_data" "provision" {
  # Re-provision whenever any shipped file (including secrets) or the target
  # server changes. To re-provision a rebuilt server at the same address, run
  # `tofu apply -replace=terraform_data.provision`.
  triggers_replace = {
    bundle = sha256(local.bundles.primary)
    host   = var.host
    port   = var.ssh_port
  }

  lifecycle {
    precondition {
      condition     = !contains(keys(var.nodes), local.primary_node)
      error_message = "A node of var.nodes has the name of this server's node (${local.primary_node}, from var.region): rename one of them."
    }
    precondition {
      condition     = !(local.has_nodes && var.apps_dns == false)
      error_message = "apps_dns can't be false with nodes: visitors reach an app on its own server through the apps' DNS. Remove apps_dns (or set it to true)."
    }
    precondition {
      condition     = !(local.apps_dns && local.dns01_enabled)
      error_message = "apps_dns (on with nodes) and acme_dns_provider don't work together: apps.<base_domain> is delegated to FodyCloud's DNS servers, so your provider can't publish the DNS-01 challenge. Remove acme_dns_provider; app hosts then get one HTTP-01 certificate each."
    }
  }

  connection {
    type        = "ssh"
    host        = var.host
    port        = var.ssh_port
    user        = var.ssh_user
    private_key = file(pathexpand(var.ssh_private_key_path))
    host_key    = var.ssh_host_key
    timeout     = "5m"
  }

  # Uploaded into the SSH user's home directory (not world-readable /tmp)
  # because the bundle contains secrets; removed right after the run.
  provisioner "file" {
    content     = local.bundles.primary
    destination = "${local.remote_home}/.fodycloud-bundle.sh"
  }

  provisioner "remote-exec" {
    inline = [
      "chmod 600 ${local.remote_home}/.fodycloud-bundle.sh",
      "${local.sudo}bash ${local.remote_home}/.fodycloud-bundle.sh; rc=$?; rm -f ${local.remote_home}/.fodycloud-bundle.sh; exit $rc",
    ]
  }
}

# The other servers (var.nodes): same steps, with their own bundle. Their
# agents connect to the control plane when it's up, so the order between
# servers doesn't matter. Rebuilt node: `tofu apply -replace='terraform_data.node_provision["cm-1"]'`.
resource "terraform_data" "node_provision" {
  for_each = var.nodes

  triggers_replace = {
    bundle = sha256(local.bundles[each.key])
    host   = each.value.host
    port   = each.value.ssh_port
  }

  connection {
    type        = "ssh"
    host        = each.value.host
    port        = each.value.ssh_port
    user        = each.value.ssh_user
    private_key = file(pathexpand(var.ssh_private_key_path))
    host_key    = each.value.ssh_host_key
    timeout     = "5m"
  }

  provisioner "file" {
    content     = local.bundles[each.key]
    destination = "${each.value.ssh_user == "root" ? "/root" : "/home/${each.value.ssh_user}"}/.fodycloud-bundle.sh"
  }

  provisioner "remote-exec" {
    inline = [
      "B=${each.value.ssh_user == "root" ? "/root" : "/home/${each.value.ssh_user}"}/.fodycloud-bundle.sh",
      "chmod 600 $B",
      "${each.value.ssh_user == "root" ? "" : "sudo "}bash $B; rc=$?; rm -f $B; exit $rc",
    ]
  }
}
