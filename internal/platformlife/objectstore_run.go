package platformlife

// objectstore_run.go — the run path that installs object storage when spec.objectStore is enabled: the store pair
// and the services gateway render from the BOM entries (BOM1 adds them); the pair's data claims are created through
// the claim receipts and the journal; the stores get generated root credentials, kept sealed and written only as
// Kubernetes Secrets; the register stage proves the portal reaches the internal store's admin frontend with its root
// credential (each project's backup bucket and limited user are created per project by the portal later), adds a
// rustfs provider and applies spec.tenants.attach to it; and the Check rows report the stores.
//
// Every helper here lives in this package; the stages call the small acq methods at the bottom.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

const (
	// StoreRootSecretSuffix names each store's root-credential Secret: <component>-root in the store namespace. The
	// gateway validation reserves both names for these Secrets and never uses one as its TLS Secret.
	storeRootSecretSuffix = "-root"
	// The keys of a root-credential Secret, as the RustFS chart's secret.existingSecret is mounted: envFrom maps
	// Secret keys to environment variables, and RustFS reads RUSTFS_ACCESS_KEY / RUSTFS_SECRET_KEY (the chart's own
	// secret.yaml writes the same two keys).
	storeAccessKeyKey = "RUSTFS_ACCESS_KEY"
	storeSecretKeyKey = "RUSTFS_SECRET_KEY"
	// InternalBucket is the base name of the platform's own database backup buckets on the internal store: each
	// project gets its own bucket "<InternalBucket>-<projectId>" (client.BackupProjectBucket), created by the portal
	// when its first database needs a backup. The shared bucket of this name is not created and nothing writes to it.
	InternalBucket = "cnpg-backups"
	// storeRegion is the RustFS region the provider row names (RustFS's default SigV4 region).
	storeRegion = "us-east-1"
	// storeHeadroomPct is the free space the store pair must leave on each system node's boot store.
	storeHeadroomPct = 15.0
	// servicesGatewayDefaultImage is the gateway chart's pinned default image (deploy/charts/proxcloud-services-gateway
	// values.yaml); a test keeps the two equal.
	servicesGatewayDefaultImage = "docker.io/library/haproxy@sha256:64361e5b22f7cac2b38e991484233e8c25f38fa45075b660c1b0dba8af55df69"
	// storeLogLevel and the disabled protocol switches are the installer's 45-object-store.yml defaults.
	storeLogLevel = "info"
	// storeAdminTenantPort and storeAdminInternalPort are the gateway's TLS admin ports (the Services the chart
	// renders next to its 443): 9443 to the tenant store's :9000 (S3 + /rustfs/admin) and 9444 to the internal
	// store's :9000. Each Source admits only the admin sources (LB loadBalancerSourceRanges + HAProxy src ACL).
	storeAdminTenantPort   = 9443
	storeAdminInternalPort = 9444
)

var (
	// ErrStoreBOM pins: the BOM names no store component, or one lacks a value the run needs.
	errStoreMissingBOM = errors.New("platform: the BOM declares no object store components; object storage needs a release that adds them")
	// ErrStoreImagePin: the store component's values name no digest-pinned RustFS image.
	errStoreImagePin = errors.New("platform: the objectstore component needs a digest-pinned image.rustfs.tag in its BOM values")
	// ErrStoreRootSecret: the root-credential Secret is absent on a store the run expects.
	errStoreRootSecret = errors.New("platform: the root-credential Secret of an object store is missing")
)

// StoreRoots is the generated root credentials of both stores, kept in Secrets (sealed at rest, never logged or
// returned). A nil field means the run has not generated it yet.
type StoreRoots struct {
	// Tenant and Internal are each store's root credential: AccessKey and SecretKey.
	Tenant   *S3Key `json:"tenant,omitempty"`
	Internal *S3Key `json:"internal,omitempty"`
}

// S3Key is one access-key pair. SecretKey is sealed at rest by Store.seal.
type S3Key struct {
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

// newS3Key generates one random access-key pair (access key 20 lower-case alphanumerics; secret 32 bytes hex), as
// the installer's computed.yml does for RustFS.
func newS3Key(accessPrefix string) (*S3Key, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	access := make([]byte, 0, len(accessPrefix)+len(raw))
	access = append(access, accessPrefix...)
	for _, b := range raw[:20-len(accessPrefix)] {
		access = append(access, alphabet[int(b)%len(alphabet)])
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	return &S3Key{AccessKey: string(access), SecretKey: hex.EncodeToString(secret)}, nil
}

// storeRoots generates any credential StoreRoots does not hold yet. The caller stores the result sealed.
func storeRoots(current *StoreRoots) (*StoreRoots, error) {
	out := &StoreRoots{}
	if current != nil {
		*out = *current
	}
	var err error
	if out.Tenant == nil {
		if out.Tenant, err = newS3Key("pcroot"); err != nil {
			return nil, err
		}
	}
	if out.Internal == nil {
		if out.Internal, err = newS3Key("pcintr"); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// storeRootSecret is the Secret a store's chart mounts as secret.existingSecret: <component>-root in the store
// namespace, carrying the root pair under the chart's keys.
func storeRootSecret(b *BOM, in RenderInput, namespace, component string, key *S3Key) map[string]any {
	s := object("v1", "Secret", namespace, component+storeRootSecretSuffix)
	s["metadata"].(map[string]any)["labels"] = labels(b, in, component)
	s["type"] = "Opaque"
	s["stringData"] = map[string]any{storeAccessKeyKey: key.AccessKey, storeSecretKeyKey: key.SecretKey}
	return s
}

// StoreRootSecretName is the Secret name of a store's root credentials, the chart's secret.existingSecret.
func StoreRootSecretName(component string) string { return component + storeRootSecretSuffix }

// storeImageTag is the digest-pinned RustFS image of a store component's BOM values: image.rustfs.tag must carry
// <version>@sha256:<64 hex>. Returns "" and an error when the BOM names none (BOM1 pins it there; the RustFS chart has
// no digest field, so tag+digest in image.rustfs.tag is the pin the study settled on).
func storeImageTag(c Component) (string, error) {
	img, _ := c.Values["image"].(map[string]any)
	rustfs, _ := img["rustfs"].(map[string]any)
	tag, _ := rustfs["tag"].(string)
	if tag == "" {
		return "", errStoreImagePin
	}
	if v, d, ok := strings.Cut(tag, "@"); ok && v != "" && sha256Digest.MatchString(d) {
		return tag, nil
	}
	return "", errStoreImagePin
}

// imageRepository splits a digest-pinned image reference (<repo>:<tag>@<digest>) into the chart's image.rustfs.repository
// and the tag+digest the chart renders as repository:tag. "" when ref is not pinned that way.
func imageRepository(ref string) (repository, tag string) {
	name, digest, ok := strings.Cut(ref, "@")
	i := strings.LastIndex(name, ":")
	if !ok || i <= 0 || !sha256Digest.MatchString(digest) {
		return "", ref
	}
	return name[:i], name[i+1:] + "@" + digest
}

// storeChartValues are the overrides the run gives a RustFS store chart: standalone mode on one existing claim
// (created by the run, with helm.sh/resource-policy keep and the proxcloud.io annotations), console off, no ingress, no
// service-account token, the system-group placement, the disabled FTPS/WebDAV/FTP/SFTP listeners (the 1.0.7 default
// build compiles them in; they stay off unless set), and the given existing Secret for root credentials.
func storeChartValues(b *BOM, in RenderInput, c Component) (map[string]any, error) {
	tag, err := storeImageTag(c)
	if err != nil && b.Images.Rustfs != "" {
		tag, err = b.Images.Rustfs, nil
	}
	if err != nil {
		return nil, err
	}
	repository, ref := imageRepository(tag)
	placement := placementValues(GroupSystem)
	nodeSelector := placement["nodeSelector"]
	tolerations := placement["tolerations"]
	annotations := map[string]any{"proxcloud.io/root-credential-sum": in.StoreRootSums[c.Name]}
	if slices.Contains(in.Cluster.Autoscaled, GroupSystem) { // a store keeps its machine
		annotations[safeToEvict] = "false"
	}
	return map[string]any{
		"fullnameOverride": c.Name,
		"replicaCount":     1,
		// The rustfs chart 1.0.7 reads the claim at mode.standalone.existingClaim.dataClaim (templates/pvc.yaml,
		// templates/deployment.yaml); a top-level existingClaim is ignored and the chart would render its own PVC.
		"mode": map[string]any{
			"standalone":  map[string]any{"enabled": true, "existingClaim": map[string]any{"dataClaim": c.Name + "-data"}},
			"distributed": map[string]any{"enabled": false},
		},
		// The chart's init container (mkdir of the data path) runs the same pinned image: its default is busybox:stable.
		"image": map[string]any{"rustfs": map[string]any{"repository": repository, "tag": ref},
			"initImage": map[string]any{"repository": repository, "tag": ref}},
		"secret": map[string]any{"existingSecret": StoreRootSecretName(c.Name)},
		// The pod reads the root Secret only at start: its sum rolls the pod when the run writes a new credential.
		"podAnnotations": annotations,
		"serviceAccount": map[string]any{"automount": false},
		"ingress":        map[string]any{"enabled": false},
		"nodeSelector":   nodeSelector,
		"tolerations":    tolerations,
		"resources":      map[string]any{"requests": map[string]any{"cpu": "250m", "memory": "512Mi"}, "limits": map[string]any{"memory": "2Gi"}},
		"config": map[string]any{"rustfs": map[string]any{
			"obs_log_directory": "", "console_enable": "false", "log_level": storeLogLevel, "obs_environment": "production",
		}},
		"extraEnv": []any{
			map[string]any{"name": "RUSTFS_FTP_ENABLE", "value": "false"},
			map[string]any{"name": "RUSTFS_FTPS_ENABLE", "value": "false"},
			map[string]any{"name": "RUSTFS_SFTP_ENABLE", "value": "false"},
			map[string]any{"name": "RUSTFS_WEBDAV_ENABLE", "value": "false"},
		},
	}, nil
}

// gatewayChartValues are the gateway chart's overrides when the run enables it: the enabled flag and the inputs
// from spec.objectStore, with the gateway chart's pinned default image. The settings have one path-style host and
// introduced address; storeGatewayValues holds the full preview checks and runs in the plan and Check stages.
func gatewayChartValues(b *BOM, c Component, in RenderInput) (map[string]any, error) {
	route, err := b.storeGateway()
	if err != nil {
		return nil, err
	}
	s := in.ObjectStore
	if s == nil || !s.Enabled || !s.PathStyle || !storeSiteDomain.MatchString(s.Host) || !strings.HasPrefix(s.Host, "s3.") ||
		!storeTLSSecretNameOK(s.storeTLSSecretName()) {
		return nil, errors.New("platform: expected path-style S3 at the site hostname with a separate gateway TLS Secret name")
	}
	if why := objectStoreTLSProblem(s); why != "" {
		return nil, errors.New(why)
	}
	// Validate covers the pool; check the address shape and the values the render input holds.
	inst := &Installation{Spec: Spec{
		Network: Network{Prefix: in.NetworkPrefix}, Access: Access{ArgoCD: in.ArgoCD},
		Clusters: []ClusterSpec{{MetalLBRange: in.Cluster.MetalLBRange}},
	}}
	if in.Sandbox != nil {
		inst.Spec.Sandbox = &SandboxSpec{Placement: in.Sandbox.Mode, ProxyAddress: in.Sandbox.ProxyAddress}
	}
	if err := storeGatewayAddressProblem(inst, s.GatewayIP); err != nil {
		return nil, err
	}
	adminSources, err := storeAdminSources(s, in.SeedAPISources)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"enabled": true, "image": servicesGatewayDefaultImage, "address": s.GatewayIP, "tlsSecretName": s.storeTLSSecretName(),
		"tls": storeGatewayTLSValues(s),
		"s3":  map[string]any{"hostname": s.Host, "tenantNamespace": route.Tenant, "internalNamespace": route.Internal, "adminSources": adminSources},
	}, nil
}

// storeGatewayTLSValues is the gateway chart's tls block for spec.objectStore.tls: the mode and, for acme, the email.
func storeGatewayTLSValues(s *ObjectStoreSpec) map[string]any {
	out := map[string]any{"mode": s.storeTLSMode()}
	if s.storeTLSMode() == StoreTLSACMEDnsCF {
		out["acmeEmail"] = s.TLS.acmeEmail()
	}
	return out
}

// storeTLSSecretNameOK reports whether name can be the gateway's TLS Secret (not a store root Secret).
func storeTLSSecretNameOK(name string) bool {
	return name != "" && len(name) <= 253 && storeTLSName.MatchString(name) &&
		name != StoreRootSecretName(objectStoreTenant) && name != StoreRootSecretName(objectStoreInternal)
}

// storeClaimPlan builds the two claim requests for a new store pair and the journal that records them before any
// POST: the operation is a fresh UUID, both roles get their own receipt (sent=false until the caller marks it before
// dispatch). The caller persists the journal, then sends each request through Client.CreateStoreClaim and records its
// reply; a partial journal blocks every later lifecycle operation.
func storeClaimPlan(in *Installation, route storeGatewayRoute, operation string) (tenant, internal kamajik8s.StoreClaimRequest, journal *StoreClaimJournal, err error) {
	id, err := uuid.Parse(operation)
	if err != nil || id == uuid.Nil || id.String() != operation {
		return tenant, internal, nil, errors.New("platform: the store operation is not a UUID")
	}
	s := in.Spec.ObjectStore
	if _, ok := s.storePairBytes(); !ok {
		return tenant, internal, nil, errors.New("platform: both stores need explicit capacities on std")
	}
	if !storeInstallationID.MatchString(in.ID) {
		return tenant, internal, nil, errors.New("platform: the installation id is not pi-<8 hex>")
	}
	tenant = kamajik8s.StoreClaimRequest{Namespace: route.Tenant, Component: objectStoreTenant, InstallationID: in.ID, Operation: operation, SizeGiB: s.TenantSizeGiB}
	internal = kamajik8s.StoreClaimRequest{Namespace: route.Internal, Component: objectStoreInternal, InstallationID: in.ID, Operation: operation, SizeGiB: s.InternalCapacityGiB}
	journal = &StoreClaimJournal{
		InstallationID: in.ID, RunID: in.LastRunID, Operation: operation, Storage: in.Spec.Storage.Boot,
		Tenant:   StoreClaimReceipt{Namespace: route.Tenant, SizeGiB: s.TenantSizeGiB},
		Internal: StoreClaimReceipt{Namespace: route.Internal, SizeGiB: s.InternalCapacityGiB},
	}
	return tenant, internal, journal, nil
}

// storeClass matches the std StorageClass as the pending-claim check expects it: the boot storage, ext4,
// WaitForFirstConsumer and Delete with expansion. It reuses pendingStorePair.matchesClass so the Check row and the
// claim match test one rule.
func storeClass(inv *kamajik8s.VolumeInventory, boot string) bool {
	if inv == nil || inv.Class == nil {
		return false
	}
	return pendingStorePair{ClassUID: str(inv.Class, "metadata", "uid")}.matchesClass(inv.Class, boot)
}

// StoreFencePolicy is the CiliumNetworkPolicy that fences a store namespace: ingress is default-denied once selected,
// and only the store's S3/admin port 9000 is admitted, from the gateway namespace (both stores: the tenant frontend
// and the admin frontends 9443/9444), the admin sources CIDRs (the portal's bootstrap and checks) and the host
// (kubelet readiness probes). The internal store also admits namespaces labelled proxcloud.io/platform-role=dbaas
// (the managed databases that need backups). Any other port and
// any other source is denied. A small egress allow keeps the store's own pods resolving DNS and reaching the API.
func StoreFencePolicy(namespace, storeComponent, gatewayNamespace string, adminSources []string) map[string]any {
	port := map[string]any{"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "9000", "protocol": "TCP"}}}}}
	withSrc := func(key string, src any) map[string]any {
		r := map[string]any{key: src}
		for k, v := range port {
			r[k] = v
		}
		return r
	}
	byCIDR := func(cidrs []string) map[string]any {
		eps := make([]any, 0, len(cidrs))
		for _, c := range cidrs {
			eps = append(eps, map[string]any{"cidr": c})
		}
		return withSrc("fromCIDRSet", eps)
	}
	ingress := []any{byCIDR(adminSources), withSrc("fromEntities", []any{"host"})}
	// The gateway pods reach both stores (the tenant frontend proxies the tenant store, the admin frontends 9443 and
	// 9444 proxy the tenant and internal stores); the internal store also admits dbaas-labelled namespaces.
	if gatewayNamespace != "" {
		ingress = append(ingress, withSrc("fromEndpoints", []any{map[string]any{"matchLabels": map[string]any{
			"k8s:io.kubernetes.pod.namespace": gatewayNamespace,
		}}}))
	}
	if storeComponent == objectStoreInternal {
		ingress = append(ingress, withSrc("fromEndpoints", []any{map[string]any{"matchLabels": map[string]any{
			"k8s:io.cilium.k8s.namespace.labels.proxcloud.io/platform-role": "dbaas",
		}}}))
	}
	egress := []any{
		map[string]any{"toEndpoints": []any{map[string]any{}}},
		map[string]any{
			"toEndpoints": []any{map[string]any{"matchLabels": map[string]any{
				"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns",
			}}},
			"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "53", "protocol": "ANY"}}}},
		},
		map[string]any{
			"toEntities": []any{"kube-apiserver"},
			"toPorts":    []any{map[string]any{"ports": []any{map[string]any{"port": "6443", "protocol": "TCP"}}}},
		},
	}
	return map[string]any{
		"apiVersion": "cilium.io/v2",
		"kind":       "CiliumNetworkPolicy",
		"metadata": map[string]any{
			"name": "proxcloud-objectstore-ingress", "namespace": namespace,
			"labels": map[string]any{"app.kubernetes.io/managed-by": ManagedBy, "proxcloud.io/component": storeComponent},
		},
		"spec": map[string]any{"endpointSelector": map[string]any{}, "ingress": ingress, "egress": egress},
	}
}

// ObjectStoreProviderBody is the POST /admin/service body the register stage creates or adopts for a managed store:
// a rustfs object-store provider named "<Name> Object Storage", pointing at the gateway's published endpoint for the
// tenant store and at the internal store's Service for the admin API, with the root credential of the tenant store in
// its encrypted secret. The provider is held back from new projects by default (attachToNewProjects false); the
// register stage applies spec.tenants.attach to it through the same PlatformAttach path as the other providers.
func ObjectStoreProviderBody(b *BOM, in RenderInput, store *ObjectStoreSpec, adminKey, adminSecret string) map[string]any {
	region := in.Region
	if region == "" {
		region = "default"
	}
	// Both endpoints are the gateway over TLS: the S3 path on port 443 and the admin API on the tenant admin port
	// 9443, reached with the tenant root key from the admin sources only. The portal verifies the gateway certificate;
	// a non-public CA goes in config.caCert.
	endpoint := "https://" + store.Host
	adminURL := fmt.Sprintf("https://%s:%d", store.Host, storeAdminTenantPort)
	cfg := map[string]any{
		"provider": "rustfs", "region": storeRegion, "regions": map[string]any{region: map[string]any{}},
		"services":   map[string]any{"object-store": map[string]any{region: true}},
		"s3Endpoint": endpoint, "adminApiUrl": adminURL,
		"attachToNewProjects":    false,
		"platformInstallationId": in.ID,
	}
	if store.CACert != "" {
		cfg["caCert"] = store.CACert
	}
	return map[string]any{
		"name": in.Name + " Object Storage", "type": "CLOUD", "status": "PUBLIC",
		"config": cfg,
		"secret": map[string]any{"adminAccessKey": adminKey, "adminSecretKey": adminSecret},
	}
}

// freeSpaceProblem says why the system node's boot store could not hold the store pair ("" when it can): the pair's
// whole size must fit on each system node with storeHeadroomPct kept free. It uses checkStoreCapacity with the
// observations supplied, so the Check row and the capacity helper agree.
func freeSpaceProblem(in *Installation, defs []pve.StorageDef, byNode map[string][]pve.NodeStorage) string {
	if _, err := checkStoreCapacity(in, defs, byNode, storeHeadroomPct); err != nil {
		return err.Error()
	}
	return ""
}

// rustfsReadyPods reports the namespaces whose RustFS deployment has a Ready pod, from the workload's pod list: the
// store components' namespaces (objectstore, objectstore-internal) as the BOM's route names them.
func rustfsReady(ns string, pods []map[string]any) bool {
	for _, p := range pods {
		if str(p, "metadata", "namespace") != ns {
			continue
		}
		for _, c := range podConditions(p) {
			if c.typ == "Ready" && c.status == "True" {
				return true
			}
		}
	}
	return false
}

type podCond struct{ typ, status string }

func podConditions(pod map[string]any) []podCond {
	var out []podCond
	conds, _ := dig(pod, "status", "conditions").([]any)
	for _, raw := range conds {
		m, _ := raw.(map[string]any)
		out = append(out, podCond{str(m, "type"), str(m, "status")})
	}
	return out
}

// objectStoreChecks are the Check rows of an enabled store when the platform is installed and readable: both RustFS
// stores have a Ready pod, the internal store's admin API answered the portal's signed check with the root key (the
// run recorded that the admin frontend is reachable, client.CheckRustFS), before the first enable nothing is in the way
// of the two claims (storeClaimsCheck), the admin sources overlap nothing tenants reach, the system nodes
// have room for the pair with their headroom (omitted once store inventory is recorded), and a warning that there
// is no copy outside the host. Preflight calls it when the workload cluster is readable; a read that fails
// warns, but for the volumes of an installed platform, which also fail when the workload cluster was not opened.
func (p Preflight) objectStoreChecks(ctx context.Context, b *BOM, in *Installation) []Check {
	if !in.Spec.ObjectStore.enabled() {
		return nil
	}
	if p.Workload == nil {
		// Installed, so there are volumes nobody looked at.
		if route, err := b.storeGateway(); err == nil && in.Installed() {
			if c := p.storeClaimsCheck(ctx, in, route); c != nil {
				return []Check{*c}
			}
		}
		return nil
	}
	out := []Check{
		{ID: "object-store-copy", Status: CheckWarn, Message: "Both stores are kept on this platform's own storage. There is no copy outside the host: if that storage is lost, so are they. Keep a copy elsewhere if you need one."},
	}
	route, err := b.storeGateway()
	if err != nil {
		return append(out, Check{ID: "object-store", Status: CheckFail, Message: "The BOM declares no object store route: " + err.Error()})
	}
	// Address: MetalLB gives it once, so any other Service that has it leaves the gateway without one.
	addr := Check{ID: "object-store-address", Status: CheckOK, Message: "No other Service of the platform cluster has the store gateway's address " + in.Spec.ObjectStore.GatewayIP + "."}
	if svcs, err := p.Workload.ListServicesAllNamespaces(ctx); err != nil {
		addr.Status, addr.Message = CheckWarn, "Could not read the platform cluster's Services, so whether another one has the store gateway's address "+in.Spec.ObjectStore.GatewayIP+" is not known: "+err.Error()
	} else if staying, leaving := in.storeGatewayHolders(svcs, route.Namespace); len(staying) > 0 {
		addr.Status, addr.Message = CheckFail, storeGatewayHeld(in.Spec.ObjectStore.GatewayIP, staying)
	} else if len(leaving) > 0 {
		addr.Status, addr.Message = CheckWarn, "Service "+strings.Join(leaving, ", ")+" still has the store gateway's address "+in.Spec.ObjectStore.GatewayIP+"; the next apply takes it away there before it builds the stores."
	}
	out = append(out, addr)
	if c := p.storeClaimsCheck(ctx, in, route); c != nil {
		out = append(out, *c)
	}
	// Ready: a Ready pod in each store namespace.
	ready := Check{ID: "object-store-ready", Status: CheckOK, Message: "Both RustFS stores have a Ready pod."}
	pods, perr := p.Workload.ListPodsAllNamespaces(ctx, "")
	switch {
	case perr != nil:
		ready.Status, ready.Message = CheckWarn, "Could not read the platform cluster's pods: "+perr.Error()
	default:
		var missing []string
		for _, tc := range []struct{ name, ns string }{{objectStoreTenant, route.Tenant}, {objectStoreInternal, route.Internal}} {
			if !rustfsReady(tc.ns, pods) {
				missing = append(missing, tc.name+" ("+tc.ns+")")
			}
		}
		if len(missing) > 0 {
			ready.Status, ready.Message = CheckWarn, "No Ready pod yet for "+strings.Join(missing, ", ")+"."
		}
	}
	out = append(out, ready)
	// Admin path: the internal store's root Secret is on the cluster and the run recorded that the admin frontend
	// answered the portal's signed check with the root key (client.CheckRustFS); the
	// admin sources overlap nothing tenants reach. The per-project backup buckets and users are created per project
	// by the portal later, over the same admin port.
	src := Check{ID: "object-store-admin-sources", Status: CheckOK, Message: "The store admin sources overlap no tenant, sandbox or public network."}
	if probs := in.ObjectStoreSourceProblems(p.Site); len(probs) > 0 {
		src.Status, src.Message = CheckFail, strings.Join(probs, "\n")
	}
	out = append(out, src)
	admin := Check{ID: "object-store-admin", Status: CheckOK, Message: "The internal store's admin API answered over the admin port; the portal reaches it with the store's root credential to create each project's backup bucket and limited user."}
	s, serr := p.Workload.GetSecretData(ctx, route.Internal, StoreRootSecretName(objectStoreInternal))
	switch {
	case serr != nil || len(s[storeAccessKeyKey]) == 0:
		admin.Status, admin.Message = CheckWarn, "The internal store's root-credential Secret is missing: "+errStoreRootSecret.Error()
	case !in.Status.StoreBootstrapDone:
		admin.Status, admin.Message = CheckWarn, "The admin frontend has not answered yet: the portal has not reached it with the root credential at "+in.Spec.ObjectStore.Host+"."
	}
	out = append(out, admin)
	// Free space: the pair fits each system node's boot store with the headroom kept free. Once the run has
	// recorded inventory the planned-fit rule no longer applies (growth is a separate calculation): the row is omitted.
	if p.CAPI != nil && in.Status.storeInventory().empty() {
		space := Check{ID: "object-store-space", Status: CheckOK, Message: "Every system node has room for both stores and their headroom."}
		defs, derr := p.CAPI.ListStorage(ctx)
		byNode, nerr := map[string][]pve.NodeStorage{}, error(nil)
		for _, u := range rollUnits(in.Spec.platformCluster()) {
			if u.Group == GroupSystem && u.Machines > 0 {
				rows, err := p.CAPI.NodeStorages(ctx, u.Node)
				if err != nil {
					nerr = err
				} else {
					byNode[u.Node] = rows
				}
			}
		}
		switch {
		case derr != nil:
			space.Status, space.Message = CheckWarn, "Could not read the site's storages: "+derr.Error()
		case nerr != nil:
			space.Status, space.Message = CheckWarn, "Could not read a system node's storage: "+nerr.Error()
		default:
			if msg := freeSpaceProblem(in, defs, byNode); msg != "" {
				space.Status, space.Message = CheckFail, msg
			}
		}
		out = append(out, space)
	}
	out = append(out, p.storeTLSCheckRows(ctx, b, in)...)
	return out
}

// registerObjectStore creates or adopts the rustfs provider of an installation whose settings enable object storage:
// the root credential of the tenant store goes to the provider row's encrypted secret (never to a message), and the
// row's id is recorded in status.providers.objectStorage. nil when the feature is off or the credential was not
// generated yet (the store stage generates it before the register stage).
func (x *acq) registerObjectStore(ctx context.Context, wl *kamajik8s.Client, ids *ProviderIDs) (string, error) {
	_ = wl
	s := x.in.Spec.ObjectStore
	if !s.enabled() || x.sec.StoreRoots == nil || x.sec.StoreRoots.Tenant == nil {
		return "", nil
	}
	in := x.renderInput()
	// The row trusts what the portal trusts: the operator's caCert, else in internal mode the CA a run recorded.
	trust := *s
	trust.CACert = x.in.storeTrustBundle()
	body := ObjectStoreProviderBody(x.bom, in, &trust, x.sec.StoreRoots.Tenant.AccessKey, x.sec.StoreRoots.Tenant.SecretKey)
	if p := x.in.Status.Providers; p != nil && p.ObjectStorage != "" {
		ids.ObjectStorage = p.ObjectStorage
	}
	id, err := x.r.Register(ctx, body)
	switch {
	case errors.Is(err, ErrObjectStoreUnavailable):
		// The portal's connection check of the row failed: the gateway, its TLS or its admin port does not answer
		// yet, or the admin keys were refused. The next look retries.
		return "", waiting(CodeComponentUnhealthy, "The object store provider could not be checked yet: %s", clip(err.Error()))
	case errors.Is(err, ErrProviderConflict):
		return "", permanent(CodeProviderConflict, "%s", clip(err.Error()))
	case err != nil:
		return "", err
	}
	ids.ObjectStorage = id
	return id, nil
}

// storeClaimsRefused is why the pair's two claims may not be created beside what the inventory shows, with the run's
// code; "" when they may. The run's claim step and the Check row object-store-claims both ask it. The volumes are the
// whole cluster's: Kamaji's etcd and every managed database have one on a platform that runs. In the way is only a claim
// of a store namespace, a volume of one (bound or released), or one of the class std without an owner, which a fresh
// claim could bind.
func storeClaimsRefused(inv *kamajik8s.VolumeInventory, route storeGatewayRoute, boot string) (code, why string) {
	if !storeClass(inv, boot) {
		return CodeComponentUnhealthy, fmt.Sprintf("The workload's std StorageClass does not match the boot storage %s (ext4, WaitForFirstConsumer, Delete, expansion): object storage needs it before the claims.", boot)
	}
	var held []string
	for _, c := range inv.Claims {
		held = append(held, "claim "+str(c, "metadata", "namespace")+"/"+str(c, "metadata", "name"))
	}
	for _, pv := range inv.PVs {
		name, ns := "volume "+str(pv, "metadata", "name"), str(pv, "spec", "claimRef", "namespace")
		switch {
		case ns == route.Tenant || ns == route.Internal:
			held = append(held, name+" of claim "+ns+"/"+str(pv, "spec", "claimRef", "name"))
		case ns == "" && str(pv, "spec", "storageClassName") == "std":
			held = append(held, name+" of the class std without an owner")
		}
	}
	if len(held) == 0 {
		return "", ""
	}
	return CodeObjectStorePreserved, fmt.Sprintf("%s. The workload already holds claims or volumes under the store namespaces, or that a store's claim could bind, without a claim journal: %s.",
		ErrObjectStorePreserved.Error(), strings.Join(held, ", "))
}

// storeClaimsCheck is the row object-store-claims: before the first enable, what storeClaimsStep would say of the
// volumes of the platform cluster. nil once a claim journal exists. Volumes that were not read are never ok: a failure
// on an installed platform. Before the first install finished it is a warning, because its Retry must go on on a
// cluster that does not answer or has no StorageClass yet, and the claim step waits for both.
func (p Preflight) storeClaimsCheck(ctx context.Context, in *Installation, route storeGatewayRoute) *Check {
	if in.Status.StoreClaims != nil {
		return nil
	}
	c := &Check{ID: "object-store-claims", Status: CheckOK, Message: "No claim or volume in the platform cluster is in the way of the two stores' own."}
	err := errors.New("its API could not be opened")
	var inv *kamajik8s.VolumeInventory
	if p.Workload != nil {
		inv, err = p.Workload.ReadVolumeInventory(ctx, [2]string{route.Tenant, route.Internal})
	}
	if err != nil {
		if c.Status = CheckFail; !in.Installed() {
			c.Status = CheckWarn
		}
		c.Message = "The platform cluster's volumes could not be read, so whether the stores can be created safely is not established: " + err.Error() + ". Check again once the platform cluster answers."
	} else if _, why := storeClaimsRefused(inv, route, in.Spec.Storage.Boot); why != "" {
		c.Status, c.Message = CheckFail, why
	}
	return c
}

// storeClaimsStep creates the pair's data claims on a fresh store install, once per run: the journal records each
// send before the POST and each reply after it; a second look finds both confirmed and returns. The namespaces are
// created first, then the std StorageClass is checked against the boot storage and the volume inventory is read: a
// claim or volume of the store namespaces that is there without a journal blocks the install (object_store_preserved).
func (x *acq) storeClaimsStep(ctx context.Context, wl *kamajik8s.Client) error {
	s := x.in.Spec.ObjectStore
	if !s.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	route, err := x.bom.storeGateway()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	if _, ok := s.storePairBytes(); !ok {
		return permanent(CodeComponentUnhealthy, "spec.objectStore needs both capacities on std for the stores.")
	}
	if x.in.Status.StoreClaims != nil && storeJournalComplete(x.in.Status.StoreClaims) {
		return nil
	}
	if x.in.Status.StoreClaims != nil {
		// A partial journal from an earlier run is never retried: the operator resolves it.
		return permanent(CodeObjectStorePreserved, "%s A store claim journal exists with an unconfirmed claim.", ErrObjectStorePreserved.Error())
	}
	// Before anything is created: once the claims exist the address cannot be changed any more.
	svcs, err := wl.ListServicesAllNamespaces(ctx)
	if err != nil {
		return classify(CodeWorkloadUnreachable, fmt.Errorf("could not read the platform cluster's Services to check that the store gateway's address %s is free: %w", s.GatewayIP, err))
	}
	if staying, leaving := x.in.storeGatewayHolders(svcs, route.Namespace); len(staying) > 0 {
		return permanent(CodePreflightFailed, "%s No store was created.", storeGatewayHeld(s.GatewayIP, staying))
	} else if len(leaving) > 0 {
		return waiting(CodeComponentUnhealthy, "Service %s still has the store gateway's address %s: the stores wait until this apply has moved it.", strings.Join(leaving, ", "), s.GatewayIP)
	}
	for _, ns := range []string{route.Tenant, route.Internal} {
		if err := wl.EnsureNamespace(ctx, ns, map[string]string{"app.kubernetes.io/managed-by": ManagedBy}, nil); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	inv, err := wl.ReadVolumeInventory(ctx, [2]string{route.Tenant, route.Internal})
	if err != nil {
		if kamajik8s.NotFound(err) { // proxmox-csi has not created the std StorageClass yet
			return waiting(CodeComponentUnhealthy, "The workload's std StorageClass does not exist yet: object storage waits for proxmox-csi.")
		}
		return classify(CodeWorkloadUnreachable, err)
	}
	if code, why := storeClaimsRefused(inv, route, x.in.Spec.Storage.Boot); why != "" {
		return permanent(code, "%s", why)
	}
	op, err := uuid.NewRandom()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "The store claim operation could not be made.")
	}
	tenant, internal, journal, err := storeClaimPlan(x.in, route, op.String())
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	journal.ClassUID = str(inv.Class, "metadata", "uid")
	if !storeClaimRunID.MatchString(journal.RunID) {
		return permanent(CodeComponentUnhealthy, "The run id is not of the form the claim journal records.")
	}
	if err := x.save(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.StoreClaims = journal }); err != nil {
		return err
	}
	for _, req := range []kamajik8s.StoreClaimRequest{tenant, internal} {
		role := func(in *Installation) *StoreClaimReceipt {
			if req.Component == objectStoreInternal {
				return &in.Status.StoreClaims.Internal
			}
			return &in.Status.StoreClaims.Tenant
		}
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := x.save(ctx, func(_ *Run, in *Installation, _ *Secrets) { role(in).Sent = true }); err != nil {
			return err
		}
		ack, err := wl.CreateStoreClaim(ctx, req)
		if err != nil {
			return permanent(CodeObjectStorePreserved, "%s The claim %s was sent and not confirmed: %s.", ErrObjectStorePreserved.Error(), req.Component, clip(err.Error()))
		}
		if err := x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) {
			r := role(in)
			r.UID, r.ResourceVersion = ack.UID, ack.ResourceVersion
		}); err != nil {
			return err
		}
	}
	return nil
}

// storeSecrets writes the object stores' root-credential Secrets on the workload cluster before their charts sync:
// generated once, sealed in Secrets (never in a message or an answer), and written as Kubernetes Secrets the charts
// read. The Secret names are the chart's secret.existingSecret (<component>-root). No shared backup user exists: each
// project has its own limited user on the internal store, created by the portal per project.
// storeMintRoots generates and seals the stores' root credentials once, before stage 9 renders its Applications, so
// the store charts carry their sums from the first render. No cluster call; storeSecrets writes them later.
func (x *acq) storeMintRoots(ctx context.Context) error {
	if !x.in.Spec.ObjectStore.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	roots, err := storeRoots(x.sec.StoreRoots)
	if err != nil {
		return permanent(CodeComponentUnhealthy, "The object stores' credentials could not be generated: no random bytes.")
	}
	x.hide(roots.Tenant.SecretKey)
	x.hide(roots.Internal.SecretKey)
	if sameStoreRoots(x.sec.StoreRoots, roots) {
		return nil
	}
	return x.save(ctx, func(_ *Run, _ *Installation, sec *Secrets) { sec.StoreRoots = roots })
}

// storeRootSum is a short sum of a root credential for a pod annotation: changes with the key, reveals nothing of it.
func storeRootSum(k *S3Key) string {
	if k == nil {
		return ""
	}
	h := sha256.Sum256([]byte("proxcloud-store-root\x00" + k.AccessKey + "\x00" + k.SecretKey))
	return hex.EncodeToString(h[:8])
}

func (x *acq) storeSecrets(ctx context.Context, wl *kamajik8s.Client) error {
	if !x.in.Spec.ObjectStore.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	route, err := x.bom.storeGateway()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	roots, err := storeRoots(x.sec.StoreRoots)
	if err != nil {
		return permanent(CodeComponentUnhealthy, "The object stores' credentials could not be generated: no random bytes.")
	}
	x.hide(roots.Tenant.SecretKey)
	x.hide(roots.Internal.SecretKey)
	if !sameStoreRoots(x.sec.StoreRoots, roots) {
		if err := x.save(ctx, func(_ *Run, _ *Installation, sec *Secrets) { sec.StoreRoots = roots }); err != nil {
			return err
		}
	} else if err := x.check(ctx); err != nil {
		return err
	}
	for _, ns := range []string{route.Tenant, route.Internal} {
		if err := wl.EnsureNamespace(ctx, ns, map[string]string{"app.kubernetes.io/managed-by": ManagedBy}, nil); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	in := x.renderInput()
	for _, s := range []map[string]any{
		storeRootSecret(x.bom, in, route.Tenant, objectStoreTenant, roots.Tenant),
		storeRootSecret(x.bom, in, route.Internal, objectStoreInternal, roots.Internal),
	} {
		if err := wl.ApplyCore(ctx, "secrets", s); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	return nil
}

// sameStoreRoots compares two root sets by value (StoreRoots holds pointers).
func sameStoreRoots(a, b *StoreRoots) bool {
	eq := func(x, y *S3Key) bool { return x == y || (x != nil && y != nil && *x == *y) }
	return a == b || (a != nil && b != nil && eq(a.Tenant, b.Tenant) && eq(a.Internal, b.Internal))
}

// storeFence writes the ingress-fence CiliumNetworkPolicies of both store namespaces (StoreFencePolicy): 9000 is
// admitted from the admin sources, the host and the gateway namespace on both, and namespaces labelled
// proxcloud.io/platform-role=dbaas on the internal store.
func (x *acq) storeFence(ctx context.Context, wl *kamajik8s.Client) error {
	if !x.in.Spec.ObjectStore.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	route, err := x.bom.storeGateway()
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	sources, err := storeAdminSources(x.in.Spec.ObjectStore, x.in.Spec.Seed.APISources)
	if err != nil {
		return permanent(CodeComponentUnhealthy, "%s", err.Error())
	}
	for _, ns := range []string{route.Tenant, route.Internal} {
		if err := wl.EnsureNamespace(ctx, ns, map[string]string{"app.kubernetes.io/managed-by": ManagedBy}, nil); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	for _, np := range []map[string]any{
		StoreFencePolicy(route.Tenant, objectStoreTenant, route.Namespace, sources),
		StoreFencePolicy(route.Internal, objectStoreInternal, route.Namespace, sources),
	} {
		if err := wl.ApplyCR(ctx, "cilium.io", "v2", "ciliumnetworkpolicies", np); err != nil {
			if kamajik8s.NotFound(err) { // Cilium's CRD has not landed yet
				return waiting(CodeComponentUnhealthy, "The CiliumNetworkPolicy CRD does not exist yet: the store ingress fence waits for Cilium.")
			}
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	// The earlier egress-only fence of the same namespaces is replaced by the ingress fence above.
	for _, ns := range []string{route.Tenant, route.Internal} {
		if err := wl.DeleteCR(ctx, "cilium.io", "v2", "ciliumnetworkpolicies", ns, "proxcloud-objectstore-egress"); err != nil && !kamajik8s.NotFound(err) {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	return nil
}

// checkInternalStoreAdmin proves the portal reaches the internal store's admin frontend with the store's root
// credential (client.CheckRustFS: a signed S3 ListBuckets over https://<host>:9444 with the gateway certificate, CA
// from spec.objectStore.caCert when not from a public CA, then an admin read on the same URL). The run no longer
// creates a shared backup bucket: every project's backup bucket "<InternalBucket>-<projectId>" and its limited user
// are created per project by the portal when the first database needs a backup, over this same admin port. The
// outcome is recorded in status.storeBootstrapDone. A failed call waits with the error body so Retry tries again.
func (x *acq) checkInternalStoreAdmin(ctx context.Context) error {
	s := x.in.Spec.ObjectStore
	if !s.enabled() || x.bom.Feature(FeatureObjectStore) == nil {
		return nil
	}
	if x.in.Status.StoreBootstrapDone {
		return nil
	}
	if x.sec.StoreRoots == nil || x.sec.StoreRoots.Internal == nil {
		return waiting(CodeComponentUnhealthy, "The internal store's root credentials are not generated yet; the admin frontend check waits.")
	}
	if err := x.check(ctx); err != nil {
		return err
	}
	root := x.sec.StoreRoots.Internal
	x.hide(root.SecretKey)
	adminURL := fmt.Sprintf("https://%s:%d", s.Host, storeAdminInternalPort)
	cfg := client.ObjectStoreConfig{
		S3Endpoint: adminURL, AdminURL: adminURL, Region: storeRegion,
		AdminAccessKey: root.AccessKey, AdminSecretKey: root.SecretKey, CABundle: x.in.storeTrustBundle(),
	}
	check := x.r.CheckAdmin
	if check == nil {
		check = client.CheckRustFS
	}
	if err := check(ctx, cfg); err != nil {
		return waiting(CodeComponentUnhealthy, "The internal store's admin frontend is not reachable with the root credential: %s", clip(err.Error()))
	}
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.StoreBootstrapDone = true })
}
