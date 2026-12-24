package syncjob

// tenantpath.go — whether tenants still reach the platform after ProxCloud had Proxmox apply the network (#1167). The
// reload of an apply can take a node's leg off the platform bridge, and pve.Service.BeforeApply does not see every leg.
// Every worker of a tenant cluster renews its lease on the API server over that path every few seconds, so the workers
// tell, whatever the node's network looks like and whoever built the services cluster.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// Audit actions of the tenants' path: one row when it is lost on a node, one when it is back everywhere.
const (
	auditTenantPathLost     = "TENANT_PATH_LOST"
	auditTenantPathRestored = "TENANT_PATH_RESTORED"
)

// tenantPathRead bounds each of the two reads of a look: the servers of the site, then the machines of every Kubernetes
// provider at the same time, so that one that hangs hides none of the others. A look runs before the state sample of the
// provider, which has to come every minute.
const tenantPathRead = 10 * time.Second

// checkTenantPath looks every minute for as long as an apply can still show (externalservice.PVENetworkWindow), and
// while the path is lost, and stores what it finds as config.tenantPath: the provider's page and the setup status show
// it. A Proxmox that cannot be read keeps the last state. Nothing is refused or repaired here.
func (j *Job) checkTenantPath(ctx context.Context, es *externalservice.ExternalService) {
	now, applied, prev := j.now(), es.PVENetworkApplied(), es.PVETenantPath()
	if now.After(applied.At.Add(externalservice.PVENetworkWindow+2*time.Minute)) && len(prev.Nodes) == 0 { // two looks after the last
		return
	}
	ps, err := j.pveFor(es)
	if err != nil {
		j.log.Error("syncjob: build pve client for the tenants' path", "serviceId", es.ID, "err", err)
		return
	}
	read, cancel := context.WithTimeout(ctx, tenantPathRead)
	page, err := ps.C.ClusterResources(read, "vm")
	cancel()
	if err != nil {
		j.log.Warn("syncjob: read the servers for the tenants' path; the stored state stays", "serviceId", es.ID, "err", err)
		return
	}
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		j.log.Warn("syncjob: list the Kubernetes providers for the tenants' path; the stored state stays", "serviceId", es.ID, "err", err)
		return
	}
	workers, all := j.tenantWorkers(ctx, services)
	next := externalservice.PVETenantPath{Nodes: lostPaths(applied, prev.Nodes, workers, page, all), Reason: prev.Reason, At: now}
	if next.OK = len(next.Nodes) == 0; next.OK {
		next.Reason = ""
	} else if !slices.Equal(next.Nodes, prev.Nodes) {
		next.Reason = tenantPathReason(applied.At, next.Nodes)
	}
	if err := j.services.SetPVETenantPath(ctx, es.ID, next); err != nil {
		j.log.Error("syncjob: save the state of the tenants' path", "serviceId", es.ID, "err", err)
		return // not announced: the next look still sees the change
	}
	switch {
	case slices.ContainsFunc(next.Nodes, func(node string) bool { return !slices.Contains(prev.Nodes, node) }):
		j.log.Error("tenants lost the path to the platform after a network change", "alert", "tenant_path_lost",
			"serviceId", es.ID, "service", es.Name, "nodes", next.Nodes, "reason", next.Reason)
		j.providerAudit(es, auditTenantPathLost, audit.OutcomeFailure, next.Reason, now, nil)
	case next.OK && len(prev.Nodes) > 0:
		j.log.Info("no node is left on which tenants lost the path to the platform", "serviceId", es.ID, "service", es.Name, "nodes", prev.Nodes)
		j.providerAudit(es, auditTenantPathRestored, audit.OutcomeSuccess, "", now, nil)
	}
}

// tenantWorkers are the workers of the tenant clusters of every enabled Kubernetes provider of services. all is false when
// one of them could not be read or is disabled.
func (j *Job) tenantWorkers(ctx context.Context, services []externalservice.ExternalService) (workers []kamaji.Worker, all bool) {
	ctx, cancel := context.WithTimeout(ctx, tenantPathRead)
	defer cancel()
	found, errs, off := make([][]kamaji.Worker, len(services)), make([]error, len(services)), false
	var wg sync.WaitGroup
	for i := range services {
		if !services[i].IsKamaji() {
			continue
		}
		if services[i].IsDisabled() { // not asked; its clusters go on running, so their workers are not known to be gone
			off = true
			continue
		}
		ks, err := j.kamajiFor(&services[i])
		if err != nil {
			errs[i] = err
			continue
		}
		wg.Go(func() { found[i], errs[i] = ks.Workers(ctx) })
	}
	wg.Wait()
	all = !off
	for i, err := range errs {
		if err != nil {
			all = false
			j.log.Warn("syncjob: read the workers of tenant clusters for the tenants' path", "serviceId", services[i].ID, "err", err)
		}
	}
	return slices.Concat(found...), all
}

// lostPaths are the Proxmox nodes on which not one worker reports to its API server although its server runs, and at
// least one stopped after an apply of applied. A node of was stays one until a worker there reports, or until none is
// left there: a server that is stopped or on a node that is down counts as left, and a worker without a server (it is
// being replaced, or its node is down for long) may be on any node. all: every Kubernetes provider was read.
// ponytail: one worker alone on a node that fails by itself minutes after an apply reads the same; the text says probably.
func lostPaths(applied externalservice.PVENetworkApplied, was []string, workers []kamaji.Worker, page []pve.ClusterResource, all bool) []string {
	servers := map[string]pve.ClusterResource{}
	for _, vm := range page {
		servers[vm.Name] = vm
	}
	reports, stopped, left := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, w := range workers {
		vm, found := servers[w.Name]
		if !found {
			all = all && w.Reports
			continue
		}
		left[vm.Node] = true
		if vm.Status != "running" || vm.NodeDown {
			continue
		}
		reports[vm.Node] = reports[vm.Node] || w.Reports
		if w.Silent && !w.Since.Before(applied.Since) && w.Since.Before(applied.At.Add(externalservice.PVENetworkWindow)) {
			stopped[vm.Node] = true
		}
	}
	out := []string{}
	for node := range stopped {
		if !reports[node] {
			out = append(out, node)
		}
	}
	for _, node := range was {
		if !stopped[node] && !reports[node] && (left[node] || !all) {
			out = append(out, node)
		}
	}
	slices.Sort(out)
	return out
}

func tenantPathReason(applied time.Time, nodes []string) string {
	return fmt.Sprintf("after the network change of %s the workers of tenant clusters on node %s stopped reporting to their API servers, and none there reports now, although their servers run. "+
		"The path from tenants to the platform is probably closed there, for databases too. A network apply can take the node's leg off the platform bridge: "+
		"look on the node with ip rule show and ip route show table 140. If the rule 1401 is there and table 140 is empty, the leg is gone: run the node leg command on that node (Managed services, step 3) and leave the address empty. "+
		"When the installer built the services cluster, take the command from docs/managed-services.md, \"The path from tenants to the platform\"",
		applied.UTC().Format("2006-01-02 15:04 MST"), strings.Join(nodes, ", "))
}
