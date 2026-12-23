# SPDX-FileCopyrightText: 2026 FodyDev and the FodyCloud contributors
# SPDX-License-Identifier: AGPL-3.0-or-later

# Generated secrets. They are kept in the OpenTofu state: use an encrypted
# remote backend in production.

resource "random_password" "postgres" {
  length  = 32
  special = false
}

# Superuser of the students' PostgreSQL server (apps-postgres).
resource "random_password" "apps_postgres" {
  length  = 32
  special = false
}

resource "random_password" "valkey" {
  length  = 32
  special = false
}

# Encryption password of the off-site restic repository (when none is given).
resource "random_password" "restic" {
  count   = var.restic_password == "" ? 1 : 0
  length  = 40
  special = false
}

# Key of the students' secrets in the platform's database (when none is
# given): see var.secrets_key.
resource "random_bytes" "secrets_key" {
  count  = var.secrets_key == "" ? 1 : 0
  length = 32
}

# Initial admin account (only when admin_email is set).
resource "random_password" "admin" {
  count   = var.admin_email != "" ? 1 : 0
  length  = 24
  special = false
}

# Per node (var.nodes): the superuser of its own apps-postgres, and its
# agent's token. The control plane keeps only the token's SHA-256.
resource "random_password" "node_apps_postgres" {
  for_each = var.nodes
  length   = 32
  special  = false
}

resource "random_password" "node_token" {
  for_each = var.nodes
  length   = 40
  special  = false
}

# Per node: the password of its own off-site restic repository, so a node
# can't decrypt another server's backups (the main one holds the platform's
# database).
resource "random_password" "node_restic" {
  for_each = var.nodes
  length   = 40
  special  = false
}
