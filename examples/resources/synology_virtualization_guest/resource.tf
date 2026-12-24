resource "synology_virtualization_guest" "ubuntu" {
  name         = "ubuntu"
  storage_name = "default"

  vcpu_num  = 2
  vram_size = 4096 # MB

  network {
    name = "default"
  }

  disk {
    size = 20000 # MB
  }

  iso {
    image_id = synology_virtualization_image.ubuntu.id
    boot     = true
  }

  run = true
}

# A Virtual DSM made in Virtual Machine Manager: import it by its name.
import {
  to = synology_virtualization_guest.vdsm
  id = "virtual-dsm"
}

resource "synology_virtualization_guest" "vdsm" {
  name           = "virtual-dsm"
  type           = "vdsm"
  storage_name   = "Storage 1"
  autorun        = "last_state"
  serial_console = true
  run            = true

  vcpu_num  = 2
  vram_size = 4096

  network {
    name = "Default VM Network"
    mac  = "02:00:00:00:00:01"
  }

  # The data disk only. The disks VMM adds for the system are in
  # system_disk_sizes.
  disk {
    size = 102400
  }
}
