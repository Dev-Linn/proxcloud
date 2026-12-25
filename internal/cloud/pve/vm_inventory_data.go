package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

func (v *vmInventory) disks(ctx context.Context, r ClusterResource) ([]VMDisk, error) {
	disks := ParseDisks(v.configs[r.VMID])
	for i, d := range disks {
		if isCSIDisk(d.VolID) {
			continue
		}
		if d.SizeGiB > 0 {
			continue
		}
		if !strings.HasPrefix(d.Slot, "unused") {
			return nil, errors.New("disk size is unknown")
		}
		var rows []struct {
			VolID string `json:"volid"`
			Size  *int64 `json:"size"`
		}
		path := "/nodes/" + r.Node + "/storage/" + url.PathEscape(d.Storage) + "/content"
		if err := v.svc.C.inventoryRead(ctx, path, url.Values{"content": {"images"}, "vmid": {strconv.Itoa(r.VMID)}}, &rows); err != nil || rows == nil {
			return nil, errors.Join(err, errors.New("detached disk inventory unknown"))
		}
		found := false
		for _, row := range rows {
			if row.VolID == d.VolID {
				if found || row.Size == nil || *row.Size <= 0 {
					return nil, errors.New("detached disk size malformed")
				}
				found = true
				disks[i].SizeGiB = int((*row.Size + (1 << 30) - 1) >> 30)
			}
		}
		if !found {
			return nil, errors.New("detached disk omitted by storage; retain known size")
		}
	}
	return disks, nil
}

// Use the already proved current config; a second best-effort config read must
// never silently replace a known address set with {}. Agent failure is recorded
// and can veto loss of a cached dynamic address in verify.
//
// A load balancer's appliance is not asked: its addresses are the ones the product configured, and what its guest
// holds on top is the balancer's. A pair's public addresses move between its two VMs with keepalived and are owned by
// the balancer ("lb:<id>"), never by a VM, so a row that cached one named an address its VM loses at the next switch,
// stop or pause. Its row is its configuration, and that is known (v0.11.0 drill, N2-1).
func (v *vmInventory) addresses(ctx context.Context, r ClusterResource) (map[string]any, bool) {
	cfg := v.configs[r.VMID]
	public := map[string]bool{}
	configured := []string{}
	for _, key := range nicKeys(cfg) {
		if addr := ipconfigAddr(cfg.Str("ipconfig" + key[3:])); addr != "" {
			configured = append(configured, addr)
			public[addr] = key != "net0"
		}
	}
	var entries []any
	appliance := LBOfTags(r.Tags) != ""
	agentOK := appliance
	if r.Status == "running" && !appliance {
		if ifaces, err := v.svc.C.inventoryAgentInterfaces(ctx, r.Node, r.VMID); err == nil {
			agentOK = true
			entries, _ = AgentAddresses(ifaces)["private"].([]any)
		}
	}
	if len(entries) == 0 {
		slices.Sort(configured)
		for _, addr := range configured {
			entries = append(entries, map[string]any{"addr": addr, "version": 4})
		}
	}
	out := map[string]any{}
	seen := map[string]bool{}
	for _, e := range entries {
		a := e.(map[string]any)
		addr := a["addr"].(string)
		seen[addr] = true
		group := "private"
		if public[addr] {
			group = "public"
		}
		list, _ := out[group].([]any)
		out[group] = append(list, e)
	}
	for _, addr := range configured {
		if public[addr] && !seen[addr] {
			list, _ := out["public"].([]any)
			out["public"] = append(list, map[string]any{"addr": addr, "version": 4})
		}
	}
	return out, agentOK
}

func (v *vmInventory) snapshots(ctx context.Context, r ClusterResource) (map[string]any, error) {
	var rows []Snapshot
	if err := v.svc.C.inventoryRead(ctx, qemuPath(r.Node, r.VMID)+"/snapshot", nil, &rows); err != nil {
		return nil, err
	}
	items, err := snapshotItems(rows)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return map[string]any{"items": items, "diskGb": diskGbOf(v.configs[r.VMID])}, nil
}

func addressesMissing(old, fresh any) bool {
	collect := func(v any) map[string]bool {
		out := map[string]bool{}
		if groups, ok := v.(map[string]any); ok {
			for _, items := range groups {
				if rows, ok := items.([]any); ok {
					for _, item := range rows {
						if row, ok := item.(map[string]any); ok {
							if a, ok := row["addr"].(string); ok {
								out[a] = true
							}
						}
					}
				}
			}
		}
		return out
	}
	a, b := collect(old), collect(fresh)
	for ip := range a {
		if !b[ip] {
			return true
		}
	}
	return false
}

// pendingDeviceDelete reports a VM config key for a non-disk device whose pending deletion on a running VM cannot
// affect VM identity, disks, network/IP inventory, or CPU/memory sizing. Proxmox keeps the device with the running
// VM until it stops (current=1 still has it, current=0 omits it, /pending marks delete=1 or 2).
func pendingDeviceDelete(key string) bool {
	if _, disk := diskSlotPrefix(key); disk {
		return false
	}
	for _, pref := range []string{"hostpci", "usb", "audio", "serial", "parallel", "virtiofs", "numa"} {
		if numberedConfigKey(key, pref) {
			return true
		}
	}
	switch key {
	case "rng0", "watchdog", "ivshmem":
		return true
	}
	return false
}

// configsMatchWithPendingDeletes reports whether current and merged agree on every key except those in
// pendingDeleted, each of which must still be present in current and absent from merged.
func configsMatchWithPendingDeletes(current, merged VMConfig, pendingDeleted map[string]bool) bool {
	if len(pendingDeleted) == 0 {
		return reflect.DeepEqual(current, merged)
	}
	expected := maps.Clone(current)
	for key := range pendingDeleted {
		if _, inCurrent := current[key]; !inCurrent {
			return false
		}
		if _, inMerged := merged[key]; inMerged {
			return false
		}
		delete(expected, key)
	}
	return reflect.DeepEqual(expected, merged)
}

// inventoryCurrentConfig is stricter than legacy convenience readers. Pending
// [{}], null members or a malformed NIC cannot mean an empty pending set. lock is the lock the caller read on the VM's
// row and accepts ("" = none): the config must carry that one.
//
// A pending deletion of a non-disk device (pendingDeviceDelete, such as hostpci0 removed while the VM runs) is
// allowed: current still carries the live device, merged omits only those keys, and every other key agrees.
func (s *Service) inventoryCurrentConfig(ctx context.Context, node string, id int, lock string) (VMConfig, error) {
	path := qemuPath(node, id)
	var current, merged VMConfig
	if err := s.C.inventoryRead(ctx, path+"/config", url.Values{"current": {"1"}}, &current); err != nil {
		return nil, err
	}
	if err := s.C.inventoryRead(ctx, path+"/config", url.Values{"current": {"0"}}, &merged); err != nil {
		return nil, err
	}
	if current == nil || merged == nil || current.Str("lock") != lock || merged.Str("lock") != lock {
		return nil, errors.New("VM configuration unknown or locked")
	}
	var pending []map[string]json.RawMessage
	if err := s.C.inventoryRead(ctx, path+"/pending", nil, &pending); err != nil || pending == nil {
		return nil, errors.Join(err, errors.New("pending configuration unknown"))
	}
	seen := map[string]bool{}
	pendingDeleted := map[string]bool{}
	for _, row := range pending {
		var key string
		if json.Unmarshal(row["key"], &key) != nil || key == "" || seen[key] {
			return nil, errors.New("pending identity malformed")
		}
		seen[key] = true
		if raw, ok := row["pending"]; ok && string(raw) != "null" {
			return nil, fmt.Errorf("pending change on %s; stop the server (start it if it is off) to apply it, or revert it in Proxmox", key)
		}
		if raw, ok := row["delete"]; ok && string(raw) != "0" {
			if string(raw) != "1" && string(raw) != "2" {
				return nil, errors.New("pending deletion or malformed flag")
			}
			if !pendingDeviceDelete(key) {
				return nil, fmt.Errorf("pending deletion of %s; stop the server (start it if it is off) to apply it, or revert it in Proxmox", key)
			}
			pendingDeleted[key] = true
		}
	}
	delete(current, "digest")
	delete(merged, "digest")
	if !configsMatchWithPendingDeletes(current, merged, pendingDeleted) {
		return nil, errors.New("current and merged config differ")
	}
	if err := validVMInventoryConfig(current); err != nil {
		return nil, err
	}
	for key, value := range current {
		if !numberedConfigKey(key, "net") && !numberedConfigKey(key, "ipconfig") {
			continue
		}
		text, ok := value.(string)
		if !ok || text == "" {
			return nil, errors.New("network configuration malformed")
		}
		if numberedConfigKey(key, "net") {
			kv := splitCommaKV(text)
			if len(kv) == 0 {
				return nil, errors.New("NIC identity unknown")
			}
			if _, err := net.ParseMAC(kv[0][1]); err != nil {
				return nil, errors.New("NIC MAC malformed")
			}
		} else {
			for _, kv := range splitCommaKV(text) {
				if kv[0] != "ip" && kv[0] != "ip6" {
					continue
				}
				if kv[1] == "dhcp" || kv[1] == "auto" || kv[1] == "manual" {
					continue
				}
				if _, _, err := net.ParseCIDR(kv[1]); err != nil {
					return nil, errors.New("NIC address malformed")
				}
			}
		}
	}
	return current, nil
}
func numberedConfigKey(key, prefix string) bool {
	suffix, ok := strings.CutPrefix(key, prefix)
	if !ok || suffix == "" {
		return false
	}
	_, err := strconv.ParseUint(suffix, 10, 16)
	return err == nil
}

// The legacy agent convenience method accepts absent/null result as nil,nil.
// Here only an explicit array with valid interface/address identities can prove
// that an old dynamic address disappeared. No guest write/exec is performed.
func (c *Client) inventoryAgentInterfaces(ctx context.Context, node string, id int) ([]AgentInterface, error) {
	var envelope map[string]json.RawMessage
	if err := c.inventoryRead(ctx, qemuPath(node, id)+"/agent/network-get-interfaces", nil, &envelope); err != nil {
		return nil, err
	}
	raw, ok := envelope["result"]
	if !ok || string(raw) == "null" {
		return nil, errors.New("guest-agent result is unknown")
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return nil, errors.Join(err, errors.New("guest-agent result is not an array"))
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		var name, mac string
		if json.Unmarshal(entry["name"], &name) != nil || name == "" || seen[name] {
			return nil, errors.New("guest interface identity unknown")
		}
		seen[name] = true
		if json.Unmarshal(entry["hardware-address"], &mac) != nil {
			return nil, errors.New("guest interface MAC unknown")
		}
		if _, err := net.ParseMAC(mac); err != nil {
			return nil, errors.New("guest interface MAC malformed")
		}
		var addresses []map[string]json.RawMessage
		raw, ok := entry["ip-addresses"]
		if !ok || string(raw) == "null" || json.Unmarshal(raw, &addresses) != nil || addresses == nil {
			return nil, errors.New("guest interface addresses unknown")
		}
		for _, address := range addresses {
			for _, key := range []string{"ip-address-type", "ip-address", "prefix"} {
				if raw, ok := address[key]; !ok || string(raw) == "null" {
					return nil, errors.New("guest IP address field unknown")
				}
			}
			var kind, text string
			var prefix int
			if json.Unmarshal(address["ip-address-type"], &kind) != nil || json.Unmarshal(address["ip-address"], &text) != nil || json.Unmarshal(address["prefix"], &prefix) != nil {
				return nil, errors.New("guest IP address malformed")
			}
			ip := net.ParseIP(text)
			if ip == nil || prefix < 0 || kind == "ipv4" && (ip.To4() == nil || prefix > 32) || kind == "ipv6" && (ip.To4() != nil || prefix > 128) || kind != "ipv4" && kind != "ipv6" {
				return nil, errors.New("guest IP family/prefix unknown")
			}
		}
	}
	var out []AgentInterface
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
