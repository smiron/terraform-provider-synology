# Only this site may show DSM in a frame.
resource "synology_settings_embedding" "this" {
  blocked       = true
  allowed_sites = ["https://dashboard.example.com"]
}
