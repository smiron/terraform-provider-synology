# Let ana manage shared folders and watch the system, without membership of
# administrators.
resource "synology_core_delegated_roles" "ana" {
  principal_type = "user"
  name           = "ana"
  roles          = ["shared_folder", "system_monitoring"]
}
