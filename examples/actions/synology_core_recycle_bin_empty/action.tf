action "synology_core_recycle_bin_empty" "media" {
  config {
    share = "media"
  }
}

# Run it from the command line when the Recycle Bin should be emptied:
# terraform apply -invoke=action.synology_core_recycle_bin_empty.media
