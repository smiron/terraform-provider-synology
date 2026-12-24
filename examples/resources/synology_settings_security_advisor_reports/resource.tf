# A shared folder and a path in it, without a slash in front.
resource "synology_settings_security_advisor_reports" "this" {
  monthly_report = true
  location       = "reports/security"
}
