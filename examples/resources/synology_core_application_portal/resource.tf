# File Station at https://<nas>:<port>/files
resource "synology_core_application_portal" "files" {
  application_id = "SYNO.SDS.App.FileStation3.Instance"
  alias          = "files"
}
