package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"
)

func TestBootSlot(t *testing.T) {
	const disk, cd = "local-zfs:vm-101-disk-0,size=10G", "local:iso/x.iso,media=cdrom,size=2G"
	for _, tt := range []struct {
		name string
		cfg  VMConfig
		want string
	}{
		{"the first disk of the order", VMConfig{"boot": "order=scsi0;ide2;net0", "scsi0": disk, "scsi1": disk}, "scsi0"},
		{"a CD drive and a network card come first", VMConfig{"boot": "order=ide2;net0;sata0", "ide2": cd, "net0": "virtio=AA:BB,bridge=v1", "sata0": disk, "scsi0": disk}, "sata0"},
		{"a slot other than the usual ones", VMConfig{"boot": "order=scsi3;scsi0", "scsi3": disk, "scsi0": disk}, "scsi3"},
		{"the order names a disk that is gone", VMConfig{"boot": "order=scsi5;virtio0", "virtio0": disk, "scsi0": disk}, "virtio0"},
		{"the order names no disk", VMConfig{"boot": "order=net0", "net0": "virtio=AA:BB,bridge=v1", "scsi0": disk, "sata0": disk}, ""},
		{"the order names no disk, whatever the old key says", VMConfig{"boot": "order=ide2", "bootdisk": "scsi0", "ide2": cd, "scsi0": disk}, ""},
		{"every disk of the order is gone", VMConfig{"boot": "order=scsi5", "scsi0": disk}, ""},
		{"an empty order is none", VMConfig{"boot": "order=", "scsi0": disk}, "scsi0"},
		{"the old form", VMConfig{"boot": "cdn", "bootdisk": "sata0", "sata0": disk, "scsi0": disk}, "sata0"},
		{"the old form without the disk", VMConfig{"boot": "n", "sata0": disk, "scsi0": disk}, ""},
		{"the old form without the disk, by its name", VMConfig{"boot": "legacy=dn", "bootdisk": "scsi0", "scsi0": disk}, ""},
		{"no order: scsi0 before virtio0", VMConfig{"virtio0": disk, "scsi0": disk}, "scsi0"},
		{"no order: a CD drive on ide0 is no disk", VMConfig{"boot": " ", "ide0": cd}, ""},
		{"a detached disk is no boot disk", VMConfig{"boot": "order=unused0", "unused0": disk}, ""},
		{"nothing", VMConfig{}, ""},
	} {
		if got := bootSlot(tt.cfg); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Every function that asks for the boot disk takes the one the VM boots from, and leaves the data disk alone, whatever
// slots the two are on. The first case is what the portal makes; the others are VMs made by hand and moved into a
// project's pool.
func TestBootDiskOfEveryCaller(t *testing.T) {
	const bootVol, dataVol = "local-zfs:vm-101-disk-0", "nas:101/vm-101-disk-1.raw"
	ctx := context.Background()
	for _, tt := range []struct{ name, order, boot, data string }{
		{"scsi0, as the portal makes it", "order=scsi0", "scsi0", "scsi1"},
		{"virtio0", "order=virtio0;net0", "virtio0", "scsi1"},
		{"scsi0 with a data disk on virtio0", "order=scsi0", "scsi0", "virtio0"},
		{"sata0 with a data disk on scsi0", "order=net0;sata0", "sata0", "scsi0"},
	} {
		raw, _ := json.Marshal(map[string]string{"boot": tt.order, tt.boot: bootVol + ",size=10G", tt.data: dataVol + ",size=20G",
			"smbios1": "uuid=11111111-1111-4111-8111-111111111111", "tags": "fl-a;img-old;pc-c-100;proxcloud"})
		cfg := string(raw)
		cluster := func(t *testing.T) (*Service, map[string][]url.Values) {
			writes := map[string][]url.Values{}
			return volCluster(t, cfg, writes, fakeRoutes{
				"GET " + safetyVM + "/pending":        say(`{"data":[]}`),
				"GET " + safetyVM + "/status/current": say(`{"data":{"status":"stopped"}}`),
				"PUT " + safetyVM + "/resize": func(w http.ResponseWriter, r *http.Request) {
					_ = r.ParseForm()
					writes["resize"] = append(writes["resize"], r.PostForm)
					fmt.Fprintf(w, `{"data":%q}`, volUPID)
				},
			}), writes
		}
		t.Run(tt.name+"/the disk list", func(t *testing.T) {
			var parsed VMConfig
			if err := json.Unmarshal(raw, &parsed); err != nil {
				t.Fatal(err)
			}
			for _, d := range ParseDisks(parsed) {
				if d.Boot != (d.Slot == tt.boot) {
					t.Errorf("%s: boot = %v", d.Slot, d.Boot)
				}
			}
		})
		t.Run(tt.name+"/detach", func(t *testing.T) {
			s, writes := cluster(t)
			var ce *ConflictError
			if err := s.DetachVolume(ctx, "p1", 101, bootVol); !errors.As(err, &ce) || len(writes) != 0 {
				t.Fatalf("the boot disk: err = %v, writes = %v; want ConflictError and no write", err, writes)
			}
			if err := s.DetachVolume(ctx, "p1", 101, dataVol); err != nil || len(writes["config"]) != 1 || writes["config"][0].Get("delete") != tt.data {
				t.Fatalf("the data disk: err = %v, writes = %v", err, writes)
			}
		})
		t.Run(tt.name+"/delete keeps the data disk", func(t *testing.T) {
			s, writes := cluster(t)
			// The fake drops the disk it detaches instead of parking it, so the call ends there: what it detached counts.
			_, _ = s.KeepServerVolumes(ctx, "p1", "101")
			if w := writes["config"]; len(w) != 1 || w[0].Get("delete") != tt.data {
				t.Fatalf("detached %v, want %s", w, tt.data)
			}
		})
		t.Run(tt.name+"/grow at create", func(t *testing.T) {
			s, writes := cluster(t)
			if err := s.growRootDisk(ctx, "pve1", 101, 15); err != nil {
				t.Fatal(err)
			}
			if w := writes["resize"]; len(w) != 1 || w[0].Get("disk") != tt.boot {
				t.Fatalf("resized %v, want %s", w, tt.boot)
			}
		})
		t.Run(tt.name+"/resize", func(t *testing.T) {
			s, writes := cluster(t)
			// 15 GiB is more than the boot disk and less than the data disk. What follows the grow is not faked.
			_ = s.ResizeServer(ctx, "p1", "101", ServerSpec{DiskGb: 15, Slug: "large", VCPUs: 2, RAMMb: 1024}, 10, nil)
			if w := writes["resize"]; len(w) != 1 || w[0].Get("disk") != tt.boot {
				t.Fatalf("resized %v, want %s", w, tt.boot)
			}
		})
		t.Run(tt.name+"/seed drive of a project image", func(t *testing.T) {
			s, writes := cluster(t)
			if err := s.dropSeedFromClone(ctx, "pve1", 101); err != nil {
				t.Fatal(err)
			}
			if w := writes["config"]; len(w) != 1 || w[0].Get("ide2") != "local-zfs:cloudinit" {
				t.Fatalf("writes %v, want the drive on the boot disk's storage", w)
			}
		})
		t.Run(tt.name+"/rebuild", func(t *testing.T) {
			var writes, moves []url.Values
			var stopped []string
			routes := rebuildRoutes(t, "running", `{"name":"current"}`, false, &writes, &stopped)
			routes["GET "+safetyVM+"/config"] = say(`{"data":` + cfg + `}`)
			// The image boots from sata0 too, and its scsi0 is no boot disk.
			routes["GET /api2/json/nodes/pve1/qemu/200/config"] = say(`{"data":{"boot":"order=sata0","sata0":"local-zfs:vm-200-disk-0,size=4G","scsi0":"local-zfs:vm-200-disk-1,size=1G"}}`)
			move := routes["POST /api2/json/nodes/pve1/qemu/200/move_disk"]
			routes["POST /api2/json/nodes/pve1/qemu/200/move_disk"] = func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseForm()
				moves = append(moves, r.PostForm)
				move(w, r)
			}
			_, c := fakePVE(t, routes)
			s := &Service{C: c, PoolPrefix: "tp-"}
			if _, err := s.RebuildServer(ctx, rebuildReq); err != nil {
				t.Fatal(err)
			}
			if writes[0].Get("delete") != tt.boot || writes[len(writes)-1].Get("boot") != "order="+tt.boot {
				t.Errorf("config writes %v, want %s detached and booted from", writes, tt.boot)
			}
			if len(moves) != 1 || moves[0].Get("disk") != "sata0" || moves[0].Get("target-disk") != tt.boot {
				t.Errorf("moves %v, want the image's sata0 on %s", moves, tt.boot)
			}
		})
	}
}

// A VM that boots over the network has data disks only, whatever their slot: a delete that keeps the volumes keeps each
// of them, and what replaces or grows the boot disk refuses.
func TestNoBootDisk(t *testing.T) {
	const dataVol = "nas:101/vm-101-disk-1.raw"
	ctx := context.Background()
	for _, slot := range []string{"sata0", "scsi0"} {
		cfg := fmt.Sprintf(`{"boot":"order=net0","net0":"virtio=AA:BB,bridge=v1",%q:%q}`, slot, dataVol+",size=20G")
		t.Run(slot, func(t *testing.T) {
			writes := map[string][]url.Values{}
			s := volCluster(t, cfg, writes, fakeRoutes{
				"GET " + safetyVM + "/pending":  say(`{"data":[]}`),
				"GET " + safetyVM + "/snapshot": say(`{"data":[{"name":"current"}]}`),
			})
			var ce *ConflictError
			if _, err := s.RebuildServer(ctx, rebuildReq); !errors.As(err, &ce) {
				t.Errorf("rebuild: %v, want ConflictError", err)
			}
			if err := s.ResizeServer(ctx, "p1", "101", ServerSpec{DiskGb: 30, Slug: "large", VCPUs: 2, RAMMb: 1024}, 10, nil); !errors.As(err, &ce) {
				t.Errorf("resize: %v, want ConflictError", err)
			}
			if len(writes) != 0 {
				t.Fatalf("a refused action wrote %v", writes)
			}
			// The fake drops the disk it detaches instead of parking it, so the call ends there, with an error: what it
			// detached counts, and the server is not deleted.
			if _, err := s.KeepServerVolumes(ctx, "p1", "101"); err == nil {
				t.Error("the fake has no parked disk to move")
			}
			if w := writes["config"]; len(w) != 1 || w[0].Get("delete") != slot {
				t.Fatalf("detached %v, want %s", w, slot)
			}
		})
	}
}

// The drive with a server's start-up data never takes the place of a disk.
func TestFreeSeedSlot(t *testing.T) {
	const disk = "local-zfs:vm-101-disk-0,size=10G"
	full := VMConfig{"ide0": disk, "ide1": disk, "ide2": disk, "ide3": disk, "sata0": disk, "scsi30": disk}
	for _, tt := range []struct {
		name string
		cfg  VMConfig
		want string
	}{
		{"ide2 is free", VMConfig{"scsi0": disk}, "ide2"},
		{"another CD on ide2", VMConfig{"ide2": "none,media=cdrom"}, "ide2"},
		{"a disk on ide2", VMConfig{"ide2": disk}, "ide0"},
		{"a disk on ide2 and a CD on ide0", VMConfig{"ide2": disk, "ide0": "local:iso/x.iso,media=cdrom"}, "ide1"},
		{"no room", full, ""},
	} {
		if got := freeSeedSlot(tt.cfg); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}

	writes := map[string][]url.Values{}
	s := volCluster(t, `{"boot":"order=ide2","ide2":"local-zfs:vm-101-disk-0,size=10G"}`, writes)
	if err := s.dropSeedFromClone(context.Background(), "pve1", 101); err != nil {
		t.Fatal(err)
	}
	if w := writes["config"]; len(w) != 1 || w[0].Has("ide2") || w[0].Get("ide0") != "local-zfs:cloudinit" {
		t.Errorf("an image that boots from ide2: writes %v, want the drive on ide0", w)
	}
	raw, _ := json.Marshal(full)
	writes = map[string][]url.Values{}
	var ce *ConflictError
	if err := volCluster(t, string(raw), writes).dropSeedFromClone(context.Background(), "pve1", 101); !errors.As(err, &ce) || len(writes) != 0 {
		t.Errorf("no room: err = %v, writes = %v; want ConflictError and no write", err, writes)
	}
}
