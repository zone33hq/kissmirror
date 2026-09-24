output "server_ip" {
  description = "Public IPv4 of the KissMirror server (SSH as root; the dashboard on the HTTP port)."
  value       = scaleway_instance_ip.server.address
}

output "client_ip" {
  description = "Public IPv4 of the load-generating client (SSH as root)."
  value       = scaleway_instance_ip.client.address
}

output "mirror_url" {
  description = "The mirror as the client and the allow-list reach it over plain HTTP; the bench repo is at mirror_url/bench/."
  value       = "http://${scaleway_instance_ip.server.address}:${var.http_port}"
}

output "mirror_https_url" {
  description = "The mirror over TLS, with the self-signed certificate run.sh's provision phase writes (the second bench leg; HTTPS=0 skips it)."
  value       = "https://${scaleway_instance_ip.server.address}:${var.https_port}"
}

output "seed_url" {
  description = "The load generator's seed tree on the client, which the server's bench repo fetches from."
  value       = "http://${scaleway_instance_ip.client.address}:${var.seed_port}/"
}

output "allowed_cidrs" {
  description = "The allow-list applied to both security groups."
  value       = local.allowed_cidrs
}

output "instance_types" {
  description = "The instance types the run used, recorded in the report next to the figure."
  value       = { server = var.server_type, client = var.client_type }
}
