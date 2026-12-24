# Ana may read the films folder; the family group may also add to it.
resource "synology_core_acl" "films" {
  path = "/media/films"

  entries = [
    {
      principal_type = "user"
      principal      = "ana"
      type           = "allow"
      permissions    = ["read_data", "exe_file", "read_attr", "read_ext_attr", "read_perm"]
    },
    {
      principal_type = "group"
      principal      = "family"
      type           = "allow"
      permissions = [
        "read_data", "write_data", "append_data", "exe_file",
        "read_attr", "write_attr", "read_ext_attr", "write_ext_attr", "read_perm",
      ]
      applies_to = ["this_folder", "child_folders"]
    },
  ]
}
