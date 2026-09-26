# The loopback bench: one machine runs the mirror and the load generator
# together (test/bench/local.sh), pinned to separate cores, so that no link
# caps the figure and what is measured is the software on 16 cores. It shares
# nothing with the two-machine bench next door: its own state, its own
# resources, reachable by SSH from the allow-list only (nothing else listens
# outside loopback).

data "http" "my_ip" {
  url = "https://api.ipify.org?format=text"
}

locals {
  allowed_cidrs  = length(var.allowed_cidrs) > 0 ? var.allowed_cidrs : ["${chomp(data.http.my_ip.response_body)}/32"]
  ssh_public_key = chomp(file(pathexpand(var.ssh_public_key_path)))
  tags           = ["kissmirror", "bench", "loopback"]
}

resource "scaleway_instance_ip" "machine" {
  tags = local.tags
}

resource "scaleway_instance_security_group" "machine" {
  name                    = var.name_prefix
  description             = "KissMirror loopback bench: SSH from the allow-list, nothing else"
  inbound_default_policy  = "drop"
  outbound_default_policy = "accept"
  stateful                = true
  tags                    = local.tags

  dynamic "inbound_rule" {
    for_each = local.allowed_cidrs
    content {
      action   = "accept"
      protocol = "TCP"
      port     = 22
      ip_range = inbound_rule.value
    }
  }
}

resource "scaleway_block_volume" "data" {
  name       = "${var.name_prefix}-data"
  iops       = var.volume_iops
  size_in_gb = var.data_volume_gb
  tags       = local.tags
}

resource "scaleway_instance_server" "machine" {
  name              = var.name_prefix
  type              = var.machine_type
  image             = var.image
  ip_id             = scaleway_instance_ip.machine.id
  security_group_id = scaleway_instance_security_group.machine.id
  tags              = local.tags

  root_volume {
    volume_type = "sbs_volume"
    size_in_gb  = var.root_volume_gb
  }

  additional_volume_ids = [scaleway_block_volume.data.id]

  user_data = {
    cloud-init = templatefile("${path.module}/cloud-init/machine.yaml.tftpl", {
      ssh_public_key = local.ssh_public_key
    })
  }
}
