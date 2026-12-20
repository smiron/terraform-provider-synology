data "synology_core_configuration_backup" "this" {}

check "configuration_backed_up" {
  assert {
    condition     = data.synology_core_configuration_backup.this.enabled
    error_message = "DSM does not back its configuration up automatically."
  }
}
