resource "synology_container_network" "backend" {
  name     = "backend"
  subnet   = "172.30.0.0/16"
  ip_range = "172.30.1.0/24"
  gateway  = "172.30.0.1"
}
