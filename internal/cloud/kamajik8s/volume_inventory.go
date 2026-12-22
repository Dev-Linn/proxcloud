package kamajik8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// VolumeInventory is for storage checks only. Each collection is complete at
// one resourceVersion, not a transaction across collections. Never infer disk
// ownership or authorize a change from this read alone.
type VolumeInventory struct {
	Class       map[string]any
	Claims, PVs []map[string]any
}

const (
	volumePageLimit      = 100
	volumePageBytes      = 4 << 20
	volumeInventoryBytes = 32 << 20
	volumeInventoryPages = 128
	volumeInventoryItems = 10000
)

var (
	volumeNamespace      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	errIncompleteVolumes = errors.New("kubernetes api: incomplete storage inventory")
)

// ReadVolumeInventory reads std, the claims in both dedicated namespaces and
// every PV (including possible competing claimants). A PV with one non-CSI source
// is listed with its class and claim and an empty csi. No cluster-wide PVC list,
// Secrets, writes, fallback credentials or restart from an expired cursor.
func (c *Client) ReadVolumeInventory(ctx context.Context, namespaces [2]string) (*VolumeInventory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c == nil || c.rc == nil || c.http == nil || namespaces[0] == namespaces[1] || !volumeNamespace.MatchString(namespaces[0]) || !volumeNamespace.MatchString(namespaces[1]) {
		return nil, errIncompleteVolumes
	}
	server, err := url.Parse(c.rc.server)
	if err != nil || server.Scheme != "https" || server.Hostname() == "" || server.User != nil || server.RawQuery != "" || server.ForceQuery || server.Fragment != "" || server.RawPath != "" || strings.Contains(c.rc.server, "#") || (c.rc.tlsCfg != nil && c.rc.tlsCfg.InsecureSkipVerify) {
		return nil, errIncompleteVolumes
	}
	if prefix := strings.TrimSuffix(server.Path, "/"); prefix != "" && path.Clean(prefix) != prefix {
		return nil, errIncompleteVolumes
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	r := volumeReader{client: c, bytesLeft: volumeInventoryBytes, pagesLeft: volumeInventoryPages, seen: map[string]bool{}}
	class, err := r.get(ctx, clusterPath("storage.k8s.io", "v1", "storageclasses")+"/std", nil)
	if err != nil {
		return nil, err
	}
	name, _ := metaNameNS(class)
	if class["apiVersion"] != "storage.k8s.io/v1" || class["kind"] != "StorageClass" || !r.identity(class, "") || name != "std" {
		return nil, errIncompleteVolumes
	}
	result := &VolumeInventory{Class: volumeFields(class), Claims: []map[string]any{}}
	for _, ns := range namespaces {
		claims, err := r.list(ctx, corePath("persistentvolumeclaims", ns), "PersistentVolumeClaim", ns)
		if err != nil {
			return nil, err
		}
		result.Claims = append(result.Claims, claims...)
	}
	result.PVs, err = r.list(ctx, clusterPath("", "v1", "persistentvolumes"), "PersistentVolume", "")
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

type volumeReader struct {
	client               *Client
	bytesLeft, pagesLeft int
	seen                 map[string]bool
}

// Unlike a generic listing, an absent collection or an oversized response is
// not an empty inventory. Never include response text or continuation URLs in
// errors. Keep this strict transport local to these GETs.
func (r *volumeReader) get(ctx context.Context, path string, query url.Values) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.pagesLeft <= 0 || r.bytesLeft <= 0 {
		return nil, errIncompleteVolumes
	}
	r.pagesLeft--
	u := strings.TrimRight(r.client.rc.server, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errIncompleteVolumes
	}
	req.Header.Set("Accept", "application/json")
	if token := r.client.rc.bearer(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := r.client.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUnreachable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &APIError{Status: res.StatusCode, Message: errIncompleteVolumes.Error()}
	}
	limit := min(volumePageBytes, r.bytesLeft)
	if res.ContentLength > int64(limit) {
		return nil, errIncompleteVolumes
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || len(raw) > limit || !utf8.Valid(raw) {
		return nil, errIncompleteVolumes
	}
	r.bytesLeft -= len(raw)
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := inventoryValue(d, 0)
	obj, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil, errIncompleteVolumes
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errIncompleteVolumes
	}
	return obj, nil
}

// Duplicate keys (notably items, continue or a nested claimRef) must not be
// silently overwritten. Decode the bounded page once, preserving empty arrays.
func inventoryValue(d *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, errIncompleteVolumes
	}
	token, err := d.Token()
	if err != nil {
		return nil, errIncompleteVolumes
	}
	switch token {
	case json.Delim('{'):
		obj := map[string]any{}
		for d.More() {
			k, err := d.Token()
			key, ok := k.(string)
			if err != nil || !ok {
				return nil, errIncompleteVolumes
			}
			if _, dup := obj[key]; dup {
				return nil, errIncompleteVolumes
			}
			v, err := inventoryValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = v
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errIncompleteVolumes
		}
		return obj, nil
	case json.Delim('['):
		items := []any{}
		for d.More() {
			v, err := inventoryValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, v)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errIncompleteVolumes
		}
		return items, nil
	default:
		return token, nil
	}
}

func volumeName(name string) bool {
	if len(name) == 0 || len(name) > 253 {
		return false
	}
	for _, part := range strings.Split(name, ".") {
		if !volumeNamespace.MatchString(part) {
			return false
		}
	}
	return true
}

func volumeIdentifier(v any) bool {
	s := strValue(v)
	return s != "" && len(s) <= 1024 && strings.TrimSpace(s) == s && !strings.ContainsRune(s, utf8.RuneError) && !strings.ContainsAny(s, "\x00\r\n\t")
}

func (r *volumeReader) identity(obj map[string]any, ns string) bool {
	meta, _ := obj["metadata"].(map[string]any)
	uid := strValue(meta["uid"])
	if !volumeIdentifier(uid) || !volumeName(strValue(meta["name"])) || !volumeIdentifier(meta["resourceVersion"]) || r.seen[uid] || len(r.seen) > volumeInventoryItems {
		return false
	}
	if actual, exists := meta["namespace"]; (exists || ns != "") && actual != ns {
		return false
	}
	r.seen[uid] = true
	return true
}

func (r *volumeReader) list(ctx context.Context, path, kind, ns string) ([]map[string]any, error) {
	query := url.Values{"limit": {strconv.Itoa(volumePageLimit)}}
	var revision string
	seenTokens, names := map[string]bool{}, map[string]bool{}
	all := []map[string]any{}
	expected := -1
	for {
		page, err := r.get(ctx, path, query)
		if err != nil {
			return nil, err
		}
		meta, _ := page["metadata"].(map[string]any)
		rv := strValue(meta["resourceVersion"])
		items, ok := page["items"].([]any)
		if page["apiVersion"] != "v1" || page["kind"] != kind+"List" || !volumeIdentifier(rv) || (revision != "" && rv != revision) || !ok || len(items) > volumePageLimit {
			return nil, errIncompleteVolumes
		}
		revision = rv
		for _, raw := range items {
			obj, ok := raw.(map[string]any)
			if !ok || !r.identity(obj, ns) {
				return nil, errIncompleteVolumes
			}
			if v, exists := obj["kind"]; exists && v != kind {
				return nil, errIncompleteVolumes
			}
			if v, exists := obj["apiVersion"]; exists && v != "v1" {
				return nil, errIncompleteVolumes
			}
			if kind == "PersistentVolume" && !inventoryPVSource(obj) {
				return nil, errIncompleteVolumes
			}
			name, _ := metaNameNS(obj)
			if names[name] {
				return nil, errIncompleteVolumes
			}
			names[name] = true
			all = append(all, volumeFields(obj))
		}
		next, ok := meta["continue"].(string)
		if _, exists := meta["continue"]; exists && !ok {
			return nil, errIncompleteVolumes
		}
		if raw, exists := meta["remainingItemCount"]; exists {
			count, ok := raw.(json.Number)
			n, err := count.Int64()
			if !ok || err != nil || n < 0 || n > volumeInventoryItems || (n == 0) != (next == "") || (expected >= 0 && len(all)+int(n) != expected) {
				return nil, errIncompleteVolumes
			}
			expected = len(all) + int(n)
		}
		if next == "" {
			if expected >= 0 && len(all) != expected {
				return nil, errIncompleteVolumes
			}
			return all, nil
		}
		if len(next) > 4096 || strings.ContainsRune(next, utf8.RuneError) || seenTokens[next] || (expected >= 0 && len(all) >= expected) {
			return nil, errIncompleteVolumes
		}
		seenTokens[next] = true
		query.Set("continue", next)
	}
}

// A PV needs exactly one source. A PV with only metadata, two sources or a
// damaged claimRef cannot be treated as evidence that no conflicting volume
// exists. An unbound PV may lack a ref.
func inventoryPVSource(pv map[string]any) bool {
	spec, _ := pv["spec"].(map[string]any)
	// PersistentVolumeSource is inlined in spec: any field that is not one of
	// PersistentVolumeSpec's own is a source. Projection would silently discard
	// a second one. Review any new fields before using the inventory for
	// accounting.
	sources := 0
	for field, v := range spec {
		switch field {
		case "capacity", "accessModes", "claimRef", "persistentVolumeReclaimPolicy",
			"storageClassName", "mountOptions", "volumeMode", "nodeAffinity", "volumeAttributesClassName":
		default:
			if source, _ := v.(map[string]any); len(source) == 0 {
				return false
			}
			sources++
		}
	}
	if sources != 1 {
		return false
	}
	if class, exists := spec["storageClassName"]; exists {
		if _, ok := class.(string); !ok {
			return false
		}
	}
	if raw, exists := spec["csi"]; exists { // NFS, hostPath and the like have no identity to check
		csi, _ := raw.(map[string]any)
		if !volumeName(strValue(csi["driver"])) || !volumeIdentifier(csi["volumeHandle"]) {
			return false
		}
	}
	status, _ := pv["status"].(map[string]any)
	phase := strValue(status["phase"])
	switch phase {
	case "Available", "Pending", "Bound", "Released", "Failed":
	default:
		return false
	}
	needsRef := phase == "Bound" || phase == "Released" || phase == "Failed"
	if raw, exists := spec["claimRef"]; exists || needsRef {
		ref, _ := raw.(map[string]any)
		if !volumeNamespace.MatchString(strValue(ref["namespace"])) || !volumeName(strValue(ref["name"])) {
			return false
		}
		if uid, ok := ref["uid"]; (ok || needsRef) && !volumeIdentifier(uid) {
			return false
		}
	}
	return true
}

// Keep only the fields used by the pair check. Preserve refusal signals as
// flags, not owner, selector, data source or mount option details. Never copy
// arbitrary annotations, CSI volume attributes or Secret references.
func volumeFields(obj map[string]any) map[string]any {
	fields := func(src any, keys ...string) map[string]any {
		m, _ := src.(map[string]any)
		out := map[string]any{}
		for _, key := range keys {
			if v, ok := m[key]; ok {
				out[key] = v
			}
		}
		return out
	}
	meta, _ := obj["metadata"].(map[string]any)
	result := fields(obj, "apiVersion", "kind", "provisioner", "volumeBindingMode", "allowVolumeExpansion", "allowedTopologies", "reclaimPolicy")
	// The store profile requires mountOptions to be absent, even if
	// an explicit list is empty. Keep the same rule on class and volume.
	if _, exists := obj["mountOptions"]; exists {
		result["mountOptions"] = true
	}
	result["parameters"] = fields(obj["parameters"], "storage", "csi.storage.k8s.io/fstype")
	metadata := fields(meta, "name", "namespace", "uid", "resourceVersion", "deletionTimestamp")
	if _, exists := meta["ownerReferences"]; exists {
		metadata["ownerReferences"] = true
	}
	rawAnnotations, _ := meta["annotations"].(map[string]any)
	annotations := fields(rawAnnotations, "helm.sh/resource-policy", "proxcloud.io/platform-installation", "proxcloud.io/component")
	_, ns := metaNameNS(obj)
	if ns != "" { // only claims in this inventory are namespaced
		if op := strValue(rawAnnotations["proxcloud.io/store-operation"]); storeClaimUUID(op) {
			annotations["proxcloud.io/store-operation"] = op
		}
		if _, exists := rawAnnotations["volume.kubernetes.io/selected-node"]; exists {
			annotations["volume.kubernetes.io/selected-node"] = true
		}
	}
	metadata["annotations"] = annotations
	result["metadata"] = metadata
	spec, _ := obj["spec"].(map[string]any)
	s := fields(spec, "accessModes", "storageClassName", "volumeMode", "volumeName", "nodeAffinity")
	// Kubernetes still reads a volume's class from this annotation first.
	if class, exists := rawAnnotations["volume.beta.kubernetes.io/storage-class"]; exists && ns == "" {
		s["storageClassName"] = class
	}
	for _, key := range []string{"selector", "dataSource", "dataSourceRef", "volumeAttributesClassName", "mountOptions"} {
		if _, exists := spec[key]; exists {
			s[key] = true
		}
	}
	// Only the supported values are useful for positive comparisons. Unknown
	// or malformed values must not look like an affirmative match.
	if spec["persistentVolumeReclaimPolicy"] == "Delete" {
		s["persistentVolumeReclaimPolicy"] = "Delete"
	}
	s["capacity"] = fields(spec["capacity"], "storage")
	s["claimRef"] = fields(spec["claimRef"], "name", "namespace", "uid")
	source, _ := spec["csi"].(map[string]any)
	csi := fields(source, "driver", "volumeHandle")
	if source["fsType"] == "ext4" {
		csi["fsType"] = "ext4"
	}
	if value, exists := source["readOnly"]; exists && value != false {
		csi["readOnly"] = true
	}
	s["csi"] = csi
	resources, _ := spec["resources"].(map[string]any)
	s["resources"] = map[string]any{"requests": fields(resources["requests"], "storage")}
	result["spec"] = s
	status, _ := obj["status"].(map[string]any)
	state := fields(status, "phase")
	state["capacity"] = fields(status["capacity"], "storage")
	if ns != "" {
		if raw, exists := status["allocatedResources"]; exists {
			state["allocatedResources"] = fields(raw, "storage")
		}
		// Preserve the refusal signal without retaining diagnostic messages.
		if raw, exists := status["conditions"]; exists {
			if conditions, ok := raw.([]any); !ok || len(conditions) > 0 {
				state["conditions"] = []any{true}
			}
		}
		if raw, exists := status["allocatedResourceStatuses"]; exists {
			if allocations, ok := raw.(map[string]any); !ok || len(allocations) > 0 {
				state["allocatedResourceStatuses"] = map[string]any{"storage": true}
			}
		}
	}
	result["status"] = state
	return result
}
