package dbaas

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
)

// DatabaseSyncProvider lists a project's databases → DATABASE_CLUSTER cloud resources. It
// satisfies providers.Provider + ProjectScoped implicitly (no import — keeps the dependency
// arrow pointing dbaas→cloud only). One Application = one cached resource; the LB Service
// enriches it with the tenant-side endpoint.
type DatabaseSyncProvider struct {
	svc       *Service
	region    string
	projectID string
	unread    map[string]bool // databases whose writer Service the last List could not read
}

// SyncProvider builds the read-sync provider for one project (syncjob leg).
func (s *Service) SyncProvider(region, projectID string) *DatabaseSyncProvider {
	return &DatabaseSyncProvider{svc: s, region: region, projectID: projectID}
}

func (p *DatabaseSyncProvider) Type() string      { return cloud.TypeDatabaseCluster }
func (p *DatabaseSyncProvider) ProjectID() string { return p.projectID }

// VanishGrace: the cluster is listed before the rows are read, so a database created in between has its row and is
// not in the list. Such a row is not archived while it is younger than the grace, and a row archived less than the
// grace ago is not written again for being still listed. The figure is pve's providers'.
func (p *DatabaseSyncProvider) VanishGrace() time.Duration { return 2 * time.Minute }

// KeepUnread keeps the row of a database whose writer Service the list could not read: the database is there, what it
// answers now is not known, so the row stays as it is.
func (p *DatabaseSyncProvider) KeepUnread(cached *cloud.CloudResource) (keep, changed bool) {
	return p.unread[cached.ExternalID], false
}

func (p *DatabaseSyncProvider) List(ctx context.Context) ([]cloud.CloudResource, error) {
	s := p.svc
	p.unread = map[string]bool{}
	// Ownership marker in the selector: anything unlabelled on the DB cluster never enters the
	// cache, so it never surfaces in the UI or billing.
	apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace,
		LabelProject+"="+p.projectID+","+LabelService+"="+s.serviceID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil {
		return nil, err
	}
	ns := NamespaceFor(p.projectID)
	var pods []map[string]any              // the namespace's, read when the first database is not ready
	var clusters map[string]map[string]any // by name, read when the first database is on CloudNativePG
	var mariadbs map[string]map[string]any // the same for mariadb-operator
	out := make([]cloud.CloudResource, 0, len(apps))
	for _, app := range apps {
		id := digStr(app, "metadata", "name")
		if id == "" {
			continue
		}
		// A terminating Application (delete issued, resources-finalizer still cascading) must
		// not re-enter the cache — the row was archived at delete time, and resurrecting it
		// would flash the database back into the UI and billing until the cascade finishes.
		if dig(app, "metadata", "deletionTimestamp") != nil {
			continue
		}
		// Best-effort enrichment: a half-provisioned database still syncs (endpoint stays "").
		engine := digStr(app, "spec", "source", "helm", "valuesObject", "engine")
		// A failed read of one database's writer Service leaves that database out (its row is kept, KeepUnread): the
		// others are still refreshed, and an endpoint of "" is not written over the one the row has.
		host, err := s.lbHost(ctx, ns, LBServiceNameFor(engine, id))
		if err != nil {
			p.unread[id] = true
			continue
		}
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		readerHost := ""
		if EffectiveReadEndpoint(engine, values["instances"], dig(values, "network", "readEndpoint")) {
			readerHost = s.readHost(ctx, ns, id, engine, host)
		}
		data := databaseData(app, &databaseSource{
			svc: s, projectID: p.projectID, dbID: id, live: true, host: host, readHost: readerHost,
		})
		// A database that is not ready says why when the reason is one nobody can see from outside: a pod of it that
		// the scheduler cannot place (no database node has the CPU or memory left). Without it the row read
		// PROGRESSING for as long as the room was missing.
		if d, _ := data["database"].(map[string]any); d["status"] != "READY" {
			if pods == nil {
				pods, _ = s.api.ListPods(ctx, ns, "") // best effort, once per project
				pods = append([]map[string]any{}, pods...)
			}
			if msg := unschedulable(pods, PodNamePrefixFor(engine, id)); msg != "" {
				d["status_message"] = msg
			}
		}
		// From the live Cluster: how long a planned restart waits for open connections (a platform upgrade sets it without
		// a new chart; absent, the console says 180), and how many instances are ready beside `replicas`, the ones asked
		// for. Best effort, once per project: absent means not known.
		if engine == EnginePostgreSQL || engine == EngineFerretDB {
			if clusters == nil {
				clusters = s.crsByName(ctx, "postgresql.cnpg.io", "v1", "clusters", ns)
			}
			if c := clusters[cnpgClusterName(engine, id)]; c != nil {
				d := data["database"].(map[string]any)
				if v := dig(c, "spec", "smartShutdownTimeout"); v != nil {
					d["shutdown_wait_seconds"] = v
				}
				ready, _ := dig(c, "status", "readyInstances").(float64) // left out while it is 0
				d["replicas_ready"] = ready
				if diskFull(c) {
					// Said alone: an instance that does not follow cannot be rebuilt before the primary is back.
					d["disk_full"], d["status_message"] = true, diskFullMessage
				} else if mayNotFollow(c) {
					if pods == nil {
						pods, _ = s.api.ListPods(ctx, ns, "")
						pods = append([]map[string]any{}, pods...)
					}
					if stuck := s.notFollowing(ctx, ns, c, pods, time.Now()); len(stuck) > 0 {
						d["stuck_instances"] = stuck
					}
				}
			}
		}
		if engine == EngineMariaDB {
			d := data["database"].(map[string]any)
			if dig(values, "backup", "enabled") == true {
				d["last_backup"] = s.syncedMariaDBBackup(ctx, p.projectID, id, wiredStore(app), time.Now())
			}
			if mariadbs == nil {
				mariadbs = s.crsByName(ctx, "k8s.mariadb.com", "v1alpha1", "mariadbs", ns)
			}
			if m := mariadbs[id]; m != nil {
				ready, _ := dig(m, "status", "replicas").(float64) // the operator writes the ready ones there, and leaves 0 out
				d["replicas_ready"] = ready
				if d["status"] != "READY" && d["status_message"] == nil {
					// The operator only waits for a file that is lost, so that comes before its own words.
					if msg := s.lostRestoreFile(ctx, p.projectID, m, values, time.Now()); msg != "" {
						d["status_message"] = msg
					} else if msg := readyMessage(m); msg != "" {
						d["status_message"] = "The database operator says: " + msg
					}
				}
			}
		}
		out = append(out, cloud.CloudResource{
			Type:       cloud.TypeDatabaseCluster,
			ExternalID: id,
			Region:     p.region,
			ProjectID:  p.projectID,
			Data:       data,
		})
	}
	return out, nil
}

// crsByName lists the custom resources of one kind in a namespace by name, best effort: none when they cannot be read.
func (s *Service) crsByName(ctx context.Context, group, version, plural, ns string) map[string]map[string]any {
	out := map[string]map[string]any{}
	list, _ := s.api.ListCRs(ctx, group, version, plural, ns, "")
	for _, c := range list {
		out[digStr(c, "metadata", "name")] = c
	}
	return out
}

// readyMessage is the sentence of an object's Ready condition while it is not true, "" otherwise.
func readyMessage(obj map[string]any) string {
	conds, _ := dig(obj, "status", "conditions").([]any)
	for _, c := range conds {
		if c, _ := c.(map[string]any); digStr(c, "type") == "Ready" && digStr(c, "status") != "True" {
			msg := strings.TrimSpace(digStr(c, "message"))
			if len(msg) > 300 {
				msg = strings.ToValidUTF8(msg[:300], "")
			}
			return msg
		}
	}
	return ""
}

// unschedulable is the scheduler's word on the first pod named prefix-… that it cannot place ("" when every pod of
// the database has a node): "0/4 nodes are available: 1 Insufficient cpu, …", without the preemption part.
// ponytail: the text is the scheduler's, node counts included, and nothing checks the room before a create; a
// capacity check at create (as the Kubernetes provider has) is the upgrade path.
//
// Whether the group of the database nodes grows for this pod, or has no more room on the one Proxmox node the instance
// needs, is in the pod's events and on the seed. The provider's token may read neither (deploy/dbaas-cluster/rbac.yaml),
// so the text holds in both cases.
func unschedulable(pods []map[string]any, prefix string) string {
	names, found := []string{}, map[string]string{}
	for _, pod := range pods {
		name := digStr(pod, "metadata", "name")
		if !strings.HasPrefix(name, prefix+"-") || digStr(pod, "status", "phase") != "Pending" {
			continue
		}
		conds, _ := dig(pod, "status", "conditions").([]any)
		for _, c := range conds {
			if c, _ := c.(map[string]any); digStr(c, "type") == "PodScheduled" && digStr(c, "status") == "False" && digStr(c, "reason") == "Unschedulable" {
				msg, _, _ := strings.Cut(digStr(c, "message"), " preemption:")
				if len(msg) > 300 {
					msg = msg[:300]
				}
				names, found[name] = append(names, name), msg
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	return "Waiting for room on the database nodes: pod " + names[0] + " cannot be scheduled (" + strings.TrimSpace(found[names[0]]) + "). " +
		"It starts by itself once a node it can run on has room. If this location adds nodes by itself, one may be on its way, which takes some minutes. " +
		"If it keeps waiting, a smaller size or deleting a database that is not needed can make room; if that does not help, ask your operator."
}

// databaseSource binds a fresh projection to its caller's provider and project,
// never to a cached row. Only a live list has API-server identity and LB reads.
type databaseSource struct {
	svc             *Service
	projectID, dbID string
	live            bool
	host, readHost  string
}

func databaseDataWithHost(app map[string]any, host, readHost string) map[string]any {
	return databaseData(app, &databaseSource{host: host, readHost: readHost})
}

// databaseData maps an Application to the cached `data` payload. Without a
// provider context an annotation alone can never establish a managed policy.
func databaseData(app map[string]any, source *databaseSource) map[string]any {
	if source == nil {
		source = &databaseSource{}
	}
	host, readHost := source.host, source.readHost
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)

	status := "PENDING"
	if h := digStr(app, "status", "health", "status"); h != "" {
		// Argo health: Healthy / Progressing / Degraded / Suspended / Missing / Unknown. The LB
		// Service's built-in health keeps the Application Progressing until the LB ingress IP is
		// assigned, so READY implies the endpoint exists.
		status = map[string]string{
			"Healthy":     "READY",
			"Progressing": "PROGRESSING",
			"Degraded":    "DEGRADED",
			"Suspended":   "SUSPENDED",
			"Missing":     "PROGRESSING",
			"Unknown":     "UNKNOWN",
		}[h]
		if status == "" {
			status = "UNKNOWN"
		}
	}

	// Health ALONE is not readiness. ArgoCD computes health over the resources it can actually
	// see, and it has no health check for most operator CRs — so an engine CR the API server
	// REJECTED (never applied, app left OutOfSync: e.g. an ObjectStore whose CRD is not
	// installed) leaves every remaining resource healthy, and the app reads Healthy. OutOfSync
	// is the honest signal there: ArgoCD could not put the desired state on the cluster. A
	// database whose spec never landed is not ready — PROGRESSING rather than DEGRADED, since
	// ArgoCD retries and most OutOfSync moments are a sync still in flight.
	if status == "READY" && digStr(app, "status", "sync", "status") == "OutOfSync" {
		status = "PROGRESSING"
	}

	engine := digStr(values, "engine")
	reader := EffectiveReadEndpoint(engine, values["instances"], dig(values, "network", "readEndpoint"))
	if !reader {
		readHost = "" // never advertise a stray host for an impossible/disabled reader
	}
	d := map[string]any{
		"id":            digStr(app, "metadata", "name"),
		"name":          digStr(app, "metadata", "annotations", AnnotationDisplayName),
		"engine":        engine,
		"version":       digStr(values, "engineVersion"),
		"chart_version": digStr(app, "spec", "source", "targetRevision"),
		"status":        status,
		"sync_status":   digStr(app, "status", "sync", "status"),
		"created_at":    digStr(app, "metadata", "creationTimestamp"),
		// endpoint is what the customer connects to (their domain > the LB address);
		// endpoint_ip keeps the raw address, which is what a BYO domain's A record must target.
		// Both are "" until the LB ingress IP is assigned — billing keys on endpoint being non-empty.
		"endpoint":    PublicHost(digStr(values, "opensearch", "customDomain"), host),
		"endpoint_ip": host,
		// Reader flags describe structurally valid configured policy, not observed LB
		// readiness. PostgreSQL's valid reader configuration requires a second LB;
		// mysql/mariadb reuse the writer proxy on another port.
		"parameters":    paramValues(values, engine),
		"read_endpoint": reader,
		// The address customers point readers at. Read from the live Service rather than
		// derived client-side: postgresql's is a different LB with its own address, while mysql
		// and mariadb reuse this one on another port.
		"read_endpoint_host": readHost,
		"read_endpoint_lb":   reader && ReadEndpointCostsLB(engine),
		// Customer-managed access, echoed from the values so the UI can list it without a
		// second read. Names only — passwords live in per-user Secrets on the DB cluster.
		"databases": accessNames(values, "databases"),
		"users":     accessNames(values, "users"),
		// opensearch-only surfaces; empty slices elsewhere, which stay bson-stable.
		"os_roles":       osList(values, "roles"),
		"index_policies": osList(values, "indexPolicies"),
		"port":           Port(engine),
	}
	for key, path := range map[string][]string{
		"replicas":    {"instances"},
		"cpu":         {"resources", "cpu"},
		"memory_gib":  {"resources", "memoryGi"},
		"storage_gib": {"storage", "sizeGi"},
	} {
		switch n := dig(values, path...).(type) {
		case float64:
			d[key] = n
		case int:
			d[key] = n
		}
	}
	if source.svc != nil {
		if notice := postgresNotice(app, source.svc.cfg.ChartVersion); notice != "" {
			d["notice"] = notice
		}
	}
	// A restored MariaDB is its source as of one backup, which MariaDBRestorePoint named. Before that only a time was
	// written, the one the customer asked for: which backup it led to is not known.
	if source := digStr(values, "restore", "sourceId"); engine == EngineMariaDB && source != "" {
		from := map[string]any{"id": source}
		if at, ok := mariaDBFileTime(digStr(values, "restore", "backupName")); ok {
			from["backup_at"] = at.Format(time.RFC3339)
		}
		d["restored_from"] = from
	}
	if sc := digStr(values, "storage", "storageClassName"); sc != "" {
		d["storage_class"] = sc
	}
	// Autoscale opt-in: 1/0 as a JSON number — the billing surcharge attribute keys on it.
	if enabled, _ := dig(values, "autoscale", "enabled").(bool); enabled {
		d["autoscale_enabled"] = 1
		auto, _ := values["autoscale"].(map[string]any)
		d["autoscale_max_cpu"] = intAt(auto, "maxCpu")
		d["autoscale_max_memory_gib"] = intAt(auto, "maxMemoryGi")
		d["autoscale_max_storage_gib"] = intAt(auto, "maxStorageGi")
	} else {
		d["autoscale_enabled"] = 0
	}
	if cidrs, ok := dig(values, "network", "allowedCidrs").([]any); ok && len(cidrs) > 0 {
		d["allowed_cidrs"] = cidrs
	}
	if block := source.backupData(app, values); block != nil {
		d["backup"] = block
	}
	return map[string]any{"database": d}
}

func (src *databaseSource) backupData(app, values map[string]any) map[string]any {
	b, hasBlock := values["backup"].(map[string]any)
	annotations, _ := dig(app, "metadata", "annotations").(map[string]any)
	_, marked := annotations[backupPolicyAnnotation] // even a null or unknown marker is not legacy
	if !marked && !hasBlock && !Capabilities[digStr(values, "engine")]["BACKUP"] {
		return nil // an engine without backups has no policy to lose, also beside a platform store
	}
	if !marked && (src.svc == nil || !src.svc.cfg.Backup.PlatformManaged) {
		if !hasBlock {
			return nil
		}
		block := map[string]any{"enabled": b["enabled"] == true}
		if sched := digStr(b, "schedule"); sched != "" {
			block["schedule"] = sched
		}
		if days := intAt(b, "retentionDays"); days > 0 {
			block["retentionDays"] = days
		}
		return block
	}

	// Both the restore picker and the create handler check enabled. Preserve
	// a valid window for display, but never offer an ambiguous restore source.
	block := map[string]any{"policy": backupUnavailable, "enabled": false}
	if days, err := PlatformRetentionDays(b["retentionDays"]); err == nil {
		block["retentionDays"] = days
	}
	s := src.svc
	if s == nil || s.cfg.BackupPolicy() != platformBackupPolicy || !managedBy(app) ||
		dig(app, "metadata", "deletionTimestamp") != nil || digStr(app, "metadata", "name") != src.dbID ||
		digStr(app, "metadata", "namespace") != s.cfg.ArgoNamespace || s.serviceID == "" ||
		digStr(app, "metadata", "labels", LabelService) != s.serviceID {
		return block
	}
	if src.live {
		uid, rv := digStr(app, "metadata", "uid"), digStr(app, "metadata", "resourceVersion")
		if strings.TrimSpace(uid) == "" || strings.TrimSpace(rv) == "" || rv == "0" {
			return block
		}
	}
	if s.platformBackupOff(app, src.projectID, src.dbID) {
		block["policy"] = platformBackupPolicy // available, and off until the owner turns it on
		return block
	}
	if _, err := s.platformBackupBlock(app, src.projectID, src.dbID); err != nil {
		return block
	}
	if raw, present := b["schedule"]; present {
		schedule, ok := raw.(string)
		if !ok || ValidatePlatformSchedule(schedule) != nil {
			return block
		}
		if schedule != "" {
			block["schedule"] = schedule
		}
	}
	block["policy"], block["enabled"] = platformBackupPolicy, true
	return block
}

// accessNames flattens a values access list (databases/users) to the display shape the client
// renders: [{name, owner|databases|roles}]. Values are already bson-round-trip-stable strings.
func accessNames(values map[string]any, key string) []any {
	list, _ := dig(values, key).([]any)
	out := make([]any, 0, len(list))
	for _, raw := range list {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := digStr(item, "name")
		entry := map[string]any{"name": name}
		// OpenSearch has no username field on its user CR — the CR name IS the login, and it
		// stays prefixed so two databases in one namespace cannot collide. Echo the effective
		// login so the UI shows what to type (see templates/opensearch/users.yaml).
		if key == "users" && digStr(values, "engine") == EngineOpenSearch {
			// K8sName: the CR name is the login, and object names map '_' to '-'.
			entry["login"] = digStr(values, "proxcloud", "resourceId") + "-u-" + K8sName(name)
		}
		for _, f := range []string{"owner"} {
			if v := digStr(item, f); v != "" {
				entry[f] = v
			}
		}
		for _, f := range []string{"databases", "roles"} {
			if v, _ := item[f].([]any); len(v) > 0 {
				entry[f] = v
			}
		}
		out = append(out, entry)
	}
	return out
}

// osList echoes an opensearch sub-list (custom roles, retention policies) from the values so the
// client can render what is deployed without a second read. Plain strings/numbers only.
func osList(values map[string]any, key string) []any {
	block, _ := dig(values, "opensearch").(map[string]any)
	list, _ := dig(block, key).([]any)
	out := make([]any, 0, len(list))
	for _, raw := range list {
		if item, ok := raw.(map[string]any); ok {
			out = append(out, item)
		}
	}
	return out
}

// paramValues echoes a database's applied runtime settings from the values document, so the
// configuration form shows what is deployed rather than what someone last typed.
func paramValues(values map[string]any, engine string) map[string]any {
	block := ParamBlockFor(engine)
	if block == "" {
		return map[string]any{}
	}
	cur, _ := dig(values, block, "parameters").(map[string]any)
	out := make(map[string]any, len(cur))
	for k, v := range cur {
		out[k] = v
	}
	return out
}

// readHost resolves the address of a database's read-only endpoint, or "" when it has none.
// postgresql serves reads from a SECOND LoadBalancer Service with its own address; mysql and
// mariadb serve them on another port of the writer's, so the host is the same and only the port
// differs.
func (s *Service) readHost(ctx context.Context, ns, dbID, engine, writeHost string) string {
	if writeHost == "" {
		return ""
	}
	if !ReadEndpointCostsLB(engine) {
		return writeHost
	}
	vip, err := s.lbHost(ctx, ns, dbID+"-ro-lb")
	if err != nil {
		return ""
	}
	return vip
}
