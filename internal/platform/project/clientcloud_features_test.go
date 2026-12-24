package project

import (
	"reflect"
	"slices"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

func TestCloudFeaturesServerBackupCreate(t *testing.T) {
	features := func(store string) []string {
		active := map[string]any{"node-a": map[string]any{"active": true}}
		return cloudFeatures(&externalservice.ExternalService{Config: map[string]any{
			"provider":      "proxmox",
			"backupStorage": store,
			"capabilities": map[string]any{"storages": map[string]any{
				"local":        map[string]any{"shared": false, "content": []string{"backup"}, "nodes": active},
				"nas-images":   map[string]any{"shared": true, "content": []string{"images"}, "nodes": active},
				"nas-inactive": map[string]any{"shared": true, "content": []string{"backup"}, "nodes": map[string]any{"node-a": map[string]any{"active": false}}},
				"nas-backups":  map[string]any{"shared": true, "content": []string{"backup"}, "nodes": active},
			}},
		}})
	}
	for _, tc := range []struct {
		name, store string
		canCreate   bool
	}{
		{name: "no store"},
		{name: "unknown store", store: "missing"},
		{name: "non-shared store", store: "local"},
		{name: "shared store without backup content", store: "nas-images"},
		{name: "shared backup store active on no node", store: "nas-inactive"},
		{name: "shared store with backup content", store: "nas-backups", canCreate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := features(tc.store)
			if slices.Contains(got, "serverBackupCreate") != tc.canCreate {
				t.Errorf("features = %v, want serverBackupCreate = %t", got, tc.canCreate)
			}
			if slices.Contains(got, "serverBackups") != (tc.store != "") {
				t.Errorf("features = %v, want serverBackups = %t", got, tc.store != "")
			}
		})
	}
}

func TestCloudFeatures(t *testing.T) {
	profile := func(storage string) map[string]any {
		return map[string]any{"storages": map[string]any{"*": storage}}
	}
	cases := []struct {
		name string
		cfg  map[string]any
		want []string
	}{
		{"ceph-s3 serves none", map[string]any{"provider": "ceph-s3"}, []string{}},
		{"kamaji serves none", map[string]any{"provider": "kamaji"}, []string{}},
		{"proxmox without profiles", map[string]any{"provider": "proxmox"}, []string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups"}},
		{"proxmox with one profile: nothing to retype to", map[string]any{
			"provider": "proxmox", "storageProfiles": map[string]any{"std": profile("local-zfs")},
		}, []string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups"}},
		{"proxmox with a storage-less profile does not count it", map[string]any{
			"provider": "proxmox", "storageProfiles": map[string]any{"std": profile("local-zfs"), "empty": map[string]any{}},
		}, []string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups"}},
		{"proxmox with a backup store", map[string]any{"provider": "proxmox", "backupStorage": "nas-backup"},
			[]string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups", "serverBackups"}},
		{"proxmox with an import store", map[string]any{"provider": "proxmox", "importStorage": "nas-templates"},
			[]string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups", "imageImport"}},
		{"an attached ESXi host is no import store", map[string]any{"provider": "proxmox", "importStorage": "esx-1",
			"capabilities": map[string]any{"storages": map[string]any{"esx-1": map[string]any{"type": "esxi", "content": []any{"import"}}}}},
			[]string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups"}},
		{"proxmox with two profiles", map[string]any{
			"provider": "proxmox", "storageProfiles": map[string]any{"std": profile("local-zfs"), "nas": profile("nas")},
		}, []string{"serverSnapshots", "userData", "serverPassword", "serverRebuild", "serverDiskSnapshots", "subnets", "spreadGroups", "volumeRetype"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := cloudFeatures(&externalservice.ExternalService{Config: c.cfg})
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("cloudFeatures = %v, want %v", got, c.want)
			}
		})
	}
}
