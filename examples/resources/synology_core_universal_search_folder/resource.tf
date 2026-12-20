# Universal Search indexes the names of every file in the folder, and the
# content of its documents.
resource "synology_core_universal_search_folder" "manuals" {
  path     = "/docs/manuals"
  name     = "Manuals"
  document = true
}
