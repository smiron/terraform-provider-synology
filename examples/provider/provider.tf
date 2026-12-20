// basic usage
provider "synology" {
  host     = "https://synology.local:5001"
  user     = "tf-user"
  password = "testing-password" // use it only for testing purposes, use SYNOLOGY_PASSWORD env var to set this value

  // DSM's self-signed certificate: pin its public key (see Certificate Verification)
  tls_spki_sha256 = ["0dUd2fH1ZsYnWZq9tiW6mfY4FpMldrlbbf6LHXwmbJQ="]
}

// OTP with cached session in keyring
provider "synology" {
  host       = "https://synology.local:5001"
  user       = "tf-user"
  password   = "testing-password"
  otp_secret = "0123456789ABCDEF"
  session_cache = {
    mode = "keyring" # auto | keyring | file | memory | off
  }
}

// OTP with cached session in file
provider "synology" {
  host       = "https://synology.local:5001"
  user       = "tf-user"
  password   = "testing-password"
  otp_secret = "0123456789ABCDEF"
  session_cache = {
    mode = "file" # auto | keyring | file | memory | off
    path = pathexpand("~/.cache/synology-tf")
  }
}
