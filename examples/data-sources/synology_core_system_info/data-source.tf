data "synology_core_system_info" "this" {}

output "dsm" {
  value = "${data.synology_core_system_info.this.model} runs DSM ${data.synology_core_system_info.this.product_version}"
}

# Stop a plan on a DSM older than the release the configuration was written for.
check "dsm_release" {
  assert {
    condition     = data.synology_core_system_info.this.build_number >= 90080
    error_message = "This configuration needs DSM 7.4.1 or later."
  }
}
