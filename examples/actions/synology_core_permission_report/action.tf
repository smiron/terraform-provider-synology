action "synology_core_permission_report" "monthly" {
  config {
    shares    = ["media", "family"]
    save_path = "/reports/permissions"
  }
}

# Write a new report whenever the permissions on media change.
resource "terraform_data" "media_permissions" {
  input = synology_core_share_permissions.media.users

  lifecycle {
    action_trigger {
      events  = [after_update]
      actions = [action.synology_core_permission_report.monthly]
    }
  }
}

# Or write one from the command line:
# terraform apply -invoke=action.synology_core_permission_report.monthly
