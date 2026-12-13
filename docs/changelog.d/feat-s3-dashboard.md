### Added

- **Project overview: S3 endpoint and signing region.** The customer dashboard shows the S3 data endpoint on
  eligible Ceph RGW and RustFS bucket locations for users with cloud read and API access. The optional
  `s3Endpoint` field of `GET /api/v1/project/{id}/resource-types` lets the dashboard do this without requesting
  the project's keys. The S3 access keys page still shows the endpoint and region next to the credentials.
