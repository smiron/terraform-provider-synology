data "synology_core_time_zones" "all" {}

# Fail the plan when the zone a configuration sets is not one DSM offers.
check "time_zone_known" {
  assert {
    condition     = contains([for z in data.synology_core_time_zones.all.zones : z.name], "Amsterdam")
    error_message = "DSM offers no time zone named Amsterdam."
  }
}
