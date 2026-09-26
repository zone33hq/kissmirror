variable "zone" {
  description = "Scaleway availability zone of the machine and its volume."
  type        = string
  default     = "fr-par-1"
}

variable "region" {
  description = "Scaleway region (must contain var.zone)."
  type        = string
  default     = "fr-par"
}

variable "name_prefix" {
  description = "Prefix of every resource's name."
  type        = string
  default     = "kissmirror-loopback"
}

# The two-machine bench's type: 48 cores, so that the mirror can have the
# reference node's 16 (HA design §8) and the load generator the other 32.
variable "machine_type" {
  description = "Instance type of the one machine that runs the mirror and the load generator."
  type        = string
  default     = "POP2-HC-48C-96G"
}

variable "image" {
  description = "Marketplace image label."
  type        = string
  default     = "ubuntu_noble"
}

# The mirror's store and every generated tree live here (mounted at /data).
# A pypi overflow working set alone stores one torch wheel per package on the
# mirror's side, about 29 GB (bench/scaleway/README.md).
variable "data_volume_gb" {
  description = "Block volume mounted at /data: the mirror's store and the trees."
  type        = number
  default     = 150
}

variable "volume_iops" {
  description = "Block volume IOPS class: 5000 (sbs_5k) or 15000 (sbs_15k)."
  type        = number
  default     = 15000
}

variable "root_volume_gb" {
  description = "Root volume: the OS and the binaries."
  type        = number
  default     = 20
}

variable "ssh_public_key_path" {
  description = "Public key authorised for root."
  type        = string
  default     = "~/.ssh/id_ed25519.pub"
}

variable "allowed_cidrs" {
  description = "Who may SSH in. Empty: the public address of the machine running terraform."
  type        = list(string)
  default     = []
}
