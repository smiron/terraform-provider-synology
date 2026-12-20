# Import by shared folder, kind (user or group) and name. Only a permission
# set for that user or group itself can be imported; one it has through a
# group belongs to the group.
terraform import synology_core_share_permission.ana_photo photo/user/ana
terraform import synology_core_share_permission.family_photo photo/group/family
