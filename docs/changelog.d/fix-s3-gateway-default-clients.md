### Upgrade notes

- **Uploads with a current AWS CLI or SDK need the new gateway chart** (#1166). The fix is in the services gateway, so
  it reaches a site when the platform moves to this release's BOM; upgrading the portal alone does not bring it. Until
  then, and on `v0.16.0` and `v0.16.1`, customers set `AWS_REQUEST_CHECKSUM_CALCULATION=when_required` (or
  `request_checksum_calculation = when_required` in `~/.aws/config`). The setting can stay after the upgrade. The two
  gateway pods are replaced one after the other; the address, the certificate and the stores do not change.
- **The BOM pins the services gateway chart 0.3.3**, which has the fix of 0.3.2, with `upgradeFrom` 0.3.1 and 0.3.2. Where
  object storage is on, the plan has the row `services-gateway`.

### Fixed

- **The S3 gateway takes the uploads of current AWS clients** (#1166, chart `proxcloud-services-gateway` 0.3.2). By
  default they send an upload chunked, with a checksum after the data and without a `Content-Length`, and the gateway
  refused it with an HTML 400: `aws s3api put-object`, `upload-part` and uploads from a pipe failed, and with many
  versions `aws s3 cp` too. The gateway now takes a chunked PUT that declares its size, at most the same 64 MiB per
  request. The store refuses a body of any other size and a wrong checksum, and stores nothing then. A chunked request
  without a declared size, other transfer codings, repeated headers and HTTP/1.0 stay refused.
- **What the S3 gateway refuses is an S3 error with a reason**, not an HTML page: `EntityTooLarge` names the limit, and
  `SlowDown`, `AccessDenied`, `InvalidRequest` and `ServiceUnavailable` say what to change.
- **A refused upload no longer blocks the client's next request.** A client that waited for the gateway's permission to
  send kept the connection, and its next request hung for up to a minute. The gateway now closes that connection.
- **The S3 gateway no longer speaks HTTP/2 to a client that starts it unasked.** It offered HTTP/1.1 only, but still
  switched when a client sent the HTTP/2 preface.
- **The object storage guide has working settings** for the AWS CLI, boto3 and rclone, and says what the common errors
  mean.
