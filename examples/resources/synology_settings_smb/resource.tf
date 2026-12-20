resource "synology_settings_smb" "this" {
  enabled      = true
  workgroup    = "WORKGROUP"
  min_protocol = "SMB2"
  max_protocol = "SMB3"

  transport_encryption = "client_defined"
  server_signing       = "client_defined"
  ntlmv1_auth          = false
}
