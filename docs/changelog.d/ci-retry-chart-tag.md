### Fixed

- **Publishing a chart no longer fails on GHCR's delay** (`.github/scripts/publish_chart.sh`,
  `.github/scripts/charts_mirror.py`): when GHCR takes a chart's manifest and cannot find it a moment later to set the
  tag, the push is tried again up to four times. The chart of `v0.16.0` needed three attempts of its job for this. Any
  other failed push still fails the job at once.
