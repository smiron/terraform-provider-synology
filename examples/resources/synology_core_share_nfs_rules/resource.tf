# The home network may mount the media shared folder read and write, and
# the hosts of example.com read only.
resource "synology_core_share_nfs_rules" "media" {
  share = "media"

  rules = [
    {
      client = "192.0.2.0/24"
      access = "read_write"
    },
    {
      client = "*.example.com"
      access = "read_only"
      squash = "all_to_guest"
    },
  ]
}
