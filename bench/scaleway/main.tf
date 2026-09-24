# One KissMirror server with a block volume for its store, and one
# load-generating client, reachable only from the allow-list (the public IP of
# the machine running terraform by default) and from each other on exactly the
# two ports the bench needs.

data "http" "my_ip" {
  url = "https://api.ipify.org?format=text"
}

locals {
  allowed_cidrs  = length(var.allowed_cidrs) > 0 ? var.allowed_cidrs : ["${chomp(data.http.my_ip.response_body)}/32"]
  ssh_public_key = chomp(file(pathexpand(var.ssh_public_key_path)))
  common_tags    = ["kissmirror", "bench"]
}

# The addresses are reserved first, so that each security group can name the
# other machine's address without a cycle through the instances.
resource "scaleway_instance_ip" "server" {
  tags = local.common_tags
}

resource "scaleway_instance_ip" "client" {
  tags = local.common_tags
}

resource "scaleway_instance_security_group" "server" {
  name                    = "${var.name_prefix}-server"
  description             = "KissMirror bench server: SSH from the allow-list, the mirror's HTTP and HTTPS ports from the allow-list and the client"
  inbound_default_policy  = "drop"
  outbound_default_policy = "accept"
  stateful                = true
  tags                    = local.common_tags

  dynamic "inbound_rule" {
    for_each = local.allowed_cidrs
    content {
      action   = "accept"
      protocol = "TCP"
      port     = 22
      ip_range = inbound_rule.value
    }
  }

  # The mirror's two ports, from the allow-list (so that a human can open the
  # dashboard during a run) and from the client (which is what measures).
  dynamic "inbound_rule" {
    for_each = { for pair in setproduct(local.allowed_cidrs, [var.http_port, var.https_port]) : "${pair[0]}-${pair[1]}" => pair }
    content {
      action   = "accept"
      protocol = "TCP"
      port     = inbound_rule.value[1]
      ip_range = inbound_rule.value[0]
    }
  }

  dynamic "inbound_rule" {
    for_each = [var.http_port, var.https_port]
    content {
      action   = "accept"
      protocol = "TCP"
      port     = inbound_rule.value
      ip_range = "${scaleway_instance_ip.client.address}/32"
    }
  }

  # The admin listener (spec §11.1) stays on loopback and is reached over SSH,
  # so it is not opened here.
}

resource "scaleway_instance_security_group" "client" {
  name                    = "${var.name_prefix}-client"
  description             = "KissMirror bench client: SSH from the allow-list, the seed tree from the server only"
  inbound_default_policy  = "drop"
  outbound_default_policy = "accept"
  stateful                = true
  tags                    = local.common_tags

  dynamic "inbound_rule" {
    for_each = local.allowed_cidrs
    content {
      action   = "accept"
      protocol = "TCP"
      port     = 22
      ip_range = inbound_rule.value
    }
  }

  # The load generator serves the seed tree here, and the mirror's `bench` repo
  # fetches from it during the seed phase. Only the server may reach it: the
  # tree is the upstream, and nothing else has any business reading it.
  inbound_rule {
    action   = "accept"
    protocol = "TCP"
    port     = var.seed_port
    ip_range = "${scaleway_instance_ip.server.address}/32"
  }
}

# The store lives on its own volume: an NVMe-class block volume, mounted at
# /var/lib/kissmirror by run.sh's provision phase (by label, so that an
# instance replacement finds it again).
resource "scaleway_block_volume" "data" {
  name       = "${var.name_prefix}-data"
  iops       = var.volume_iops
  size_in_gb = var.data_volume_gb
  tags       = local.common_tags
}

resource "scaleway_instance_server" "server" {
  name              = "${var.name_prefix}-server"
  type              = var.server_type
  image             = var.image
  ip_id             = scaleway_instance_ip.server.id
  security_group_id = scaleway_instance_security_group.server.id
  tags              = concat(local.common_tags, ["server"])

  root_volume {
    volume_type = "sbs_volume"
    size_in_gb  = var.server_root_volume_gb
  }

  additional_volume_ids = [scaleway_block_volume.data.id]

  user_data = {
    cloud-init = templatefile("${path.module}/cloud-init/server.yaml.tftpl", {
      ssh_public_key = local.ssh_public_key
    })
  }
}

resource "scaleway_instance_server" "client" {
  name              = "${var.name_prefix}-client"
  type              = var.client_type
  image             = var.image
  ip_id             = scaleway_instance_ip.client.id
  security_group_id = scaleway_instance_security_group.client.id
  tags              = concat(local.common_tags, ["client"])

  root_volume {
    volume_type = "sbs_volume"
    size_in_gb  = var.client_root_volume_gb
  }

  user_data = {
    cloud-init = templatefile("${path.module}/cloud-init/client.yaml.tftpl", {
      ssh_public_key = local.ssh_public_key
    })
  }
}
