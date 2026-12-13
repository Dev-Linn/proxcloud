### Added

- **Customer MCP: `list_buckets`** lists the project's cached bucket resources, up to 50 at a time. Pass
  `paging.nextMarker` as `after` for the next page. This uses the same project read permission as the console;
  it does not enumerate objects, fetch credentials or make changes to storage.
- **Customer MCP: `create_bucket` and `delete_bucket`** use the project's existing cloud management permission.
  Creating a bucket requires an attached store. Deleting one requires the bucket resource ID and never empties it.
