output "hash" {
  value     = provider::synology::mkpasswd(var.password)
  sensitive = true
}
