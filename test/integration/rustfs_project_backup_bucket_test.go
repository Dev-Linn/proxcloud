//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	awsv2 "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
)

// TestRustFSProjectBackupBucket runs the REAL RustFS 1.0.7 (the digest the platform BOM pins) and proves the
// per-project database backup policy end to end through the admin API and the S3 data plane.
//
// It is the regression test for the v0.16.0-rc.1 lab finding: every managed PostgreSQL backup failed WAL archiving
// with "Permission denied when accessing bucket 'cnpg-backups'" because barman-cloud calls HeadBucket first, RustFS
// 1.0.7 authorizes HeadBucket as s3:ListBucket, and a ListBucket Allow conditioned on s3:prefix (the old shared
// bucket, projects/<projectId>/) never matched a HeadBucket (it carries no prefix). The last block drives the OLD
// policy shape on the same server and asserts HeadBucket is refused, so this test would have caught that bug.
func TestRustFSProjectBackupBucket(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	cur, err := platformlife.Current()
	if err != nil {
		t.Fatalf("platform BOM: %v", err)
	}
	image := cur.BOM.Images.Rustfs
	if !strings.Contains(image, "@sha256:") || !strings.HasPrefix(image, "ghcr.io/rustfs/rustfs:1.0.7@") {
		t.Fatalf("BOM images.rustfs = %q, want the digest-pinned RustFS 1.0.7 image", image)
	}

	const rootAK, rootSK = "pctestrootaccess", "0123456789abcdef0123456789abcdef"
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image: image,
			Env: map[string]string{
				"RUSTFS_ACCESS_KEY":       rootAK,
				"RUSTFS_SECRET_KEY":       rootSK,
				"RUSTFS_CONSOLE_ENABLE":   "false",
				"RUSTFS_OBS_LOGGER_LEVEL": "warn",
			},
			ExposedPorts: []string{"9000/tcp"},
			WaitingFor:   wait.ForHTTP("/health").WithPort("9000/tcp").WithStartupTimeout(90 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start RustFS %s: %v", image, err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })

	host, err := c.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := c.MappedPort(ctx, "9000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := fmt.Sprintf("http://%s:%s", host, port.Port())
	cfg := client.ObjectStoreConfig{
		S3Endpoint: endpoint, AdminURL: endpoint, Region: "us-east-1",
		AdminAccessKey: rootAK, AdminSecretKey: rootSK,
	}

	// The admin API answers with the root key (the readiness gate for IAM, not just the S3 port).
	deadline := time.Now().Add(60 * time.Second)
	for {
		if err := client.CheckRustFS(ctx, cfg); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("RustFS admin API never became ready: %v", err)
		}
		time.Sleep(time.Second)
	}

	const baseBucket = "cnpg-backups"
	const projectA, projectB = "665f0123456789abcdef0001", "665f0123456789abcdef0002"
	const secretA, secretB = "secret-a-0123456789abcdef", "secret-b-0123456789abcdef"
	for _, p := range []struct{ id, secret string }{{projectA, secretA}, {projectB, secretB}} {
		if err := client.EnsureProjectBackupUser(ctx, cfg, baseBucket, p.id, p.secret); err != nil {
			t.Fatalf("EnsureProjectBackupUser(%s): %v", p.id, err)
		}
	}
	bucketA := client.BackupProjectBucket(baseBucket, projectA)
	bucketB := client.BackupProjectBucket(baseBucket, projectB)
	if bucketA != "cnpg-backups-"+projectA || bucketB != "cnpg-backups-"+projectB {
		t.Fatalf("derived buckets: %q %q", bucketA, bucketB)
	}

	limited := func(ak, sk string) *s3.Client {
		return s3.New(s3.Options{
			Region:                     "us-east-1",
			Credentials:                credentials.NewStaticCredentialsProvider(ak, sk, ""),
			BaseEndpoint:               awsv2.String(endpoint),
			UsePathStyle:               true,
			RequestChecksumCalculation: awsv2.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: awsv2.ResponseChecksumValidationWhenRequired,
		})
	}
	s3A := limited(client.BackupProjectUser(projectA), secretA)
	s3B := limited(client.BackupProjectUser(projectB), secretB)
	root := limited(rootAK, rootSK)

	// 1. HeadBucket on A's own bucket succeeds — the exact call that failed on the lab.
	if _, err := s3A.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucketA}); err != nil {
		t.Fatalf("HeadBucket on the project's own bucket: %v", err)
	}
	// 2. ListObjectsV2 with and without a prefix succeeds.
	if _, err := s3A.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucketA}); err != nil {
		t.Fatalf("ListObjectsV2 without prefix: %v", err)
	}
	if _, err := s3A.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucketA, Prefix: awsv2.String("db-1/")}); err != nil {
		t.Fatalf("ListObjectsV2 with prefix: %v", err)
	}
	// 3. Put/Get/Delete object succeeds under the database's folder.
	key := "pc-d-00000001/base.tar"
	if _, err := s3A.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucketA, Key: &key, Body: bytes.NewReader([]byte("payload"))}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	// The portal's own listing: the folder it asks for and no other, and an error for a project without a bucket.
	for prefix, want := range map[string]int{"pc-d-00000001/": 1, "pc-d-00000002/": 0} {
		if names, err := client.ListProjectBackupFiles(ctx, cfg, baseBucket, projectA, prefix); err != nil || len(names) != want || want == 1 && names[0] != key {
			t.Fatalf("ListProjectBackupFiles(%s) = %v, %v", prefix, names, err)
		}
	}
	if names, err := client.ListProjectBackupFiles(ctx, cfg, baseBucket, "665f0123456789abcdef0009", "pc-d-00000001/"); err == nil {
		t.Fatalf("ListProjectBackupFiles of a project without a bucket = %v", names)
	}
	got, err := s3A.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucketA, Key: &key})
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	body, _ := io.ReadAll(got.Body)
	_ = got.Body.Close()
	if string(body) != "payload" {
		t.Fatalf("GetObject body = %q", body)
	}
	if _, err := s3A.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &bucketA, Key: &key}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	// 4. Multipart upload succeeds (barman uploads base backups as multipart).
	mpKey := "pc-d-00000001/base.tar.gz"
	create, err := s3A.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &bucketA, Key: &mpKey})
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	part := make([]byte, 5<<20)
	partNum := int32(1)
	up, err := s3A.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: &bucketA, Key: &mpKey, UploadId: create.UploadId, PartNumber: &partNum, Body: bytes.NewReader(part),
	})
	if err != nil {
		t.Fatalf("UploadPart: %v", err)
	}
	if _, err := s3A.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: &bucketA, Key: &mpKey, UploadId: create.UploadId,
		MultipartUpload: &s3types.CompletedMultipartUpload{Parts: []s3types.CompletedPart{{PartNumber: &partNum, ETag: up.ETag}}},
	}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	if _, err := s3A.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucketA, Key: &mpKey}); err != nil {
		t.Fatalf("HeadObject on the multipart object: %v", err)
	}
	// The portal lists one database's folder with the root key. The bucket is versioned: a deleted object is not listed.
	listing := cfg
	listing.ProjectAccessKey, listing.ProjectSecretKey = rootAK, rootSK
	if got, err := client.ListFolder(ctx, listing, true, bucketA, "pc-d-00000001/"); err != nil || len(got) != 1 || got[0].Key != mpKey || got[0].Size != int64(len(part)) || got[0].Modified.IsZero() {
		t.Fatalf("ListFolder = %v (%v), want the multipart object only", got, err)
	}
	if got, err := client.ListFolder(ctx, listing, true, "cnpg-backups-gone", "pc-d-00000001/"); err != nil || len(got) != 0 {
		t.Fatalf("ListFolder in a bucket that does not exist = %v (%v), want none", got, err)
	}
	listing.ProjectSecretKey = "wrong-secret-0123456789"
	if _, err := client.ListFolder(ctx, listing, true, bucketA, "pc-d-00000001/"); err == nil {
		t.Fatal("ListFolder with a wrong key said nothing")
	}
	// The other engines' tools send these beside HeadBucket, PUT, multipart, HEAD, GET and DELETE of an object.
	// Seen from xbcloud and mariadb-operator's backup binary against this RustFS image: xbcloud lists with the V1 API,
	// mariadb-operator with V2, a delimiter and the owner, and it reads parts of an object. Read from the sources, not
	// run: the Percona operator lists with V1; its binlog server asks for the bucket's location and reads parts of an
	// object; barman-cloud prunes with DeleteObjects.
	for _, engine := range []string{"proxcloud/pc-d-00000002/", "proxcloud/pc-d-00000003/"} {
		name := engine + "full/xtrabackup_info.00000000000000000000"
		if _, err := s3A.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucketA, Key: &name, Body: bytes.NewReader([]byte("payload"))}); err != nil {
			t.Fatalf("PutObject %s: %v", name, err)
		}
	}
	prefix := "proxcloud/pc-d-00000002/"
	v1, err := s3A.ListObjects(ctx, &s3.ListObjectsInput{Bucket: &bucketA, Prefix: &prefix, MaxKeys: awsv2.Int32(1000)})
	if err != nil || len(v1.Contents) != 1 {
		t.Fatalf("ListObjects (V1): %v, %v", v1, err)
	}
	v2, err := s3A.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucketA, Prefix: &prefix, Delimiter: awsv2.String("/"), FetchOwner: awsv2.Bool(true)})
	if err != nil || len(v2.CommonPrefixes) != 1 {
		t.Fatalf("ListObjectsV2 with a delimiter and the owner: %v, %v", v2, err)
	}
	if _, err := s3A.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: &bucketA}); err != nil {
		t.Fatalf("GetBucketLocation: %v", err)
	}
	ranged, err := s3A.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucketA, Key: v1.Contents[0].Key, Range: awsv2.String("bytes=0-2")})
	if err != nil {
		t.Fatalf("GetObject with a range: %v", err)
	}
	body, _ = io.ReadAll(ranged.Body)
	_ = ranged.Body.Close()
	if string(body) != "pay" {
		t.Fatalf("ranged GetObject body = %q", body)
	}
	pruned, err := s3A.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: &bucketA, Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{{Key: v1.Contents[0].Key}}}})
	if err != nil || len(pruned.Errors) != 0 {
		t.Fatalf("DeleteObjects: %v, %v", pruned, err)
	}
	// 5. Project B's bucket is unreachable with A's key: HeadBucket, List and Get are 403.
	otherKey := "pc-d-00000002/base.tar"
	if _, err := root.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucketB, Key: &otherKey, Body: bytes.NewReader([]byte("b"))}); err != nil {
		t.Fatalf("root PutObject into B's bucket: %v", err)
	}
	if _, err := s3A.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucketB}); !isForbidden(err) {
		t.Errorf("HeadBucket on B's bucket: err=%v, want 403", err)
	}
	if _, err := s3A.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucketB}); !isForbidden(err) {
		t.Errorf("ListObjectsV2 on B's bucket: err=%v, want 403", err)
	}
	if _, err := s3A.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucketB, Key: &otherKey}); !isForbidden(err) {
		t.Errorf("GetObject on B's bucket: err=%v, want 403", err)
	}
	if _, err := s3B.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucketB}); err != nil {
		t.Errorf("HeadBucket on B's own bucket: %v", err)
	}
	// 6. The limited key cannot create a bucket or write a bucket policy (or versioning/Object Lock) on its own
	// bucket: these are the admin's, denied everywhere.
	newBucket := "cnpg-backups-escape"
	if _, err := s3A.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &newBucket}); !isForbidden(err) {
		t.Errorf("CreateBucket with the limited key: err=%v, want 403", err)
	}
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["*"]},"Action":["s3:GetObject"],"Resource":["arn:aws:s3:::` + bucketA + `/*"]}]}`
	if _, err := s3A.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: &bucketA, Policy: &pol}); !isForbidden(err) {
		t.Errorf("PutBucketPolicy on its own bucket: err=%v, want 403", err)
	}
	if _, err := s3A.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: &bucketA,
		VersioningConfiguration: &s3types.VersioningConfiguration{Status: s3types.BucketVersioningStatusSuspended}}); !isForbidden(err) {
		t.Errorf("PutBucketVersioning on its own bucket: err=%v, want 403", err)
	}

	// 7. Control: the OLD policy shape (one shared bucket, s3:ListBucket conditioned on s3:prefix) on this same
	// RustFS refuses HeadBucket — the bug this test exists for.
	const projectOld = "665f0123456789abcdef0003"
	const secretOld = "secret-old-0123456789abcdef"
	oldPolicy := map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{
			map[string]any{"Effect": "Deny", "Action": []any{"s3:CreateBucket", "s3:DeleteBucket"}, "Resource": []any{"arn:aws:s3:::*"}},
			map[string]any{"Effect": "Allow", "Action": []any{"s3:ListBucket"}, "Resource": []any{"arn:aws:s3:::" + baseBucket},
				"Condition": map[string]any{"StringLike": map[string]any{"s3:prefix": []any{"projects/" + projectOld + "/", "projects/" + projectOld + "/*"}}}},
			map[string]any{"Effect": "Allow", "Action": []any{"s3:*"}, "Resource": []any{"arn:aws:s3:::" + baseBucket + "/projects/" + projectOld + "/*"}},
		},
	}
	if err := client.EnsureInternalBucket(ctx, cfg, baseBucket, client.BackupProjectUser(projectOld), secretOld, oldPolicy); err != nil {
		t.Fatalf("apply the old policy shape: %v", err)
	}
	s3Old := limited(client.BackupProjectUser(projectOld), secretOld)
	if _, err := s3Old.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: awsString(baseBucket)}); !isForbidden(err) {
		t.Fatalf("control: the old prefix-conditioned policy must refuse HeadBucket on %s; err=%v", baseBucket, err)
	}
}

func awsString(s string) *string { return &s }

// isForbidden reports whether err is an S3 403 AccessDenied answer.
func isForbidden(err error) bool {
	if err == nil {
		return false
	}
	var status interface{ HTTPStatusCode() int }
	if errors.As(err, &status) && status.HTTPStatusCode() == 403 {
		return true
	}
	return strings.Contains(err.Error(), "AccessDenied") || strings.Contains(err.Error(), "Forbidden")
}
