// Package dbaascred stores the per-project credentials of the platform's internal object store used by managed
// database backups. A platform-managed provider gives every project its own limited S3 user on the internal store
// (client.EnsureProjectBackupUser), scoped to the project's own bucket arn:aws:s3:::<baseBucket>-<projectId>/*; its
// secret key is kept here sealed with the shared encryption key, keyed by (projectId, serviceId). Never in a
// project document (which is serialized to the client) and never in a project namespace other than the per-database
// backup Secret derived from it.
package dbaascred

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// Credential is one dbaasBackupCredential document: the project's limited backup user on the internal store.
type Credential struct {
	ID        string     `json:"id,omitempty"` // _id = projectId + "_" + serviceId
	ProjectID string     `json:"projectId"`
	ServiceID string     `json:"serviceId"`
	AccessKey string     `json:"accessKey"`
	SecretKey string     `json:"secretKey"` // encrypted at rest, decrypted on read
	CreatedAt *time.Time `json:"createdAt,omitempty"`
}

// Repo persists the per-project backup credentials (secret key encrypted via the shared textcrypt key).
type Repo struct {
	db  *pgdoc.DB
	col *pgdoc.Store
	enc *textcrypt.Encryptor
}

// New returns the repository over db, sealing secret keys with enc.
func New(db *pgdoc.DB, enc *textcrypt.Encryptor) *Repo {
	return &Repo{db: db, col: db.C("dbaasBackupCredential"), enc: enc}
}

func credID(projectID, serviceID string) string { return projectID + "_" + serviceID }

// Get loads the (decrypted) credential for a project on a dbaas service, or nil when absent.
func (r *Repo) Get(ctx context.Context, projectID, serviceID string) (*Credential, error) {
	var c Credential
	found, err := r.col.Get(ctx, credID(projectID, serviceID), &c)
	if err != nil || !found {
		return nil, err
	}
	c.SecretKey = r.enc.Decrypt(c.SecretKey)
	return &c, nil
}

// Save upserts the credential (encrypting the secret key).
func (r *Repo) Save(ctx context.Context, c *Credential) error {
	c.ID = credID(c.ProjectID, c.ServiceID)
	if c.CreatedAt == nil {
		now := time.Now().UTC()
		c.CreatedAt = &now
	}
	stored := *c
	stored.SecretKey = r.enc.Encrypt(c.SecretKey)
	return r.col.Upsert(ctx, c.ID, &stored)
}

// Delete removes a project's stored credential.
func (r *Repo) Delete(ctx context.Context, projectID, serviceID string) error {
	_, err := r.col.DeleteByID(ctx, credID(projectID, serviceID))
	return err
}

// Ensure returns the project's limited backup-user keys on the internal store. The credential is created once per
// (project, provider) and re-asserted on every use: the stored secret is set on the user again (add-user with the
// stored access key and secret, policy, attach) so a store that lost the user (object storage off then on, or
// Remove then apply) matches the record and backups keep working. A new secret is minted only when nothing is
// stored. The read-mint-store sequence is serialised per (project, service) by a database advisory lock, so two
// concurrent first creates mint one secret and both callers get it.
func (r *Repo) Ensure(ctx context.Context, admin client.ObjectStoreConfig, bucket, projectID, serviceID string) (accessKey, secretKey string, err error) {
	if bucket == "" || projectID == "" || serviceID == "" {
		return "", "", errors.New("dbaas backup credential: project, service and bucket are required")
	}
	_, err = r.db.WithAdvisoryLock(ctx, "dbaas-backup-cred:"+projectID+":"+serviceID, false, func() error {
		if c, gerr := r.Get(ctx, projectID, serviceID); gerr != nil {
			return gerr
		} else if c != nil {
			accessKey, secretKey = c.AccessKey, c.SecretKey
			return client.EnsureProjectBackupUser(ctx, admin, bucket, projectID, c.SecretKey)
		}
		raw := make([]byte, 32)
		if _, rerr := rand.Read(raw); rerr != nil {
			return rerr
		}
		secret := hex.EncodeToString(raw)
		if uerr := client.EnsureProjectBackupUser(ctx, admin, bucket, projectID, secret); uerr != nil {
			return uerr
		}
		access := client.BackupProjectUser(projectID)
		c := &Credential{ProjectID: projectID, ServiceID: serviceID, AccessKey: access, SecretKey: secret}
		if serr := r.Save(ctx, c); serr != nil {
			return serr
		}
		accessKey, secretKey = access, secret
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return accessKey, secretKey, nil
}
