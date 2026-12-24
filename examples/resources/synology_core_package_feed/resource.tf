# Package Center > Settings > Package Sources.
resource "synology_core_package_feed" "community" {
  name = "Example feed"
  url  = "https://packages.example.com/"
}
