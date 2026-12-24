package syncjob

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
)

// The sandbox provider's release gates (docs/managed-sandbox.md §3), checked through the Proxmox provider that owns the
// workers (config.sandbox.proxmoxServiceId): that provider's sync fences them, and its sandbox kubeconfig (the
// proxcloud-firewall service account) and PVE token are what the gates read with. Everything here only reads, except
// the API server's dry run, which stores nothing.

// nodeRestrictionProbe is the node identity the NodeRestriction gate impersonates. The firewall service account may
// impersonate this user and the system:nodes group and nothing else (deploy/sandbox-cluster/rbac.yaml).
const nodeRestrictionProbe = "proxcloud-noderestriction-probe"

// nodeProber is the part of the sandbox cluster's API the NodeRestriction gate uses (kamajik8s.Client).
type nodeProber interface {
	CreateNodeDryRunAs(ctx context.Context, user string, groups []string, node map[string]any) error
}

// probeNodeRestriction asks the API server, as a node, to create its own Node twice in a dry run: plain, which the Node
// authorizer allows (so the identity works), and with a node-restriction.kubernetes.io/ label, which only the
// NodeRestriction admission plugin refuses. The gate holds when the first passes and the second is refused by that
// plugin; a refusal for any other reason proves nothing.
func probeNodeRestriction(ctx context.Context, kc nodeProber) error {
	user, groups := "system:node:"+nodeRestrictionProbe, []string{"system:nodes"}
	node := func(labels map[string]any) map[string]any {
		meta := map[string]any{"name": nodeRestrictionProbe}
		if labels != nil {
			meta["labels"] = labels
		}
		return map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": meta}
	}
	if err := kc.CreateNodeDryRunAs(ctx, user, groups, node(nil)); err != nil {
		return fmt.Errorf("a node identity could not register its own Node in a dry run, so the probe proves nothing (impersonation rights of the firewall service account, or no Node authorizer): %w", err)
	}
	err := kc.CreateNodeDryRunAs(ctx, user, groups, node(map[string]any{"node-restriction.kubernetes.io/proxcloud-probe": "x"}))
	if err == nil {
		return errors.New("NodeRestriction is off: a node could label itself node-restriction.kubernetes.io/ and drop its own taints")
	}
	var ae *kamajik8s.APIError
	if errors.As(err, &ae) && ae.Status == 403 && strings.Contains(ae.Message, "is not allowed to set the following labels") {
		return nil
	}
	return fmt.Errorf("the labelled dry run was refused, but not by NodeRestriction: %w", err)
}

// SandboxReleaseGates checks the three release gates of a sandbox provider; each Gate says whether it holds and why.
func (j *Job) SandboxReleaseGates(ctx context.Context, es *externalservice.ExternalService) []sandbox.Gate {
	gates := []sandbox.Gate{{Name: sandbox.GateNodeRestriction}, {Name: sandbox.GateIsolation}, {Name: sandbox.GateFence}}
	set := func(i int, err error, ok string) {
		gates[i].OK, gates[i].Detail = err == nil, ok
		if err != nil {
			gates[i].Detail = err.Error()
		}
	}
	pes, cfg, kc, ps, err := j.sandboxSite(ctx, es)
	if err != nil {
		for i := range gates {
			set(i, err, "")
		}
		return gates
	}
	set(0, probeNodeRestriction(ctx, kc), "a node identity is refused a node-restriction.kubernetes.io/ label on its own Node")
	netCfg := pes.PVENetworkConfig()
	set(1, ps.CheckSandboxIsolation(ctx, netCfg.CIDRPool, netCfg.BlockedCIDRs, netCfg.SandboxCIDRs, pes.PVESandboxEndpoints()...),
		"the cluster firewall drops "+strings.Join(netCfg.SandboxCIDRs, ",")+" to and from the tenant pool and the blocked networks")
	open, ferr := fenceHolds(ctx, pes, cfg, kc, ps)
	if ferr != nil {
		// Once more, from the settings on: they, the machines and their groups are read one after the other, and a run or a
		// sync that changes them in between makes a mix that never was. Settings and machines that do not fit are refused
		// again.
		if pes, cfg, kc, ps, err := j.sandboxSite(ctx, es); err == nil {
			open, ferr = fenceHolds(ctx, pes, cfg, kc, ps)
		}
	}
	set(2, ferr, fmt.Sprintf("%d worker(s) open to sandboxes, each with the VM firewall of pool %s pinned to its address", len(open), cfg.Pool))
	ss, nerr := sandbox.New(es.SandboxConfig(), es.ID)
	if nerr == nil {
		nerr = ss.CheckNetworkGuard(ctx)
	}
	ng := sandbox.Gate{Name: "network-guard", OK: nerr == nil, Detail: "host CNI guard installed on every schedulable node"}
	if nerr != nil {
		ng.Detail = nerr.Error()
	}
	gates = append(gates, ng)
	return gates
}

// fenceHolds is the fence gate on one read of the settings, with the workers open to sandboxes.
func fenceHolds(ctx context.Context, pes *externalservice.ExternalService, cfg externalservice.PVESandbox, kc gateNodes, ps *pve.Service) (map[string]string, error) {
	open, err := openWorkers(ctx, kc, cfg.Mode == sandbox.ModeShared)
	if err != nil {
		return nil, err
	}
	f, err := sandboxFirewall(ctx, ps, pes.PVENetworkConfig(), cfg, kc.Server())
	if err != nil {
		return open, err
	}
	return open, ps.CheckSandboxFence(ctx, f, open)
}

// sandboxSite resolves what the gates read through: the Proxmox provider of the workers, its sandbox config, the
// firewall service account's client and the PVE service. Both kubeconfigs must name the same API server, or the gates
// would vouch for another cluster than the one sandboxes are created on.
func (j *Job) sandboxSite(ctx context.Context, es *externalservice.ExternalService) (*externalservice.ExternalService, externalservice.PVESandbox, *kamajik8s.Client, *pve.Service, error) {
	var none externalservice.PVESandbox
	id := es.SandboxProxmoxServiceID()
	if id == "" {
		return nil, none, nil, nil, errors.New("config.sandbox.proxmoxServiceId is not set: no Proxmox provider fences this provider's workers")
	}
	pes, err := j.services.Get(ctx, id)
	if err != nil {
		return nil, none, nil, nil, err
	}
	if pes == nil || !pes.IsProxmox() || pes.IsDisabled() {
		return nil, none, nil, nil, fmt.Errorf("config.sandbox.proxmoxServiceId %s is no enabled Proxmox provider", id)
	}
	cfg, ok := pes.PVESandboxConfig()
	if !ok || cfg.Kubeconfig == "" {
		return nil, none, nil, nil, fmt.Errorf("Proxmox provider %s has no sandbox pool (config.sandbox) or no secret.sandboxKubeconfig", id)
	}
	kc, err := kamajik8s.New(cfg.Kubeconfig)
	if err != nil {
		return nil, none, nil, nil, fmt.Errorf("Proxmox provider %s: sandbox kubeconfig: %w", id, err)
	}
	own, err := kamajik8s.New(es.SandboxConfig().Kubeconfig)
	if err != nil {
		return nil, none, nil, nil, fmt.Errorf("secret.kubeconfig: %w", err)
	}
	if own.Server() != kc.Server() {
		return nil, none, nil, nil, fmt.Errorf("this provider's kubeconfig names %s, Proxmox provider %s fences %s: they must be one cluster", own.Server(), id, kc.Server())
	}
	ps, err := j.pveFor(pes)
	if err != nil {
		return nil, none, nil, nil, err
	}
	return pes, cfg, kc, ps, nil
}

// gateNodes is what the fence gate reads of the sandbox cluster (kamajik8s.Client).
type gateNodes interface {
	SandboxNodes
	GetClusterScoped(ctx context.Context, group, version, plural, name string) (map[string]any, error)
}

// taintLeaving is what the cluster autoscaler puts on a machine it removes, after it cordoned it.
const taintLeaving = "ToBeDeletedByClusterAutoscaler"

// openWorkers is every Node the scheduler may put a sandbox on → the address it reports: every Node without the
// unsecured taint. One the autoscaler removes, cordoned and tainted by it, is not one: it runs no sandbox and takes
// none, and its VM goes while the gate looks. A cordon alone does not count, since sandboxes may still run there. On a shared cluster most Nodes are not sandbox machines and take no sandbox: what keeps sandboxes
// off them is the RuntimeClass every tenant pod must name (the chart's pod policy), whose scheduling Kubernetes merges
// into the pod. So there the gate first requires that class to select the sandbox group and to tolerate nothing but
// the sandbox taint (checkSandboxClass), and then asks for the Nodes of that group alone. A class changed by hand
// fails the gate; it never makes a platform machine count as fenced or a sandbox machine go unasked.
func openWorkers(ctx context.Context, kc gateNodes, shared bool) (map[string]string, error) {
	if shared {
		rc, err := kc.GetClusterScoped(ctx, "node.k8s.io", "v1", "runtimeclasses", sandboxRuntimeClass)
		if err != nil {
			return nil, fmt.Errorf("RuntimeClass %s could not be read, so nothing shows that sandboxes stay on the sandbox machines: %w", sandboxRuntimeClass, err)
		}
		if err := checkSandboxClass(rc); err != nil {
			return nil, err
		}
	}
	nodes, err := kc.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	open := map[string]string{}
	for _, n := range nodes {
		if shared && strAt(n, "metadata", "labels", sandbox.LabelNodeGroup) != sandbox.NodeGroupSandbox {
			continue
		}
		spec, _ := n["spec"].(map[string]any)
		leaving := spec["unschedulable"] == true && hasTaint(n, taintLeaving)
		if !leaving && !hasTaint(n, pve.SandboxUnsecuredTaint) {
			open[strAt(n, "metadata", "name")] = internalIP(n)
		}
	}
	return open, nil
}

// sandboxRuntimeClass is the class every sandbox pod names (sandbox.Config's default; the chart's runtimeClass.name).
const sandboxRuntimeClass = "gvisor"

// checkSandboxClass requires of a shared cluster's RuntimeClass that its scheduling selects exactly the sandbox group
// by the label a kubelet cannot set, and tolerates the sandbox taint and nothing else: with the unsecured taint
// tolerated a sandbox would start on a machine whose VM firewall is not written yet.
func checkSandboxClass(rc map[string]any) error {
	sched, _ := rc["scheduling"].(map[string]any)
	sel, _ := sched["nodeSelector"].(map[string]any)
	if len(sel) != 1 || sel[sandbox.LabelNodeGroup] != sandbox.NodeGroupSandbox {
		return fmt.Errorf("RuntimeClass %s does not keep sandboxes on the sandbox machines: its scheduling.nodeSelector must be {%s: %s} and nothing else",
			sandboxRuntimeClass, sandbox.LabelNodeGroup, sandbox.NodeGroupSandbox)
	}
	tols, _ := sched["tolerations"].([]any)
	for _, t := range tols {
		if m, _ := t.(map[string]any); m["key"] != sandbox.TaintSandbox {
			return fmt.Errorf("RuntimeClass %s tolerates %v: it may tolerate %s alone, or a sandbox starts on a machine that is not fenced yet", sandboxRuntimeClass, m["key"], sandbox.TaintSandbox)
		}
	}
	return nil
}

// syncSandboxService reconciles the project's SANDBOX rows off the sandbox cluster. A sandbox the controller removed at
// its shutdownTime vanishes from the list; its row is ended (sandbox.MarkVanished) and archived, and the charge rates it to its end.
// The error is the caller's to report: the minutely read says it once per provider, not once per project.
//
// A DISABLED provider takes no new sandbox and no new build, so a project with no SANDBOX row left on it has nothing
// to end and its cluster is not asked. A provider with no placement (externalservice.SandboxOffSince: the run that
// switched sandboxes off saw the last machine gone) has no cluster to ask: the rows left on it are ended and archived
// here. A provider WITH a placement whose cluster does not answer is not read that way: its error is returned.
func (j *Job) syncSandboxService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) (int, error) {
	if j.sandboxFor == nil {
		return 0, nil
	}
	if since, off := es.SandboxOffSince(); off {
		// No placement (sandboxes switched off): the rows that are left end without a call to any cluster.
		rows, err := j.cloud.FindByServiceProjectAndType(ctx, es.ID, p.ID, cloud.TypeSandbox)
		if err != nil || len(rows) == 0 {
			return 0, err
		}
		return sandbox.EndRowsOff(ctx, j.cloud, rows, since, j.now())
	}
	if es.IsDisabled() {
		if rows, err := j.cloud.FindByServiceProjectAndType(ctx, es.ID, p.ID, cloud.TypeSandbox); err == nil && len(rows) == 0 {
			return 0, nil
		}
	}
	ss, err := j.sandboxFor(es)
	if err != nil {
		return 0, fmt.Errorf("build sandbox service: %w", err)
	}
	st, err := providers.Reconcile(ctx, ss.SyncProvider(es.SandboxRegion(), p.ID), j.cloud, es.ID, j.now())
	return st.Created + st.Updated, err
}

// RunSandboxState is the minutely sandbox read, ahead of the minutely charge: every enabled project on every sandbox
// provider (a DISABLED provider's sandboxes still run until they end, so its rows are read until none is left). A
// sandbox lives for seconds to hours, so the 15-minute sync alone would see many start and end unread: this pins each
// start (runningSince) within a minute and ends each vanished row (sandbox.MarkVanished). Returns the rows changed.
//
// A read that fails is logged once per provider and run, with the first project's error and the count: an ERROR for a
// live provider, a WARN for a DISABLED one, whose cluster an "off" may have taken away while rows were left.
// ponytail: one list per project per minute; one cluster-wide list per provider if the project count grows.
func (j *Job) RunSandboxState(ctx context.Context) (int, error) {
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		return 0, err
	}
	projects, err := j.projects.AllEnabled(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for i := range services {
		es := &services[i]
		if !es.IsSandbox() {
			continue
		}
		failed, firstProject, first := 0, "", error(nil)
		for k := range projects {
			if !projects[k].HasService(es.ID) {
				continue
			}
			n, err := j.syncSandboxService(ctx, &projects[k], es)
			total += n
			if err != nil {
				if failed++; first == nil {
					firstProject, first = projects[k].ID, err
				}
			}
		}
		if failed > 0 {
			logf := j.log.Error
			if es.IsDisabled() {
				logf = j.log.Warn
			}
			logf("syncjob: reconcile sandboxes", "serviceId", es.ID, "status", es.Status, "projectsFailed", failed, "project", firstProject, "err", first)
		}
	}
	return total, nil
}
