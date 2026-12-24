package platformlife

// machines.go: what a stage sees of a cluster's machines while it waits for them. The platform cluster's own machines are
// Machines on the seed (stage cluster), those of the separate sandbox cluster are on the platform cluster (sandboxCluster);
// both waits read them here.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// machineLook is one look at the machines of a cluster: what the settings ask for and what Cluster API reports.
type machineLook struct {
	cluster, on string // the cluster, and the one that holds its Machines, for a message
	token       string // the cluster's own Proxmox token; "" is the one of the settings
	groups      []NodeGroup
	rendered    []string // machineDeployments: the ones the settings name
	mds, kcps   []map[string]any
	machines    []map[string]any
	infra       []map[string]any // the ProxmoxMachines
	vmids       map[string]int
	synced      bool // ArgoCD has put the settings on the cluster (applied)
	ready       bool // see machinesOf
}

// machineState is what a machineLook says: how many machines the groups ask for, how many are Running, how many are to be
// replaced, what has not settled, one item for each machine, the errors of those that are not Running, and the first
// machine CAPMOX gave up on that the settings need.
type machineState struct {
	total, running, left int
	moving               []string
	items                []StageItem
	note                 string
	failed               error
}

func (l machineLook) read() (out machineState) {
	out.total, out.moving = machinesOf(l.groups, groupsOf(l.cluster, l.mds), l.ready)
	conds := map[string]map[string]any{} // a ProxmoxMachine's name → its VirtualMachineProvisioned condition
	cloned := map[string]string{}        // → the template it was made from
	for _, pm := range l.infra {
		conds[str(pm, "metadata", "name")], cloned[str(pm, "metadata", "name")] = cond(pm, vmProvisioned), str(pm, "metadata", "annotations", clonedFrom)
	}
	asked := map[string]string{} // a MachineDeployment or the KubeadmControlPlane → the machine template it names now
	for _, md := range l.mds {
		asked[str(md, "metadata", "name")] = str(md, "spec", "template", "spec", "infrastructureRef", "name")
	}
	for _, k := range l.kcps {
		asked[str(k, "metadata", "name")] = str(k, "spec", "machineTemplate", "spec", "infrastructureRef", "name")
		if _, current, _, _ := ownerState(k); !current {
			out.moving = append(out.moving, "control plane (machines being built or replaced)")
		}
	}
	// The counts can still be those of the machines before: only the template tells. A machine without the annotation is
	// no old one, as for Cluster API (controlplane/kubeadm/internal/filters.go at v1.12.11).
	outdated := func(m map[string]any) bool {
		from, want := cloned[str(m, "spec", "infrastructureRef", "name")], asked[ownerOf(m)]
		return from != "" && want != "" && from != want
	}
	// Cluster API is taking it away, with its MachineDeployment (its node left the group) or alone.
	leaving := func(m map[string]any) bool {
		owner := ownerOf(m)
		return str(m, "metadata", "deletionTimestamp") != "" || (owner != "" && owner != l.cluster+"-cp" && !slices.Contains(l.rendered, owner))
	}
	runs := map[string]int{} // the machines of each owner that are Running
	old := map[string]int{}  // the machines of each owner that are to be replaced
	for _, m := range l.machines {
		if str(m, "status", "phase") == "Running" {
			runs[ownerOf(m)]++
		}
		if outdated(m) {
			old[ownerOf(m)]++
			out.left++
		}
	}
	if out.left > 0 {
		out.moving = append(out.moving, fmt.Sprintf("%d of %d machines are of an earlier size", out.left, len(l.machines)))
	}
	// The autoscaler removes it, and its MachineDeployment has its share of the minimum without it. Not while machines of an
	// earlier size are left beside it: then it is the replacement of one of them, and nothing goes on without it.
	spared := func(m map[string]any) bool {
		owner := ownerOf(m)
		return old[owner] == 0 && slices.ContainsFunc(l.groups, func(g NodeGroup) bool {
			i := slices.Index(g.Nodes, strings.TrimPrefix(owner, l.cluster+"-"+g.Name+"-"))
			return scaled(g) && i >= 0 && runs[owner] >= evenShare(g.floor(), len(g.Nodes), i)
		})
	}
	for _, m := range l.machines {
		name, phase := str(m, "metadata", "name"), str(m, "status", "phase")
		msg := str(m, "status", "failureMessage")
		if msg == "" {
			msg = str(m, "status", "deprecated", "v1beta1", "failureMessage")
		}
		c := conds[str(m, "spec", "infrastructureRef", "name")]
		step := strings.TrimSuffix(str(c, "reason")+": "+str(c, "message"), ": ")
		if msg == "" && capmoxGaveUp(c) {
			msg = step
		}
		item := StageItem{ID: name, State: phase, Message: vmText(l.vmids[name])}
		if phase == "Running" {
			out.running++
		} else if msg == "" {
			text := "" // the step CAPMOX is at, with its error when it has one
			if str(c, "status") == "False" {
				text = step
			}
			// CAPMOX calls a VM provisioned once it runs and has its addresses (the chart sets skipCloudInitStatus): what
			// keeps it from joining after that (kubeadm, the API address, etcd) is on the Machine's Ready condition,
			// which sums up BootstrapConfigReady, InfrastructureReady and NodeHealthy.
			// A machine that goes says there only that it is drained: the pod that holds the drain is on Deleting.
			if gone := deletingStep(m); str(m, "metadata", "deletionTimestamp") != "" && gone != "" {
				text = "being removed: " + gone
			} else if r := cond(m, "Ready"); str(c, "message") == "" && str(r, "status") != "True" && str(r, "message") != "" {
				text = strings.TrimPrefix(text+"; Cluster API: "+str(r, "reason")+": "+oneLine(str(r, "message")), "; ")
			}
			if text != "" {
				item.Message = clip(item.Message + ": " + text)
				if text != str(c, "reason") { // a step alone is in the item only
					out.note += fmt.Sprintf(" %s (%s): %s", name, vmText(l.vmids[name]), text)
				}
			}
		}
		if phase == "Failed" || msg != "" {
			item.State, item.Message = "Failed", clip(item.Message+": "+msg)
			// Cluster API takes a machine given up away when the settings no longer ask for its size: a size set back, or
			// to one that fits, is a way out.
			why := ""
			switch {
			case pveAuthFailure(msg): // no machine can be made, whatever the settings say
			case !l.synced:
				why = "It counts once ArgoCD has synced these settings."
			case leaving(m):
				why = "Cluster API is removing it."
			case outdated(m):
				why = "It is of an earlier size, and Cluster API removes it."
			case spared(m):
				why = "Its group has its minimum on that node without it, and the autoscaler removes it."
			}
			if why != "" {
				out.note += fmt.Sprintf(" %s (%s) failed: %s. %s", name, vmText(l.vmids[name]), clip(msg), why)
				out.items = append(out.items, item)
				continue
			}
			// CodeCAPMOXAuthFailed tells the operator to paste the token of the settings again: no help for another one.
			code, cause := CodeMachineFailed, "correct the cause"
			if pveAuthFailure(msg) && l.token == "" {
				code = CodeCAPMOXAuthFailed
			} else if pveAuthFailure(msg) {
				cause = fmt.Sprintf("Proxmox refuses %s, this cluster's own token and not the one in the settings; give it the rights it lacks "+
					"(docs/proxmox-permissions.md, \"Sandboxes on the managed platform\")", l.token)
			}
			advice := fmt.Sprintf("%s, delete the Machine on %s (kubectl -n %s delete machine %s; Cluster API makes a new one), then Retry.", cause, l.on, l.cluster, name)
			if strings.Contains(msg, "expected VM name to match") { // internal/service/vmservice/find.go at v0.9.2
				advice = fmt.Sprintf("VM %d is another VM, not this machine's. Do not delete the Machine as it is: CAPMOX then deletes the VM at that VMID. "+
					"Look in Proxmox whose VM %d is; ProxmoxMachine %s must no longer name it (spec.virtualMachineID) before its Machine is deleted.",
					l.vmids[name], l.vmids[name], str(m, "spec", "infrastructureRef", "name"))
			}
			if out.failed == nil {
				out.failed = permanent(code, "Machine %s (%s) failed: %s. CAPMOX does not try this machine again: %s", name, vmText(l.vmids[name]), clip(msg), advice)
			}
		}
		out.items = append(out.items, item)
	}
	return out
}

// deletingStep is what Cluster API says of a machine it removes: the step it is at and, of a drain that waits, the pods
// that hold it. "" when it says nothing.
func deletingStep(m map[string]any) string {
	d := cond(m, "Deleting")
	return strings.Trim(str(d, "reason")+": "+oneLine(str(d, "message")), ": ")
}

// drainedDatabases names the customers' databases whose pods hold the drain of a machine, for the message of a stage that
// waits for it. "" when no disruption budget holds one, or the platform cluster does not say whose it is.
func (x *acq) drainedDatabases(ctx context.Context, seed *kamajik8s.Client, machines []map[string]any) string {
	held := ""
	for _, m := range machines {
		if str(m, "metadata", "deletionTimestamp") == "" {
			continue
		}
		// Cluster API lists the pods with one line for each reason (internal/controllers/machine/drain/drain.go at v1.12.11): a
		// pod that is only stopping stands beside the one a budget holds, and its database holds nothing.
		for line := range strings.Lines(str(cond(m, "Deleting"), "message")) {
			if strings.Contains(line, "disruption budget") {
				held += " " + line
			}
		}
	}
	if held == "" {
		return ""
	}
	wl, err := x.workload(ctx, seed)
	if err != nil || wl == nil {
		return ""
	}
	names := databasesIn(ctx, customerApplications(ctx, wl), x.r.ProjectName, held)
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf(" The drain waits for the disruption budget of %s. A database of one instance on a chart before 0.5.2 never lets its machine go: "+
		"tell its owner that it restarts, then bump its chart (docs/managed-dbaas.md, \"Chart pin / platform update\"), and this run goes on by itself.", strings.Join(names, ", "))
}

// customerApplications are the Applications of the customers' databases, for databasesIn: nil when they cannot be read, and
// a message then has the generated name alone.
func customerApplications(ctx context.Context, wl *kamajik8s.Client) []map[string]any {
	apps, _ := wl.ListApplications(ctx, argoNamespace, tenantSelector)
	return apps
}

// databasesIn are the databases of apps (customerApplications) that text names by the names of their pods or budgets, as their owners know
// them. The name a database has on the cluster is made by the portal and says nothing to an operator; the customer's
// name and the project are on its Application. projectName may be nil. An operator reads this, never a customer.
func databasesIn(ctx context.Context, apps []map[string]any, projectName func(context.Context, string) string, text string) (out []string) {
	for _, a := range apps {
		id, project := str(a, "metadata", "name"), str(a, "metadata", "labels", dbaas.LabelProject)
		if project == "" || str(a, "spec", "destination", "namespace") != dbaas.NamespaceFor(project) || !strings.Contains(text, id+"-") {
			continue
		}
		name := "database " + id
		if shown := str(a, "metadata", "annotations", dbaas.AnnotationDisplayName); shown != "" {
			name = fmt.Sprintf("database %q (%s)", shown, id)
		}
		of := project
		if projectName != nil {
			if shown := projectName(ctx, project); shown != "" {
				of = fmt.Sprintf("%q (%s)", shown, project)
			}
		}
		out = append(out, name+" of project "+of)
	}
	slices.Sort(out)
	return out
}
