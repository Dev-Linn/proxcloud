### Fixed

- **Template updates.** After a GitHub integration or its token changed, the operator could still see
  the previous list for up to two minutes. The next check now uses the current integration; removing
  it stops discovery even if a cached list is still fresh.
