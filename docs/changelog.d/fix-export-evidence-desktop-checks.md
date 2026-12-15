### Fixed

- **A desktop VM export builds its public evidence** (#977, `images/vm_export/evidence.py`). The evidence schema
  listed the cold-boot checks without the two desktop checks (`graphical_target_default`, `display_manager_active`)
  that the cold boot reports for a `-desktop` OS, so every desktop export was refused at the evidence step after a
  passing cold boot. The schema now takes the desktop flag the same way the cold boot does.
