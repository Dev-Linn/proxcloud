package csigw

// cluster.go is the gateway's side of a cluster's life: the controller config minted at create, and the release after
// a delete that revokes the credential and removes the disks the cluster still has.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// ControllerVMID is the plugin's default features.controllerVmID: every disk a cluster creates is vm-9999-pvc-….
const ControllerVMID = pve.CSIControllerVMID

// Endpoint is the gateway as the clusters' controllers reach it: its URL (https://host:port) and the PEM CA its
// certificate is checked against.
type Endpoint struct {
	URL string
	CA  string
	// CertFile is the listener's certificate, empty where this replica does not serve the gateway. It is a path and not
	// an answer: the file is renewed in place (cert-manager, a mounted Secret), so Off reads it each time.
	CertFile string
}

// ControllerSecret mints the cluster's credential and returns the data of the Secret its proxmox-csi controller mounts
// at /etc/proxmox: config.yaml, pointing at the gateway with the cluster's token, and the CA it trusts. The secret
// exists only in this answer.
func (s *Store) ControllerSecret(ctx context.Context, c Credential, ep Endpoint) (map[string]string, error) {
	if ep.URL == "" || ep.CA == "" {
		return nil, errors.New("csigw: the gateway needs a URL and a CA")
	}
	c.ControllerVMID = ControllerVMID
	tokenID, secret, err := s.MintCredential(ctx, c)
	if err != nil {
		return nil, err
	}
	cfg, err := json.Marshal(map[string]any{
		"features": map[string]any{"provider": "capmox", "controllerVmID": c.ControllerVMID},
		"clusters": []any{map[string]any{
			"url":          strings.TrimRight(ep.URL, "/") + "/api2/json",
			"ca_file":      "/etc/proxmox/ca.crt",
			"token_id":     tokenID,
			"token_secret": secret,
			"region":       c.Region,
		}},
	})
	if err != nil {
		return nil, err
	}
	// JSON is YAML.
	return map[string]string{"config.yaml": string(cfg), "ca.crt": ep.CA}, nil
}

// ReleaseCluster runs once a deleted cluster's workers are gone: it revokes the credential, then deletes every disk the
// registry still holds for the cluster and marks its row deleted. gw builds the gateway's client of a compute provider.
// A provider that no longer exists has nothing left to delete on. Any other error leaves the remaining rows as they are,
// so the caller's sweep runs it again: a disk a running VM uses may answer in-use until it does not. Which VM a disk is
// attached to is not asked, so one attached by hand to another VM goes too.
// A PersistentVolume with the Retain policy goes too: with the cluster gone, nothing can mount it again.
func (s *Store) ReleaseCluster(ctx context.Context, clusterID string, gw func(context.Context, string) (*pve.Client, error)) error {
	if err := s.RevokeCredential(ctx, clusterID); err != nil {
		return err
	}
	var rows []Volume
	if err := s.vols.Find(ctx, pgdoc.M{"clusterId": clusterID, "state": pgdoc.M{"$ne": StateDeleted}}, &rows); err != nil {
		return err
	}
	clients := map[string]*pve.Client{}
	for i := range rows {
		v := &rows[i]
		cl, ok := clients[v.ComputeServiceID]
		if !ok {
			var err error
			cl, err = gw(ctx, v.ComputeServiceID)
			if errors.Is(err, externalservice.ErrNotFound) {
				cl = nil
			} else if err != nil {
				return err
			}
			clients[v.ComputeServiceID] = cl
		}
		if cl != nil {
			if err := deleteDisk(ctx, cl, v); err != nil {
				return fmt.Errorf("csigw: delete %s: %w", v.VolID, err)
			}
		}
		if err := s.markDeleted(ctx, v.ID); err != nil {
			return err
		}
	}
	return nil
}

// deleteDisk removes v's disk when its store still lists it. Asking first keeps "already gone" from being read off an
// error message. The disk is matched by name: a creating row on a file store holds "<s>:<name>" while PVE lists
// "<s>:<vmid>/<name>", and the delete takes the listed one. The log names the
// disk before each try, so an operator can tell later what went.
func deleteDisk(ctx context.Context, cl *pve.Client, v *Volume) error {
	disks, err := listDisks(ctx, cl, v.Node, v.Storage)
	if err != nil {
		return err
	}
	d, there := disks[diskBase(v.VolID)]
	if !there {
		return nil
	}
	_, name, _ := strings.Cut(d.VolID, ":")
	slog.Info("csi gateway: deleting a disk of a deleted cluster", "cluster", v.ClusterID, "project", v.ProjectID, "volume", d.VolID)
	return cl.DeleteStorageVolume(ctx, v.Node, v.Storage, name)
}

// listedDisk is a disk as its store lists it.
type listedDisk struct {
	VolID string
	Size  int64
}

// listDisks lists the disks store s holds on node by name (diskBase). Proxmox leaves out what the token may not see
// instead of refusing the call, and a disk of vm-9999, which is no VM, shows only with Datastore.Allocate. Both callers
// take a disk that is not listed for gone, so a token without that right gets an error here, not a short list.
func listDisks(ctx context.Context, cl *pve.Client, node, s string) (map[string]listedDisk, error) {
	have, err := cl.Permissions(ctx, "/storage/"+s)
	if err != nil {
		return nil, err
	}
	if !have["Datastore.Allocate"] {
		return nil, fmt.Errorf("csigw: the gateway token lacks Datastore.Allocate on /storage/%s, so Proxmox hides the clusters' disks from it", s)
	}
	list, err := cl.StorageContents(ctx, node, s, "images", 0)
	if err != nil {
		return nil, err
	}
	out := make(map[string]listedDisk, len(list))
	for _, c := range list {
		out[diskBase(c.VolID)] = listedDisk{VolID: c.VolID, Size: c.Size}
	}
	return out, nil
}

// diskBase is a volid's disk name without the store and a file store's "<vmid>/" directory: the name in a row's id.
func diskBase(volid string) string {
	_, disk, _ := strings.Cut(volid, ":")
	return disk[strings.LastIndex(disk, "/")+1:]
}

func (s *Store) markDeleted(ctx context.Context, id string) error {
	_, err := s.vols.SetByID(ctx, id, pgdoc.M{"state": StateDeleted, "deletedAt": time.Now().UTC()}, nil)
	return err
}
