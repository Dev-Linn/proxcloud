package platformlife

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
)

// roomAnnotation marks the Application of the installed Kamaji that an upgrade gave the resources of the BOM of this
// release. A Retry then waits for the controller as the first run did. The wave that moves Kamaji takes it off.
const roomAnnotation = "proxcloud.io/room-for-release"

// kamajiRoom gives the installed Kamaji controller the resources the target BOM names, and waits until it is available.
// Everything up to the wave that moves Kamaji needs the installed controller: the note of what the tenants run on, the
// gate after each wave and the growth of etcd. With the limits of its chart it restarts in a loop (#1094), and the run
// then waited for it to its deadline.
//
// The Application is applied as the installed BOM renders it, with only the resources replaced: the same version, so no
// API server of a tenant is replaced. Nothing is done when its limits are there or larger already, or once the
// Application has left the installed version: Kamaji never goes back.
func (x *acq) kamajiRoom(ctx context.Context, seed, wl *kamajik8s.Client) error {
	if x.from == nil || x.receipt().KamajiRoom {
		return nil
	}
	kamaji := func(c Component) bool { return c.Cluster == ClusterWorkload && c.Name == "kamaji" }
	from := x.from.For(x.in.Spec)
	was, to := slices.IndexFunc(from.Components, kamaji), slices.IndexFunc(x.bom.Components, kamaji)
	if was < 0 || to < 0 || from.Components[was].Chart.Version == x.bom.Components[to].Chart.Version {
		return nil
	}
	a := appOf{c: from.Components[was]}
	live, err := seed.GetApplication(ctx, argoNamespace, applicationName(a.c))
	if err != nil {
		return classify(CodeSeedAPIUnreachable, err)
	}
	if str(live, "spec", "source", "targetRevision") != a.c.Chart.Version {
		return nil
	}
	target, _ := x.bom.Components[to].Values["resources"].(map[string]any)
	resources, enough := withRoom(dig(live, "spec", "source", "helm", "valuesObject", "resources"), target)
	if enough && str(live, "metadata", "annotations", roomAnnotation) == "" {
		return nil
	}
	objs, err := Applications(from, x.renderInput())
	if err != nil {
		return permanent(CodeComponentUnhealthy, "The Application of the installed Kamaji could not be rendered: %s", clip(err.Error()))
	}
	a.obj = objs[slices.IndexFunc(objs, func(o map[string]any) bool { return str(o, "metadata", "name") == applicationName(a.c) })]
	if !enough {
		a.obj["metadata"].(map[string]any)["annotations"] = map[string]any{roomAnnotation: x.bom.Release}
		dig(a.obj, "spec", "source", "helm", "valuesObject").(map[string]any)["resources"] = resources
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := seed.ApplyApplication(ctx, a.obj); err != nil {
			return classify(CodeComponentUnhealthy, err)
		}
	}
	live, state, detail, ok, err := x.settled(ctx, seed, a)
	if err != nil {
		return err
	}
	if !ok && live != nil {
		if _, err := x.resync(ctx, seed, a, live, false, CodeComponentUnhealthy, detail); err != nil {
			return err
		}
	}
	d, err := wl.GetCR(ctx, "apps", "v1", "deployments", a.c.Namespace, a.c.Name)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	down := unavailable(d)
	if !ok || down != "" {
		why := a.name() + " is " + state
		if down != "" {
			why += ", Deployment " + a.c.Namespace + "/" + a.c.Name + ": " + down
		}
		return waiting(CodeComponentUnhealthy, "Waiting for the installed Kamaji controller (%s) to be available with the CPU and memory limits of release %s, which this run gave it: "+
			"the upgrade needs it before it is replaced. %s. %s", a.c.Chart.Version, x.bom.Release, why, clip(strings.TrimSuffix(detail, "; ")))
	}
	return x.recordReceipt(ctx, func(r *StageReceipt, in *Installation, _ *Secrets) {
		r.KamajiRoom = true
		if b := in.Status.TenantsDownBefore; b != nil { // noted by an earlier run, while the controller was down
			before := exceptKamaji(*b)
			in.Status.TenantsDownBefore = &before
		}
	})
}

// exceptKamaji is a note of what was down before the upgrade without the Kamaji controller: a run that saw it available
// must not go on without it.
func exceptKamaji(down []string) []string {
	return slices.DeleteFunc(append([]string{}, down...), func(d string) bool { return strings.HasPrefix(d, "Operator kamaji-system/kamaji (") })
}

// withRoom is target with each limit that live has larger already, and whether live has all of them. A limit that live
// does not name is the chart's default, and not enough.
func withRoom(live any, target map[string]any) (resources map[string]any, enough bool) {
	limits, _ := target["limits"].(map[string]any)
	limits, enough = maps.Clone(limits), true
	for key, parse := range map[string]func(any) (int64, bool){"cpu": sandbox.ParseCPUMilli, "memory": sandbox.ParseMemBytes} {
		want, named := parse(limits[key])
		if !named {
			continue
		}
		if have, ok := parse(dig(live, "limits", key)); ok && have >= want {
			limits[key] = dig(live, "limits", key)
		} else {
			enough = false
		}
	}
	resources = maps.Clone(target)
	if limits != nil {
		resources["limits"] = limits
	}
	return resources, enough
}
