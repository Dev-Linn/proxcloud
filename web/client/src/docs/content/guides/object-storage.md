# Object Storage Buckets

Object storage holds unstructured data — backups, media, artifacts, static assets — in S3-style buckets rather than on a disk attached to a server. You'll find it under **Storage → Object storage** in the sidebar.

## Buckets

A **bucket** is a flat container for objects (files), each addressed by a key. Create a bucket, then upload objects into it. Because object storage is reached over an API rather than mounted like a volume, it suits data that many clients read and write independently, that needs to scale without provisioning disks, or that you want to serve directly.

Buckets are stored on S3-compatible object storage (Ceph RGW or RustFS) that your operator connects to the platform. Website hosting and object-count quotas appear only where the backend offers them.

The size and the number of objects shown for a bucket follow the store with a delay. The platform normally reads them every 15 minutes, and some stores count new uploads later than that. Storage is billed by this size.

> **Bucket names are globally unique.** A name is shared across the whole platform (just like Amazon S3), so if a name is already taken you'll need to choose another.

## Working with objects

Within a bucket you upload, download, and delete objects, and organise them into folders. Buckets present an S3-compatible surface, so existing S3 tooling and SDKs work against them without change.

## S3 access keys

The project dashboard lists the S3 endpoint and signing region for each available object store when you have API access. It does not request your access keys. If several stores are listed, the S3 access keys page shows credentials for the default store only. Use the endpoint and region shown next to those keys.

Under **Storage → S3 access keys** you'll find your project's **S3 credentials** — an access key, a secret key, an endpoint, and a region. Use them with any S3 client: [Connect a client](#connect-a-client) has working settings for the AWS CLI, boto3 and rclone.

The project credentials have full access to every bucket in the project. Treat the secret key like a password. You can **rotate** it at any time — a new key is issued and the previous one stops working immediately, so update anything that used it.

### Additional keys for apps and teammates

You can also create **additional access keys** scoped to specific buckets — hand one to a backup job, a CDN, or a teammate without sharing the project credentials. A new key has **no access until you grant it a bucket**: open a bucket's **Settings → Access** and grant the key **Read**, **Read & write**, or **Full control**. Revoke it there too. Additional keys can be rotated and deleted independently, and deleting one removes its access from every bucket.

## Connect a client

Replace the endpoint, region, keys and bucket name with your own. Create the bucket in the console first.

### AWS CLI

```bash
export AWS_ACCESS_KEY_ID=your-access-key
export AWS_SECRET_ACCESS_KEY=your-secret-key
export AWS_DEFAULT_REGION=your-region
export AWS_ENDPOINT_URL_S3=https://your-s3-endpoint

aws s3 cp ./file.txt s3://my-bucket/
aws s3 ls s3://my-bucket/
tar cz ./folder | aws s3 cp - s3://my-bucket/folder.tar.gz
```

### Python (boto3)

```python
import boto3
from botocore.config import Config

s3 = boto3.client(
    "s3",
    endpoint_url="https://your-s3-endpoint",
    aws_access_key_id="your-access-key",
    aws_secret_access_key="your-secret-key",
    region_name="your-region",
    config=Config(s3={"addressing_style": "path"}),
)
s3.upload_file("file.txt", "my-bucket", "file.txt")
s3.download_file("my-bucket", "file.txt", "copy.txt")
```

### rclone

Put this in `rclone.conf` (`rclone config file` prints where it is):

```ini
[mystore]
type = s3
provider = Other
endpoint = https://your-s3-endpoint
access_key_id = your-access-key
secret_access_key = your-secret-key
region = your-region
upload_cutoff = 50M
no_check_bucket = true
```

```bash
rclone copy ./folder mystore:my-bucket/folder
rclone check ./folder mystore:my-bucket/folder
```

`upload_cutoff` makes rclone send files above 50 MiB in parts. `no_check_bucket` stops it from trying to create the bucket.

### If something fails

- **An upload fails with `An error occurred ()` or a plain 400.** Your operator's S3 gateway is older than your client. Set `AWS_REQUEST_CHECKSUM_CALCULATION=when_required` in the environment, or `request_checksum_calculation = when_required` in `~/.aws/config`, and try again. Newer gateways do not need it, and it does no harm there.
- **`EntityTooLarge`.** The operator limits the size of one request, often to 64 MiB. Larger objects must be sent in parts below that size. The AWS CLI and boto3's `upload_file` do this on their own; `put-object` does not.
- **`SlowDown`.** Too many requests at once from your address. Wait and retry, or lower the client's concurrency.
- **A certificate error.** Your operator may use a private certificate authority. Ask for its CA file, then set `AWS_CA_BUNDLE=/path/to/ca.pem` for the AWS CLI and boto3, or pass `--ca-cert /path/to/ca.pem` to rclone.
- **The host name `my-bucket.your-s3-endpoint` is not found.** The client puts the bucket in the host name. Switch it to path-style addressing.

## Bucket settings

Open a bucket's menu and choose **Settings**:

- **Versioning** — keep previous versions of every object, so an overwrite or delete is recoverable. Old versions keep counting toward the storage you're billed for; once enabled, versioning can be suspended but not fully turned off.
- **Object lock** — protect objects from deletion for a retention period (write-once-read-many). This can only be chosen **when the bucket is created**, and it turns on versioning.
- **Quota** — cap a bucket's size and/or object count.
- **Lifecycle** — automatically delete objects after a number of days, optionally by key prefix. Useful for logs and temporary files — expired objects stop being billed.
- **Policy** — advanced: paste a raw S3 bucket policy for fine-grained rules.

## Public buckets and static websites

By default a bucket is private — only your keys can read it. You can make a bucket's objects **publicly readable**, or serve it as a **static website**.

Enabling a website turns the bucket into a public site served at its own address (`your-bucket.your-website-domain`), with an index document (e.g. `index.html`) and an optional error document. **This makes every object in the bucket readable by anyone on the internet** — the toggle says so, and disabling it removes public access again. Making the bucket private also turns its website off. Don't enable it on a bucket holding private data.

## When to reach for it

Prefer object storage over a [block volume](/docs/guides/volumes) when the data is file-shaped rather than a disk: think image and video assets, log and backup archives, build artifacts, or anything a web front end serves directly. Reach for a volume instead when a single server needs a real filesystem it can mount and run a database or application on.
