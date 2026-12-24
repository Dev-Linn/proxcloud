package pve

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// StorageDef is one row of GET /storage — the cluster-level storage definition.
type StorageDef struct {
	Storage string `json:"storage"`
	Type    string `json:"type"`    // "zfspool" | "lvmthin" | "rbd" | "nfs" | "dir" | ...
	Content string `json:"content"` // comma-separated: "images,rootdir,iso,..."
	Nodes   string `json:"nodes"`   // comma-separated node restriction; "" = all nodes
	Shared  int    `json:"shared"`
	Disable int    `json:"disable"`
	Sparse  int    `json:"sparse"`  // zfspool / zfs: thin-provisioned zvols
	Server  string `json:"server"`  // nfs / cifs / glusterfs: the file server's address
	Monhost string `json:"monhost"` // rbd / cephfs on an external Ceph: its monitors; empty = the nodes' own Ceph
	Portal  string `json:"portal"`  // iscsi / iscsidirect: the target's address
}

// ListStorage lists cluster storage definitions (validates admin storage-profile config).
func (c *Client) ListStorage(ctx context.Context) ([]StorageDef, error) {
	var out []StorageDef
	if err := c.get(ctx, "/storage", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// NodeStorage is one row of GET /nodes/{node}/storage — live status + capacity.
type NodeStorage struct {
	Storage string `json:"storage"`
	Type    string `json:"type"`
	Content string `json:"content"`
	Active  int    `json:"active"`
	Enabled int    `json:"enabled"`
	Shared  int    `json:"shared"`
	Total   int64  `json:"total"`
	Used    int64  `json:"used"`
	Avail   int64  `json:"avail"`
}

// NodeStorages lists storage visible on one node (scheduler capacity input).
func (c *Client) NodeStorages(ctx context.Context, node string) ([]NodeStorage, error) {
	var out []NodeStorage
	if err := c.get(ctx, "/nodes/"+node+"/storage", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// looseInt reads an integer that Proxmox sends as a number or as a string; null and "" are 0. Only ctime uses it, so
// its error names that field.
type looseInt int64

func (n *looseInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("ctime: %s is not an integer", b)
	}
	*n = looseInt(v)
	return nil
}

// StorageContent is one volume/ISO/template on a storage.
type StorageContent struct {
	VolID   string   `json:"volid"` // "local-zfs:vm-101-disk-0"
	Content string   `json:"content"`
	Format  string   `json:"format"`
	Size    int64    `json:"size"`
	Used    int64    `json:"used"`
	VMID    int      `json:"vmid"`
	Parent  string   `json:"parent"` // a linked clone's base volume ("base-9200-disk-0@__base__", a backing file path)
	CTime   looseInt `json:"ctime"`  // backups: when it was taken; a string on LVM and LVM-thin
	Notes   string   `json:"notes"`  // backups: vzdump's notes-template, rendered
}

// StorageContents lists a storage's content, optionally filtered by content type
// ("images", "iso", "vztmpl", ...) and owning vmid.
func (c *Client) StorageContents(ctx context.Context, node, storage, content string, vmid int) ([]StorageContent, error) {
	form := formVals{"content": content, "vmid": itoa(vmid)}.values()
	var out []StorageContent
	if err := c.get(ctx, "/nodes/"+node+"/storage/"+url.PathEscape(storage)+"/content", form, &out); err != nil {
		return nil, err
	}
	return out, nil
}
