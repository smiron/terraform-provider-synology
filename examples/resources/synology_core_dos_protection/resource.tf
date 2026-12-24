# DoS protection on the interface facing the internet. The plan warns when
# it turns protection on: make sure the provider does not reach DSM through
# that interface.
resource "synology_core_dos_protection" "this" {
  adapters = {
    pppoe = true
  }
}
