data "synology_core_firewall_countries" "all" {}

# Fail the plan when a country a rule needs is not in DSM's GeoIP database.
check "countries_known" {
  assert {
    condition     = alltrue([for c in ["NL", "BE"] : contains(data.synology_core_firewall_countries.all.codes, c)])
    error_message = "DSM's GeoIP database lacks a country the firewall rules name."
  }
}
