# Import by the target's name. CHAP passwords cannot be read from DSM: the
# first apply after an import sends the configured ones.
terraform import synology_core_iscsi_target.vm vm
