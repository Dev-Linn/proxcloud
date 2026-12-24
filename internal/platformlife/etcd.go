package platformlife

// etcd.go: the etcd that holds the state of every tenant cluster (component kamaji-etcd), from chart etcdChart on. It has
// three members, so that a move of its image, a new certificate or the loss of one member stops no tenant API server. A
// store an older release built has one: the run grows it, and only then replaces the first member.
//
// The step stands in stage 9 right before the Application of kamaji-etcd is applied, in every run (acq.etcd). Each look
// reads the cluster and etcd first and does one thing. The record (Status.Etcd) is written before what it allows, and
// only ever raised: with members taken from a record that is behind, an apply would take voters out of a running store.
// The admission policy says the same to everybody else who writes the StatefulSet.
//
// Three facts of etcd decide the order, each seen with 3.6.12 and 3.6.18:
//   - A new member must be told that the cluster exists, and the member list it starts with must be the real one:
//     otherwise it starts an empty cluster of its own, which takes writes.
//   - Between the second voter and the third the loss of either stops the store. So the third member's volume and image
//     are there before the second one votes, and nothing in between waits for a sync.
//   - With etcd's permissions on, only the leader promotes a member. A follower passes the request on without the
//     user, and it fails.
//
// etcd is asked through a pod with its own image (etcdctl and etcdutl; the image has no shell).

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	kamajiEtcd = "kamaji-etcd" // the component, its release and its StatefulSet
	// etcdChart is the first kamaji-etcd chart whose store a run grows. An apply of an older BOM renders as it always did.
	etcdChart     = "0.19.0"
	etcdThree     = 3
	etcdVolumeGiB = 8 // the chart's volume of one member, which is also etcd's quota
	// etcdSnapshotGiB holds two snapshots of a full store: etcdctl writes a new one beside the old before it replaces it.
	etcdSnapshotGiB = 2 * etcdVolumeGiB
	etcdGrowthGiB   = (etcdThree-1)*etcdVolumeGiB + etcdSnapshotGiB
	// etcdMemberMiB is what each of three members requests. A choice: one with an almost empty store takes about 40 MiB.
	etcdMemberMiB = 256
	// etcdMemberCPU is what each member requests beside control planes that request CPU: as much as one of those
	// (kamaji.ControlPlaneCPUChartVersion), so a busy machine shares its time between them as it did when none requested any.
	etcdMemberCPU = "50m"
	etcdCPU       = "etcd.cpu" // the plan row of the move that brings it

	etcdCertsSecret = kamajiEtcd + "-certs"             // CA with its key, server and peer certificate (the chart's Job)
	etcdRootSecret  = kamajiEtcd + "-root-client-certs" // the client certificate of etcd's user root
	etcdToolPod     = "proxcloud-etcd-tools"
	etcdSnapshotPVC = "proxcloud-etcd-snapshot"
	etcdPolicy      = "proxcloud-kamaji-etcd-replicas"
	planesPolicy    = "proxcloud-single-control-planes"
	etcdItem        = "etcd" // the stage item that says where the step stands
	etcdDone        = "done" // the last of Receipt.EtcdSteps
	etcdStateFlag   = "--initial-cluster-state=existing"
	// etcdAccepted, on the StatefulSet, is how somebody who changed the store by hand (a restored snapshot, a member made
	// anew) says so: its value is the identity to accept, as the refusal names it (identify).
	etcdAccepted = "proxcloud.io/etcd-identity"

	etcdLookEvery = 2 * time.Second // between two looks of one acquisition
	etcdSlowSync  = 0.010           // seconds: etcd's own limit for the 99th percentile of a write's sync
)

// lookPause is the wait between two looks inside one acquisition; tests replace it.
var lookPause = func(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// etcdMembers is how many members the settings ask for: three, unless they say one.
func (s Spec) etcdMembers() int {
	if len(s.Clusters) > 0 && s.Clusters[0].EtcdMembers == 1 {
		return 1
	}
	return etcdThree
}

// etcdComponent is b's kamaji-etcd when a run manages its members (nil: an older chart, or none).
func etcdComponent(b *BOM) *Component {
	if b == nil {
		return nil
	}
	i := slices.IndexFunc(b.Components, func(c Component) bool {
		return c.Cluster == ClusterWorkload && c.Name == kamajiEtcd && versionAtLeast(c.Chart.Version, etcdChart)
	})
	if i < 0 {
		return nil
	}
	return &b.Components[i]
}

// renderEtcd is what every render but the step's own writes for kamaji-etcd: the record, and what the settings ask for
// where there is none. Only the step's render is ever applied (acq.waves).
func (in *Installation) renderEtcd() RenderEtcd {
	r := RenderEtcd{Members: in.Spec.etcdMembers(), Endpoints: true}
	if e := in.Status.Etcd; e != nil && e.Members > 0 {
		r.Members, r.Existing = e.Members, e.Existing
	}
	return r
}

// etcdValues are the values of kamaji-etcd that depend on its members. In 0.19.0 the chart writes the DataStore's
// endpoints from the replicas, so while the tenant API servers must not move the DataStore is left out: ArgoCD never prunes
// this component, and the one on the cluster stays as it is.
func etcdValues(e RenderEtcd) (map[string]any, error) {
	if e.Members < 1 {
		return nil, errors.New("the number of etcd members is not known")
	}
	v := map[string]any{"replicas": e.Members}
	if e.Existing {
		v["extraArgs"] = []any{etcdStateFlag} // after the chart's own flag: the last one counts
	}
	requests := map[string]any{}
	if e.CPU {
		requests["cpu"] = etcdMemberCPU
	}
	if e.Members > 1 {
		// Soft: a platform with one machine in the group holds all three.
		v["topologySpreadConstraints"] = []any{map[string]any{"maxSkew": 1, "topologyKey": "kubernetes.io/hostname", "whenUnsatisfiable": "ScheduleAnyway",
			"labelSelector": map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/name": kamajiEtcd, "app.kubernetes.io/instance": kamajiEtcd}}}}
		requests["memory"] = fmt.Sprintf("%dMi", etcdMemberMiB)
	}
	if len(requests) > 0 {
		v["resources"] = map[string]any{"requests": requests}
	}
	return v, nil
}

func etcdPod(i int) string { return fmt.Sprintf("%s-%d", kamajiEtcd, i) }

// etcdClient and etcdPeer are the addresses of member i as the chart writes them.
func etcdClient(ns string, i int) string {
	return fmt.Sprintf("%s.%s.%s.svc.cluster.local:2379", etcdPod(i), kamajiEtcd, ns)
}
func etcdPeer(ns string, i int) string {
	return fmt.Sprintf("https://%s.%s.%s.svc.cluster.local:2380", etcdPod(i), kamajiEtcd, ns)
}

// etcdNew is a name of member i that only a certificate a run issued holds: it says which one a member serves.
func etcdNew(ns string, i int) string { return etcdPod(i) + "." + kamajiEtcd + "." + ns }

// etcdMember is one entry of etcd's member list; a member that has not started yet has no name.
type etcdMember struct {
	ID        uint64   `json:"ID"`
	Name      string   `json:"name"`
	PeerURLs  []string `json:"peerURLs"`
	IsLearner bool     `json:"isLearner"`
}

func (m *etcdMember) votes() bool { return m != nil && !m.IsLearner }

// etcdAnswer is what one member says of itself.
type etcdAnswer struct {
	Header struct {
		ClusterID uint64 `json:"cluster_id"`
		MemberID  uint64 `json:"member_id"`
	} `json:"header"`
	Leader  uint64 `json:"leader"`
	Applied uint64 `json:"raftAppliedIndex"`
}

func hexID(id uint64) string { return strconv.FormatUint(id, 16) }

// etcdStore is one look at the store.
type etcdStore struct {
	x        *acq
	seed, wl *kamajik8s.Client
	c        Component
	sts      map[string]any
	replicas int
	pods     [etcdThree]map[string]any
	claims   [etcdThree]map[string]any
	app      map[string]any // the Application as it is
	// published is how many members the tenant API servers were told of, by the Application (when it renders the DataStore) and by the
	// DataStore itself. A run publishes a member only after it votes, so etcd has at least these, whatever the record says.
	published int
	// From etcd (ask):
	cluster uint64
	at      [etcdThree]*etcdMember // by ordinal, nil = not a member
	members int
	status  [etcdThree]*etcdAnswer // nil = does not answer
}

// recordEtcd writes the record; written also when a Cancel is waiting, because it says what is there.
func (x *acq) recordEtcd(ctx context.Context, fn func(*EtcdStatus)) error {
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) {
		if in.Status.Etcd == nil {
			in.Status.Etcd = &EtcdStatus{}
		}
		fn(in.Status.Etcd)
	})
}

func (x *acq) etcdRecord() EtcdStatus {
	if e := x.in.Status.Etcd; e != nil {
		return *e
	}
	return EtcdStatus{}
}

// etcdWait is a wait of the step; etcdStop ends the run, with every member left as it is.
func etcdWait(format string, a ...any) error { return waiting(CodeEtcdStopped, format, a...) }
func etcdStop(format string, a ...any) error { return permanent(CodeEtcdStopped, format, a...) }

// again looks until fn has nothing left to wait for, or for as long as one acquisition may take.
func (x *acq) again(ctx context.Context, fn func(context.Context) error) error {
	for end := time.Now().Add(taskBudget); ; {
		err := fn(ctx)
		var se *stageErr
		if !errors.As(err, &se) || se.kind != kindWait || time.Now().After(end) {
			return err
		}
		if lookPause(ctx, etcdLookEvery) != nil {
			return err
		}
	}
}

// etcdStep notes a finished part of the step: the stage's deadline starts again, once per part and run.
func (x *acq) etcdStep(ctx context.Context, name, what string) error {
	if slices.Contains(x.receipt().EtcdSteps, name) {
		return nil
	}
	return x.save(ctx, func(run *Run, _ *Installation, _ *Secrets) {
		s, now := &run.Stages[x.si], time.Now().UTC()
		if s.Receipt == nil {
			s.Receipt = &StageReceipt{}
		}
		d := now.Add(waveStall)
		s.Receipt.EtcdSteps = append(s.Receipt.EtcdSteps, name)
		s.LastProgressAt, s.Deadline = &now, &d
		state := "running"
		if name == etcdDone {
			state = name
		}
		s.Items = append(slices.DeleteFunc(slices.Clone(s.Items), func(i StageItem) bool { return i.ID == etcdItem }), StageItem{ID: etcdItem, State: state, Message: clip(what)})
	})
}

// etcd brings the store to the members the settings ask for and to the BOM's chart, and returns the Application the wave
// applies and waits for. Everything it does is in place when it returns, so that apply changes nothing (but for a store
// that stays at one member, whose member the wave then replaces).
func (x *acq) etcd(ctx context.Context, seed, wl *kamajik8s.Client, c Component) (appOf, error) {
	if !slices.Contains(x.receipt().EtcdSteps, etcdDone) {
		if err := x.etcdKeepsMembers(ctx, wl, c.Namespace); err != nil {
			return appOf{}, err
		}
		if err := x.again(ctx, func(ctx context.Context) error { return x.etcdLook(ctx, &etcdStore{x: x, seed: seed, wl: wl, c: c}) }); err != nil {
			return appOf{}, err
		}
		if x.in.Spec.etcdMembers() == etcdThree {
			if err := x.endSinglePlanes(ctx, wl); err != nil {
				return appOf{}, err
			}
			if err := x.etcdPlaces(ctx, wl, c.Namespace); err != nil {
				return appOf{}, err
			}
		}
		if err := x.etcdStep(ctx, etcdDone, fmt.Sprintf("etcd of the tenant clusters has %d members.", x.etcdRecord().Members)); err != nil {
			return appOf{}, err
		}
	}
	return x.etcdApp(x.in.renderEtcd())
}

// etcdPlaces records on how many machines and Proxmox nodes the three members run. It comes after everything else of the
// step: the portal offers high availability by it, and not by the number of members, which stands there before they do.
func (x *acq) etcdPlaces(ctx context.Context, wl *kamajik8s.Client, ns string) error {
	pods, err := wl.ListPods(ctx, ns, "")
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	nodes, err := wl.ListNodes(ctx)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	machines, hosts := map[string]bool{}, map[string]bool{}
	for i := range etcdThree {
		at := slices.IndexFunc(pods, func(p map[string]any) bool { return str(p, "metadata", "name") == etcdPod(i) })
		if at < 0 || str(pods[at], "spec", "nodeName") == "" {
			return nil // an apply does not wait for a member that is away; the next one records it
		}
		name := str(pods[at], "spec", "nodeName")
		machines[name] = true
		for _, n := range nodes {
			if str(n, "metadata", "name") == name {
				hosts[str(n, "metadata", "labels", "topology.kubernetes.io/zone")] = true // the cluster chart's label
			}
		}
	}
	if e := x.etcdRecord(); e.Machines == len(machines) && e.Nodes == len(hosts) {
		return nil
	}
	return x.recordEtcd(ctx, func(e *EtcdStatus) { e.Machines, e.Nodes = len(machines), len(hosts) })
}

// etcdFinishVote is the first thing of stage 9 while the record says that a run stopped between two voters and three.
func (x *acq) etcdFinishVote(ctx context.Context, seed, wl *kamajik8s.Client) error {
	c := etcdComponent(x.bom)
	if c == nil || !x.etcdRecord().Critical {
		return nil
	}
	return x.again(ctx, func(ctx context.Context) error {
		if !x.etcdRecord().Critical { // it went back to one vote (staged)
			return nil
		}
		s := &etcdStore{x: x, seed: seed, wl: wl, c: *c}
		if err := s.read(ctx); err != nil {
			return err
		}
		if err := s.tools(ctx, false); err != nil {
			return err
		}
		return s.vote(ctx)
	})
}

const admissionGroup = "admissionregistration.k8s.io"

// policy applies a ValidatingAdmissionPolicy of the platform cluster and what puts it into force.
func (x *acq) policy(ctx context.Context, wl *kamajik8s.Client, name string, spec map[string]any) error {
	if err := x.check(ctx); err != nil {
		return err
	}
	named := func(kind string, spec map[string]any) map[string]any {
		o := object(admissionGroup+"/v1", kind, "", name)
		o["metadata"].(map[string]any)["labels"] = map[string]any{"app.kubernetes.io/managed-by": ManagedBy}
		o["spec"] = spec
		return o
	}
	if err := wl.ApplyClusterScoped(ctx, admissionGroup, "v1", "validatingadmissionpolicies", named("ValidatingAdmissionPolicy", spec)); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	return classify(CodeWorkloadUnreachable, wl.ApplyClusterScoped(ctx, admissionGroup, "v1", "validatingadmissionpolicybindings", named("ValidatingAdmissionPolicyBinding", map[string]any{
		"policyName": name, "validationActions": []any{"Deny"}})))
}

// etcdKeepsMembers applies the admission policy that lets nobody lower the replicas of the store: not a portal of an
// older release, whose render says one, and not a scale by hand. Every other change passes.
func (x *acq) etcdKeepsMembers(ctx context.Context, wl *kamajik8s.Client, ns string) error {
	return x.policy(ctx, wl, etcdPolicy, map[string]any{
		"failurePolicy": "Fail",
		"matchConstraints": map[string]any{
			"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": ns}},
			"resourceRules": []any{map[string]any{"apiGroups": []any{"apps"}, "apiVersions": []any{"v1"}, "operations": []any{"UPDATE"},
				"resources": []any{"statefulsets", "statefulsets/scale"}, "resourceNames": []any{kamajiEtcd}}},
		},
		"validations": []any{map[string]any{
			// A Scale leaves a zero out.
			"expression": "(has(object.spec.replicas) ? object.spec.replicas : 0) >= (has(oldObject.spec.replicas) ? oldObject.spec.replicas : 0)",
			"message":    "kamaji-etcd holds the state of every tenant cluster: its members are never taken away by lowering the replicas.",
		}},
	})
}

// singlePlanes keeps every tenant control plane that is made from now on at one API server, where the one member of etcd is
// about to restart. The record (Status.Etcd.Members) says the same to the portal, but a cluster that was asked for before the
// run wrote it can come after that. It waits once, so that every API server of the platform cluster
// knows the rule before the run looks which clusters there are. The rule stays until the store has three members.
func (x *acq) singlePlanes(ctx context.Context, wl *kamajik8s.Client) error {
	in, err := wl.GetClusterScoped(ctx, admissionGroup, "v1", "validatingadmissionpolicybindings", planesPolicy)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	if in != nil {
		return nil
	}
	if err := x.policy(ctx, wl, planesPolicy, map[string]any{
		"failurePolicy": "Fail",
		"matchConstraints": map[string]any{
			"resourceRules": []any{map[string]any{"apiGroups": []any{kamajiGroup}, "apiVersions": []any{kamajiVersion}, "operations": []any{"CREATE", "UPDATE"},
				"resources": []any{"tenantcontrolplanes"}}},
		},
		"validations": []any{map[string]any{
			// Kamaji's own default is two. One that has several already may still be changed.
			"expression": "object.spec.controlPlane.?deployment.?replicas.orValue(2) < 2 || (oldObject != null && oldObject.spec.controlPlane.?deployment.?replicas.orValue(2) > 1)",
			"message":    "The etcd of this platform has one member, and each restart of it would stop all control planes of a cluster together: make the cluster with one control plane.",
		}},
	}); err != nil {
		return err
	}
	return etcdWait("No tenant cluster with several control planes is made any more, because etcd has one member.")
}

// endSinglePlanes takes the rule of singlePlanes back: the store has three members.
func (x *acq) endSinglePlanes(ctx context.Context, wl *kamajik8s.Client) error {
	for _, plural := range []string{"validatingadmissionpolicybindings", "validatingadmissionpolicies"} {
		o, err := wl.GetClusterScoped(ctx, admissionGroup, "v1", plural, planesPolicy)
		if err == nil && o != nil {
			err = wl.DeleteClusterScoped(ctx, admissionGroup, "v1", plural, planesPolicy)
		}
		if err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	return nil
}

// etcdLook does the next thing the store needs; nil when there is nothing left.
func (x *acq) etcdLook(ctx context.Context, s *etcdStore) error {
	if err := s.read(ctx); err != nil {
		return err
	}
	want, e := x.in.Spec.etcdMembers(), x.etcdRecord()
	if s.sts == nil {
		n, err := s.lost(ctx)
		if err != nil {
			return err
		}
		r := RenderEtcd{Members: cmp.Or(n, e.Members, want), Existing: e.Existing || s.appExisting(), Endpoints: true}
		if r.Members != e.Members || r.Existing != e.Existing {
			if err := x.recordEtcd(ctx, func(e *EtcdStatus) { e.Members, e.Existing = r.Members, r.Existing }); err != nil {
				return err
			}
		}
		if n > 0 { // it may have stood in the middle of the growth, where the tenant API servers must not move
			addresses, err := s.storeAddresses(ctx)
			if err != nil {
				return err
			}
			r.Endpoints = slices.Equal(addresses, s.clients([]int{0, 1, 2}[:min(n, etcdThree)]...))
		}
		if err := s.apply(ctx, r); err != nil {
			return err
		}
		return etcdWait("Waiting for the StatefulSet of etcd.")
	}
	if why := s.conflict(); why != "" {
		return etcdStop("%s Nothing was changed.", why)
	}
	if live := s.replicas; live > e.Members || (s.existing() && !e.Existing) {
		if err := x.recordEtcd(ctx, func(e *EtcdStatus) { e.Members, e.Existing = max(e.Members, live), e.Existing || s.existing() }); err != nil {
			return err
		}
	}
	certs, err := s.certificates(ctx)
	if err != nil {
		return err
	}
	if s.idle(certs) {
		return s.toolsDone(ctx) // a run may have ended before it could
	}
	if err := s.tools(ctx, want == etcdThree && s.replicas == 1); err != nil {
		return err
	}
	if certs.expired { // etcd answers nobody until they are new
		if err := s.renew(ctx, certs); err != nil {
			return err
		}
	}
	if err := s.ask(ctx); err != nil {
		return err
	}
	if n := x.etcdRecord().Members; want == 1 && n > 1 {
		return etcdStop("The settings ask for one etcd member and the store has %d. It does not go back: set etcdMembers to 3.", n)
	}
	if want == etcdThree {
		if err := s.knownAddresses(ctx); err != nil {
			return err
		}
	}
	alone := s.replicas == 1 && s.members == 1
	if want == etcdThree && alone {
		if err := s.room(ctx); err != nil {
			return err
		}
		if err := s.snapshot(ctx); err != nil {
			return err
		}
	}
	if err := s.renew(ctx, certs); err != nil {
		return err
	}
	if want == 1 {
		// The wave replaces the one member; its image is on the machine, because the tool pod pulled it there. Asked right
		// before it, and not in stage 1 alone: a customer may have made a cluster since.
		a, err := x.etcdApp(x.in.renderEtcd())
		if err != nil {
			return err
		}
		if !s.current(0) || !sameJSON(dig(s.app, "spec", "source"), dig(a.obj, "spec", "source")) {
			if err := x.singlePlanes(ctx, s.wl); err != nil {
				return err
			}
			tcps, err := s.wl.ListCRsAllNamespaces(ctx, kamajiGroup, kamajiVersion, "tenantcontrolplanes", "")
			if err != nil && !kamajik8s.NotFound(err) {
				return classify(CodeWorkloadUnreachable, err)
			}
			if ha := severalPlanes(tcps); len(ha) > 0 {
				return etcdStop("%s etcd was not restarted.", oneMemberStops(ha))
			}
		}
		if err := s.partition(ctx, 0); err != nil {
			return err
		}
		return s.toolsDone(ctx)
	}
	if err := s.grow(ctx); err != nil {
		return err
	}
	if err := s.endpoints(ctx); err != nil {
		return err
	}
	if err := s.roll(ctx); err != nil {
		return err
	}
	return s.toolsDone(ctx)
}

// conflict is what the StatefulSet or a volume of an installed store contradicts, before the run writes anything ("": nothing).
// A new platform's volumes come one after the other, with the addresses there already.
func (s *etcdStore) conflict() string {
	if !s.x.in.recorded(&s.c) {
		return ""
	}
	if s.replicas < s.published {
		return fmt.Sprintf("The StatefulSet %s/%s has %d replicas, and Kamaji's DataStore or its Application names %d members of etcd: somebody scaled it down. Scale it back, then Retry.", s.c.Namespace, kamajiEtcd, s.replicas, s.published)
	}
	for i := range min(s.published, etcdThree) {
		switch {
		case s.claims[i] == nil:
			return fmt.Sprintf("The volume claim %s/data-%s of an etcd member is gone: at its next start the member would be empty. Bring the volume back, then Retry.", s.c.Namespace, etcdPod(i))
		case deleting(s.claims[i]): // it goes with the pod, and the next one gets a new volume
			return fmt.Sprintf("The volume claim %s/data-%s of an etcd member is being deleted: at its next start the member would be empty. Do not restart its pod. See \"A member that etcd no longer lists\" in docs/managed-services.md.", s.c.Namespace, etcdPod(i))
		}
	}
	return ""
}

// lost is how many members a store without its StatefulSet has (0: there never was one, this is a new platform). What a run
// installed or asked, or a volume that is there, is a store: before anything of it is rendered again, every volume and
// both Secrets must be there. A member with a new volume would start empty, and the chart would sign a new CA.
func (s *etcdStore) lost(ctx context.Context) (int, error) {
	e := s.x.etcdRecord()
	asked := int(numberOr(dig(s.app, "spec", "source", "helm", "valuesObject", "replicas"), 0)) // also of a growth that had not published them yet
	n, was := max(e.Members, s.published, asked), s.x.in.recorded(&s.c) || e.ClusterID != ""
	for i, claim := range s.claims {
		if claim != nil {
			n, was = max(n, i+1), true
		}
	}
	if !was {
		return 0, nil
	}
	n = max(n, 1)
	for i := range min(n, etcdThree) {
		if s.claims[i] == nil || deleting(s.claims[i]) {
			return 0, etcdStop("The StatefulSet %s/%s is gone, and so is the volume claim data-%s: that member would start empty. Bring the volume back. Nothing was changed.", s.c.Namespace, kamajiEtcd, etcdPod(i))
		}
	}
	_, err := s.certificates(ctx)
	return n, err
}

// read takes what the clusters' APIs know. An error means that nothing is applied.
func (s *etcdStore) read(ctx context.Context) error {
	var err error
	if s.sts, err = s.wl.GetCR(ctx, "apps", "v1", "statefulsets", s.c.Namespace, kamajiEtcd); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	s.replicas = 0
	if s.sts != nil {
		s.replicas = 1 // the API server's default
		if n, ok := dig(s.sts, "spec", "replicas").(float64); ok {
			s.replicas = int(n)
		}
	}
	pods, err := s.wl.ListPods(ctx, s.c.Namespace, "")
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	for i := range etcdThree {
		s.pods[i] = nil
		if at := slices.IndexFunc(pods, func(p map[string]any) bool { return str(p, "metadata", "name") == etcdPod(i) }); at >= 0 {
			s.pods[i] = pods[at]
		}
		if s.claims[i], err = s.wl.GetCore(ctx, "persistentvolumeclaims", s.c.Namespace, "data-"+etcdPod(i)); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	if s.app, err = s.seed.GetApplication(ctx, argoNamespace, applicationName(s.c)); err != nil {
		return classify(CodeSeedAPIUnreachable, err)
	}
	s.published = 0
	if values := dig(s.app, "spec", "source", "helm", "valuesObject"); dig(values, "datastore", "enabled") != false {
		s.published = int(numberOr(dig(values, "replicas"), 0))
	}
	addresses, err := s.storeAddresses(ctx)
	if err != nil {
		return err
	}
	for n := range min(len(addresses), etcdThree) {
		if slices.Equal(addresses, s.clients([]int{0, 1, 2}[:n+1]...)) {
			s.published = max(s.published, n+1)
		}
	}
	return nil
}

// appExisting: the Application says that new members join a cluster that exists.
func (s *etcdStore) appExisting() bool {
	extra, _ := dig(s.app, "spec", "source", "helm", "valuesObject", "extraArgs").([]any)
	return slices.Contains(extra, any(etcdStateFlag))
}

// existing: the members' command says so.
func (s *etcdStore) existing() bool {
	containers, _ := dig(s.sts, "spec", "template", "spec", "containers").([]any)
	return slices.ContainsFunc(containers, func(c any) bool {
		command, _ := dig(c, "command").([]any)
		return slices.Contains(command, any(etcdStateFlag))
	})
}

func (s *etcdStore) atPartition() int {
	n, _ := dig(s.sts, "spec", "updateStrategy", "rollingUpdate", "partition").(float64)
	return int(n)
}

// target is the revision every pod must have ("" while the controller has not seen the last change).
func (s *etcdStore) target() string {
	gen, _ := dig(s.sts, "metadata", "generation").(float64)
	seen, _ := dig(s.sts, "status", "observedGeneration").(float64)
	if seen < gen {
		return ""
	}
	return str(s.sts, "status", "updateRevision")
}

// current: pod i runs what the StatefulSet's template says now. A pod keeps its revision for life, so one that has the new
// one is a new pod.
func (s *etcdStore) current(i int) bool {
	p := s.pods[i]
	return p != nil && dig(p, "metadata", "deletionTimestamp") == nil && s.target() != "" && str(p, "metadata", "labels", "controller-revision-hash") == s.target()
}

// idle: a store with nothing to do. It is not asked anything then, so that an apply which repairs something else does not
// need every member.
func (s *etcdStore) idle(certs *etcdCerts) bool {
	e, n := s.x.etcdRecord(), s.x.in.Spec.etcdMembers()
	rest := 0 // the partition of one member; three rest above the last one
	if n > 1 {
		rest = n
	}
	if e.Critical || e.CertsEnd == nil || len(e.Paused) > 0 || certs.due() || e.Members != n || s.replicas != n || s.atPartition() != rest || len(e.MemberIDs) != n {
		return false
	}
	for i := range n {
		if !s.current(i) {
			return false
		}
	}
	a, err := s.x.etcdApp(s.x.in.renderEtcd())
	return err == nil && sameJSON(dig(s.app, "spec", "source"), dig(a.obj, "spec", "source"))
}

// etcdApp is the Application of kamaji-etcd rendered with e.
func (x *acq) etcdApp(e RenderEtcd) (appOf, error) {
	in := x.renderInput()
	in.Etcd = e
	objs, err := Applications(x.bom, in)
	if err != nil {
		return appOf{}, permanent(CodeComponentUnhealthy, "The Application of etcd could not be rendered: %s", clip(err.Error()))
	}
	c := etcdComponent(x.bom)
	i := slices.IndexFunc(objs, func(o map[string]any) bool { return c != nil && str(o, "metadata", "name") == applicationName(*c) })
	if i < 0 {
		return appOf{}, permanent(CodeComponentUnhealthy, "The BOM renders no Application of etcd.")
	}
	return appOf{*c, objs[i]}, nil
}

// apply puts the Application at the render of e and waits for its sync. Without the endpoints ArgoCD reports the DataStore
// it no longer finds in the render: that one object may be left over, and nothing else.
func (s *etcdStore) apply(ctx context.Context, e RenderEtcd) error {
	a, err := s.x.etcdApp(e)
	if err != nil {
		return err
	}
	if err := s.write(ctx, a); err != nil {
		return err
	}
	live, state, detail, ok, err := s.x.settled(ctx, s.seed, a)
	if err != nil {
		return err
	}
	if !e.Endpoints {
		ok = lastSyncIsCurrent(live) && onlyDataStoreLeft(live)
	}
	if ok {
		return nil
	}
	msg, err := s.x.resync(ctx, s.seed, a, live, false, CodeComponentUnhealthy, detail)
	if err != nil {
		return err
	}
	return etcdWait("Waiting for ArgoCD to sync etcd with %d members (%s). %s", e.Members, state, clip(strings.Trim(msg+"; "+detail, "; ")))
}

// write applies a where the Application is not at its source yet.
func (s *etcdStore) write(ctx context.Context, a appOf) error {
	if s.app != nil && sameJSON(dig(s.app, "spec", "source"), dig(a.obj, "spec", "source")) && dig(s.app, "spec", "syncPolicy", "automated") != nil {
		return nil
	}
	if err := s.x.check(ctx); err != nil {
		return err
	}
	return classify(CodeComponentUnhealthy, s.seed.ApplyApplication(ctx, a.obj))
}

// onlyDataStoreLeft: ArgoCD compared the cluster with the Application's source, and the one object it would prune is
// Kamaji's DataStore.
func onlyDataStoreLeft(app map[string]any) bool {
	resources, _ := dig(app, "status", "resources").([]any)
	return onlyPruneLeft(app) && !slices.ContainsFunc(resources, func(r any) bool {
		return dig(r, "status") != "Synced" && dig(r, "hook") != true && (dig(r, "kind") != "DataStore" || dig(r, "name") != defaultDatastore)
	})
}

// partition sets below which ordinal the StatefulSet leaves the pods as they are. The chart names no strategy, so ArgoCD
// does not take it back.
func (s *etcdStore) partition(ctx context.Context, n int) error {
	if s.atPartition() == n {
		return nil
	}
	if err := s.x.check(ctx); err != nil {
		return err
	}
	sts, err := s.wl.MergePatchCR(ctx, "apps", "v1", "statefulsets", s.c.Namespace, kamajiEtcd,
		map[string]any{"spec": map[string]any{"updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": n}}}})
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	s.sts = sts
	return nil
}

// tools keeps the pod the store is asked through: the new etcd image, which it also pulls to the machine of the first
// member. With volume it holds the snapshot's volume. Its process waits for an input that never comes and needs no etcd.
func (s *etcdStore) tools(ctx context.Context, volume bool) error {
	ns := s.c.Namespace
	pod, err := s.wl.GetCore(ctx, "pods", ns, etcdToolPod)
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	if pod != nil && !toolPod(pod) {
		return etcdStop("The pod %s/%s is not the platform's, and the run needs that name. Look at what it is and remove it.", ns, etcdToolPod)
	}
	image := fmt.Sprintf("%v:%v", dig(s.c.Values, "image", "repository"), etcdTag(&s.c))
	node := str(s.pods[0], "spec", "nodeName")
	made := dig(pod, "metadata", "annotations")
	running := str(pod, "status", "phase") == "Running" && condition(pod, "Ready") == "True"
	switch {
	case pod == nil:
	case dig(pod, "metadata", "deletionTimestamp") != nil:
		return etcdWait("Waiting for the old pod %s to go.", etcdToolPod)
	case dig(made, "proxcloud.io/image") != image || (volume && dig(made, "proxcloud.io/volume") != "true") || (!running && node != "" && dig(made, "proxcloud.io/node") != node):
		if err := s.x.check(ctx); err != nil {
			return err
		}
		if err := s.wl.DeleteCoreUID(ctx, "pods", ns, etcdToolPod, str(pod, "metadata", "uid")); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
		return etcdWait("The pod %s is made again.", etcdToolPod)
	case running:
		return nil
	default:
		return etcdWait("Waiting for the pod %s/%s, which holds etcd's tools (%s).", ns, etcdToolPod, podReason(pod))
	}
	if err := s.x.check(ctx); err != nil {
		return err
	}
	labels := map[string]any{"app.kubernetes.io/managed-by": ManagedBy, "app.kubernetes.io/name": etcdToolPod}
	mounts := []any{map[string]any{"name": "ca", "mountPath": "/pki/ca", "readOnly": true}, map[string]any{"name": "root", "mountPath": "/pki/root", "readOnly": true}}
	volumes := []any{
		// The CA's certificate alone: its key is in the same Secret.
		map[string]any{"name": "ca", "secret": map[string]any{"secretName": etcdCertsSecret, "items": []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}}}},
		map[string]any{"name": "root", "secret": map[string]any{"secretName": etcdRootSecret}},
	}
	if volume {
		pvc := object("v1", "PersistentVolumeClaim", ns, etcdSnapshotPVC)
		pvc["metadata"].(map[string]any)["labels"] = labels
		pvc["spec"] = map[string]any{"storageClassName": "std", "accessModes": []any{"ReadWriteOnce"},
			"resources": map[string]any{"requests": map[string]any{"storage": fmt.Sprintf("%dGi", etcdSnapshotGiB)}}}
		if err := s.wl.ApplyCore(ctx, "persistentvolumeclaims", pvc); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
		mounts = append(mounts, map[string]any{"name": "snapshot", "mountPath": "/snapshot"})
		volumes = append(volumes, map[string]any{"name": "snapshot", "persistentVolumeClaim": map[string]any{"claimName": etcdSnapshotPVC}})
	}
	pod = object("v1", "Pod", ns, etcdToolPod)
	pod["metadata"].(map[string]any)["labels"] = labels
	pod["metadata"].(map[string]any)["annotations"] = map[string]any{"proxcloud.io/image": image, "proxcloud.io/node": node, "proxcloud.io/volume": strconv.FormatBool(volume)}
	spec := placementValues(cmp.Or(s.c.Group, GroupSystem))
	spec["automountServiceAccountToken"], spec["volumes"] = false, volumes
	spec["securityContext"] = map[string]any{"seccompProfile": map[string]any{"type": "RuntimeDefault"}}
	spec["containers"] = []any{map[string]any{"name": "etcdctl", "image": image, "command": []any{"etcdctl", "watch", "-i"}, "stdin": true, "volumeMounts": mounts,
		"securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}},
		"env": []any{map[string]any{"name": "ETCDCTL_CACERT", "value": "/pki/ca/ca.crt"}, map[string]any{"name": "ETCDCTL_CERT", "value": "/pki/root/tls.crt"},
			map[string]any{"name": "ETCDCTL_KEY", "value": "/pki/root/tls.key"}}}}
	if node != "" { // an affinity and not nodeName: a new volume waits for the scheduler to choose the machine
		spec["affinity"] = map[string]any{"nodeAffinity": map[string]any{"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{"nodeSelectorTerms": []any{
			map[string]any{"matchFields": []any{map[string]any{"key": "metadata.name", "operator": "In", "values": []any{node}}}}}}}}
	}
	pod["spec"] = spec
	if err := s.wl.ApplyCore(ctx, "pods", pod); err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	return etcdWait("Waiting for the pod %s/%s, which holds etcd's tools.", ns, etcdToolPod)
}

// toolsDone takes the pod away. The snapshot's volume stays: it is for a disaster, and goes with the platform.
func (s *etcdStore) toolsDone(ctx context.Context) error {
	pod, err := s.wl.GetCore(ctx, "pods", s.c.Namespace, etcdToolPod)
	if err != nil || !toolPod(pod) {
		return classify(CodeWorkloadUnreachable, err)
	}
	return classify(CodeWorkloadUnreachable, s.wl.DeleteCoreUID(ctx, "pods", s.c.Namespace, etcdToolPod, str(pod, "metadata", "uid")))
}

// toolPod: a run made it.
func toolPod(pod map[string]any) bool {
	return str(pod, "metadata", "labels", "app.kubernetes.io/managed-by") == ManagedBy && str(pod, "metadata", "labels", "app.kubernetes.io/name") == etcdToolPod
}

// podReason is why a pod does not run, in a few words.
func podReason(p map[string]any) string {
	for _, list := range []string{"initContainerStatuses", "containerStatuses"} {
		statuses, _ := dig(p, "status", list).([]any)
		for _, c := range statuses {
			if m, _ := c.(map[string]any); str(m, "state", "waiting", "reason") != "" {
				return str(m, "state", "waiting", "reason")
			}
		}
	}
	return cmp.Or(oneLine(str(cond(p, "PodScheduled"), "message")), str(p, "status", "phase"), "not started")
}

// run runs one of etcd's tools in the pod.
func (s *etcdStore) run(ctx context.Context, cmd ...string) (*kamajik8s.ExecResult, error) {
	if f := s.x.r.EtcdExec; f != nil {
		return f(ctx, cmd)
	}
	return s.wl.Exec(ctx, s.c.Namespace, etcdToolPod, "etcdctl", cmd, nil, 1<<20)
}

// ctl runs etcdctl against endpoints and reads its answer into out (nil: none). The answer is read also from a command
// that failed: the health of three members of which one is away is such a one.
func (s *etcdStore) ctl(ctx context.Context, out any, endpoints []string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	urls := make([]string, len(endpoints))
	for i, e := range endpoints {
		urls[i] = "https://" + e
	}
	res, err := s.run(ctx, append([]string{"etcdctl", "--endpoints=" + strings.Join(urls, ","), "--command-timeout=5s", "--write-out=json"}, args...)...)
	if err != nil {
		return err
	}
	if out != nil {
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), out); jerr != nil && res.ExitCode == 0 {
			return fmt.Errorf("etcdctl %s: an answer that is not JSON", strings.Join(args[:min(2, len(args))], " "))
		}
	}
	if res.ExitCode != 0 {
		lines := strings.Split(strings.TrimSpace(res.Stderr), "\n")
		return errors.New(strings.TrimPrefix(lines[len(lines)-1], "Error: "))
	}
	return nil
}

func (s *etcdStore) clients(ordinals ...int) []string {
	out := make([]string, len(ordinals))
	for i, n := range ordinals {
		out[i] = etcdClient(s.c.Namespace, n)
	}
	return out
}

// ask reads the member list and the status of each member, and compares them with the record. The list is linearizable:
// without a majority there is none, and the run changes no membership.
func (s *etcdStore) ask(ctx context.Context) error {
	s.at, s.status, s.members = [etcdThree]*etcdMember{}, [etcdThree]*etcdAnswer{}, 0
	var list struct {
		Header struct {
			ClusterID uint64 `json:"cluster_id"`
		} `json:"header"`
		Members []etcdMember `json:"members"`
	}
	err := errors.New("no member runs")
	var runs []int
	for i, p := range s.pods {
		if _, running := etcdContainer(p); running && i < s.replicas {
			runs = append(runs, i)
		}
	}
	for _, i := range runs { // a learner refuses the question
		if err = s.ctl(ctx, &list, s.clients(i), "member", "list"); err == nil {
			break
		}
		list.Members = nil
	}
	if err != nil {
		s.answers(ctx, runs)
		var away []string
		for i := range min(s.replicas, etcdThree) {
			if s.status[i] == nil {
				away = append(away, etcdPod(i))
			}
		}
		who := "etcd does not answer"
		if len(away) > 0 && len(away) < s.replicas {
			who = "etcd has no majority. Bring back the machine and the volume of " + strings.Join(away, " and ")
		}
		return etcdWait("%s; no member is added or taken out meanwhile (%s).", who, clip(err.Error()))
	}
	s.cluster = list.Header.ClusterID
	for _, m := range list.Members {
		i := slices.IndexFunc([]int{0, 1, 2}, func(i int) bool { return slices.Equal(m.PeerURLs, []string{etcdPeer(s.c.Namespace, i)}) })
		if i < 0 || s.at[i] != nil || (m.Name != "" && m.Name != etcdPod(i)) {
			return etcdStop("etcd lists a member this platform does not know: %s, %s. Nothing was changed.", cmp.Or(m.Name, hexID(m.ID)), strings.Join(m.PeerURLs, " "))
		}
		s.at[i] = &m
		s.members++
	}
	// A pod that is no member is asked too: it may have started a cluster of its own. Not between two votes, where the third
	// member's pod is known not to be one and the question would cost the time of a refused connection.
	critical := s.x.etcdRecord().Critical
	s.answers(ctx, slices.DeleteFunc(runs, func(i int) bool { return (s.at[i] == nil && critical) || (s.at[i] != nil && s.at[i].Name == "") }))
	for i, st := range s.status {
		if st != nil && st.Header.ClusterID != s.cluster {
			return etcdStop("%s belongs to another etcd cluster (%s) than the store (%s): it was started as a new one. Nothing was changed.", etcdPod(i), hexID(st.Header.ClusterID), hexID(s.cluster))
		}
	}
	return s.identify(ctx)
}

// answers fills the status of the given members; one that does not answer has none.
func (s *etcdStore) answers(ctx context.Context, ordinals []int) {
	if len(ordinals) == 0 {
		return
	}
	var out []struct {
		Endpoint string
		Status   *etcdAnswer
	}
	_ = s.ctl(ctx, &out, s.clients(ordinals...), "endpoint", "status")
	for _, i := range ordinals {
		for _, a := range out {
			if a.Endpoint == "https://"+etcdClient(s.c.Namespace, i) {
				s.status[i] = a.Status
			}
		}
	}
}

// identify compares the ids with the record. A member that is missing ends the run. Another id is another store, or a member
// somebody made anew: the run stops, also at rest, until the annotation etcdAccepted on the StatefulSet names exactly what etcd says.
func (s *etcdStore) identify(ctx context.Context) error {
	e := s.x.etcdRecord()
	ids, now, other := slices.Clone(e.MemberIDs), hexID(s.cluster), e.ClusterID != "" && e.ClusterID != hexID(s.cluster)
	for i, m := range s.at {
		if m == nil {
			if i < s.published || i < len(ids) && ids[i] != "" { // a new one would start with the old one's volume
				return etcdStop("etcd does not list %s any more: somebody took that member out, or restored the store with fewer. Nothing was changed. Add it again by hand, with an empty volume, then Retry: "+
					"\"A member that etcd no longer lists\" in docs/managed-services.md has the commands.", etcdPod(i))
			}
			continue
		}
		for len(ids) <= i {
			ids = append(ids, "")
		}
		other = other || (ids[i] != "" && ids[i] != hexID(m.ID))
		ids[i] = hexID(m.ID)
		now += "." + ids[i]
	}
	if other && str(s.sts, "metadata", "annotations", etcdAccepted) != now {
		return etcdStop("etcd is not the store of the record: cluster and members are %s, and the record says %s. Nothing was changed. If you restored or repaired it on purpose, accept it, then Retry: "+
			"kubectl -n %s annotate --overwrite statefulset %s %s=%s", now, strings.Join(append([]string{e.ClusterID}, e.MemberIDs...), "."), s.c.Namespace, kamajiEtcd, etcdAccepted, now)
	}
	if members := max(e.Members, s.members); e.ClusterID != hexID(s.cluster) || !slices.Equal(ids, e.MemberIDs) || members != e.Members {
		return s.x.recordEtcd(ctx, func(e *EtcdStatus) { e.ClusterID, e.MemberIDs, e.Members = hexID(s.cluster), ids, members })
	}
	return nil
}

// unhealthy is why the first n members are not all well ("": they are): each is a voter under its name, answers a read
// that needs the majority, and sees the leader. The chart has no readiness probe: a pod is Ready when its process runs.
func (s *etcdStore) unhealthy(ctx context.Context, n int) string {
	leaders := map[uint64]bool{}
	for i := range n {
		switch m := s.at[i]; {
		case m == nil || m.IsLearner || m.Name == "":
			return etcdPod(i) + " is not a voting member"
		case s.status[i] == nil:
			return etcdPod(i) + " does not answer"
		case s.status[i].Header.MemberID != m.ID:
			return etcdPod(i) + " answers with another member's id"
		}
		leaders[s.status[i].Leader] = true
	}
	if s.members != n {
		return fmt.Sprintf("etcd lists %d members and not %d", s.members, n)
	}
	if len(leaders) != 1 || leaders[0] {
		return "the members do not agree on a leader"
	}
	var health []struct {
		Endpoint, Error string
		Health          bool
	}
	err := s.ctl(ctx, &health, s.clients([]int{0, 1, 2}[:n]...), "endpoint", "health")
	for i := range n {
		at := slices.IndexFunc(health, func(h struct {
			Endpoint, Error string
			Health          bool
		}) bool {
			return h.Endpoint == "https://"+etcdClient(s.c.Namespace, i)
		})
		if at < 0 || !health[at].Health {
			why := ""
			if at >= 0 {
				why = health[at].Error
			}
			return fmt.Sprintf("%s is not healthy (%s)", etcdPod(i), clip(cmp.Or(why, fmt.Sprint(err))))
		}
	}
	return ""
}

// leader is the ordinal of the member that leads (-1: none answers as one).
func (s *etcdStore) leader() int {
	return slices.IndexFunc(s.status[:], func(st *etcdAnswer) bool { return st != nil && st.Leader != 0 && st.Leader == st.Header.MemberID })
}

// caughtUp: member i has started and holds nine tenths of what the leader has written, from where etcd promotes it.
func (s *etcdStore) caughtUp(i int) bool {
	l := s.leader()
	return l >= 0 && s.at[i] != nil && s.at[i].Name != "" && s.status[i] != nil && s.status[i].Applied >= s.status[l].Applied/10*9
}

// room is stage 1's look at what the growth needs, again right before it begins.
func (s *etcdStore) room(ctx context.Context) error {
	r := ReadEtcd(ctx, s.x.in, s.x.bom, RollSite{CAPI: s.x.capi, Workload: s.wl})
	if len(r.Blocking) > 0 {
		return etcdStop("%s etcd was not changed.", clip(strings.Join(r.Blocking, " ")))
	}
	return nil
}

// snapshot saves the store before it grows, once for each run that finds it with one member, and notes what the file
// says of itself. No run ever restores it.
func (s *etcdStore) snapshot(ctx context.Context) error {
	e, run := s.x.etcdRecord(), s.x.run
	if e.Snapshot != nil && run.StartedAt != nil && !e.Snapshot.TakenAt.Before(*run.StartedAt) {
		return nil
	}
	if err := s.x.check(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	const file = "/snapshot/etcd.db"
	at := time.Now().UTC()
	res, err := s.run(ctx, "etcdctl", "--endpoints=https://"+etcdClient(s.c.Namespace, 0), "snapshot", "save", file)
	if err == nil && res.ExitCode != 0 {
		err = errors.New(res.Stderr)
	}
	if err != nil {
		return transient(CodeEtcdStopped, fmt.Errorf("the snapshot of etcd could not be saved: %w", err))
	}
	var st struct {
		Hash     uint32 `json:"hash"`
		Revision int64  `json:"revision"`
	}
	if res, err = s.run(ctx, "etcdutl", "--write-out=json", "snapshot", "status", file); err == nil {
		if err = json.Unmarshal([]byte(res.Stdout), &st); res.ExitCode != 0 || (err == nil && st.Revision == 0) {
			err = errors.New(cmp.Or(res.Stderr, "it holds no revision"))
		}
	}
	if err != nil {
		return transient(CodeEtcdStopped, fmt.Errorf("the snapshot of etcd could not be verified: %w", err))
	}
	if err := s.x.recordEtcd(ctx, func(e *EtcdStatus) {
		e.Snapshot = &EtcdSnapshot{TakenAt: at, Revision: st.Revision, Hash: fmt.Sprintf("%08x", st.Hash)}
	}); err != nil {
		return err
	}
	return s.x.etcdStep(ctx, "snapshot", fmt.Sprintf("A snapshot at revision %d is on the volume %s/%s.", st.Revision, s.c.Namespace, etcdSnapshotPVC))
}

// etcdCerts is what the two Secrets of the chart's Job hold. next are the certificates to write, by Secret and key.
type etcdCerts struct {
	end     time.Time // of the CA, and of every certificate a run issues
	expired bool
	next    map[string]map[string]string
}

func (c *etcdCerts) due() bool { return len(c.next) > 0 }

// certificates reads both Secrets and issues what does not hold: a certificate that ends before its CA (the chart's Job
// signs for a year and never again), and a server or peer certificate without the names of three members. Each keeps its key
// and everything else it says, so a member that reads the new file and the old key between two writes still has a pair.
// The rule is applied to each Secret by itself, so a run that stopped between the two writes the other one.
//
// One Secret that is missing stops the run: at its next sync the chart's Job would sign that one with a new CA.
func (s *etcdStore) certificates(ctx context.Context) (*etcdCerts, error) {
	out, why, err := etcdCertificates(ctx, s.wl, s.c.Namespace, time.Now())
	if err != nil {
		return nil, classify(CodeWorkloadUnreachable, err)
	}
	if why != "" {
		return nil, etcdStop("%s Nothing was changed.", why)
	}
	return out, nil
}

func etcdCertificates(ctx context.Context, wl *kamajik8s.Client, ns string, now time.Time) (c *etcdCerts, why string, err error) {
	data := map[string]map[string][]byte{}
	for _, name := range []string{etcdCertsSecret, etcdRootSecret} {
		_, d, found, err := wl.GetSecret(ctx, ns, name)
		if err != nil {
			return nil, "", err
		}
		if !found {
			return nil, fmt.Sprintf("The Secret %s/%s of etcd's certificates is missing, and the chart would make a new one that the store does not accept. Restore it from a backup.", ns, name), nil
		}
		data[name] = d
	}
	bad := func(what string) (*etcdCerts, string, error) {
		return nil, fmt.Sprintf("etcd's certificates in %s cannot be used: %s.", ns, what), nil
	}
	parse := func(raw []byte) *x509.Certificate {
		if b, _ := pem.Decode(raw); b != nil {
			if c, err := x509.ParseCertificate(b.Bytes); err == nil {
				return c
			}
		}
		return nil
	}
	ca := parse(data[etcdCertsSecret]["ca.crt"])
	key, err := parsePrivateKey(data[etcdCertsSecret]["ca.key"])
	if ca == nil || err != nil {
		return bad("the CA or its key is not readable")
	}
	c = &etcdCerts{end: ca.NotAfter, next: map[string]map[string]string{}}
	var server, peer []string
	for i := range etcdThree {
		pod := etcdPod(i)
		full := pod + "." + kamajiEtcd + "." + ns
		server = append(server, full+".svc.cluster.local", etcdNew(ns, i))
		peer = append(peer, pod, pod+"."+kamajiEtcd, full+".svc", full+".svc.cluster.local", etcdNew(ns, i))
	}
	for _, l := range []struct {
		secret, key string
		names       []string
	}{{etcdCertsSecret, "server.pem", server}, {etcdCertsSecret, "peer.pem", peer}, {etcdRootSecret, "tls.crt", nil}} {
		old := parse(data[l.secret][l.key])
		if old == nil {
			return bad(l.key + " is not readable")
		}
		if old.CheckSignatureFrom(ca) != nil {
			return bad(l.key + " in " + l.secret + " is not signed by the CA in " + etcdCertsSecret)
		}
		c.expired = c.expired || now.After(old.NotAfter)
		missing := slices.DeleteFunc(slices.Clone(l.names), func(n string) bool { return slices.Contains(old.DNSNames, n) })
		if len(missing) == 0 && old.NotAfter.Equal(ca.NotAfter) {
			continue
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
		if err != nil {
			return nil, "", err
		}
		from := now.Add(-time.Hour) // the machines' clocks may be behind
		if from.Before(ca.NotBefore) {
			from = ca.NotBefore
		}
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: serial, RawSubject: old.RawSubject, NotBefore: from, NotAfter: ca.NotAfter,
			KeyUsage: old.KeyUsage, ExtKeyUsage: old.ExtKeyUsage, BasicConstraintsValid: true, DNSNames: append(slices.Clone(old.DNSNames), missing...), IPAddresses: old.IPAddresses},
			ca, old.PublicKey, key)
		if err != nil {
			return bad(l.key + " could not be signed again")
		}
		if c.next[l.secret] == nil {
			c.next[l.secret] = map[string]string{}
		}
		c.next[l.secret][l.key] = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	return c, "", nil
}

func parsePrivateKey(raw []byte) (any, error) {
	b, _ := pem.Decode(raw)
	if b == nil {
		return nil, errors.New("no PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParseECPrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	return x509.ParsePKCS8PrivateKey(b.Bytes)
}

// renew writes the certificates that are due and goes on when every member serves them. etcd reads its files at each
// handshake, so no member restarts; the kubelet brings them to the pods within a minute or two.
func (s *etcdStore) renew(ctx context.Context, c *etcdCerts) error {
	for _, secret := range []string{etcdCertsSecret, etcdRootSecret} {
		if len(c.next[secret]) == 0 {
			continue
		}
		if s.x.etcdRecord().CertsEnd != nil { // served by nobody yet
			if err := s.x.recordEtcd(ctx, func(e *EtcdStatus) { e.CertsEnd = nil }); err != nil {
				return err
			}
		}
		if err := s.x.check(ctx); err != nil {
			return err
		}
		if err := s.wl.PatchSecretData(ctx, s.c.Namespace, secret, c.next[secret]); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	if e := s.x.etcdRecord().CertsEnd; !c.due() && e != nil && e.Equal(c.end) {
		return nil
	}
	c.next, c.expired = nil, false
	for i := range min(s.replicas, etcdThree) {
		if s.members > 0 && !s.at[i].votes() {
			continue // it joins with the new files
		}
		name := etcdNew(s.c.Namespace, i)
		if err := s.ctl(ctx, nil, []string{name + ":2379"}, "endpoint", "health"); err != nil {
			return etcdWait("Waiting until %s serves its new certificate (%s).", etcdPod(i), clip(err.Error()))
		}
		// The port of the other members answers HTTP/1.1 and not the tool's protocol. That answer comes only after a
		// handshake that verified the certificate against this name.
		res, err := s.run(ctx, "etcdctl", "--endpoints=https://"+name+":2380", "--command-timeout=3s", "endpoint", "status")
		if err != nil || !strings.Contains(res.Stderr, "error reading server preface") {
			return etcdWait("Waiting until %s serves its new certificate to the other members.", etcdPod(i))
		}
	}
	if err := s.ctl(ctx, nil, s.clients(0), "user", "get", "root"); err != nil {
		return etcdWait("Waiting until etcd accepts the new certificate of its user root (%s).", clip(err.Error()))
	}
	end := c.end.UTC()
	if err := s.x.recordEtcd(ctx, func(e *EtcdStatus) { e.CertsEnd = &end }); err != nil {
		return err
	}
	return s.x.etcdStep(ctx, "certificates", "etcd's certificates name three members and end with their CA, on "+end.Format(time.DateOnly)+".")
}

// grow takes a store of one member to three voters.
func (s *etcdStore) grow(ctx context.Context) error {
	x, e := s.x, s.x.etcdRecord()
	if s.members == etcdThree && s.at[0].votes() && s.at[1].votes() && s.at[2].votes() && !e.Critical {
		return nil
	}
	if e.Critical || (s.at[1].votes() && s.replicas == etcdThree) {
		return s.vote(ctx)
	}
	if s.replicas > 1 && s.at[1] == nil {
		return etcdStop("The StatefulSet of etcd has %d replicas and etcd lists one member: it was scaled by hand, or a member was taken out of the list. Nothing was changed.", s.replicas)
	}
	for i := 1; i < etcdThree && s.replicas == 1 && s.members == 1; i++ {
		if s.claims[i] != nil {
			return etcdStop("%s", etcdLeftover(s.c.Namespace, i))
		}
	}
	// The second member: a learner, which counts for no majority. It is not promoted before the third one's pod is ready.
	if s.replicas < 2 || e.Members < etcdThree {
		if s.at[1] == nil {
			if why := s.unhealthy(ctx, 1); why != "" {
				return etcdWait("etcd must be healthy before it grows: %s.", why)
			}
		}
		if e.Members < 2 || !e.Existing {
			if err := x.recordEtcd(ctx, func(e *EtcdStatus) { e.Members, e.Existing = max(e.Members, 2), true }); err != nil {
				return err
			}
		}
		if s.replicas < 2 {
			if err := s.partition(ctx, 1); err != nil {
				return err
			}
		}
		if s.at[1] == nil {
			if err := s.add(ctx, 1); err != nil {
				return err
			}
		}
		if err := s.apply(ctx, RenderEtcd{Members: 2, Existing: true}); err != nil {
			return err
		}
		if !s.caughtUp(1) {
			return etcdWait("Waiting for %s to join (%s).", etcdPod(1), podReason(s.pods[1]))
		}
		if err := x.etcdStep(ctx, "member-1", etcdPod(1)+" has joined and does not vote yet."); err != nil {
			return err
		}
		if err := x.recordEtcd(ctx, func(e *EtcdStatus) { e.Members = etcdThree }); err != nil {
			return err
		}
	}
	// The third member's pod gets its volume and its image. etcd ends there again and again: it is no member yet.
	if s.replicas < etcdThree {
		if err := s.partition(ctx, 2); err != nil {
			return err
		}
		if err := s.apply(ctx, RenderEtcd{Members: etcdThree, Existing: true}); err != nil {
			return err
		}
		return etcdWait("Waiting for ArgoCD to add the pod of %s.", etcdPod(2))
	}
	if err := s.staged(ctx); err != nil {
		return err
	}
	return s.vote(ctx)
}

// staged waits for what the second vote needs, because from it on the store stops with either of two members. The second
// one has to answer now: etcd promotes a learner by how far it had come, also when it is gone. The third one's pod has had its
// volume and its image, and the machine and the claim are there for its next start. Neither pod is on its way out.
func (s *etcdStore) staged(ctx context.Context) error {
	name := str(s.pods[2], "spec", "nodeName")
	var node map[string]any
	if name != "" {
		var err error
		if node, err = s.wl.GetClusterScoped(ctx, "", "v1", "nodes", name); err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
	}
	switch {
	case !hasRun(s.pods[2]) || deleting(s.pods[2]):
		return etcdWait("Waiting for the volume and the image of %s before %s votes (%s).", etcdPod(2), etcdPod(1), podReason(s.pods[2]))
	case condition(node, "Ready") != "True" || dig(node, "spec", "unschedulable") == true:
		return etcdWait("Waiting for the machine %s of %s before %s votes: it is not Ready, or takes no pods.", name, etcdPod(2), etcdPod(1))
	case deleting(s.claims[2]) || str(s.claims[2], "status", "phase") != "Bound":
		return etcdWait("Waiting for the volume claim data-%s before %s votes: it is not bound, or is being deleted.", etcdPod(2), etcdPod(1))
	case !s.caughtUp(1) || s.status[1].Header.MemberID != s.at[1].ID || deleting(s.pods[1]):
		return etcdWait("Waiting for %s to answer before it votes (%s).", etcdPod(1), podReason(s.pods[1]))
	}
	return nil
}

// etcdLeftover refuses the growth beside a volume of an earlier one.
func etcdLeftover(ns string, i int) string {
	return fmt.Sprintf("The volume claim %s/data-%s exists and etcd has one member: a new member would start with old data. Look at what it holds, then delete the claim.", ns, etcdPod(i))
}

// etcdContainer is the status of the etcd container of pod p, and whether it is running.
func etcdContainer(p map[string]any) (status map[string]any, running bool) {
	statuses, _ := dig(p, "status", "containerStatuses").([]any)
	for _, c := range statuses {
		if m, _ := c.(map[string]any); str(m, "name") == "etcd" {
			return m, dig(m, "state", "running") != nil
		}
	}
	return nil, false
}

// hasRun: the container has started at least once, so its volume and its image are there.
func hasRun(p map[string]any) bool {
	c, running := etcdContainer(p)
	n, _ := dig(c, "restartCount").(float64)
	return running || n > 0 || dig(c, "lastState", "terminated") != nil || dig(c, "state", "terminated") != nil
}

// vote is the short part between one voter and three: promote the second member, add the third, start its pod at once,
// promote it. A Cancel waits until it is over (holdsCancel), an error is tried again until the stage's deadline, and a run
// that was cut off goes on here first (etcdFinishVote). Nothing in it pulls an image, attaches a volume or waits for a sync.
func (s *etcdStore) vote(ctx context.Context) error {
	x := s.x
	if !x.etcdRecord().Critical {
		if err := x.save(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.Etcd.Critical = true }); err != nil {
			return err
		}
	}
	err := s.votes(ctx)
	var se *stageErr
	if errors.As(err, &se) && (se.kind == kindRetry || se.kind == kindRefused) { // no growing delay here
		return etcdWait("etcd is between two voting members and three: %s", se.msg)
	}
	return err
}

func (s *etcdStore) votes(ctx context.Context) error {
	for {
		if err := s.read(ctx); err != nil {
			return err
		}
		if err := s.ask(ctx); err != nil {
			return err
		}
		switch m1, m2 := s.at[1], s.at[2]; {
		case !s.at[0].votes() || m1 == nil:
			return etcdStop("etcd lists no %s and %s as members any more. Nothing was changed.", etcdPod(0), etcdPod(1))
		case m1.IsLearner:
			if why := s.staged(ctx); why != nil { // something changed since; with one vote nothing is urgent, and a Cancel may pass
				if err := s.x.recordEtcd(ctx, func(e *EtcdStatus) { e.Critical = false }); err != nil {
					return err
				}
				return why
			}
			if err := s.promote(ctx, 1); err != nil {
				return err
			}
		case m2 == nil:
			if err := s.add(ctx, 2); err != nil {
				return err
			}
		case m2.IsLearner && s.waitsToStart():
			if err := s.x.check(ctx); err != nil {
				return err
			}
			if err := s.wl.DeleteCoreUID(ctx, "pods", s.c.Namespace, etcdPod(2), str(s.pods[2], "metadata", "uid")); err != nil {
				return classify(CodeWorkloadUnreachable, err)
			}
			return etcdWait("%s starts as a member now.", etcdPod(2))
		case m2.IsLearner && !s.caughtUp(2):
			return etcdWait("Waiting for %s to join (%s).", etcdPod(2), podReason(s.pods[2]))
		case m2.IsLearner:
			if err := s.promote(ctx, 2); err != nil {
				return err
			}
		default:
			if why := s.unhealthy(ctx, etcdThree); why != "" {
				return etcdWait("etcd has three voting members; waiting until all are healthy: %s.", why)
			}
			if err := s.x.recordEtcd(ctx, func(e *EtcdStatus) { e.Critical = false }); err != nil {
				return err
			}
			return s.x.etcdStep(ctx, "voters", "etcd has three voting members.")
		}
	}
}

// waitsToStart: the third member's pod ended before it was a member and waits out its back-off. A new pod starts at once.
func (s *etcdStore) waitsToStart() bool {
	_, running := etcdContainer(s.pods[2])
	return !running && hasRun(s.pods[2]) && dig(s.pods[2], "metadata", "deletionTimestamp") == nil
}

// add makes member i a learner. An answer that was lost is no harm: the next list has it, under the same address. The list is
// read again right before it (votes has just done so): the snapshot and the certificates take minutes, and a store that was
// replaced meanwhile gets no member.
func (s *etcdStore) add(ctx context.Context, i int) error {
	if !s.x.etcdRecord().Critical {
		if err := s.ask(ctx); err != nil || s.at[i] != nil {
			return err
		}
	}
	if err := s.x.check(ctx); err != nil {
		return err
	}
	voters := s.clients()
	for n, m := range s.at {
		if m.votes() {
			voters = append(voters, s.clients(n)...)
		}
	}
	if err := s.ctl(ctx, nil, voters, "member", "add", etcdPod(i), "--learner", "--peer-urls="+etcdPeer(s.c.Namespace, i)); err != nil {
		return etcdWait("etcd did not add %s yet (%s).", etcdPod(i), clip(err.Error()))
	}
	return s.ask(ctx)
}

// promote asks the leader, and nobody else, to let member i vote.
func (s *etcdStore) promote(ctx context.Context, i int) error {
	l := s.leader()
	if l < 0 {
		return etcdWait("etcd has no leader yet.")
	}
	if err := s.x.check(ctx); err != nil {
		return err
	}
	if err := s.ctl(ctx, nil, s.clients(l), "member", "promote", hexID(s.at[i].ID)); err != nil {
		return etcdWait("etcd did not promote %s yet (%s).", etcdPod(i), clip(err.Error()))
	}
	return nil
}

// roll replaces the members that do not run the template yet, from the last to the first, one at a time: the partition
// lets one pod go, and only when every member is healthy. At rest it is three, so a change of the template replaces nobody
// before a run comes to it. The first member also waits for every API server that knows no other (oneEndpoint).
func (s *etcdStore) roll(ctx context.Context) error {
	if err := s.read(ctx); err != nil { // the Application may have changed the template since the look began
		return err
	}
	if s.target() == "" {
		return etcdWait("Waiting for the StatefulSet of etcd to see its last change.")
	}
	// The look asked etcd before it replaced API servers, which takes minutes: the lead may have moved since.
	if err := s.ask(ctx); err != nil {
		return err
	}
	at := s.atPartition()
	for i := etcdThree - 1; i >= 0; i-- {
		if s.current(i) {
			continue
		}
		if at <= i {
			return etcdWait("%s is replaced (%s).", etcdPod(i), podReason(s.pods[i]))
		}
		if why := s.unhealthy(ctx, etcdThree); why != "" {
			return etcdWait("%s is replaced when every member is healthy: %s.", etcdPod(i), why)
		}
		if i == 0 {
			names, err := s.oneEndpoint(ctx)
			if err != nil {
				return err
			}
			if len(names) > 0 {
				return etcdWait("%s is not replaced: the API servers of %s know no other member and would stop. Look at why they were not replaced.", etcdPod(0), clip(strings.Join(names, ", ")))
			}
		}
		if s.leader() == i { // a write that is on its way to the leader when it stops can be lost
			if err := s.x.check(ctx); err != nil {
				return err
			}
			to := (i + 1) % etcdThree
			if err := s.ctl(ctx, nil, s.clients(i), "move-leader", hexID(s.at[to].ID)); err != nil {
				return etcdWait("%s did not hand the lead to %s yet (%s).", etcdPod(i), etcdPod(to), clip(err.Error()))
			}
			return etcdWait("%s has handed the lead to %s and is replaced next.", etcdPod(i), etcdPod(to))
		}
		if err := s.x.etcdStep(ctx, "replace-"+strconv.Itoa(i), etcdPod(i)+" is being replaced."); err != nil {
			return err
		}
		// The controller asks nobody: the pods that were healthy above must be the ones that run now, and none on its way out,
		// though it may still answer.
		healthy := s.pods
		if err := s.read(ctx); err != nil {
			return err
		}
		if why := s.conflict(); why != "" {
			return etcdStop("%s", why)
		}
		for j, p := range s.pods {
			if p == nil || deleting(p) || dig(p, "metadata", "uid") != dig(healthy[j], "metadata", "uid") {
				return etcdWait("%s is replaced when every member stays: %s is being replaced by somebody else.", etcdPod(i), etcdPod(j))
			}
		}
		if err := s.partition(ctx, i); err != nil {
			return err
		}
		return etcdWait("%s is replaced.", etcdPod(i))
	}
	if at == etcdThree {
		return nil
	}
	if why := s.unhealthy(ctx, etcdThree); why != "" {
		return etcdWait("Every member runs the new version; waiting until all are healthy: %s.", why)
	}
	return s.partition(ctx, etcdThree)
}

// EtcdRead is what the site says about the members of the tenants' etcd before a run of a BOM that manages them: read for
// the plan (Plan.NeedEtcd), in stage 1 and right before the growth begins.
type EtcdRead struct {
	Members  int      // of the running StatefulSet; 0 = there is none, or it could not be read
	Blocking []string // why the run would stop at etcd
	Warnings []string
	err      error // the platform cluster could not be read: nothing above is known
}

// ReadEtcd reads it with the clients of s; Proxmox is asked with Cluster API's token, which sees the nodes' stores.
func ReadEtcd(ctx context.Context, in *Installation, b *BOM, s RollSite) EtcdRead {
	r, c, want := EtcdRead{}, etcdComponent(b), in.Spec.etcdMembers()
	if c == nil {
		return r
	}
	if s.Workload == nil {
		r.err = errors.New("the platform cluster's API does not answer")
		return r
	}
	fail := func(err error) EtcdRead { return EtcdRead{err: err} }
	sts, err := s.Workload.GetCR(ctx, "apps", "v1", "statefulsets", c.Namespace, kamajiEtcd)
	if err != nil || sts == nil {
		return fail(err)
	}
	r.Members = 1
	if n, ok := dig(sts, "spec", "replicas").(float64); ok {
		r.Members = int(n)
	}
	containers, _ := dig(sts, "spec", "template", "spec", "containers").([]any)
	cpu := "" // what b's render requests for a member (componentPart)
	if kamaji.ChartHasControlPlaneCPU(b.TenantCharts.Kubernetes.Version) {
		cpu = etcdMemberCPU
	}
	moves := !slices.ContainsFunc(containers, func(o any) bool {
		image, _ := dig(o, "image").(string)
		has, _ := dig(o, "resources", "requests", "cpu").(string)
		return strings.HasSuffix(image, etcdTag(c)) && has == cpu
	})
	block := func(format string, a ...any) { r.Blocking = append(r.Blocking, fmt.Sprintf(format, a...)) }
	_, why, err := etcdCertificates(ctx, s.Workload, c.Namespace, time.Now())
	if err != nil {
		return fail(err)
	}
	if why != "" {
		block("%s", why)
	}
	tcps, err := s.Workload.ListCRsAllNamespaces(ctx, kamajiGroup, kamajiVersion, "tenantcontrolplanes", "")
	if err != nil && !kamajik8s.NotFound(err) {
		return fail(err)
	}
	var replicas []int
	for _, t := range tcps {
		n, _ := dig(t, "spec", "controlPlane", "deployment", "replicas").(float64)
		replicas = append(replicas, max(int(n), 1))
	}
	ha := severalPlanes(tcps)
	recorded := 0
	if in.Status.Etcd != nil {
		recorded = in.Status.Etcd.Members
	}
	if want == 1 {
		switch {
		case max(r.Members, recorded) > 1:
			block("The store of the tenant clusters has %d members and does not go back to one: set etcdMembers to 3.", max(r.Members, recorded))
		case len(ha) > 0 && moves:
			block("%s", oneMemberStops(ha))
		case len(ha) > 0: // this run does not restart it, and may be what repairs the platform
			r.Warnings = append(r.Warnings, oneMemberStops(ha))
		}
		return r
	}
	if r.Members >= etcdThree {
		return r
	}
	owned := map[string]bool{}
	for _, name := range []string{"data-" + etcdPod(1), "data-" + etcdPod(2), etcdSnapshotPVC} {
		claim, err := s.Workload.GetCore(ctx, "persistentvolumeclaims", c.Namespace, name)
		if err != nil {
			return fail(err)
		}
		owned[name] = claim != nil
	}
	need := 0
	for i := 1; i < etcdThree; i++ {
		if !owned["data-"+etcdPod(i)] {
			need += etcdVolumeGiB
		} else if r.Members == 1 && recorded <= 1 {
			block("%s", etcdLeftover(c.Namespace, i))
		}
	}
	if !owned[etcdSnapshotPVC] {
		need += etcdSnapshotGiB
	}
	or := " Or keep one member (etcdMembers: 1): every tenant API server then stops for each restart of etcd."
	if len(ha) > 0 {
		or = fmt.Sprintf(" %d tenant clusters have several control planes, so etcdMembers cannot stay at 1.", len(ha))
	}
	for _, g := range in.Spec.platformCluster().NodeGroups {
		if g.Name != groupKamaji {
			continue
		}
		if n := g.floor(); n < etcdThree {
			r.Warnings = append(r.Warnings, fmt.Sprintf("The group kamaji has %d of the three machines that three members need to survive the loss of one. A member stays on the Proxmox node it starts on: machines added "+
				"after the growth do not help. For high availability add them first, with an apply of their own at a quiet hour.", n))
		}
		if why := kamajiRoom(g, replicas, etcdThree); why != "" {
			block("Three members of etcd do not fit the group kamaji: %s%s", why, or)
		}
		// Each volume is on the Proxmox node of the machine its pod starts on, and all may start on one.
		for _, node := range g.Nodes {
			if need == 0 {
				break
			}
			avail := int64(-1)
			if s.CAPI != nil {
				if stores, err := s.CAPI.NodeStorages(ctx, node); err == nil {
					for _, st := range stores {
						if st.Storage == in.Spec.Storage.Boot {
							avail = st.Avail
						}
					}
				}
			}
			if avail < 0 {
				r.Warnings = append(r.Warnings, fmt.Sprintf("The free space of store %s on node %s could not be read: etcd needs %d GiB there.", in.Spec.Storage.Boot, node, need))
			} else if avail < int64(need)<<30 {
				block("Store %s on node %s has %d GiB free, and two more members of etcd and a snapshot of it need %d GiB: make room for %d GiB.%s", in.Spec.Storage.Boot, node, avail>>30, need,
					need-int(avail>>30), or)
			}
		}
	}
	if text, err := s.Workload.PodProxy(ctx, c.Namespace, etcdPod(0), 2381, "metrics"); err == nil {
		if p99 := histogramP99(string(text), "etcd_disk_wal_fsync_duration_seconds"); p99 > etcdSlowSync {
			r.Warnings = append(r.Warnings, fmt.Sprintf("The disk of etcd is slow: one write in a hundred takes %.0f ms or more to sync, and etcd wants under %.0f ms. Three members on it write three times as much and can lose "+
				"their leader for a moment. A faster boot store is worth it before you go on.", p99*1000, etcdSlowSync*1000))
		}
	}
	return r
}

// etcdTag is the tag of the etcd image that c brings.
func etcdTag(c *Component) string { return fmt.Sprint(dig(c.Values, "image", "tag")) }

// severalPlanes names the tenant control planes with more than one API server.
func severalPlanes(tcps []map[string]any) (out []string) {
	for _, t := range tcps {
		if n, _ := dig(t, "spec", "controlPlane", "deployment", "replicas").(float64); n > 1 && !deleting(t) {
			out = append(out, nsName(t))
		}
	}
	return out
}

func oneMemberStops(ha []string) string {
	return fmt.Sprintf("etcdMembers is 1, and %d tenant clusters have several control planes, which a restart of the one etcd member stops all together: %s. Set etcdMembers to 3 and make room for %d GiB on the boot store.",
		len(ha), clip(strings.Join(ha, ", ")), etcdGrowthGiB)
}

// histogramP99 is the 99th percentile of a Prometheus histogram, linear inside its bucket; 0 when it holds nothing.
func histogramP99(text, name string) float64 {
	type bucket struct{ le, n float64 }
	var buckets []bucket
	for line := range strings.Lines(text) {
		rest, ok := strings.CutPrefix(line, name+`_bucket{le="`)
		if !ok {
			continue
		}
		le, count, _ := strings.Cut(strings.TrimSpace(rest), `"} `)
		b, err1 := strconv.ParseFloat(le, 64) // +Inf too
		n, err2 := strconv.ParseFloat(count, 64)
		if err1 == nil && err2 == nil {
			buckets = append(buckets, bucket{b, n})
		}
	}
	if len(buckets) == 0 || buckets[len(buckets)-1].n == 0 {
		return 0
	}
	rank, below := buckets[len(buckets)-1].n*0.99, bucket{}
	for i, b := range buckets {
		if b.n >= rank {
			if i == len(buckets)-1 { // above the last bound
				return below.le
			}
			return below.le + (b.le-below.le)*(rank-below.n)/(b.n-below.n)
		}
		below = b
	}
	return 0
}

// NeedEtcd completes p with what the site says about the members of etcd, for the apply without a target and for each
// upgrade on offer: the row etcd.members when the run adds members, and why it would stop. read is called for a BOM that
// manages them alone. The reasons against an upgrade that has begun stand in p.Blocking, like those against an apply.
func (p *Plan) NeedEtcd(in *Installation, read func(b *BOM) EtcdRead) {
	moves := slices.DeleteFunc([]*Upgrade{p.Upgrade, p.Replacement}, func(u *Upgrade) bool { return u == nil })
	at := func(ref BOMRef, blocking *[]string, changes *[]PlanChange) bool {
		b, ok := Lookup(ref.SHA256)
		if !ok || etcdComponent(b.BOM) == nil {
			return false
		}
		r := read(b.BOM)
		if r.err != nil && slices.ContainsFunc(moves, func(u *Upgrade) bool { return u.To == ref }) { // no reason to refuse here: stage 1 of an upgrade needs the answer
			*changes = append(*changes, PlanChange{Cluster: ClusterName, Name: "etcd.members", Class: ClassChart, Stage: stageWorkloadPlatform,
				Impact: "Whether the etcd of the tenant clusters grows, and whether there is room, could not be read (" + clip(r.err.Error()) + "). Read the plan again; the run reads it in its first stage."})
		}
		if r.Members > 0 && r.Members < in.Spec.etcdMembers() {
			c := PlanChange{Cluster: ClusterName, Name: "etcd.members", From: strconv.Itoa(r.Members), To: strconv.Itoa(etcdThree), Class: ClassChart, Stage: stageWorkloadPlatform,
				Impact: etcdGrowthImpact, Blocking: strings.Join(r.Blocking, " ")}
			if len(r.Warnings) > 0 {
				c.Impact += " " + strings.Join(r.Warnings, " ")
			}
			*changes = append(*changes, c)
		}
		for _, why := range r.Blocking {
			*blocking = append(*blocking, "etcd.members: "+why)
		}
		return len(r.Blocking) > 0
	}
	at(p.Target, &p.Blocking, &p.Changes)
	for _, u := range moves {
		if u.To.SHA256 == p.Target.SHA256 {
			continue
		}
		if at(u.To, &u.Blocking, &u.Changes) {
			u.Allowed, u.Confirm = false, ""
		}
		u.Effects = in.effects(u.Changes) // the growth replaces API servers, also when the release moves no chart for it
	}
}

const etcdGrowthImpact = "The etcd that holds the state of every tenant cluster grows to three members, so that a restart of one stops no tenant API server. The run saves a snapshot first, " +
	"adds two members beside the running one, then replaces the API servers of each tenant cluster once, one cluster at a time: the new ones are Ready and the old ones out of the " +
	"load balancer before they stop. A connection that stays open is closed and must be made again. A cluster that waits for its turn serves and cannot be changed or deleted. " +
	"The members never go back to one."

// etcdChecks is the end of stage 1: what the plan blocks for, read again before anything moves. A platform cluster that
// does not answer holds only an upgrade: an apply may be what brings it back, and the growth reads all of it again.
func (x *acq) etcdChecks(ctx context.Context) error {
	if x.run.Part != "" || !x.in.Installed() || etcdComponent(x.bom) == nil {
		return nil
	}
	seed, err := x.seed()
	if err != nil {
		return err
	}
	wl, err := x.workload(ctx, seed)
	r := EtcdRead{err: err}
	if err == nil {
		r = ReadEtcd(ctx, x.in, x.bom, RollSite{CAPI: x.capi, Workload: wl})
	}
	if r.err != nil {
		if x.from == nil {
			return nil
		}
		return classify(CodeWorkloadUnreachable, r.err)
	}
	if len(r.Warnings) > 0 {
		if err := x.saveStage(ctx, func(s *Stage) {
			s.Items = append(slices.DeleteFunc(slices.Clone(s.Items), func(i StageItem) bool { return i.ID == etcdItem }), StageItem{ID: etcdItem, State: CheckWarn, Message: clip(strings.Join(r.Warnings, " "))})
		}); err != nil {
			return err
		}
	}
	if len(r.Blocking) > 0 {
		x.unchanged = true
		return permanent(CodePreflightFailed, "etcd.members: %s Nothing was changed.", clip(strings.Join(r.Blocking, " ")))
	}
	return nil
}
