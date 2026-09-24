variable "zone" {
  description = "Scaleway availability zone for both instances and the data volume."
  type        = string
  default     = "fr-par-1"
}

variable "region" {
  description = "Scaleway region (must contain var.zone)."
  type        = string
  default     = "fr-par"
}

variable "name_prefix" {
  description = "Prefix for every resource name, so that several benches can coexist in one project."
  type        = string
  default     = "kissmirror-bench"
}

# Why these types. The acceptance criterion (spec §13.2 item 10, HA design §8)
# is a reference node of 16 cores, 64 GiB and a 10 GbE link, saturated by cache
# hits from at least 200 concurrent clients. Scaleway sells network bandwidth
# with vCPUs, and no 16-core type comes close to 10 Gbit/s: the best are
# POP2-16C-64G at 3.2 Gbit/s and STANDARD3-X16C-64G at 4.0 Gbit/s. What is
# available, from the Instance API's network.sum_internal_bandwidth per type in
# fr-par-1 (read on 2026-09-23, hourly prices excluding VAT):
#
#   POP2-HC-48C-96G    48 vCPU   96 GiB   9.6 Gbit/s   EUR 1.2700/h   (default)
#   COMPUTE3-X48C-96G  48 vCPU   96 GiB  16.0 Gbit/s   EUR 1.3970/h
#   POP2-HN-10          4 vCPU    8 GiB  10.0 Gbit/s   EUR 0.7264/h
#   GP1-XL             48 vCPU  256 GiB  10.0 Gbit/s   EUR 1.6738/h
#   COMPUTE3-X32C-64G  32 vCPU   64 GiB   8.0 Gbit/s   EUR 0.9363/h
#   POP2-16C-64G       16 vCPU   64 GiB   3.2 Gbit/s   EUR 0.5900/h
#
# The default is POP2-HC-48C-96G: 9.6 Gbit/s is 96 % of the reference link —
# the closest to 10 GbE at a sane price — and its block-storage bandwidth
# (5.9 GB/s) is far above the NIC, so a large object read from the volume
# instead of the page cache never becomes the limit. Its 48 cores are three
# times the reference's 16, which matters only for the HTTPS leg, where Go
# encrypts every byte in user space: read that figure as an upper bound for the
# reference node and record the core count with it (report.py does).
# COMPUTE3-X48C-96G is the type to pass when the question is "how far past
# 10 GbE does it go"; POP2-HN-10 is the cheapest exact 10.0 Gbit/s link, and
# fine for the plain-HTTP leg where sendfile does the work, but its 4 cores
# cannot carry the HTTPS one.
variable "server_type" {
  description = "Instance type of the KissMirror server. Default POP2-HC-48C-96G: 48 vCPU, 96 GiB, 9.6 Gbit/s (96 % of the 10 GbE reference of HA design §8), EUR 1.27/hour."
  type        = string
  default     = "POP2-HC-48C-96G"
}

variable "client_type" {
  description = "Instance type of the load-generating client. The same type as the server on purpose: a client with a narrower link caps the whole run and the figure would be the client's, not the mirror's."
  type        = string
  default     = "POP2-HC-48C-96G"
}

variable "image" {
  description = "Marketplace image label for both instances."
  type        = string
  default     = "ubuntu_noble"
}

variable "data_volume_gb" {
  description = "Size of the block volume mounted at /var/lib/kissmirror (the store). The default tree is about 4 GiB; the rest is room to raise LARGE."
  type        = number
  default     = 100
}

variable "volume_iops" {
  description = "Block volume IOPS class: 5000 (sbs_5k) or 15000 (sbs_15k). The default is sbs_15k, so that a cold read of a large object is never the bottleneck."
  type        = number
  default     = 15000
}

variable "server_root_volume_gb" {
  description = "Root volume of the server. The store is on the block volume; this holds the system and the binary."
  type        = number
  default     = 20
}

variable "client_root_volume_gb" {
  description = "Root volume of the client. It holds the generated tree (about 4 GiB by default), so it has room for a larger LARGE."
  type        = number
  default     = 60
}

variable "seed_port" {
  description = "Port the load generator serves the seed tree on, which the server's bench repo fetches from. The client's security group opens it to the server only."
  type        = number
  default     = 9080
}

variable "http_port" {
  description = "Plain-HTTP port of the mirror (the first bench leg)."
  type        = number
  default     = 8080
}

variable "https_port" {
  description = "HTTPS port of the mirror (the second leg, a self-signed certificate written by run.sh provision)."
  type        = number
  default     = 8443
}

variable "ssh_public_key_path" {
  description = "Public key injected through cloud-init for the root user on both instances."
  type        = string
  default     = "~/.ssh/id_ed25519.pub"
}

variable "allowed_cidrs" {
  description = "CIDRs allowed to reach SSH on both instances and the mirror's ports on the server. Empty: the public IP of the machine running terraform, as a /32."
  type        = list(string)
  default     = []
}
