# Import by the certificate's id, as DSM lists it. The PEM cannot be read
# from DSM: the first apply after an import sends the configuration's again.
terraform import synology_core_certificate.home Ab1Cd2
