# Multi-region test cluster (qemu/run-cluster.sh): applied after test.tfvars,
#   tofu -chdir=terraform apply -var-file=../qemu/test.tfvars -var-file=../qemu/test-cluster.tfvars
# eu-1 (203.0.113.10) runs the control plane and the apps of region "eu";
# et-1 and cm-1 run the apps of their region through the node agent. Their
# links to the others are slowed down by net-setup.sh (tc netem).
region = { name = "eu", label = "Europe", node = "eu-1" }

nodes = {
  et-1 = { host = "203.0.113.11", region = "et", region_label = "Ethiopia", data_disk_device = "/dev/vdb", swap_size_gb = 1 }
  # cm-1 runs its apps on gVisor (cluster-test.sh checks it; eu-1 and et-1 keep runc).
  cm-1 = { host = "203.0.113.12", region = "cm", region_label = "Cameroon", data_disk_device = "/dev/vdb", swap_size_gb = 1, app_runtime = "runsc" }
}

# cm-1 backs up to "its own" storage (the same SeaweedFS, another bucket):
# the per-node override; et-1 uses the main storage's nodes/et-1 folder.
node_backup_s3 = {
  cm-1 = { endpoint = "http://203.0.113.10:8333", bucket = "fodycloud-backups-cm/test" }
}
