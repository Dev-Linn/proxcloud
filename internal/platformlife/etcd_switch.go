package platformlife

// etcd_switch.go: how the API servers of a tenant cluster are replaced without refusing a new connection, and how a run gives all
// of them the three addresses of etcd, one cluster at a time.
//
// Kamaji starts a second set of API server pods, and the Deployment stops the first one as soon as the second is Ready. The
// old pods then close their port while the load balancers still send to them: under load that was about a hundred failed
// requests in each replacement. switchControlPlane moves the Service to the new pods first, by the hash of their template
// in its selector, and lets the Deployment stop the old ones when no EndpointSlice names them any more.
//
// An API server reaches the webhooks, aggregated APIs and kubelets of its cluster through konnectivity: its pod has a server to
// which an agent on each machine has to connect. An agent finds the servers by dialling the Service again and again
// (agentFlag). So the Service names the old pods alone while the new ones start, and an EndpointSlice of the run's own adds
// the new ones for the agents' port only (agentsReach): requests come to an API server when it can pass them on.
//
// Two writers have to keep still for that, and never both at once are let go:
//   - The Deployment is paused, but for the moment in which it makes the new pods. Those get a minReadySeconds that never ends, so
//     they do not count as available, and no old pod is stopped for them.
//   - Kamaji writes the Service's selector and the template at each look. It is paused (its own annotation) while the Deployment
//     goes on and while the selector names one set. While it is not, a change of the cluster's settings gets into the template
//     and starts nothing. New pods that take longer than startWait may need such a change: from then on it is let go.
//
// So a run that dies, wherever, leaves API servers that serve, until a run comes back.
//
// Kamaji asks for its pause once, at the start of a look. One that began before the pause can still write: the Service first,
// within a second or so. That is why the selector is read again leaveWait later, before the old pods go.
//
// What is half way is found on the cluster: the annotation etcdPausedMark on the TenantControlPlane says that a run has it.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	kamajiGroup, kamajiVersion = "kamaji.clastix.io", "v1alpha1"
	kamajiPaused               = "kamaji.clastix.io/paused"    // Kamaji leaves a TenantControlPlane with it alone, whatever its value
	kamajiName                 = "kamaji.clastix.io/name"      // on an API server's pod; the Service and the Deployment select by it
	kamajiPods                 = "kamaji.clastix.io/component" // =deployment on every API server's pod
	podHash                    = "pod-template-hash"           // on a ReplicaSet and its pods
	// etcdPausedMark says that a run has the TenantControlPlane until its API servers are replaced: markWaits while its turn has
	// not come, markSwitching from when it has. An annotation and not a label: the Cluster API provider writes the labels of
	// its own object over them at every look.
	etcdPausedMark           = "proxcloud.io/etcd-endpoints"
	markWaits, markSwitching = "paused", "switching"

	// holdSeconds is the minReadySeconds of the new pods until the old ones may stop: 68 years. A real time would end while a
	// machine is away or no run looks. The API server wants the progress deadline above it; the largest one means none.
	holdSeconds = math.MaxInt32 - 1
	// leaveWait is how long an old pod still serves after the last EndpointSlice without it: every kube-proxy and load
	// balancer has read the change by then.
	leaveWait = 5 * time.Second
	// startWait is how long the new pods have to get Ready, from when they were made, and then to be found by the agents, from when
	// those can look.
	startWait = 5 * time.Minute
	// shutdownFlag is for the replacements no run makes: the port closes only after the load balancers know. No flag helps a
	// connection that is held (apiserver 1.34 to 1.37): the server sends its GOAWAY in the moment it also stops to take
	// requests. One that crosses it is not taken, or gets 503 with Retry-After, and client-go repeats it. With
	// --shutdown-send-retry-after the answer is 429, to every request until the last one in flight has ended, and
	// --goaway-chance moves only the connections that send many.
	shutdownFlag = "--shutdown-delay-duration=10s"
	// agentFlag makes a konnectivity agent (0.34 to 0.37) look for servers for as long as it runs, once a second. Without it an
	// agent that has as many as there are replicas looks no further, and new API servers have none until old ones stop.
	agentFlag = "--sync-forever=true"
	// The port of the agents in the Service, and where a konnectivity server says that it has one (Kamaji's constants).
	agentPort, agentHealth = "konnectivity-server", 8134
)

// nsName names a TenantControlPlane, or a Deployment of one.
func nsName(o map[string]any) string {
	return str(o, "metadata", "namespace") + "/" + str(o, "metadata", "name")
}

func annotated(o map[string]any, key string) bool {
	a, _ := dig(o, "metadata", "annotations").(map[string]any)
	_, has := a[key]
	return has
}

// etcdServers are the etcd addresses the API server of a pod (or a pod template) is started with.
func etcdServers(spec any) []string {
	containers, _ := dig(spec, "containers").([]any)
	for _, c := range containers {
		if dig(c, "name") != "kube-apiserver" {
			continue
		}
		for _, field := range []string{"command", "args"} {
			list, _ := dig(c, field).([]any)
			for _, a := range list {
				arg, _ := a.(string)
				if urls, ok := strings.CutPrefix(arg, "--etcd-servers="); ok {
					return strings.Split(urls, ",")
				}
			}
		}
	}
	return nil
}

// oneEndpoint names the tenant clusters with a Ready API server that knows the first etcd member and no other. A cluster
// without a Ready one has nothing to lose, and holds nobody.
func (s *etcdStore) oneEndpoint(ctx context.Context) ([]string, error) {
	pods, err := s.wl.ListPodsAllNamespaces(ctx, kamajiPods+"=deployment")
	if err != nil {
		return nil, classify(CodeWorkloadUnreachable, err)
	}
	var out []string
	for _, p := range pods {
		if u := etcdServers(p["spec"]); condition(p, "Ready") == "True" && dig(p, "metadata", "deletionTimestamp") == nil && slices.Equal(u, []string{"https://" + etcdClient(s.c.Namespace, 0)}) {
			out = append(out, str(p, "metadata", "namespace")+"/"+cmp.Or(str(p, "metadata", "labels", kamajiName), str(p, "metadata", "name")))
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// storeAddresses are the endpoints of Kamaji's DataStore.
func (s *etcdStore) storeAddresses(ctx context.Context) ([]string, error) {
	ds, err := s.wl.GetClusterScoped(ctx, kamajiGroup, kamajiVersion, "datastores", defaultDatastore)
	if err != nil {
		return nil, classify(CodeWorkloadUnreachable, err)
	}
	list, _ := dig(ds, "spec", "endpoints").([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		v, _ := e.(string)
		out = append(out, v)
	}
	return out, nil
}

// endpoints puts the final Application in place and gives every tenant API server the three addresses. Kamaji answers a
// changed DataStore by replacing the API servers of all clusters at once, so all are paused first and let go one after
// the other. The template of etcd's own pods may change with the Application: the partition holds every member until roll.
func (s *etcdStore) endpoints(ctx context.Context) error {
	x := s.x
	if err := s.knownAddresses(ctx); err != nil { // again: the look began minutes ago
		return err
	}
	last, err := s.isFinal()
	if err != nil {
		return err
	}
	if !last {
		if err := s.partition(ctx, etcdThree); err != nil {
			return err
		}
	}
	addresses, err := s.storeAddresses(ctx)
	if err != nil {
		return err
	}
	three := s.clients(0, 1, 2)
	if !slices.Equal(addresses, three) {
		for range 5 { // a cluster made meanwhile is paused too
			tcps, err := tenantControlPlanes(ctx, s.wl)
			if err != nil {
				return err
			}
			tcps = slices.DeleteFunc(tcps, func(t map[string]any) bool { return annotated(t, kamajiPaused) || deleting(t) })
			if len(tcps) == 0 {
				break
			}
			for _, t := range tcps {
				if err := x.check(ctx); err != nil {
					return err
				}
				// The name first, so that a run that ends right after the pause says so.
				if err := x.recordEtcd(ctx, func(e *EtcdStatus) {
					if !slices.Contains(e.Paused, nsName(t)) {
						e.Paused = append(slices.Clone(e.Paused), nsName(t))
					}
				}); err != nil {
					return err
				}
				if err := annotateTCP(ctx, s.wl, t, map[string]any{kamajiPaused: "true", etcdPausedMark: markWaits}); err != nil {
					_, _ = x.pausedControlPlanes(ctx, s.wl) // the record then names the ones that are paused, and no other
					return err
				}
			}
		}
	}
	marked, err := x.pausedControlPlanes(ctx, s.wl)
	if err != nil {
		return err
	}
	if err := x.keepSwitching(ctx, func(key string) bool {
		return slices.ContainsFunc(marked, func(t map[string]any) bool { return nsName(t) == key })
	}); err != nil {
		return err
	}
	if err := s.apply(ctx, RenderEtcd{Members: etcdThree, Existing: x.etcdRecord().Existing, Endpoints: true}); err != nil {
		return err
	}
	if addresses, err = s.storeAddresses(ctx); err != nil {
		return err
	}
	if !slices.Equal(addresses, three) {
		return etcdWait("Waiting for the three addresses of etcd in Kamaji's DataStore.")
	}
	if len(marked) > 0 {
		if err := x.etcdStep(ctx, "endpoints", fmt.Sprintf("The API servers of %d tenant clusters are replaced one cluster at a time, to know all three members.", len(marked))); err != nil {
			return err
		}
	}
	for _, t := range marked {
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := s.release(ctx, t, three, nil); err != nil {
			return err
		}
	}
	return nil
}

// isFinal: the Application is at the render with three members and the DataStore.
func (s *etcdStore) isFinal() (bool, error) {
	a, err := s.x.etcdApp(RenderEtcd{Members: etcdThree, Existing: s.x.etcdRecord().Existing, Endpoints: true})
	return err == nil && sameJSON(dig(s.app, "spec", "source"), dig(a.obj, "spec", "source")), err
}

// knownAddresses stops the run before it changes the store when Kamaji's DataStore does not say where the tenant API servers
// find etcd: they could then not be told apart from ones that know every member. After the final render it is ArgoCD's to
// write, and without a tenant cluster it says nothing yet.
func (s *etcdStore) knownAddresses(ctx context.Context) error {
	if last, err := s.isFinal(); err != nil || last {
		return err
	}
	addresses, err := s.storeAddresses(ctx)
	if err != nil || slices.Equal(addresses, s.clients(0)) || slices.Equal(addresses, s.clients(0, 1, 2)) {
		return err
	}
	if len(addresses) == 0 {
		if tcps, err := tenantControlPlanes(ctx, s.wl); err != nil || len(tcps) == 0 {
			return err
		}
	}
	return etcdStop("Kamaji's DataStore %s should name %s and names %s: somebody changed or deleted it. Put it back, then Retry. Nothing was changed.",
		defaultDatastore, s.clients(0)[0], cmp.Or(strings.Join(addresses, ", "), "nothing"))
}

// finishSwitches comes right after kamajiRoom in stage 9: the replacements a run left half way. Such a cluster has two sets of API
// servers, for which Kamaji reports Unknown and Kubernetes an unavailable Deployment, so every gate behind a wave would wait
// for it, and only this ends it. A cluster that cannot be finished holds an upgrade, as those gates do, and no other apply.
func (x *acq) finishSwitches(ctx context.Context, wl *kamajik8s.Client) error {
	c := etcdComponent(x.bom)
	if c == nil {
		return nil
	}
	err := x.again(ctx, func(ctx context.Context) error {
		marked, err := x.pausedControlPlanes(ctx, wl)
		if err != nil {
			return err
		}
		marked = slices.DeleteFunc(marked, func(t map[string]any) bool { return !switching(t) })
		if err := x.keepSwitching(ctx, func(key string) bool {
			return slices.ContainsFunc(marked, func(t map[string]any) bool { return nsName(t) == key })
		}); err != nil || len(marked) == 0 {
			return err
		}
		s := &etcdStore{x: x, wl: wl, c: *c}
		addresses, err := s.storeAddresses(ctx)
		if err != nil {
			return err
		}
		apps, err := wl.ListApplications(ctx, argoNamespace, tenantSelector)
		if err != nil && !kamajik8s.NotFound(err) {
			return classify(CodeWorkloadUnreachable, err)
		}
		for _, t := range marked {
			// The autoscaler's change may be on its way too (controlPlaneRequests).
			var asked func(d map[string]any) bool
			if slices.ContainsFunc(apps, func(a map[string]any) bool { return planeKey(a) == nsName(t) && requestsPatched(a) && !deleting(a) }) {
				asked = templateRequests
			}
			if err := s.release(ctx, t, addresses, asked); err != nil {
				return err
			}
		}
		return nil
	})
	if x.from == nil && isWait(err) {
		return nil
	}
	return err
}

// switching: a run has begun to replace the API servers of t.
func switching(t map[string]any) bool {
	return str(t, "metadata", "annotations", etcdPausedMark) == markSwitching
}

func deleting(o map[string]any) bool { return dig(o, "metadata", "deletionTimestamp") != nil }

// release replaces the API servers of one cluster by ones that know the etcd addresses, and lets Kamaji have it again. asked
// is what else the new ones must have (nil: nothing).
func (s *etcdStore) release(ctx context.Context, t map[string]any, addresses []string, asked func(d map[string]any) bool) error {
	ns, name := str(t, "metadata", "namespace"), str(t, "metadata", "name")
	var want []string
	for _, a := range addresses {
		want = append(want, "https://"+a)
	}
	if err := s.x.switchControlPlane(ctx, s.wl, ns, name, func(context.Context) error { return nil }, func(d map[string]any) bool {
		return slices.Equal(etcdServers(dig(d, "spec", "template", "spec")), want) && (asked == nil || asked(d))
	}); err != nil {
		return err
	}
	return s.x.etcdStep(ctx, "cluster "+nsName(t), fmt.Sprintf("%s runs with the addresses of etcd; %d tenant clusters are left.", nsName(t), len(s.x.etcdRecord().Paused)))
}

// controlPlaneArgs gives a control plane the two arguments a replacement needs, in one write and before Kamaji makes the new
// template: the API servers shutdownFlag, for the later replacements no run makes, and the konnectivity agents agentFlag,
// without which agentsReach has nothing to wait for. A list that is there already is the cluster's own and stays.
func controlPlaneArgs(ctx context.Context, wl *kamajik8s.Client, ns, name string) error {
	const provider, version, plural = "controlplane.cluster.x-k8s.io", "v1alpha2", "kamajicontrolplanes"
	kcp, err := wl.GetCR(ctx, provider, version, plural, ns, name)
	if err != nil || kcp == nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	add := map[string]any{}
	if args, _ := dig(kcp, "spec", "apiServer", "extraArgs").([]any); len(args) == 0 {
		add["apiServer"] = map[string]any{"extraArgs": []any{shutdownFlag}}
	}
	if args, _ := dig(kcp, "spec", "addons", "konnectivity", "agent", "extraArgs").([]any); len(args) == 0 && dig(kcp, "spec", "addons", "konnectivity") != nil {
		add["addons"] = map[string]any{"konnectivity": map[string]any{"agent": map[string]any{"extraArgs": []any{agentFlag}}}}
	}
	if len(add) > 0 {
		if kcp, err = wl.MergePatchCR(ctx, provider, version, plural, ns, name, map[string]any{"spec": add}); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	t, err := wl.GetTenantControlPlane(ctx, ns, name)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	if !sameJSON(dig(kcp, "spec", "apiServer", "extraArgs"), dig(t, "spec", "controlPlane", "deployment", "extraArgs", "apiServer")) ||
		!sameJSON(dig(kcp, "spec", "addons", "konnectivity", "agent", "extraArgs"), dig(t, "spec", "addons", "konnectivity", "agent", "extraArgs")) {
		return waiting(CodeTenantsUnhealthy, "Waiting for the Cluster API provider to pass the arguments of %s/%s on.", ns, name)
	}
	return nil
}

func annotateTCP(ctx context.Context, wl *kamajik8s.Client, t map[string]any, annotations map[string]any) error {
	_, err := wl.MergePatchCR(ctx, kamajiGroup, kamajiVersion, "tenantcontrolplanes", str(t, "metadata", "namespace"), str(t, "metadata", "name"),
		map[string]any{"metadata": map[string]any{"annotations": annotations}})
	if kamajik8s.NotFound(err) { // deleted since the list
		return nil
	}
	return classify(CodeWorkloadUnreachable, err)
}

// tenantControlPlanes are the ones on the platform's DataStore, by name.
func tenantControlPlanes(ctx context.Context, wl *kamajik8s.Client) ([]map[string]any, error) {
	list, err := wl.ListCRsAllNamespaces(ctx, kamajiGroup, kamajiVersion, "tenantcontrolplanes", "")
	if err != nil && !kamajik8s.NotFound(err) {
		return nil, classify(CodeWorkloadUnreachable, err)
	}
	list = slices.DeleteFunc(list, func(t map[string]any) bool {
		return cmp.Or(str(t, "spec", "dataStore"), defaultDatastore) != defaultDatastore
	})
	slices.SortFunc(list, func(a, b map[string]any) int { return strings.Compare(nsName(a), nsName(b)) })
	return list, nil
}

// pausedControlPlanes are the ones a run has paused and not finished, and notes them in the record for its reader. One that
// was deleted meanwhile is let go at once: Kamaji finishes no deletion of a paused one, and its API servers would run on
// with the one address they know.
func (x *acq) pausedControlPlanes(ctx context.Context, wl *kamajik8s.Client) ([]map[string]any, error) {
	all, err := tenantControlPlanes(ctx, wl)
	if err != nil {
		return nil, err
	}
	var list []map[string]any
	var names []string
	for _, t := range all {
		switch {
		case !annotated(t, etcdPausedMark):
		case deleting(t):
			if err := annotateTCP(ctx, wl, t, map[string]any{kamajiPaused: nil, etcdPausedMark: nil}); err != nil {
				return nil, err
			}
		default:
			list, names = append(list, t), append(names, nsName(t))
		}
	}
	if !slices.Equal(names, x.etcdRecord().Paused) {
		return list, x.recordEtcd(ctx, func(e *EtcdStatus) { e.Paused = names })
	}
	return list, nil
}

// freeDeletedPlanes lets a control plane in deletion go that a stopped run left paused, where a stage waits for the deletion.
func (x *acq) freeDeletedPlanes(ctx context.Context, seed *kamajik8s.Client) error {
	wl, err := x.workload(ctx, seed)
	if err != nil || wl == nil {
		return err
	}
	_, err = x.pausedControlPlanes(ctx, wl)
	return err
}

// pausedNote is what a run that did not succeed says of the clusters it leaves with a mark ("": none). The one it was at
// (inHand) is no longer kept from its owner, and its settings are often what it waits for.
func (in *Installation) pausedNote(inHand []string) string {
	if in.Status.Etcd == nil {
		return ""
	}
	var note []string
	at, wait := []string{}, []string{}
	for _, n := range in.Status.Etcd.Paused {
		if slices.Contains(inHand, n) {
			at = append(at, n)
		} else {
			wait = append(wait, n)
		}
	}
	if len(at) > 0 {
		note = append(note, fmt.Sprintf("The API servers of %s are half replaced: it serves, a setting that keeps the new ones from starting can be corrected now, and Retry takes it.", strings.Join(at, ", ")))
	}
	if len(wait) > 0 { // every name: nothing else shows them
		note = append(note, fmt.Sprintf("%d tenant clusters serve as before and cannot be changed or deleted until Retry: %s.", len(wait), strings.Join(wait, ", ")))
	}
	if slices.ContainsFunc(in.Status.Etcd.Paused, func(n string) bool { return strings.HasPrefix(n, SandboxClusterName+"/") }) {
		note = append(note, SandboxClusterName+" is the platform's own cluster for sandboxes: do not change the sandbox settings meanwhile.")
	}
	return strings.Join(note, " ")
}

// holdsCancel reports that the run stands where a Cancel has to wait: etcd has two voting members, or the API servers of a
// tenant cluster are being replaced. Both take a minute, and stopping there is worse than going on. The stage's deadline
// still ends the run.
func holdsCancel(run *Run, in *Installation, si int) bool {
	if si >= len(run.Stages) {
		return false
	}
	s := run.Stages[si]
	if s.StartedAt == nil || s.FinishedAt != nil {
		return false
	}
	return (s.ID == stageWorkloadPlatform && in.Status.Etcd != nil && in.Status.Etcd.Critical) || (s.Receipt != nil && len(s.Receipt.Switching) > 0)
}

// switchControlPlane replaces the API server pods of ns/name without refusing a new connection. prepare asks for
// the new template (controlPlaneArgs is asked for with it), and has says that the Deployment carries it; both again at every look. nil: only
// new pods are left and Kamaji has the cluster again, or it had no Ready one and only got the change. Otherwise it waits, like
// every step of a stage.
//
// Each look reads first and does the next thing (the head of this file says why in this order):
//  1. pause the Deployment, let Kamaji write the new template
//  2. pause Kamaji, name the old pods alone in the Service (serveOnly), let the Deployment make the new ones, held
//  3. pause the Deployment again until every new pod is Ready. After startWait let Kamaji go meanwhile: somebody who corrects
//     the setting that keeps them from starting gets back to 2
//  4. pause Kamaji, wait for the agents (agentsReach), name the new pods alone in the Service, and end the hold: the Deployment
//     stops the old ones
//  5. when they are gone let Kamaji go, which writes its own selector, and then the Deployment
func (x *acq) switchControlPlane(ctx context.Context, wl *kamajik8s.Client, ns, name string, prepare func(context.Context) error, has func(d map[string]any) bool) error {
	key := ns + "/" + name
	wait := func(format string, a ...any) error {
		return waiting(CodeTenantsUnhealthy, "API servers of "+key+": "+format, a...)
	}
	t, err := wl.GetTenantControlPlane(ctx, ns, name)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	d, err := wl.GetCR(ctx, "apps", "v1", "deployments", ns, name)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	if !owned(d, t) { // somebody else's, in place of one that is gone: Kamaji says so, and no run writes to it
		d = nil
	}
	svc, err := wl.GetService(ctx, ns, name)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	pods, err := apiServerPods(ctx, wl, ns, name)
	if err != nil {
		return err
	}
	kamajiGoes := func(on bool) error {
		if annotated(t, kamajiPaused) != on {
			return nil
		}
		return annotateTCP(ctx, wl, t, map[string]any{kamajiPaused: map[bool]any{true: nil, false: "true"}[on]})
	}
	done := func() error {
		if err := dropAgentSlice(ctx, wl, ns, name); err != nil {
			return err
		}
		if err := annotateTCP(ctx, wl, t, map[string]any{kamajiPaused: nil, etcdPausedMark: nil}); err != nil {
			return err
		}
		if slices.Contains(x.etcdRecord().Paused, key) {
			if err := x.recordEtcd(ctx, func(e *EtcdStatus) {
				e.Paused = slices.DeleteFunc(slices.Clone(e.Paused), func(n string) bool { return n == key })
			}); err != nil {
				return err
			}
		}
		return x.recordSwitching(ctx, key, false)
	}
	if !switching(t) {
		if err := x.check(ctx); err != nil {
			return err
		}
		if annotated(t, kamajiPaused) && !annotated(t, etcdPausedMark) {
			return wait("somebody paused it (the annotation %s), and no run takes that back.", kamajiPaused)
		}
	}
	ask := func() error {
		args := controlPlaneArgs(ctx, wl, ns, name)
		if args != nil && !isWait(args) {
			return args
		}
		return cmp.Or(prepare(ctx), args)
	}
	if t == nil || d == nil || !switching(t) && !slices.ContainsFunc(pods, isReady) { // nobody is served: nothing to protect, and nothing to wait for
		if err := ask(); err != nil && !isWait(err) {
			return err
		}
		return done()
	}
	if !switching(t) && x.run.CancelRequested { // a Cancel that waits for another cluster's replacement starts no new one
		return wait("not started, because the run is being cancelled.")
	}
	if err := x.recordSwitching(ctx, key, true); err != nil {
		return err
	}
	if err := x.check(ctx); err != nil {
		return err
	}
	if !switching(t) {
		if err := annotateTCP(ctx, wl, t, map[string]any{etcdPausedMark: markSwitching}); err != nil {
			return err
		}
	}

	current, sets, err := replicaSets(ctx, wl, d)
	if err != nil {
		return err
	}
	want := int(numberOr(dig(d, "spec", "replicas"), 1))
	hash := str(current, "metadata", "labels", podHash) // "": no pods of this template were made yet
	made := current != nil && int(numberOr(dig(current, "spec", "replicas"), 0)) >= want
	up, old, oldReady, readyOf := 0, 0, 0, map[string]int{}
	for _, p := range pods {
		h := str(p, "metadata", "labels", podHash)
		if isReady(p) {
			readyOf[h]++
		}
		switch {
		case h != hash && !(deleting(p) && condition(p, "Ready") != "True"): // one that has stopped may stay listed on a machine that is away
			old++
			if isReady(p) {
				oldReady++
			}
		case h == hash && isReady(p):
			up++
		}
	}
	// deployment writes the three fields of the hold where they differ.
	deployment := func(paused bool, hold bool) error {
		if (dig(d, "spec", "paused") == true) == paused && (minReady(d) == holdSeconds) == hold && dig(d, "spec", "progressDeadlineSeconds") == float64(holdSeconds+1) {
			return nil
		}
		spec := map[string]any{"paused": paused, "minReadySeconds": 0, "progressDeadlineSeconds": holdSeconds + 1}
		if hold {
			spec["minReadySeconds"] = holdSeconds
		}
		_, err := wl.MergePatchCR(ctx, "apps", "v1", "deployments", ns, name, map[string]any{"spec": spec})
		return classify(CodeWorkloadUnreachable, err)
	}
	// A set on its way beside an older one. It is held while that one serves; another must not be: its pods would no longer count
	// as available, and a Deployment stops those first. A hold that is there stays until the old ones have left the Service.
	unfinished := made && up < want && old > 0
	hold := old > 0 && (minReady(d) != 0 || unfinished && oldReady > 0)
	named := str(svc, "spec", "selector", podHash)
	begun, _ := time.Parse(time.RFC3339, str(current, "metadata", "creationTimestamp"))
	late := !begun.IsZero() && time.Since(begun) > startWait // also when the settings went back to a set that was there before
	switch {
	case svc == nil: // no client gets here before Kamaji has made it again
		if err := deployment(true, hold); err != nil {
			return err
		}
		if err := kamajiGoes(true); err != nil {
			return err
		}
		return wait("its Service is gone; waiting for Kamaji to make it again.")
	case !has(d):
		if err := deployment(true, hold); err != nil {
			return err
		}
		if err := ask(); err != nil {
			return err
		}
		if has(d) { // the template has it, and only what asks for it was lost: Kamaji has nothing to write, and would open the Service
			return wait("the change was taken back and is asked for again.")
		}
		if err := kamajiGoes(true); err != nil {
			return err
		}
		return wait("waiting for Kamaji to write the new settings.")
	case !made:
		if !annotated(t, kamajiPaused) { // and look again: it may have written since
			if err := kamajiGoes(false); err != nil {
				return err
			}
			return wait("waiting for the new pods.")
		}
		if dig(d, "spec", "paused") == true {
			// As it goes on the Deployment stops the pods of an unfinished set, also the ones that are Ready, and of the others the
			// oldest first: the Service names the newest finished set alone before that, or else the newest unfinished one. Not where
			// none serves; it then begins with the older pods, which are not Ready.
			serves, finished := "", false
			for _, rs := range sets {
				if h := str(rs, "metadata", "labels", podHash); readyOf[h] > 0 && (minReady(rs) == 0 || !finished) {
					serves, finished = h, minReady(rs) == 0
				}
			}
			if err := dropAgentSlice(ctx, wl, ns, name); err != nil { // it names pods that may go now
				return err
			}
			if serves != "" {
				if ok, err := serveOnly(ctx, wl, ns, name, serves, readyOf[serves]); err != nil || !ok {
					return cmp.Or(err, wait("the load balancer keeps to the ones that serve while the new ones start."))
				}
			}
			if err := deployment(false, true); err != nil {
				return err
			}
		}
		return wait("waiting for the new pods.")
	case unfinished:
		if err := deployment(true, hold); err != nil {
			return err
		}
		if late || named != "" && readyOf[named] == 0 { // or the ones that served are away: the Service then names whoever is Ready
			if err := kamajiGoes(true); err != nil {
				return err
			}
		}
		return wait("%d of %d new pods are Ready; the old ones serve.", up, want)
	case old > 0:
		if dig(d, "spec", "paused") != true {
			if err := deployment(true, minReady(d) != 0); err != nil {
				return err
			}
		}
		if !annotated(t, kamajiPaused) { // and look again: it may have written since
			if err := kamajiGoes(false); err != nil {
				return err
			}
			return wait("the new ones are Ready.")
		}
		if named != hash {
			if missing, err := agentsReach(ctx, wl, t, svc, pods, hash); err != nil || missing != "" {
				return cmp.Or(err, wait("the new ones are Ready; waiting until the konnectivity agents of the cluster have found them (%s).", missing))
			}
		}
		if ok, err := serveOnly(ctx, wl, ns, name, hash, up); err != nil || !ok {
			return cmp.Or(err, wait("the new ones are Ready, the old ones are leaving the load balancer."))
		}
		if err := deployment(true, false); err != nil {
			return err
		}
		return wait("%d old pods are out of the load balancer and stop.", old)
	}
	// With one set named no other may be started. And a setting that was changed since the pause gets into the template now: the
	// next look finds it before the Deployment goes on, and takes it the same way.
	if annotated(t, kamajiPaused) || named != "" {
		if err := kamajiGoes(true); err != nil {
			return err
		}
		return wait("only new pods are left; waiting for Kamaji to write its Service again.")
	}
	if _, err := wl.MergePatchCR(ctx, "apps", "v1", "deployments", ns, name, map[string]any{"spec": map[string]any{"paused": nil, "minReadySeconds": nil, "progressDeadlineSeconds": nil}}); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	return done()
}

// serveOnly makes the Service of a control plane name the pods with that hash and no other, and answers true once its
// EndpointSlices have done so for leaveWait. Only while Kamaji is paused, whose selector names every pod.
func serveOnly(ctx context.Context, wl *kamajik8s.Client, ns, name, hash string, pods int) (bool, error) {
	want := map[string]any{kamajiName: name, podHash: hash}
	named := func() (bool, error) {
		svc, err := wl.GetService(ctx, ns, name)
		if err != nil || svc == nil {
			return false, classify(CodeWorkloadUnreachable, err)
		}
		if !sameJSON(dig(svc, "spec", "selector"), want) {
			return false, classify(CodeWorkloadUnreachable, wl.PatchService(ctx, ns, name, map[string]any{"spec": map[string]any{"selector": want}}))
		}
		list, err := wl.ListCRs(ctx, "discovery.k8s.io", "v1", "endpointslices", ns, "kubernetes.io/service-name="+name)
		if err != nil {
			return false, classify(CodeWorkloadUnreachable, err)
		}
		all, err := apiServerPods(ctx, wl, ns, name)
		if err != nil {
			return false, err
		}
		of := map[any]string{}
		for _, p := range all {
			of[dig(p, "metadata", "uid")] = str(p, "metadata", "labels", podHash)
		}
		ready := map[any]bool{}
		for _, s := range list {
			endpoints, _ := s["endpoints"].([]any)
			if str(s, "metadata", "name") == name+agentSlice { // for the agents' port alone
				continue
			}
			for _, e := range endpoints {
				uid := dig(e, "targetRef", "uid")
				if of[uid] != hash {
					return false, nil
				}
				if dig(e, "conditions", "ready") != false {
					ready[uid] = true
				}
			}
		}
		return len(ready) >= pods, nil
	}
	if ok, err := named(); err != nil || !ok {
		return false, err
	}
	if err := lookPause(ctx, leaveWait); err != nil {
		return false, err
	}
	return named()
}

// agentSlice ends the name of the EndpointSlice a run adds to a control plane's Service. Cilium 1.19.12 drops a pod's port
// from the ClusterIP when this slice stops naming the pod, although Kamaji's own slice still does. Nothing uses that
// ClusterIP for the agents now: they come through the load balancer address, which kube-proxy serves. With
// kubeProxyReplacement=true on the platform cluster, agents that connect again would find no server: change this first.
const agentSlice = "-proxcloud-agents"

// noAgent is what a konnectivity server without an agent answers (0.34 to 0.37). Any other failure is the way to it, and says nothing.
const noAgent = "no connection to any proxy agent"

// agentsReach answers "" once every new pod's konnectivity server has an agent, and until then what is missing. It lets the
// agents of the cluster find them: an EndpointSlice adds the new pods to the Service, for the agents' port alone. There is
// nothing to wait for when the old pods say that they have no agent either (a cluster without machines), or the agents do not
// look (agentFlag; also a cluster without konnectivity). It ends startWait after that slice was made, whatever is missing.
func agentsReach(ctx context.Context, wl *kamajik8s.Client, t, svc map[string]any, pods []map[string]any, hash string) (missing string, err error) {
	ns, name := str(t, "metadata", "namespace"), str(t, "metadata", "name")
	args, _ := dig(t, "spec", "addons", "konnectivity", "agent", "extraArgs").([]any)
	if !slices.Contains(args, any(agentFlag)) {
		return "", nil
	}
	var endpoints []any
	before, family := false, "IPv4" // before: an old pod has an agent, or does not say
	for _, p := range pods {
		if !isReady(p) {
			continue
		}
		pod := str(p, "metadata", "name")
		_, err := wl.PodProxy(ctx, ns, pod, agentHealth, "readyz")
		var said *kamajik8s.APIError
		none := errors.As(err, &said) && said.Message == noAgent
		if str(p, "metadata", "labels", podHash) != hash {
			before = before || !none
			continue
		}
		if none {
			missing = pod + " has none"
		} else if err != nil {
			missing = pod + " does not say: " + clip(strings.Join(strings.Fields(err.Error()), " ")) // on one line
		}
		if strings.Contains(str(p, "status", "podIP"), ":") {
			family = "IPv6"
		}
		endpoints = append(endpoints, map[string]any{"addresses": []any{str(p, "status", "podIP")}, "conditions": map[string]any{"ready": true}, "nodeName": str(p, "spec", "nodeName"),
			"targetRef": map[string]any{"kind": "Pod", "namespace": ns, "name": pod, "uid": dig(p, "metadata", "uid")}})
	}
	ports, _ := dig(svc, "spec", "ports").([]any)
	at := slices.IndexFunc(ports, func(p any) bool { return dig(p, "name") == agentPort })
	if !before || missing == "" || at < 0 {
		return "", nil
	}
	const group, version, plural = "discovery.k8s.io", "v1", "endpointslices"
	slice, err := wl.GetCR(ctx, group, version, plural, ns, name+agentSlice)
	if err != nil {
		return "", classify(CodeWorkloadUnreachable, err)
	}
	if since, err := time.Parse(time.RFC3339, str(slice, "metadata", "creationTimestamp")); err == nil && time.Since(since) > startWait {
		return "", nil
	}
	return missing, classify(CodeWorkloadUnreachable, wl.ApplyCR(ctx, group, version, plural, map[string]any{"apiVersion": "discovery.k8s.io/v1", "kind": "EndpointSlice", "addressType": family,
		"metadata": map[string]any{"name": name + agentSlice, "namespace": ns, "labels": map[string]any{"kubernetes.io/service-name": name, "endpointslice.kubernetes.io/managed-by": "proxcloud.io"},
			"ownerReferences": []any{map[string]any{"apiVersion": "v1", "kind": "Service", "name": name, "uid": dig(svc, "metadata", "uid")}}},
		"ports": []any{map[string]any{"name": agentPort, "protocol": "TCP", "port": dig(ports[at], "targetPort")}}, "endpoints": endpoints}))
}

func dropAgentSlice(ctx context.Context, wl *kamajik8s.Client, ns, name string) error {
	return classify(CodeWorkloadUnreachable, wl.DeleteCR(ctx, "discovery.k8s.io", "v1", "endpointslices", ns, name+agentSlice))
}

// owned: Kamaji made d for t. A Deployment of that name that somebody else made is not the run's to hold.
func owned(d, t map[string]any) bool {
	owners, _ := dig(d, "metadata", "ownerReferences").([]any)
	return slices.ContainsFunc(owners, func(o any) bool { return dig(o, "uid") == dig(t, "metadata", "uid") })
}

// recordSwitching notes that the API servers of key are being replaced, for the Cancel that waits for them (holdsCancel).
func (x *acq) recordSwitching(ctx context.Context, key string, on bool) error {
	if slices.Contains(x.receipt().Switching, key) == on {
		return nil
	}
	return x.recordReceipt(ctx, func(r *StageReceipt, _ *Installation, _ *Secrets) {
		r.Switching = slices.DeleteFunc(slices.Clone(r.Switching), func(k string) bool { return k == key })
		if on {
			r.Switching = append(r.Switching, key)
		}
	})
}

// keepSwitching forgets the clusters keep does not know: one that was deleted meanwhile holds no Cancel.
func (x *acq) keepSwitching(ctx context.Context, keep func(key string) bool) error {
	drop := func(key string) bool { return !keep(key) }
	if !slices.ContainsFunc(x.receipt().Switching, drop) {
		return nil
	}
	return x.recordReceipt(ctx, func(r *StageReceipt, _ *Installation, _ *Secrets) { r.Switching = slices.DeleteFunc(r.Switching, drop) })
}

func isWait(err error) bool {
	se, ok := err.(*stageErr)
	return ok && se.kind == kindWait
}

// apiServerPods are the pods of one hosted control plane, also the ones that stop. Not one that has ended, such as an evicted
// one: it stays listed, and its ReplicaSet neither counts nor deletes it.
func apiServerPods(ctx context.Context, wl *kamajik8s.Client, ns, name string) ([]map[string]any, error) {
	pods, err := wl.ListPods(ctx, ns, kamajiName+"="+name)
	return slices.DeleteFunc(pods, func(p map[string]any) bool {
		return slices.Contains([]string{"Failed", "Succeeded"}, str(p, "status", "phase"))
	}), classify(CodeWorkloadUnreachable, err)
}

func isReady(p map[string]any) bool { return condition(p, "Ready") == "True" && !deleting(p) }

func numberOr(v any, or float64) float64 {
	if n, ok := v.(float64); ok {
		return n
	}
	return or
}

func minReady(o map[string]any) int { return int(numberOr(dig(o, "spec", "minReadySeconds"), 0)) }

// replicaSets are d's, the oldest first, and current is the one with d's template (nil: there is none yet). It is found as the
// Deployment finds it (FindNewReplicaSet) and not by the revision: a paused Deployment keeps its revision when its template
// changes.
func replicaSets(ctx context.Context, wl *kamajik8s.Client, d map[string]any) (current map[string]any, sets []map[string]any, err error) {
	list, err := wl.ListCRs(ctx, "apps", "v1", "replicasets", str(d, "metadata", "namespace"), "")
	if err != nil {
		return nil, nil, classify(CodeWorkloadUnreachable, err)
	}
	slices.SortFunc(list, func(a, b map[string]any) int {
		return strings.Compare(str(a, "metadata", "creationTimestamp"), str(b, "metadata", "creationTimestamp"))
	})
	for _, rs := range list {
		owners, _ := dig(rs, "metadata", "ownerReferences").([]any)
		if !slices.ContainsFunc(owners, func(o any) bool { return dig(o, "uid") == dig(d, "metadata", "uid") }) {
			continue
		}
		sets = append(sets, rs)
		template, _ := dig(rs, "spec", "template").(map[string]any)
		meta, _ := template["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		template, meta, labels = maps.Clone(template), maps.Clone(meta), maps.Clone(labels)
		if template == nil || meta == nil {
			continue
		}
		delete(labels, podHash)
		meta["labels"], template["metadata"] = labels, meta
		if current == nil && sameJSON(template, dig(d, "spec", "template")) {
			current = rs
		}
	}
	return current, sets, nil
}
