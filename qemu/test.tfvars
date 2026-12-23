# Variables for the local QEMU test VM on the virtual network created by
# `sudo qemu/net-setup.sh` (see run-vm.sh): the VM is 203.0.113.10 with real
# ports, like a VPS. Without that network use test-usernet.tfvars (NET=user).
host                 = "203.0.113.10"
public_ip            = "203.0.113.10"
ssh_port             = 22
ssh_user             = "root"
ssh_private_key_path = "../qemu/.work/id_ed25519"
base_domain          = "fodycloud.internal"
acme_email           = "admin@fodycloud.internal"
test_ca_dir          = "../qemu/.work/ca" # local ACME CA (step-ca in the VM); root made by qemu/ca-init.sh
data_disk_device     = "/dev/vdb"
swap_size_gb         = 2
admin_email          = "admin@fodycloud.internal"

# Test fixtures: Mailpit (email) and SeaweedFS (S3 for restic backups) run in the VM.
test_fixtures = true
# Flag CPU abuse after 2 minutes instead of 30 so the e2e test stays short.
abuse_cpu_minutes = 2
# Most test traffic comes from one client address: allow repeated runs within an hour.
signup_limit_per_hour = 200

# The apps' DNS on the single VM too (on by itself with nodes): its tests run
# in every cycle, and the PC's delegation of apps.fodycloud.internal
# (sudo qemu/net-setup.sh --delegate-apps) gets answers without the cluster.
apps_dns = true

# The public status page (status.fodycloud.internal), and on the cluster
# each server's copy (<node>.status.apps.fodycloud.internal).
status_page = true

# The production plans' app sizes, relaxed where other tests would be
# disturbed: nothing sleeps, stops or counts bandwidth, student and research
# keep 5 and 10 custom domains (e2e/18 fills 5), and apps share the default
# memory × max_apps (free: 1 GB instead of 512 MB). Plus "sleepy" (idle sleep after 1 minute), "tiny"
# (storage limits small enough to fill), "budget" (a small memory total),
# "unused" (short unused-app delays) and "metered" (a tiny monthly bandwidth)
# for their tests.
plans = {
  free     = { cpus = 0.5, memory = "512m", disk = "1G", pids = 128, max_apps = 2, max_custom_domains = 0, sleep_after_minutes = 0, db_size = "100M", db_connections = 5, cache_memory = "32m" }
  student  = { cpus = 1, memory = "1g", disk = "5G", pids = 512, max_apps = 5, max_custom_domains = 5, sleep_after_minutes = 0, volume_size = "1G", db_size = "1G", db_connections = 20, cache_memory = "128m" }
  research = { cpus = 2, memory = "4g", disk = "20G", pids = 1024, max_apps = 10, max_custom_domains = 10, sleep_after_minutes = 0, volume_size = "5G", db_size = "5G", db_connections = 50, cache_memory = "512m" }
  sleepy   = { cpus = 0.25, memory = "256m", disk = "1G", pids = 128, max_apps = 2, max_custom_domains = 0, sleep_after_minutes = 1 }
  # "tiny": storage limits small enough to fill in a test.
  tiny = { cpus = 0.25, memory = "256m", disk = "1G", pids = 128, max_apps = 2, max_custom_domains = 0, sleep_after_minutes = 0, volume_size = "20M", db_size = "20M", db_connections = 5, cache_memory = "16m" }
  # Unused-app rule in minutes instead of weeks: warned after ~3 min without
  # visits or deploys, stopped ~2 min later (abandon_grace_days below).
  unused = { cpus = 0.25, memory = "256m", disk = "1G", pids = 128, max_apps = 2, max_custom_domains = 0, sleep_after_minutes = 0, abandon_after_days = 0.0021 }
  # "budget": apps share 512 MB, an app has up to 512 MB (e2e/05-plans.sh).
  budget = { cpus = 1, memory = "512m", memory_total = "512m", disk = "1G", pids = 128, max_apps = 3, max_custom_domains = 0, sleep_after_minutes = 0 }
  # "metered": 100 KB of bandwidth a month per app (e2e/17-metrics-and-unused.sh).
  metered = { cpus = 0.25, memory = "256m", disk = "1G", pids = 128, max_apps = 2, max_custom_domains = 0, sleep_after_minutes = 0, bandwidth_monthly = "100k" }
}
abandon_grace_days       = 0.0014
abandon_check_interval   = "1m"
bandwidth_check_interval = "1m"
log_level                = "debug" # every request, so a failure can be traced
cert_retry_after         = "1m"
build_timeout            = "30m" # a slow link must not fail a first Java build

# Example operator for the legal policies.
operator_name          = "FodyCloud Test Operator"
operator_country       = "Cameroon"
operator_contact_email = "privacy@fodycloud.internal"
operator_data_location = "a test VM"

# Sign-in with a forge: a dummy GitHub app (the e2e suite checks the button and
# the redirect to github.com, never signs in). The full flow uses the local
# Forgejo as "Codeberg", enabled by qemu/e2e/25-forge-sign-in.sh.
oauth_github = { client_id = "e2e-dummy-client-id", client_secret = "e2e-dummy-client-secret" }
