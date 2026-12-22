# Every SMB DFS link DSM has. Clients follow them while DFS is enabled in
# the SMB settings.
resource "synology_core_smb_dfs_links" "this" {
  links = [
    {
      folder  = "/media/remote"
      name    = "archive"
      server  = "files.example.com"
      share   = "archive"
      enabled = true
    },
  ]
}
