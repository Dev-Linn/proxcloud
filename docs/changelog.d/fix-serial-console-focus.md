### Fixed

- **Customer console: Serial.** Pressing Enter after reconnecting could start another connection instead
  of reaching the guest. The terminal now takes focus when the connection is ready unless you moved to
  another control. A quiet connection stays open and shows guidance if no new output arrives.
