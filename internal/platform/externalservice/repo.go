package externalservice

import (
	"context"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// Repo backs the `externalService` table. It returns the RAW (still-encrypted)
// documents; the Service layer decrypts.
type Repo struct {
	db  *pgdoc.DB
	col *pgdoc.Store
	// installations is platformlife.InstallationCollection, read only (PlatformEtcd). That package imports this one.
	installations *pgdoc.Store
}

func NewRepo(db *pgdoc.DB) *Repo {
	return &Repo{db: db, col: db.C("externalService"), installations: db.C("platformInstallation")}
}

// FindByID returns the service by _id (nil when absent).
func (r *Repo) FindByID(ctx context.Context, id string) (*ExternalService, error) {
	var es ExternalService
	found, err := r.col.Get(ctx, id, &es)
	if err != nil || !found {
		return nil, err
	}
	return &es, nil
}

// SharedEtcd is the part of platformlife.EtcdStatus the portal goes by. Members is what a run asked for, written before
// they are there; Machines and Nodes are 0 until three members are in service.
type SharedEtcd struct {
	Members  int `json:"members"`
	Machines int `json:"machines"`
	Nodes    int `json:"nodes"`
}

// PlatformEtcd is status.etcd of a managed-services installation: the etcd its Kubernetes clusters share. Zero when the
// installation is gone or its runs have not recorded it.
func (r *Repo) PlatformEtcd(ctx context.Context, installationID string) (SharedEtcd, error) {
	var in struct {
		Status struct {
			Etcd SharedEtcd `json:"etcd"`
		} `json:"status"`
	}
	_, err := r.installations.Get(ctx, installationID, &in)
	return in.Status.Etcd, err
}

// FindAll returns every external service.
func (r *Repo) FindAll(ctx context.Context) ([]ExternalService, error) {
	return r.find(ctx, pgdoc.M{})
}

// FindByType returns services of one type.
func (r *Repo) FindByType(ctx context.Context, t string) ([]ExternalService, error) {
	return r.find(ctx, pgdoc.M{"type": t})
}

// SetTemplateImage moves a sandbox template to another image only while it still holds from (an operator's edit in
// the meantime wins). false: nothing written.
func (r *Repo) SetTemplateImage(ctx context.Context, id, tmpl, from, to string) (bool, error) {
	f := "config.sandbox.templates." + tmpl + ".image"
	return r.col.SetFieldsOne(ctx, pgdoc.M{"_id": id, f: from}, pgdoc.M{f: to}, nil)
}

func (r *Repo) find(ctx context.Context, filter pgdoc.M) ([]ExternalService, error) {
	out := []ExternalService{}
	// A fixed order: the callers that take the first of a kind must get the same one at every read.
	if err := r.col.Find(ctx, filter, &out, pgdoc.Sort(pgdoc.Asc("name"), pgdoc.Asc("_id"))); err != nil {
		return nil, err
	}
	return out, nil
}
