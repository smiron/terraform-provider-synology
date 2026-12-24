# Alert after 5 failed sign-ins within 10 minutes.
resource "synology_core_security_advisor_alert" "brute_force" {
  analyzer = "brute_force_attack"
  label    = "BruteForceAttack"

  thresholds = {
    thresh_fails   = 5
    thresh_minutes = 10
  }
}
