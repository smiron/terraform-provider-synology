# FTPS uses the certificate.
resource "synology_core_certificate_binding" "ftps" {
  subscriber     = "smbftpd"
  service        = "ftpd"
  certificate_id = synology_core_certificate.home.id
}

# A reverse proxy rule's certificate: its subscriber is ReverseProxy, and its
# service the rule's id.
resource "synology_core_certificate_binding" "app" {
  subscriber     = "ReverseProxy"
  service        = synology_core_reverse_proxy.app.id
  certificate_id = synology_core_certificate.home.id
}
