package mcp

// clientTools is the toolset for clients-realm principals (a portal sign-in or a client personal
// access token). Every row maps to an existing /api/v1 endpoint; dispatch re-enters the router with
// the caller's own credential, so project/org policy, suspension and quota apply unchanged.
//
// Note: some rows embed a constant query string (e.g. ?type=SERVER) directly
// in the path. dispatch only appends "?"+encoded when the tool declares query
// params, so this is safe as long as such rows declare NO query params.
var clientTools = concatTools(clientCoreTools, clientComputeTools, clientManagedTools, clientSandboxTools, clientFunctionTools)

func concatTools(sets ...[]toolDef) []toolDef {
	out := []toolDef{}
	for _, s := range sets {
		out = append(out, s...)
	}
	return out
}

// projectID is the path param every project-scoped client tool takes.
var projectID = param{name: "id", typ: "string", desc: "Project id.", required: true, in: "path"}

// resourceID is the cloud resource a per-resource action targets.
func resourceID(desc string) param {
	return param{name: "resourceId", typ: "string", desc: desc, required: true, in: "path"}
}

// listOf is a cached-resource list of one type.
func listOf(name, desc, typ string) toolDef {
	return toolDef{name: name, desc: desc, method: "POST", path: "/api/v1/project/{id}/resource?type=" + typ, params: []param{projectID}}
}

// action is a per-resource cloud action with its action string fixed by the tool.
func action(name, desc, act, resDesc string, extra ...param) toolDef {
	ps := append([]param{projectID, resourceID(resDesc), {name: "action", in: "body", fixed: act}}, extra...)
	return toolDef{name: name, desc: desc, method: "POST", path: "/api/v1/project/{id}/cloud/{resourceId}/action", params: ps}
}

// deleteOf deletes one cloud resource of one type: the route refuses (409) an id of another type, so a wrong id
// cannot destroy something else.
func deleteOf(name, desc, typ, resDesc string, extra ...param) toolDef {
	ps := append([]param{projectID, resourceID(resDesc), {name: "type", in: "query", fixed: typ}}, extra...)
	return toolDef{name: name, desc: desc, method: "DELETE", path: "/api/v1/project/{id}/cloud/{resourceId}", params: ps}
}

// destructive marks a tool whose name does not say it destroys (a restore, a replace).
func destructive(d toolDef) toolDef {
	d.destructive = true
	return d
}

// dataParam is the action/create payload.
func dataParam(desc string, required bool) param {
	return param{name: "data", typ: "object", desc: desc, required: required, in: "body"}
}

// inviteProjectID is the project of an invitation, under the name invite_user_to_project has for it.
var inviteProjectID = param{name: "projectId", typ: "string", desc: "Project id.", required: true, in: "path"}

// serviceIDParam picks the provider a create goes to. Without it the API picks the project's
// Proxmox provider, which cannot create clusters or databases.
func serviceIDParam(kind string) param {
	return param{name: "serviceId", typ: "string", desc: "Id of the project's " + kind + " service (from list_project_services).", required: true, in: "query"}
}

var clientCoreTools = []toolDef{
	{
		name:   "list_projects",
		desc:   "List the projects the authenticated user belongs to.",
		method: "GET",
		path:   "/api/v1/project",
	},
	{
		name:   "get_current_user",
		desc:   "Get the authenticated user's account details (name, email).",
		method: "GET",
		path:   "/api/v1/account/details",
	},
	{
		name:   "get_project",
		desc:   "Get one project by its id (the user must be a member).",
		method: "GET",
		path:   "/api/v1/project/{id}",
		params: []param{projectID},
	},
	{
		name:   "list_project_services",
		desc:   "List the project's cloud services (one per provider: compute, object storage, Kubernetes, databases, DNS, shares, sandboxes) with their id, kind and the catalog the create forms use: sandboxTemplates and sandboxLimits on a sandbox service, the engines on a database service (with databasePlacementNote where several instances can share one physical node, databaseMaxNewReplicas where a new database can have fewer instances than its engine offers, and databaseAutoscaleRefusal where autoscale cannot be turned on), the versions on a Kubernetes service (kubernetesVersions) with, only when the provider sets them, the image variants per version (kubernetesImageVariants) and the flavors a node group may use (kubernetesFlavorIds; without that list, any id of list_flavors), and kubernetesBlockVolumes: whether a new cluster there gets StorageClasses for block volumes (available), whether an existing one without them may get them with enable_kubernetes_block_volumes (existing), and what a claim does when not; and kubernetesHA: whether a cluster there may have three control plane replicas (available), with a message when not or when the portal cannot tell what they protect from. A service id is the serviceId of create_kubernetes_cluster and create_database.",
		method: "GET",
		path:   "/api/v1/project/{id}/service",
		params: []param{projectID},
	},
	{
		name:   "get_cloud_resource",
		desc:   "Get one cloud resource (server, volume, network, ...) by its resource id. A server, a bucket, a Kubernetes cluster and a managed database are refreshed from their provider on read, best effort (a cluster or database that is gone from its provider answers 404, once its row is two minutes old); every other type answers the cached row.",
		method: "GET",
		path:   "/api/v1/project/{id}/cloud/{resourceId}",
		params: []param{projectID, resourceID("Cloud resource id (the id field from a list_* result).")},
	},
	{
		name:   "get_project_billing",
		desc:   "Get the project's billing-profile summary including its financials (balance, accountCredit, promotionalCredit, currentMonthUsage). A figure that could not be read is left out: a missing field is unknown, not zero.",
		method: "GET",
		path:   "/api/v1/project/{id}/billing",
		params: []param{projectID},
	},
	{
		name:   "get_project_cost",
		desc:   "Get the project's cost overview: current/last month costs, cost by resource type, top cost generators, balance and credits, plus an estimated month-end cost (forecastedMonthEndCosts; forecastApproximate says when part of it is held at its current cost). payableAmount is what is left to pay with tax on issued bills, in payableCurrency; dueAmount is the unpaid net of issued and open bills, before tax, in currency like every other amount. A field is left out when the caller lacks billing_profile:read or it could not be read (payableAmount also when no exchange rate from currency to payableCurrency is available): a missing field is unknown, not zero. A negative balance does not by itself refuse a create: the operator's suspension policy does, by suspending the billing profile.",
		method: "GET",
		path:   "/api/v1/project/{id}/cost-info",
		params: []param{projectID},
	},
	{
		name:   "list_billing_profiles",
		desc:   "List the billing profiles the user can access (source of billingProfileId for bill queries).",
		method: "GET",
		path:   "/api/v1/billing-profile",
	},
	{
		name:   "list_bills",
		desc:   "List the bills of a billing profile.",
		method: "GET",
		path:   "/api/v1/bill/{billingProfileId}",
		params: []param{
			{name: "billingProfileId", typ: "string", desc: "Billing profile id.", required: true, in: "path"},
		},
	},
	{
		name:   "list_organizations",
		desc:   "List the organizations the authenticated user belongs to.",
		method: "GET",
		path:   "/api/v1/organizations",
	},
	{
		name:   "list_org_members",
		desc:   "List the members of an organization (name, email, role).",
		method: "GET",
		path:   "/api/v1/organizations/{id}/members",
		params: []param{
			{name: "id", typ: "string", desc: "Organization id.", required: true, in: "path"},
		},
	},
	{
		name:   "invite_user_to_project",
		desc:   "Invite a user by email to join a project (sends an invite mail, 24h token).",
		method: "POST",
		path:   "/api/v1/project-invites/invite",
		params: []param{
			{name: "email", typ: "string", desc: "Email address to invite.", required: true, in: "body"},
			{name: "projectId", typ: "string", desc: "Project id to invite the user into.", required: true, in: "body"},
		},
	},
	{
		name:   "list_project_invites",
		desc:   "List a project's pending invitations (id, email, expiresAt, inviteUrl). A project admin sees every one, another member the ones they sent. An id is what delete_project_invite takes.",
		method: "GET",
		path:   "/api/v1/project-invites/project/{projectId}",
		params: []param{inviteProjectID},
	},
	{
		name:   "delete_project_invite",
		desc:   "Withdraw a pending project invitation: its link stops working. Someone who has accepted already stays a member of the project.",
		method: "DELETE",
		path:   "/api/v1/project-invites/project/{projectId}/{inviteId}",
		params: []param{
			inviteProjectID,
			{name: "inviteId", typ: "string", desc: "Invitation id (from list_project_invites or invite_user_to_project).", required: true, in: "path"},
		},
	},
}

// Lists read the platform's resource cache (kept current by the sync and by every write).
var clientComputeTools = []toolDef{
	listOf("list_servers", "List the project's servers (virtual machines).", "SERVER"),
	listOf("list_volumes", "List the project's block-storage volumes.", "VOLUME"),
	listOf("list_networks", "List the project's networks. A network's id goes in networkIds of create_server.", "NETWORK"),
	listOf("list_floating_ips", "List the project's floating IPs.", "FLOATING_IP"),
	listOf("list_security_groups", "List the project's security groups.", "SECURITY_GROUP"),
	listOf("list_images", "List the project's own images (server templates saved in the project). The public catalog is list_public_images.", "IMAGE"),
	listOf("list_load_balancers", "List the project's load balancers.", "LOAD_BALANCER"),
	{
		name:   "list_flavors",
		desc:   "List the compute flavors (hardware sizes) available to the project. A flavor's id is the flavorId of create_server.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud/action",
		params: []param{projectID, {name: "action", in: "body", fixed: "LIST_FLAVORS"}},
	},
	{
		name:   "list_public_images",
		desc:   "List the public image catalog (operating-system templates). An image's id is the imageId of create_server.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud/action",
		params: []param{projectID, {name: "action", in: "body", fixed: "PUBLIC_IMAGES"}},
	},
	{
		name:   "create_server",
		desc:   "Create a server (virtual machine). Billed from creation; the project's quota and GPU quota apply. On Proxmox it answers before the server exists, with its row in BUILD: poll get_cloud_resource with the row's id until data.server.status leaves BUILD, for ACTIVE, or ERROR with the reason in data.server.fault.message (then delete the row and create again). A tool that acts on a server answers HTTP 409 \"The server is still being created. Try again in a moment\" while the server is still being built: the server is not missing, so wait about 10 seconds and call the tool again.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud",
		params: []param{
			projectID,
			{name: "type", in: "body", fixed: "SERVER"},
			dataParam("Server spec: {\"name\": string (required), \"flavorId\": string (required, from list_flavors), \"imageId\": string (required, from list_public_images, or a project image's external id), \"networkIds\": [string] (required, the first is used: a network id from list_networks), \"keyName\": string (an SSH keypair name), \"securityGroupNames\": [string], \"gpuSameSocket\": boolean (GPU flavors: refuse with 409 unless all GPUs are known to share one CPU socket), \"rootVolume\": {\"sizeGiB\": integer, \"type\": string}, \"userData\": string (cloud-init), \"adminUser\": string and \"adminPass\": string (set together; adminUser \"root\" opens root password SSH to that password and is exposed to brute force, prefer a normal user or a key)}.", true),
		},
	},
	{
		name:   "server_action",
		desc:   "Run a power action on a server. action: one of REBOOT (soft), HARDREBOOT, START, STOP. On Proxmox the call answers once Proxmox accepts the task (within a second), not when the power change is over: a soft STOP lets the guest shut down for up to 60 seconds and a soft REBOOT waits for the guest to react, both in the background. A change Proxmox refuses at once (the server is not running, its host is down, the server is busy) still answers 409 at the call. A task that fails later is shown on the server: read get_cloud_resource (data.server.status, and data.server.fault.message once the task failed); the server's row then follows at the next state sample (about a minute). Backups, snapshots, restores and protection have their own tools.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud/{resourceId}/action",
		params: []param{
			projectID,
			resourceID("Server resource id (from list_servers)."),
			// Only the power actions: the same route also takes DELETE_BACKUP, ROLLBACK_SNAPSHOT and the like, which
			// have their own tools with destructiveHint, and this tool is annotated non-destructive.
			{name: "action", typ: "string", desc: "One of REBOOT, HARDREBOOT, START, STOP.", required: true, in: "body", enum: []string{"REBOOT", "HARDREBOOT", "START", "STOP"}},
		},
	},
	deleteOf("delete_server", "Delete a server. Irreversible: the server, its boot disk, its snapshots and its backups are destroyed. Its data volumes are kept unless deleteVolumes is true: each stays in the project as a detached volume (find it with list_volumes), still billed, until it is deleted itself. A load balancer's own VM is refused (409), and so is an id that is not a server.", "SERVER",
		"Server resource id (from list_servers).",
		param{name: "deleteVolumes", typ: "boolean", desc: "true also destroys the server's data volumes. Irreversible. Default false: they are kept.", in: "query"}),
	{
		name:   "create_volume",
		desc:   "Create a volume (data disk). With data.serverId it is created on that server; without it, a standalone detached volume is created, which a server can attach later. Returns the created volume (its resource id, externalId, and data.volume with name, size, status).",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud",
		params: []param{
			projectID,
			{name: "type", in: "body", fixed: "VOLUME"},
			dataParam("Volume spec: {\"sizeGiB\": integer (required, at least 1), \"name\": string (optional, at most 64 characters; a name is derived when omitted), \"serverId\": string (server resource id; omit for a standalone volume), \"availabilityZone\": string (node of a standalone volume, optional), \"type\": string (storage-profile slug, optional)}.", true),
		},
	},
	deleteOf("delete_volume", "Delete a volume. Irreversible: the data on it is destroyed. A volume still attached to a server is refused (409); detach it first (detach_volume). An id that is not a volume is refused (409).", "VOLUME",
		"Volume resource id (from list_volumes)."),
	// Destructive: the server loses the disk at once (attach_volume gives it back).
	destructive(action("detach_volume", "Detach a volume from its server, so that delete_volume can delete it. The server loses the disk at once; the data stays on the volume, which is kept and still billed (status available in list_volumes). A boot disk is refused (409). attach_volume attaches it again.", "DETACH",
		"Volume resource id (from list_volumes).")),
	action("attach_volume", "Attach a detached volume to a server. Without data.serverId it goes back to the server it was detached from; a standalone volume needs one. To another server the disk moves and keeps its volume id and name. A volume on local storage attaches only to a server on its own node, and a volume that is still attached is refused (409 for both).", "ATTACH",
		"Volume resource id (from list_volumes).", dataParam("{\"serverId\": string} (a server resource id from list_servers; omit it to attach the volume back to the server it was detached from).", false)),
	// Backups: a server's backups (Proxmox vzdump archives) or a managed database's.
	action("list_backups", "List the backups of a server or a managed database. A server backup's id is what restore_server_backup and delete_server_backup take. A database has backups only where its database service reports databaseBackupConfigured: true in list_project_services; on another service the list is empty. A server on a compute provider with no backup storage has none: the list is empty.", "LIST_BACKUPS",
		"Server or database resource id."),
	action("create_backup", "Back up a server or a managed database now. Needs a provider with backup storage; a database engine must support backups. For a database, its database service must report databaseBackupConfigured: true in list_project_services; otherwise this call answers 400.", "CREATE_BACKUP",
		"Server or database resource id."),
	destructive(action("restore_server_backup", "Restore a server from one of its backups. Replaces the server's current disks with the archive's; anything written since is lost. Refused when the result would exceed the project's quota.", "RESTORE_BACKUP",
		"Server resource id.", dataParam("{\"id\": string} (a backup id from list_backups).", true))),
	action("delete_server_backup", "Delete one backup of a server. Irreversible.", "DELETE_BACKUP", "Server resource id.",
		dataParam("{\"id\": string} (a backup id from list_backups).", true)),
	// Snapshots: point-in-time states of a server's disks, kept on the server.
	action("list_server_snapshots", "List a server's snapshots (name, description, createdAt, latest).", "LIST_SNAPSHOTS", "Server resource id."),
	action("create_server_snapshot", "Take a snapshot of a server.", "CREATE_SNAPSHOT", "Server resource id.",
		dataParam("{\"name\": string (required: 2 to 40 characters, a letter first, then letters, digits, dashes, underscores), \"description\": string}.", true)),
	destructive(action("rollback_server_snapshot", "Roll a server back to one of its snapshots. Anything written since the snapshot is lost.", "ROLLBACK_SNAPSHOT",
		"Server resource id.", dataParam("{\"name\": string} (from list_server_snapshots).", true))),
	action("delete_server_snapshot", "Delete one snapshot of a server. Irreversible.", "DELETE_SNAPSHOT", "Server resource id.",
		dataParam("{\"name\": string} (from list_server_snapshots).", true)),
	// Protection: the billed "Protected" add-on (high availability across two nodes).
	action("get_server_protection", "Get a server's Protected add-on: {result: {available, reason, protection}}. available says whether the provider can protect servers, and reason why not; protection is the state, null while protection is off.", "GET_PROTECTION", "Server resource id."),
	action("enable_server_protection", "Turn on the Protected add-on for a server: it fails over to another node when its node dies (billed while on). Returns {result: {available, reason, protection}}; refused with 409 and the reason when the provider cannot protect servers (for example, it needs at least two nodes). A server's data.server.protection (get_cloud_resource) is absent while protection is off.", "ENABLE_PROTECTION", "Server resource id."),
	destructive(action("disable_server_protection", "Turn off the Protected add-on for a server: it no longer fails over to another node. Returns {result: {available, reason, protection}}; on a server that is not protected it changes nothing and answers the same shape, with protection null.", "DISABLE_PROTECTION",
		"Server resource id.")),
}

// s3KeyServiceParam is the object store an S3 key tool works on.
var s3KeyServiceParam = param{name: "serviceId", typ: "string", desc: "Id of the project's object-storage service (from list_project_services) the key is on. Omit for the project's default object store.", in: "query"}

// Managed services: S3 buckets, Kubernetes clusters, databases, DNS zones.
var clientManagedTools = []toolDef{
	{
		name:   "list_buckets",
		desc:   "List the project's cached S3 buckets across attached stores (up to 50 per page). For another page, pass paging.nextMarker as after. This does not list objects, read their contents or retrieve access keys.",
		method: "POST",
		path:   "/api/v1/project/{id}/resource",
		strict: true,
		params: []param{
			projectID,
			{name: "type", in: "query", fixed: "BUCKET"},
			{name: "limit", in: "query", fixed: 50},
			{name: "after", typ: "string", desc: "Cursor from paging.nextMarker of the preceding page for the same project. Omit for the first page.", in: "query"},
		},
	},
	{
		name:     "create_bucket",
		desc:     "Create an empty S3 bucket on an explicitly selected object-storage service attached to the project. Ask the user to confirm the project, store and bucket name before creating. Returns the created bucket resource. Requires project cloud-manage.",
		method:   "POST",
		path:     "/api/v1/project/{id}/cloud",
		strict:   true,
		validate: validateObjectStoreWrite,
		params: []param{
			projectID,
			serviceIDParam("object-storage"),
			{name: "type", in: "body", fixed: "BUCKET"},
			{name: "bucketName", typ: "string", desc: "S3 bucket name: 3–63 lowercase letters, digits, dots and hyphens; start and end with a letter or digit, with no adjacent dots or IP address. S3 bucket names are globally unique.", in: "data", required: true},
		},
	},
	{
		name:     "delete_bucket",
		desc:     "Irreversibly delete one empty S3 bucket. Ask the user to confirm the exact bucket and project before deleting. Use the bucket's resource id from list_buckets, not its name or externalId. A non-bucket id or a non-empty bucket is refused; this tool never empties a bucket. Requires project cloud-manage.",
		method:   "DELETE",
		path:     "/api/v1/project/{id}/cloud/{resourceId}",
		strict:   true,
		validate: validateObjectStoreWrite,
		params: []param{
			projectID,
			resourceID("Bucket resource id (the id from list_buckets)."),
			{name: "type", in: "query", fixed: "BUCKET"},
		},
	},
	{
		name:   "list_s3_keys",
		desc:   "List the project's additional S3 access keys: [{id, name, rgwUid, accessKey, createdAt}], without the secret keys. A key's id is what delete_s3_key takes. The project's own key pair is not in the list. Requires project API access.",
		method: "GET",
		path:   "/api/v1/project/{id}/s3-keys",
		strict: true,
		params: []param{
			projectID,
			s3KeyServiceParam,
			{name: "secrets", in: "query", fixed: false},
		},
	},
	{
		name:     "delete_s3_key",
		desc:     "Irreversibly delete one additional S3 access key: what uses it loses access at once, and the grants buckets gave it are removed. The buckets and their objects stay. Ask the user to confirm the key and project before deleting. The project's own key pair cannot be deleted. Requires project API access.",
		method:   "DELETE",
		path:     "/api/v1/project/{id}/s3-keys/{keyId}",
		strict:   true,
		validate: validateObjectStoreWrite,
		params: []param{
			projectID,
			{name: "keyId", typ: "string", desc: "Id of the key (the id from list_s3_keys or create_s3_key).", required: true, in: "path"},
			s3KeyServiceParam,
		},
	},
	{
		name:     "create_s3_key",
		desc:     "Create an additional S3 access key for the project: an access key and secret key pair for the AWS CLI or any S3 client. Ask the user to confirm the project and key name before creating. The key reaches no bucket until a bucket grants it one in the console. Returns the new key {id, name, rgwUid, accessKey, secretKey, createdAt}: the secret key is returned once and lands in this conversation, so handle it like a password; no MCP tool returns it again. delete_s3_key deletes the key by that id. Requires project API access.",
		method:   "POST",
		path:     "/api/v1/project/{id}/s3-keys",
		strict:   true,
		validate: validateObjectStoreWrite,
		params: []param{
			projectID,
			s3KeyServiceParam,
			{name: "name", typ: "string", desc: "Key name: 3 to 32 lowercase letters, digits and hyphens, starting and ending with a letter or digit. It is part of the key's user id and policy ARNs; use a fresh name for each key.", in: "body", required: true},
		},
	},
	listOf("list_kubernetes_clusters", "List the project's managed Kubernetes clusters with their status (refreshed on read). This read can also delete workers: the old ones of a node group that moved to other hosts, once the group has its count of ready workers there.", "KUBERNETES_CLUSTER"),
	{
		name:   "create_kubernetes_cluster",
		desc:   "Create a managed Kubernetes cluster. The versions are on the Kubernetes service in list_project_services (kubernetesVersions), with, only when the provider sets them, the image variants per version (kubernetesImageVariants) and the flavors a node group may use (kubernetesFlavorIds); without that list a flavorId is any id of list_flavors. kubernetesBlockVolumes on the same service says whether the cluster gets block volumes: with available false, for the versions its message names or else for all, a PersistentVolumeClaim stays Pending unless the cluster has another StorageClass, so tell the user before creating. Its worker nodes are billed as servers while they exist; quota and GPU quota apply, to a node group that autoscales at its max. A cluster holds at most 15 workers, counted the same way. Autoscaling is refused (409) on a provider whose platform version is older, and when the hosts have no room for the max: that room is held for the group from the start. With ha true the control plane has three replicas, which can cost more; it is refused (409) where kubernetesHA on the same service has available false. The name is a display label for people: it need not be unique and no object is named after it. The cluster's externalId (pc-c-…) never changes and names its objects: its workers are the servers of list_servers whose name starts with that externalId.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud",
		params: []param{
			projectID,
			serviceIDParam("Kubernetes"),
			{name: "type", in: "body", fixed: "KUBERNETES_CLUSTER"},
			dataParam("Cluster spec: {\"name\": string (required, a display label: trimmed, at most 64 characters, no control characters, need not be unique), \"version\": string, \"ha\": boolean, \"networkId\": string, \"allowedCidrs\": [string], \"nodeGroups\": [{\"name\": string, \"flavorId\": string, \"count\": integer (a fixed size), \"autoscale\": boolean, \"min\": integer, \"max\": integer (with autoscale true instead of count: the group starts at min, nodes are added when pods do not fit by what they request and removed after about 10 minutes when not needed), \"imageVariant\": string, \"rootVolumeGiB\": integer, \"labels\": {string: string}, \"taints\": [\"key=value:Effect\"]}] (required)}.", true),
		},
	},
	action("get_kubeconfig", "Get a cluster's admin kubeconfig. Returns {data: {result: {kubeconfig}}}: like every action's answer, it sits under result in the data envelope. It is a cluster-admin credential: it lands in this conversation, so handle it like a password.", "GET_KUBECONFIG",
		"Kubernetes cluster resource id."),
	destructive(action("set_kubernetes_node_groups", "Replace a cluster's node groups (add, remove, resize, turn autoscale on or off). The list is the whole new set: a group left out is deleted with its nodes, and one sent without autoscale true gets the fixed size count. For a group that autoscales, list_kubernetes_clusters shows autoscale, min and max, with the nodes it has now in replicas: to switch it off without removing nodes, send replicas as count. A higher max is refused (409) when the hosts have no room for it. A lower max removes nothing at once: nodes leave when they are not needed, and count toward the quota and the 15 workers of a cluster until then. A cluster on an older platform version answers 409 until its platform update is applied. Its workers are drained and deleted after the answer: until a worker's VM is gone it stays in list_servers and is billed. When the change moves a group to other hosts, its old workers stay, serve and are billed until the group has its count of ready workers there, with no time limit; the cluster's next read or the 15-minute sync then deletes them.", "SET_NODE_GROUPS",
		"Kubernetes cluster resource id.", dataParam("{\"nodeGroups\": [ ...same shape as create_kubernetes_cluster... ]}.", true))),
	destructive(action("upgrade_kubernetes_cluster", "Upgrade a cluster to the next Kubernetes minor version (one minor at a time, never backwards). The control plane rolls first, then the node groups. It also deletes workers: those that an earlier node group removal left behind, at once, and those on a node that the new version's image is not on, once the group has its count of ready workers on the other nodes (until then they stay, serve and are billed, with no time limit; the cluster's next read or the 15-minute sync removes them).", "UPGRADE",
		"Kubernetes cluster resource id.", dataParam("{\"version\": string} (offered by the Kubernetes service).", true))),
	action("enable_kubernetes_ha", "Give an existing cluster three control plane replicas instead of one. It cannot be turned off again, and the control plane can cost more then, as the price plan says: ask the user first. While the change is applied the first replica is replaced once, and API requests can fail for some seconds; the workloads keep running. Refused (409) when the cluster has them already, or where the location does not offer it (kubernetesHA in list_project_services says why). A warning in the answer says that the portal cannot tell what the replicas protect from at this location: show it to the user.", "SET_HA",
		"Kubernetes cluster resource id.", param{name: "ha", in: "data", fixed: true}),
	action("enable_kubernetes_block_volumes", "Give an existing cluster that has none its StorageClasses for block volumes; no node is replaced. Refused (409) with the reason when it has them already, when the cluster has a StorageClass or CSI driver of the same name, when its platform version is too old (the platform update on its console page comes first, and that can replace nodes), or when the location offers none. A cluster whose default StorageClass is another one (NFS) is refused until makeDefault is true, because the new block class then becomes the default: show the user that text and ask first. The answer names the classes; volumes can be claimed once the add-on runs, a few minutes later.", "ENABLE_BLOCK_VOLUMES",
		"Kubernetes cluster resource id.", dataParam("{\"makeDefault\": boolean} (default false).", false)),
	deleteOf("delete_kubernetes_cluster", "Delete a managed Kubernetes cluster. Irreversible: the control plane and all worker nodes are deleted, and the workloads and data on the cluster are lost. An id that is not a Kubernetes cluster is refused (409).", "KUBERNETES_CLUSTER",
		"Kubernetes cluster resource id (from list_kubernetes_clusters)."),
	listOf("list_databases", "List the project's managed databases with their status (refreshed on read).", "DATABASE_CLUSTER"),
	{
		name:   "create_database",
		desc:   "Create a managed database. Engines, versions, replica choices and storage classes are on the database service in list_project_services. The name is a free label: it need not be unique in the project, and the resource id of the answer is what identifies the database in every later call. Use get_database_connection to connect to it, and list_backups and create_backup on it afterwards.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud",
		params: []param{
			projectID,
			serviceIDParam("database"),
			{name: "type", in: "body", fixed: "DATABASE_CLUSTER"},
			dataParam("Database spec: {\"name\": string (required, at most 64 characters), \"engine\": string (required), \"version\": string (required), \"replicas\": integer (required), \"cpu\": integer (required), \"memoryGiB\": integer (required), \"storageGiB\": integer (required), \"storageClass\": string, \"allowedCidrs\": [string]}.", true),
		},
	},
	deleteOf("delete_database", "Delete a managed database. Irreversible: the instance and all data stored in it are destroyed. An id that is not a database is refused (409).", "DATABASE_CLUSTER",
		"Database resource id (from list_databases)."),
	action("get_database_connection", "Get how to connect to a managed database as its built-in user: {result: {engine, host, port, dbname, username, password, uri}}. It is a credential: the password lands in this conversation, so handle it like a password. Answers an error while the database's credentials or address are not ready yet, as soon after create_database. PostgreSQL supports TLS; psql and common Go and Python drivers negotiate it by default with this URI. With Node.js pg, set ssl: { rejectUnauthorized: false } to encrypt the connection without verifying the server.", "GET_CONNECTION_INFO",
		"Database resource id (from list_databases)."),
	// Destructive: the lists are the whole set, and a database left out is dropped with its data.
	destructive(action("set_database_access", "Set the logical databases and users of a managed database (postgresql, mariadb and opensearch; valkey takes users only). The lists are the whole new set: a database left out is dropped with its data, a user left out is removed. Read the current names first: data.database.databases and data.database.users of get_cloud_resource. The answer's credentials {user: password} holds the password of each newly listed user, once: it lands in this conversation. With backupFirst true a backup starts before the change where the database's backups are on (backupStarted in the answer). Not for mariadb, which answers 400: make a dump first, or call create_backup and wait until list_backups shows that backup as completed, then make the change.", "MANAGE_ACCESS",
		"Database resource id.", dataParam("{\"databases\": [{\"name\": string, \"owner\": string (a listed user)}], \"users\": [{\"name\": string, \"databases\": [string] (listed databases it may use), \"roles\": [string] (opensearch only)}], \"roles\": [{\"name\": string, \"indexPatterns\": [string], \"actions\": [string]}] (opensearch only), \"backupFirst\": boolean}. A name is lower-case letters, digits and underscores, a letter first, at most 31 characters.", true))),
	destructive(action("set_database_parameters", "Set a managed database's runtime settings. The list is the whole set: a setting left out returns to the engine's default, so read the current ones first (data.database.parameters of get_cloud_resource). The settings an engine takes, with their kind and bounds, are databaseParameters on the database service in list_project_services. A value is a string; an int, float or duration setting also takes a number (1.1 or \"1.1\"), whole for an int or a duration. A number is taken by its value (1e3 as 1000, 200.0 as 200); a number in a string is a plain decimal, no leading zero or exponent. Answers {result: \"UPDATING\", restarts}: restarts true means the change restarts the database, which drops its connections.", "SET_PARAMETERS",
		"Database resource id.", dataParam("{\"parameters\": {string: string or number}} (the whole set, required: {} clears every setting).", true))),
	listOf("list_dns_zones", "List the project's DNS zones (existing legacy zones remain manageable without a new proof).", "DNS_ZONE"),
	{
		name:   "create_dns_ownership_challenge",
		desc:   "Start a nonexclusive DNS ownership challenge before creating a zone. Returns a TXT recordValue ONCE; publish it at the current independent DNS host, not a zone created here first. Pending expires in 30 minutes and reserves nothing. Then verify_dns_ownership and create_dns_zone within 10 minutes. Requires project cloud-manage.",
		method: "POST", path: "/api/v1/project/{id}/dns-ownership",
		params: []param{projectID,
			{name: "serviceId", typ: "string", in: "body", required: true, desc: "Attached PowerDNS provider id."},
			{name: "name", typ: "string", in: "body", required: true, desc: "Domain to prove (IDNA is canonicalized)."}},
	},
	{
		name: "get_dns_ownership", desc: "Get the scoped DNS challenge state and deadlines, never the token. A lost token requires a new challenge.",
		method: "GET", path: "/api/v1/project/{id}/dns-ownership/{ownershipId}",
		params: []param{projectID, {name: "ownershipId", typ: "string", in: "path", required: true, desc: "Challenge id."}, serviceIDParam("DNS")},
	},
	{
		name: "verify_dns_ownership", desc: "Verify the exact TXT value through operator-trusted fixed resolvers before ANY zone is created. CNAME indirection is refused. Wait at least 10 seconds between retries and allow DNS cache propagation. A successful proof is scoped and usable once for 10 minutes; it does not reserve the domain.",
		method: "POST", path: "/api/v1/project/{id}/dns-ownership/{ownershipId}/verify",
		params: []param{projectID, {name: "ownershipId", typ: "string", in: "path", required: true, desc: "Challenge id."},
			{name: "serviceId", typ: "string", in: "body", required: true, desc: "Same attached PowerDNS provider id."}},
	},
	{
		name: "cancel_dns_ownership", desc: "Cancel a DNS ownership challenge. This never deletes a zone or unlocks an existing domain; a pending challenge reserved nothing.",
		method: "DELETE", path: "/api/v1/project/{id}/dns-ownership/{ownershipId}",
		params: []param{projectID, {name: "ownershipId", typ: "string", in: "path", required: true, desc: "Challenge id."}, serviceIDParam("DNS")},
	},
	{
		name: "create_dns_zone", desc: "Create a zone ONLY after verify_dns_ownership succeeded for this project, provider and exact name. The fresh proof is consumed before the upstream request; after an uncertain failure check list_dns_zones, and start a new challenge if absent. Keep current DNS hosting until proof succeeds, then delegate to the shown name servers.",
		method: "POST", path: "/api/v1/project/{id}/cloud",
		params: []param{projectID, serviceIDParam("DNS"), {name: "type", in: "body", fixed: "DNS_ZONE"},
			dataParam("{\"name\": string, \"ownershipId\": string} (both required; id from a fresh verified challenge).", true)},
	},
	action("list_dns_records", "List a DNS zone's records.", "LIST_RECORDS", "DNS zone resource id."),
	destructive(action("set_dns_record", "Create or replace the records of one name and type in a DNS zone (the old records of that name and type are dropped).", "SET_RECORD", "DNS zone resource id.",
		dataParam("{\"name\": string (required), \"type\": string (required, e.g. A, AAAA, CNAME, MX, TXT), \"ttl\": integer, \"records\": [string] (required)}.", true))),
	action("delete_dns_record", "Delete the records of one name and type from a DNS zone.", "DELETE_RECORD", "DNS zone resource id.",
		dataParam("{\"name\": string, \"type\": string} (both required).", true)),
	deleteOf("delete_dns_zone", "Delete a DNS zone. Irreversible: the zone and every record still in it are deleted at once, and the name servers stop answering for the domain. Creating the zone again needs a new verified ownership challenge. An id that is not a DNS zone is refused (409).", "DNS_ZONE",
		"DNS zone resource id (from list_dns_zones)."),
}

// Sandboxes (gVisor sandboxes for running code; docs/managed-sandbox.md §3).
var clientSandboxTools = []toolDef{
	listOf("list_sandboxes", "List the project's sandboxes with their live status (PENDING or RUNNING), template, size, GPU and shutdownTime.", "SANDBOX"),
	{
		name:   "list_sandbox_templates",
		desc:   "List the project's own sandbox templates (built from a Dockerfile) with their build status. The provider's templates are sandboxTemplates in list_project_services.",
		method: "GET",
		path:   "/api/v1/project/{id}/sandbox-templates",
		params: []param{projectID},
	},
	{
		name:   "create_sandbox",
		desc:   "Start an isolated sandbox (gVisor) to run code in. A create whose GPU, CPU or memory request cannot fit the free capacity of any eligible sandbox node is refused at once with 409 and the shortfall. Where the operator lets the sandbox machines autoscale, a create that would fit one machine more makes the platform add it: the call then waits up to 120 s and usually ends with 503, \"no sandbox machine has room yet\"; send the create again after 25 to 45 minutes, not at once. The call waits until the sandbox is RUNNING, usually a few seconds. One that does not start within the location's startup budget (by default 120 s to find a node), or whose start cannot succeed, is answered 503 with the phase it stopped in and the reason, for example \"sandbox startup scheduling: waiting for a schedulable node; check size, GPU and pool capacity\". The failed sandbox is deleted before the 503 (up to three tries); if no try reached the cluster, the sandbox stays in list_sandboxes until it is deleted or ends. A sandbox deleted while the create waits answers 503 too, phase control-plane. At its timeout a running sandbox is deleted. Managed pause/resume/fork and autoPause/autoResume are currently held with a fixed 403, or 400 for autoPause where the location stores no snapshots; named snapshot capture and ordinary CREATE are separate capabilities. Billed per minute while running. The templates (sandboxTemplates) and limits (sandboxLimits) are on the sandbox service in list_project_services; the project's own templates are in list_sandbox_templates.",
		method: "POST",
		path:   "/api/v1/project/{id}/cloud",
		params: []param{
			projectID,
			{name: "type", in: "body", fixed: "SANDBOX"},
			dataParam("Sandbox spec: {\"template\": string (required), \"name\": string, \"cpu\": integer, \"memoryGiB\": integer, \"gpu\": {\"model\": string, \"count\": integer}, \"timeoutSeconds\": integer (1 to maxTimeoutSeconds, default defaultTimeoutSeconds), \"env\": {string: string}, \"metadata\": {string: string} (not secret), \"network\": {\"allowInternet\": boolean (false = no internet except allowOut), \"allowOut\": [IPv4 address, CIDR or domain such as example.com or *.example.com], \"denyOut\": [IPv4 address or CIDR]} (outbound rules; omitted = open internet; an unknown field is refused; a domain rule allows the addresses the name resolved to, and DNS answers every name, so an allow list does not stop data leaving through DNS), \"allowPublicTraffic\": boolean (default true: whoever knows the sandbox's host name reaches its ports; false: they need the trafficAccessToken of get_sandbox_access), \"autoPause\": boolean (currently held with 403, or 400 where the location stores no snapshots; do not request), \"autoResume\": boolean (currently held with 403; existing invalid combination/configuration checks still return 400)}.", true),
		},
	},
	action("exec_in_sandbox", "Run one command in a RUNNING sandbox and wait for it (up to timeoutSeconds, default 60, max 600). Returns {result: {stdout, stderr (each capped at 1 MiB), exitCode, truncated}}. Pass data.cmd for a shell string (run with sh -c) or data.command for an argv array; optional data.stdin. At the timeout the call answers 504; on a location whose sandbox runtime is current the command and its process group are killed first; a process that left the group (setsid, setpgid, for example a command under timeout in a shell line) is not. errors.details holds what the command wrote until then ({stdout, stderr, truncated}). A process that left the group and holds the command's output keeps the call open until 5 s past the timeout, and that 504 carries no errors.details.", "EXEC",
		"Sandbox resource id (the id field from list_sandboxes or create_sandbox).",
		dataParam("{\"cmd\": string} or {\"command\": [string]}, plus optional \"stdin\": string and \"timeoutSeconds\": integer.", true)),
	action("get_sandbox_logs", "The newest lines of a sandbox's output (its start command and what it wrote to stdout/stderr).", "GET_LOGS", "Sandbox resource id.",
		dataParam("{\"tailLines\": integer} (default 200; at most 2000, larger values are capped).", false)),
	action("get_sandbox_access", "How to reach a sandbox's ports: {result: {domain, host, trafficAccessToken?, envdAccessToken?}}. The tokens are credentials for this sandbox: they land in this conversation.", "GET_ACCESS",
		"Sandbox resource id."),
	action("set_sandbox_timeout", "Keep a sandbox alive longer (or end it sooner): its shutdown moves to now + timeoutSeconds.", "SET_TIMEOUT", "Sandbox resource id.",
		dataParam("{\"timeoutSeconds\": integer}.", true)),
	deleteOf("delete_sandbox", "Delete a sandbox now (its files are lost). Billing stops at once. An id that is not a sandbox is refused (409).", "SANDBOX",
		"Sandbox resource id (from list_sandboxes)."),
}

// functionID is the function a per-function tool targets.
var functionID = param{name: "fn", typ: "string", desc: "Function id (fn-…), the id field from list_functions or create_function.", required: true, in: "path"}

// The registry credentials of a function, as create, update and rollback take them. A nulls param must come after
// the field it removes: dispatch refuses the two together only when the field was already read.
var (
	registryAuthParam       = param{name: "registryAuth", typ: "object", desc: "Credentials for an image in a private registry: {username, password, server}. server is optional and defaults to the registry of the image (Docker Hub for a bare name). The password is write-only: it is stored sealed and never returned by any call, so it is given whole every time the credentials are set. The platform does not check them: a rollout that cannot pull fails and says so. They land in this conversation.", in: "body"}
	removeRegistryAuthParam = param{name: "removeRegistryAuth", typ: "boolean", desc: "true removes the stored private registry credentials (not together with registryAuth).", in: "body", nulls: "registryAuth"}
)

// The public endpoint of a function, as create and update take it.
var (
	exposureParam        = param{name: "exposure", typ: "string", desc: "\"private\" (default) or \"public\". Public endpoints are not offered yet: \"public\" is refused with 400 (\"not offered\"), so leave this out or send \"private\".", in: "body", enum: []string{"private", "public"}}
	authParam            = param{name: "auth", typ: "string", desc: "How callers of the public endpoint prove themselves: \"token\" (default: the header Proxcloud-Function-Token with the function's token; until one is minted every public request is refused) or \"none\" (anyone on the internet can call the function, and each call keeps it running at its owner's cost).", in: "body", enum: []string{"token", "none"}}
	publicRateLimitParam = param{name: "publicRateLimit", typ: "object", desc: "{rps, burst}: the rate limit of a public endpoint. Public endpoints are not offered yet, so any value is refused with 400.", in: "body"}
)

// networkParam is a function's outbound rules, as create and update take them.
var networkParam = param{name: "network", typ: "object", desc: "Outbound rules {allowInternet, allowOut, denyOut}: allowInternet false lets out only allowOut (CIDRs, IPv4 addresses or domains such as *.example.com); denyOut blocks CIDRs on the open internet. Private ranges stay closed either way. In create_function, absent means the open internet. In update_function, absent keeps the rules and {} removes them (a null argument is not sent, so it keeps them too). Rules that keep anything out are taken only where the location can enforce them, else refused with the reason; allowInternet false is not offered yet, so it is refused with 400. A change is a new deployment.", in: "body"}

// clientFunctionTools are the tools of serverless functions (/api/v1/project/{id}/functions): a container image
// behind a stable internal HTTPS URL that starts on a request and stops when idle. No tool takes a GPU, a source to
// build from or a hostname of its own: the API refuses those, and there is nothing to call. No tool mints the caller
// token of a public endpoint: the token is shown once, and an MCP result is a place it must never be.
var clientFunctionTools = []toolDef{
	{
		name:   "list_functions",
		desc:   "List the project's serverless functions with their URL, status (DEPLOYING, READY, IDLE, SUSPENDED or FAILED), live instance count, size and current deployment. Secrets are listed by name only (secretNames), private registry credentials as registryAuth {server, username, setAt} without the password.",
		method: "GET",
		path:   "/api/v1/project/{id}/functions",
		params: []param{projectID},
	},
	{
		name:   "get_function",
		desc:   "Get one function: URL, status, live instance count, config, lastError of a failed deployment, and reason: while DEPLOYING what the rollout is waiting for, and while IDLE with an instance that was asked for and is not ready yet (after a resume, or a request) what that start is waiting for. reason is one of a fixed set of sentences, never the cluster's own text. Secrets are shown by name only (secretNames, and secretsSetAt: when each was last set); their values are never returned. Private registry credentials are shown as registryAuth {server, username, setAt}. exposure, auth and publicRateLimit are the member's choice of a public endpoint, and tokenSetAt when its caller token was minted; the token itself is never returned. network is its outbound rules (absent: the internet).",
		method: "GET",
		path:   "/api/v1/project/{id}/functions/{fn}",
		params: []param{projectID, functionID},
	},
	{
		name:   "create_function",
		desc:   "Deploy a container image as a serverless function. It gets a stable internal HTTPS URL (https://<name>-<6 hex>.<the location's sandbox domain>), starts on the first request, scales out to maxInstances on load and to zero when idle, and is billed per minute only while instances run. The container must listen for HTTP on the port (also given to it as PORT). It returns at once with status DEPLOYING; poll get_function every few seconds until READY, or FAILED with lastError: a deployment whose instance does not become ready fails after about two minutes, and until then reason says what it is waiting for. The internal URL has no caller authentication and no rate limit: whoever reaches the platform network's proxy address and knows the host name can call the function, each call keeps it running, and its owner pays for that. A public endpoint is not offered yet: exposure \"public\" or a publicRateLimit is refused with 400. A GPU, a build from a repository and a hostname of its own are not offered: a request that names one is refused, as is any argument this tool does not declare. A number is left out for its default: 0 is refused.",
		method: "POST",
		path:   "/api/v1/project/{id}/functions",
		strict: true,
		params: []param{
			projectID,
			{name: "name", typ: "string", desc: "1-40 lowercase letters, digits or '-', starting with a letter and ending with a letter or digit; unique in the project. It is the first part of the URL.", required: true, in: "body"},
			{name: "image", typ: "string", desc: "Container image reference, from any registry with a DNS name the platform's machines reach (no IP address, no localhost). Name it by digest (repo@sha256:…) to always run the same bits: an instance of a tag that is started later pulls whatever the tag points at then.", required: true, in: "body"},
			registryAuthParam,
			{name: "port", typ: "integer", desc: "Port the container listens on for HTTP, 1-65535 (default 8080).", in: "body"},
			{name: "cpuMillis", typ: "integer", desc: "CPU of one instance in millicores: 250, 500, 1000 or 2000, up to the location's limit (default 250).", in: "body"},
			{name: "memoryMi", typ: "integer", desc: "Memory of one instance in MiB, from 256 up to the location's limit (default 256).", in: "body"},
			{name: "env", typ: "object", desc: "Environment variables {string: string}. Readable by every member of the project who may manage it; put credentials in secrets.", in: "body"},
			{name: "secrets", typ: "object", desc: "Secrets {string: string}: environment variables whose values are write-only. They are stored sealed and never returned by any call (get_function shows the names only). A function can still print them, and every member who may read the project reads its logs. The values land in this conversation.", in: "body"},
			{name: "command", typ: "array", desc: "Replaces the image's entrypoint (array of strings).", in: "body"},
			{name: "args", typ: "array", desc: "Replaces the image's arguments (array of strings). Passed as written: nothing is expanded.", in: "body"},
			{name: "minInstances", typ: "integer", desc: "Instances kept running when idle: 0 (scale to zero) or 1, if the location allows it. With 1 the function is billed all the time.", in: "body"},
			{name: "idleSeconds", typ: "integer", desc: "Seconds without requests before the function stops (default 300, within the location's bounds, usually 60 to 3600). The idle time is billed.", in: "body"},
			{name: "maxInstances", typ: "integer", desc: "Most instances the function is scaled to on load (default 1: one instance at most), up to the location's limit (usually 5). The project's quota counts the function at this many instances.", in: "body"},
			{name: "concurrency", typ: "integer", desc: "Requests in flight one instance is meant to take, 1-1000 (default 50): the function runs ceil(requests in flight / concurrency) instances, up to maxInstances. A target for scaling, not a limit per instance.", in: "body"},
			exposureParam, authParam, publicRateLimitParam, networkParam,
		},
	},
	{
		name:   "update_function",
		desc:   "Change a function. Pass only what changes. A new image, port, size, env, command, args or network, a secret set or removed, or registry credentials set, replaced or removed, is rolled out as a new deployment (status DEPLOYING; a failed rollout, for instance one that cannot pull the image with new credentials, goes back to the previous deployment with its secrets and registry credentials, and sets lastError); minInstances, idleSeconds, maxInstances, concurrency, exposure, auth and publicRateLimit apply without one (a change of exposure rolls the running instances once, one at a time). env, command and args replace the stored value as a whole; secrets are merged. While the status is DEPLOYING the function still shows the image and configuration that serve: the ones being rolled out are the newest entry of list_function_deployments. Answers 409 while a deployment is in progress, and 400 (the request body is empty) when it is called with nothing to change.",
		method: "PATCH",
		path:   "/api/v1/project/{id}/functions/{fn}",
		strict: true,
		params: []param{
			projectID, functionID,
			{name: "image", typ: "string", desc: "Container image reference. An image in another registry than the stored registry credentials are for is refused: send registryAuth for that registry, or removeRegistryAuth, with it. So is any other image while the function follows a tag: send imageFollow with paused true with it.", in: "body"},
			{name: "imageFollow", typ: "object", desc: "Follow a tag of the image's repository: {tag: string, paused: boolean}. The function is deployed with the image the tag names, by digest, soon after the choice and whenever the tag moves, at most every 5 minutes. paused true switches that off and keeps the tag: to stop at once, send it in a call of its own, because with another change it is refused when that change is. Only for an image that names docker.io, ghcr.io or quay.io as its registry and is public. Start following in a call of its own, without a change that deploys. Whoever can push to that repository then decides what the function runs, with its secrets. A rollback pauses it. The call itself deploys nothing.", in: "body"},
			registryAuthParam, removeRegistryAuthParam,
			{name: "port", typ: "integer", desc: "Port the container listens on for HTTP.", in: "body"},
			{name: "cpuMillis", typ: "integer", desc: "CPU of one instance in millicores: 250, 500, 1000 or 2000, up to the location's limit.", in: "body"},
			{name: "memoryMi", typ: "integer", desc: "Memory of one instance in MiB.", in: "body"},
			{name: "env", typ: "object", desc: "Environment variables {string: string}; replaces all of them.", in: "body"},
			{name: "secrets", typ: "object", desc: "Secrets to set or remove {string: string or null}: a string sets or replaces that secret, null removes it, names not given stay as they are. Values are write-only and land in this conversation.", in: "body"},
			{name: "command", typ: "array", desc: "Replaces the image's entrypoint (array of strings).", in: "body"},
			{name: "args", typ: "array", desc: "Replaces the image's arguments (array of strings).", in: "body"},
			{name: "minInstances", typ: "integer", desc: "Instances kept running when idle: 0 or 1, if the location allows it.", in: "body"},
			{name: "idleSeconds", typ: "integer", desc: "Seconds without requests before the function stops.", in: "body"},
			{name: "maxInstances", typ: "integer", desc: "Most instances the function is scaled to on load (1 = one at most).", in: "body"},
			{name: "concurrency", typ: "integer", desc: "Requests in flight one instance is meant to take, 1-1000.", in: "body"},
			exposureParam, authParam, publicRateLimitParam, networkParam,
		},
	},
	{
		name:   "delete_function",
		desc:   "Delete a function: its instances stop and its URL stops answering, for good (a URL is never handed out twice). Its last running interval is billed to this moment and nothing after it. Works also where functions were switched off.",
		method: "DELETE",
		path:   "/api/v1/project/{id}/functions/{fn}",
		params: []param{projectID, functionID},
	},
	{
		name:   "list_function_deployments",
		desc:   "List a function's deployments, newest first (the 10 newest are kept): sequence number, image and config, state (DEPLOYING, ACTIVE, SUPERSEDED or FAILED), the failure message and, for one that became ACTIVE, imageDigest: the digest it ran. Of secrets a deployment records the names (secretNames) and an opaque secretsVersion that changes whenever they do, never a value; of private registry credentials registryAuth {server, username, version}, never the password.",
		method: "GET",
		path:   "/api/v1/project/{id}/functions/{fn}/deployments",
		params: []param{projectID, functionID},
	},
	{
		name:   "rollback_function",
		desc:   "Roll a function back to an earlier deployment (state SUPERSEDED, from list_function_deployments). Its image, config and env are rolled out again as a new deployment; one that ran a tag is deployed by the digest it ran then, whatever the tag points at since. Secrets and private registry credentials are not versioned: the rollback runs with the function's current ones. When that deployment's image is in another registry than the current credentials are for, the rollback is refused unless registryAuth or removeRegistryAuth is sent with it. Its outbound rules (network) come back with it; when they let the function reach more than its current ones, the answer's warning says so. The answer is the function as get_function shows it: while the status is DEPLOYING its image and configuration are still the ones that serve, and the deployment being rolled out is the newest entry of list_function_deployments.",
		method: "POST",
		path:   "/api/v1/project/{id}/functions/{fn}/rollback",
		strict: true,
		params: []param{
			projectID, functionID,
			{name: "deploymentId", typ: "string", desc: "Id of the deployment to roll back to.", required: true, in: "body"},
			registryAuthParam, removeRegistryAuthParam,
		},
	},
	{
		name:   "function_action",
		desc:   "Suspend or resume a function. suspend stops its instances and keeps it stopped (requests get 503, nothing is billed); resume lets requests start it again, and starts the instance of a function that keeps one running: until it is ready the response is IDLE with instances 0 and a reason. suspend answers 409 while a deployment is in progress.",
		method: "POST",
		path:   "/api/v1/project/{id}/functions/{fn}/action",
		params: []param{
			projectID, functionID,
			{name: "action", typ: "string", desc: "\"suspend\" or \"resume\".", required: true, in: "body", enum: []string{"suspend", "resume"}},
		},
	},
	{
		name:   "get_function_logs",
		desc:   "Get the newest log lines (stdout and stderr, timestamped) of a function's running instances. Empty while it is scaled to zero. A function that prints its secrets shows them here, to every member who may read the project.",
		method: "GET",
		path:   "/api/v1/project/{id}/functions/{fn}/logs",
		params: []param{
			projectID, functionID,
			{name: "tail", typ: "integer", desc: "Number of lines (default 200, at most 5000).", in: "query"},
		},
	},
}
