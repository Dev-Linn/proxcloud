### Fixed

- **Two npm packages with a published vulnerability moved to a fixed version**: `es-toolkit` 1.54.0 (was 1.49.0,
  CVE-2026-144776), which the charts of both consoles bring in, and `axios` 1.21.1 (was 1.20.0, CVE-2026-139876) in the
  sandbox template `mcp-gateway`, where `firecrawl` pins the old one. `postcss-selector-parser`, a build tool of the
  consoles, is 7.2.1 (was 7.1.7).
