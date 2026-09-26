output "ip" {
  description = "The machine's public address (SSH only)."
  value       = scaleway_instance_ip.machine.address
}

output "machine_type" {
  description = "The instance type, for the report."
  value       = var.machine_type
}
