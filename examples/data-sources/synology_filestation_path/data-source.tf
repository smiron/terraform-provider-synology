data "synology_filestation_path" "films" {
  path = "/media/films"
}

check "films_folder" {
  assert {
    condition     = data.synology_filestation_path.films.exists && data.synology_filestation_path.films.is_dir
    error_message = "/media/films is missing or is not a folder."
  }
}

output "films_owner" {
  value = data.synology_filestation_path.films.owner
}
