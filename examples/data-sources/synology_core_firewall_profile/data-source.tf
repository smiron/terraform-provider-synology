data "synology_core_firewall_profile" "default" {
  name = "default"
}

# The rules that apply to every interface.
output "global_rules" {
  value = [for r in data.synology_core_firewall_profile.default.adapters["global"].rules : "${r.policy} ${r.source_ip}" if r.enabled]
}
