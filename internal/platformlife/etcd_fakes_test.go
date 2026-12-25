package platformlife

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	etcdNS     = "kamaji-system"
	etcdSts    = "/apis/apps/v1/namespaces/kamaji-system/statefulsets/kamaji-etcd"
	etcdPods   = seedNS + "kamaji-system/pods/"
	etcdClaims = seedNS + "kamaji-system/persistentvolumeclaims/data-"
	etcdSecret = seedNS + "kamaji-system/secrets/"
	dataStore  = "/apis/kamaji.clastix.io/v1alpha1/datastores/default"
	etcdApp    = appsPath + "pc-platform-kamaji-etcd"
)

const microTime = "2006-01-02T15:04:05.000000Z" // of one length, so that it sorts

var looks int // that waited, since the test's platform was made

// A look that waits ends the acquisition after 25 of them, without a real wait.
func init() {
	lookPause = func(ctx context.Context, d time.Duration) error {
		if d != etcdLookEvery {
			return ctx.Err()
		}
		if looks++; looks%25 == 0 {
			return errors.New("the acquisition is over")
		}
		return ctx.Err()
	}
}

// etcdWorld is what makes the objects around the tenants' etcd move on the fakes: ArgoCD's sync of kamaji-etcd, the
// StatefulSet controller with its partition, etcd's membership with learners, leader and majority, Kamaji and its Cluster
// API provider, and the Deployments of the tenant API servers with their Service. It runs one step before every request to
// the platform cluster, and notes what a tenant would have felt (broken).
type etcdWorld struct {
	t       *testing.T
	p       *platform
	cluster uint64
	members []etcdMember
	data    [3]bool  // the member's volume holds a store
	lead    int      // the ordinal that leads
	dead    [3]bool  // the machine of the member is away: its pod does not run
	starts  [3]bool  // false: the pod never gets as far as its container
	wal     string   // the metrics of member 0
	asked   []string // every tool that ran
	parts   []int    // the partitions, as they changed
	lose    map[string]bool
	// broken are the moments a client would have failed: a stopped API server that was still in its Service, an etcd
	// without a majority, or an API server left without its only member.
	broken []string
	uids   int
	paths  []string
	clock  int // requests so far: an API server needs a few of them to get Ready
	// cut, when set, runs after every tool and every write: a test stops the run there.
	cut func(what string)
	// stuck are the clusters whose new API servers never get Ready.
	stuck map[string]bool
	// bad, in the arguments of an API server, keeps it from getting Ready.
	bad string
	// partly are the clusters of which only so many new API servers get Ready.
	partly map[string]int
	now    float64 // the time in seconds, which stands still unless a test moves it
	db     int     // the size of the store in GiB, and whether the snapshot's volume holds one of it
	saved  bool
	// slowSlices: the EndpointSlices follow the pods and the Service only at every twentieth request.
	slowSlices bool
	// noAgents: the tenant clusters have no machines, so no konnectivity agent.
	noAgents bool
	// mute is how many more questions for an agent do not get to the konnectivity server.
	mute int
	// blind are the moments in which a Service named an API server without an agent, while others had one: a webhook, an
	// aggregated API or an exec through it would have failed.
	blind []string
	// requests are the Applications whose kamajiControlPlane.resources the API servers of "<namespace>/<name>" get.
	requests map[string]string
}

var testCerts = sync.OnceValue(func() map[string]map[string][]byte { return issueEtcdCerts(1, nil) })

// issueEtcdCerts are both Secrets as the chart's Job signs them for members members: for a year, below a CA of five.
func issueEtcdCerts(members int, extra func(*x509.Certificate)) map[string]map[string][]byte {
	key := func() (*rsa.PrivateKey, []byte) {
		k := must(rsa.GenerateKey(rand.Reader, 2048))
		return k, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	}
	now := time.Now().Truncate(time.Second)
	caKey, caKeyPEM := key()
	caCert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Clastix CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(5, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER := must(x509.CreateCertificate(rand.Reader, caCert, caCert, &caKey.PublicKey, caKey))
	ca := must(x509.ParseCertificate(caDER))
	sign := func(subject pkix.Name, usage []x509.ExtKeyUsage, names []string, ips []net.IP) (cert, keyPEM []byte) {
		k, kp := key()
		c := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: subject, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0),
			KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: usage, DNSNames: names, IPAddresses: ips}
		if extra != nil {
			extra(c)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: must(x509.CreateCertificate(rand.Reader, c, ca, &k.PublicKey, caKey))}), kp
	}
	both, local := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, []net.IP{net.IPv4(127, 0, 0, 1)}
	server, peer := []string{"kamaji-etcd-client.kamaji-system.svc.cluster.local", "etcd-server"}, []string{}
	for i := range members {
		pod := etcdPod(i)
		server = append(server, pod+".kamaji-etcd.kamaji-system.svc.cluster.local")
		peer = append(peer, pod, pod+".kamaji-etcd", pod+".kamaji-etcd.kamaji-system.svc", pod+".kamaji-etcd.kamaji-system.svc.cluster.local")
	}
	s := map[string][]byte{"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), "ca.key": caKeyPEM}
	s["server.pem"], s["server-key.pem"] = sign(pkix.Name{CommonName: "etcd"}, both, server, local)
	s["peer.pem"], s["peer-key.pem"] = sign(pkix.Name{CommonName: "etcd"}, both, peer, local)
	r := map[string][]byte{}
	r["tls.crt"], r["tls.key"] = sign(pkix.Name{CommonName: "root", Organization: []string{"system:masters"}}, both[1:], nil, nil)
	return map[string]map[string][]byte{etcdCertsSecret: s, etcdRootSecret: r}
}

func newEtcdWorld(t *testing.T, p *platform) *etcdWorld {
	w := &etcdWorld{t: t, p: p, cluster: 13072747873040111955, starts: [3]bool{true, true, true}, lose: map[string]bool{}, stuck: map[string]bool{}}
	p.etcd, looks = w, 0
	p.seed.onApply = w.applied
	p.wl.tick = w.tick
	p.wl.onDelete = w.deleted
	p.wl.metrics = func() string { return w.wal }
	p.wl.agents = func(path string) int {
		pod := w.get(strings.TrimSuffix(strings.Replace(path, "/pods/http:", "/pods/", 1), ":8134/proxy/readyz"))
		switch {
		case w.mute > 0:
			w.mute--
			return http.StatusNotFound
		case dig(pod, "agent") == true:
			return http.StatusOK
		}
		return http.StatusInternalServerError
	}
	p.r.EtcdExec = w.exec
	return w
}

func (w *etcdWorld) uid() string { w.uids++; return fmt.Sprintf("w-%d", w.uids) }

func (w *etcdWorld) get(path string) map[string]any { return w.p.wl.objs[path] }

func (w *etcdWorld) secrets(data map[string]map[string][]byte) {
	for name, d := range data {
		enc := map[string]any{}
		for k, v := range d {
			enc[k] = base64.StdEncoding.EncodeToString(v)
		}
		w.p.wl.objs[etcdSecret+name] = map[string]any{"metadata": map[string]any{"name": name, "namespace": etcdNS}, "data": enc}
	}
}

// applied is ArgoCD's sync of kamaji-etcd (the seed's lock is held).
func (w *etcdWorld) applied(app map[string]any) {
	if str(app, "metadata", "name") != "pc-platform-kamaji-etcd" {
		return
	}
	f := w.p.wl
	f.mu.Lock()
	defer f.mu.Unlock()
	v, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	n := int(number(v["replicas"]))
	command := []any{"etcd", "--initial-cluster-state=new", "--initial-cluster=" + strconv.Itoa(n)}
	extra, _ := v["extraArgs"].([]any)
	containers := []any{map[string]any{"name": "etcd", "command": append(command, extra...), "image": fmt.Sprint(dig(v, "image", "tag")), "resources": v["resources"]}}
	template := map[string]any{"metadata": map[string]any{"annotations": v["podAnnotations"]}, "spec": map[string]any{"containers": containers}}
	sts := f.objs[etcdSts]
	if sts == nil {
		if f.objs[etcdSecret+etcdCertsSecret] == nil && f.objs[etcdSecret+etcdRootSecret] == nil { // the chart's Job
			if n == 1 {
				w.secrets(testCerts())
			} else {
				w.secrets(issueEtcdCerts(n, nil))
			}
		}
		sts = map[string]any{"metadata": map[string]any{"name": "kamaji-etcd", "namespace": etcdNS, "uid": w.uid()}, "spec": map[string]any{}, "status": map[string]any{}}
		f.objs[etcdSts] = sts
	}
	spec := sts["spec"].(map[string]any)
	if had := int(number(spec["replicas"])); n < had {
		w.t.Errorf("etcd lost replicas: %d to %d", had, n)
	}
	spec["replicas"], spec["template"] = float64(n), template
	if dig(v, "datastore", "enabled") == true {
		var endpoints []any
		for i := range n {
			endpoints = append(endpoints, etcdClient(etcdNS, i))
		}
		f.objs[dataStore] = map[string]any{"metadata": map[string]any{"name": "default"}, "spec": map[string]any{"endpoints": endpoints}}
		app["status"].(map[string]any)["resources"] = []any{map[string]any{"kind": "StatefulSet", "name": "kamaji-etcd", "status": "Synced"}, map[string]any{"kind": "DataStore", "name": "default", "status": "Synced"}, hook("ConfigMap", "kamaji-etcd-csr"), hook("ServiceAccount", "kamaji-etcd")}
	} else { // left out and not pruned
		st := app["status"].(map[string]any)
		st["sync"].(map[string]any)["status"] = "OutOfSync"
		st["resources"] = []any{map[string]any{"kind": "StatefulSet", "name": "kamaji-etcd", "status": "Synced"},
			map[string]any{"kind": "DataStore", "name": "default", "status": "OutOfSync", "requiresPruning": true}, hook("ConfigMap", "kamaji-etcd-csr"), hook("ServiceAccount", "kamaji-etcd")}
	}
}

// hook is what ArgoCD lists for an object that a hook of the chart left on the cluster: no status.
func hook(kind, name string) map[string]any {
	return map[string]any{"kind": kind, "name": name, "hook": true, "requiresPruning": true}
}

func number(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func (w *etcdWorld) tick() {
	w.clock++
	w.paths = nil
	w.kubeletAndSets()
	w.kamaji()
	for path, o := range w.p.wl.objs {
		if strings.HasSuffix(path, agentSlice) && dig(o, "metadata", "creationTimestamp") == nil {
			o["metadata"].(map[string]any)["creationTimestamp"] = time.Now().UTC().Format(microTime)
		}
	}
}

func (w *etcdWorld) member(i int) *etcdMember {
	for k := range w.members {
		if w.members[k].PeerURLs[0] == etcdPeer(etcdNS, i) {
			return &w.members[k]
		}
	}
	return nil
}

func (w *etcdWorld) running(i int) bool {
	_, running := etcdContainer(w.get(etcdPods + etcdPod(i)))
	return running && !w.dead[i]
}

func (w *etcdWorld) voters() (all, up int) {
	for i := range 3 {
		if m := w.member(i); m.votes() {
			if all++; w.running(i) {
				up++
			}
		}
	}
	return all, up
}

func (w *etcdWorld) majority() bool { all, up := w.voters(); return up > all/2 }

// kubeletAndSets is the StatefulSet controller, and etcd's start in each new pod.
func (w *etcdWorld) kubeletAndSets() {
	if o := w.get(etcdPods + etcdToolPod); o != nil {
		o["status"] = map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	}
	sts := w.get(etcdSts)
	if sts == nil {
		return
	}
	n, partition := int(number(dig(sts, "spec", "replicas"))), int(number(dig(sts, "spec", "updateStrategy", "rollingUpdate", "partition")))
	if len(w.parts) == 0 || w.parts[len(w.parts)-1] != partition {
		w.parts = append(w.parts, partition)
	}
	template := dig(sts, "spec", "template")
	status := sts["status"].(map[string]any)
	status["updateRevision"] = sumOf(template)
	if status["currentRevision"] == nil {
		status["currentRevision"], status["currentTemplate"] = status["updateRevision"], template
	}
	at := func(i int) string {
		return str(w.get(etcdPods+etcdPod(i)), "metadata", "labels", "controller-revision-hash")
	}
	for i := range n {
		path := etcdPods + etcdPod(i)
		if w.get(path) != nil {
			continue
		}
		revision, from := status["updateRevision"], template
		if i < partition {
			revision, from = status["currentRevision"], status["currentTemplate"]
		}
		w.p.wl.objs[etcdClaims+etcdPod(i)] = map[string]any{"metadata": map[string]any{"name": "data-" + etcdPod(i), "namespace": etcdNS}, "status": map[string]any{"phase": "Bound"}}
		pod := map[string]any{"metadata": map[string]any{"name": etcdPod(i), "namespace": etcdNS, "uid": w.uid(), "labels": map[string]any{"controller-revision-hash": revision, "app.kubernetes.io/name": "kamaji-etcd"}},
			"spec": map[string]any{"nodeName": "pc-platform-kamaji-pve2", "containers": dig(from, "spec", "containers")}, "status": map[string]any{"phase": "Pending"}}
		w.p.wl.objs[path] = pod
		if w.starts[i] {
			w.start(i, pod)
		}
		return // one pod at a time
	}
	for i := n - 1; i >= partition; i-- { // the rolling update, only while every pod runs
		if at(i) == status["updateRevision"] {
			if !w.running(i) {
				return
			}
			continue
		}
		w.stop(i)
		delete(w.p.wl.objs, etcdPods+etcdPod(i))
		return
	}
	if partition == 0 {
		status["currentRevision"], status["currentTemplate"] = status["updateRevision"], template
	}
}

// stop checks what the end of member i's process means.
func (w *etcdWorld) stop(i int) {
	if !w.running(i) {
		return
	}
	if all, up := w.voters(); w.member(i).votes() && up-1 <= all/2 {
		w.broken = append(w.broken, fmt.Sprintf("etcd without a majority when %s stops", etcdPod(i)))
	}
	if w.lead == i && len(w.members) == 3 {
		w.broken = append(w.broken, etcdPod(i)+" leads when it stops")
	}
	if i == 0 {
		for path, o := range w.p.wl.objs {
			if strings.Contains(path, "/pods/") && condition(o, "Ready") == "True" && len(etcdServers(o["spec"])) == 1 {
				w.broken = append(w.broken, str(o, "metadata", "name")+" loses its only etcd member")
			}
		}
	}
}

func (w *etcdWorld) start(i int, pod map[string]any) {
	command, _ := dig(pod["spec"].(map[string]any)["containers"].([]any)[0], "command").([]any)
	listed := 0
	for _, a := range command {
		if v, ok := strings.CutPrefix(a.(string), "--initial-cluster="); ok {
			listed, _ = strconv.Atoi(v)
		}
	}
	joins := slices.Contains(command, any(etcdStateFlag))
	m, ok := w.member(i), false
	switch {
	case w.data[i]:
		ok = m != nil
	case !joins:
		if i == 0 || w.member(i) == nil && listed == 3 && len(w.members) < 3 {
			w.members = append(w.members, etcdMember{ID: 1<<60 + uint64(i), Name: etcdPod(i), PeerURLs: []string{etcdPeer(etcdNS, i)}})
			w.data[i], ok = true, true
		} else {
			w.broken = append(w.broken, etcdPod(i)+" starts a store of its own")
		}
	default:
		if ok = m != nil && listed == len(w.members); ok {
			w.data[i], m.Name = true, etcdPod(i)
		}
	}
	state := map[string]any{"name": "etcd", "restartCount": 0, "state": map[string]any{"running": map[string]any{}}}
	if !ok {
		state = map[string]any{"name": "etcd", "restartCount": 3, "state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}, "lastState": map[string]any{"terminated": map[string]any{"exitCode": 1}}}
	}
	pod["status"] = map[string]any{"phase": "Running", "containerStatuses": []any{state}}
	raw, _ := json.Marshal(pod) // numbers as an API server answers them
	var clean map[string]any
	_ = json.Unmarshal(raw, &clean)
	w.p.wl.objs[etcdPods+etcdPod(i)] = clean
}

func sumOf(v any) string {
	raw, _ := json.Marshal(v)
	h := uint32(2166136261)
	for _, b := range raw {
		h = (h ^ uint32(b)) * 16777619
	}
	return fmt.Sprintf("%08x", h)
}

// exec is etcdctl and etcdutl.
func (w *etcdWorld) exec(_ context.Context, cmd []string) (*kamajik8s.ExecResult, error) {
	f := w.p.wl
	f.mu.Lock()
	defer f.mu.Unlock()
	w.tick()
	var endpoints, args []string
	for _, a := range cmd[1:] {
		if v, ok := strings.CutPrefix(a, "--endpoints="); ok {
			endpoints = strings.Split(v, ",")
		} else if !strings.HasPrefix(a, "--command-timeout") && !strings.HasPrefix(a, "--write-out") {
			args = append(args, a)
		}
	}
	what := cmd[0] + " " + strings.Join(args, " ")
	w.asked = append(w.asked, what)
	if w.cut != nil {
		defer w.cut(what)
	}
	if o := w.get(etcdPods + etcdToolPod); o == nil {
		w.t.Errorf("%s without the tool pod", what)
	}
	answer := func(v any) (*kamajik8s.ExecResult, error) {
		raw, _ := json.Marshal(v)
		return &kamajik8s.ExecResult{Stdout: string(raw)}, nil
	}
	fail := func(format string, a ...any) (*kamajik8s.ExecResult, error) {
		return &kamajik8s.ExecResult{Stdout: "null", Stderr: "Error: " + fmt.Sprintf(format, a...), ExitCode: 1}, nil
	}
	of := func(url string) int { // the ordinal of an address, -1 when the certificate or the pod does not answer there
		host, port, _ := strings.Cut(strings.TrimPrefix(url, "https://"), ":")
		i, _ := strconv.Atoi(strings.TrimPrefix(strings.Split(host, ".")[0], "kamaji-etcd-"))
		file := "server.pem"
		if port == "2380" {
			file = "peer.pem"
		}
		raw, _ := base64.StdEncoding.DecodeString(str(w.get(etcdSecret+etcdCertsSecret), "data", file))
		b, _ := pem.Decode(raw)
		if c, err := x509.ParseCertificate(b.Bytes); err != nil || c.VerifyHostname(host) != nil || !w.running(i) {
			return -1
		}
		return i
	}
	leader := func() int {
		for n := range 3 { // the one that leads, or else the next that can
			if i := (w.lead + n) % 3; w.member(i).votes() && w.running(i) {
				w.lead = i
				return i
			}
		}
		return -1
	}
	leader()
	first := of(endpoints0(endpoints))
	switch {
	case strings.HasPrefix(what, "etcdutl snapshot status"):
		return answer(map[string]any{"hash": 3260193388, "revision": 4711})
	case strings.HasPrefix(what, "etcdctl snapshot save"), what == "etcdctl user get root":
		if first < 0 {
			return fail("no answer")
		}
		if args[0] == "snapshot" { // the new file is written beside the old one
			size, _ := strconv.Atoi(strings.TrimSuffix(str(w.get(seedNS+"kamaji-system/persistentvolumeclaims/"+etcdSnapshotPVC), "spec", "resources", "requests", "storage"), "Gi"))
			if need := w.db; w.saved && 2*need > size || need > size {
				return fail("write /snapshot/etcd.db.part: no space left on device")
			}
			w.saved = true
		}
		return answer(nil)
	case strings.HasPrefix(what, "etcdctl endpoint status") && strings.HasSuffix(endpoints[0], ":2380"):
		if first < 0 {
			return fail("x509: certificate is valid for other names")
		}
		res, err := fail("context deadline exceeded")
		res.Stderr = `{"error":"error reading server preface: http2: frame too large"}` + "\n" + res.Stderr
		return res, err
	case what == "etcdctl endpoint status":
		out := []any{}
		for _, u := range endpoints {
			i := of(u)
			if i < 0 {
				continue
			}
			var id, lead uint64
			if m := w.member(i); m != nil {
				id = m.ID
			}
			if l := leader(); l >= 0 && w.majority() {
				lead = w.member(l).ID
			}
			out = append(out, map[string]any{"Endpoint": u, "Status": map[string]any{"header": map[string]any{"cluster_id": w.cluster, "member_id": id}, "leader": lead, "raftAppliedIndex": 100}})
		}
		return answer(out)
	case what == "etcdctl endpoint health":
		out, bad := []any{}, false
		for _, u := range endpoints {
			i := of(u)
			ok := i >= 0 && w.member(i).votes() && w.majority()
			bad = bad || !ok
			out = append(out, map[string]any{"endpoint": u, "health": ok})
		}
		res, err := answer(out)
		if bad {
			res.ExitCode, res.Stderr = 1, "Error: unhealthy cluster"
		}
		return res, err
	case first < 0 || !w.member(first).votes():
		return fail("rpc not supported for learner")
	case !w.majority():
		return fail("etcdserver: request timed out")
	case what == "etcdctl member list":
		return answer(map[string]any{"header": map[string]any{"cluster_id": w.cluster}, "members": w.members})
	case args[0] == "move-leader":
		id, _ := strconv.ParseUint(args[1], 16, 64)
		if first != leader() || !w.member(int(id-1<<60)).votes() {
			return fail("etcdserver: not leader")
		}
		w.lead = int(id - 1<<60)
		return answer(nil)
	case args[1] == "add":
		i, _ := strconv.Atoi(strings.TrimPrefix(args[2], "kamaji-etcd-"))
		switch {
		case w.member(i) != nil:
			return fail("etcdserver: member ID already exist")
		case slices.ContainsFunc(w.members, func(m etcdMember) bool { return m.IsLearner }):
			return fail("etcdserver: too many learner members in cluster")
		case !slices.Contains(args, "--learner"):
			w.t.Errorf("a new member votes at once: %v", args)
		}
		w.members = append(w.members, etcdMember{ID: 1<<60 + uint64(i), PeerURLs: []string{etcdPeer(etcdNS, i)}, IsLearner: true})
	case args[1] == "promote":
		if first != leader() || len(endpoints) != 1 {
			return fail("etcdserver: request timed out") // a follower passes it on without the user
		}
		id, _ := strconv.ParseUint(args[2], 16, 64)
		k := slices.IndexFunc(w.members, func(m etcdMember) bool { return m.ID == id })
		i := int(id - 1<<60)
		// The leader looks at how far the learner had come (Raft's Match) and not at whether it is still there.
		if !w.members[k].IsLearner || w.members[k].Name == "" || !w.data[i] {
			return fail("etcdserver: can only promote a learner member which is in sync with leader")
		}
		w.members[k].IsLearner = false
	default:
		w.t.Errorf("no such tool: %s", what)
	}
	if key := strings.Join(args[1:3], " "); w.lose[key] {
		delete(w.lose, key)
		return nil, fmt.Errorf("%w: exec: stream closed without an exit status", kamajik8s.ErrUnreachable)
	}
	return answer(nil)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func endpoints0(e []string) string {
	if len(e) == 0 {
		return "https://none:0"
	}
	return e[0]
}

// deleted sees every delete a run makes.
func (w *etcdWorld) deleted(path string, obj map[string]any) {
	if obj == nil || !strings.Contains(path, "/pods/") {
		return
	}
	name := str(obj, "metadata", "name")
	for i := range 3 {
		if name == etcdPod(i) && str(obj, "metadata", "namespace") == etcdNS {
			w.stop(i)
		}
	}
	w.gone(obj)
}

// gone: an API server stops. A client feels it while an EndpointSlice still names the pod.
func (w *etcdWorld) gone(pod map[string]any) {
	ns, uid := str(pod, "metadata", "namespace"), dig(pod, "metadata", "uid")
	for _, path := range w.under("/apis/discovery.k8s.io/v1/namespaces/" + ns + "/") {
		endpoints, _ := w.get(path)["endpoints"].([]any)
		if slices.ContainsFunc(endpoints, func(e any) bool { return dig(e, "targetRef", "uid") == uid }) {
			w.broken = append(w.broken, str(pod, "metadata", "name")+" stops while its Service names it")
		}
	}
}

// cluster adds a tenant cluster with replicas API servers that run on one etcd address.
func (w *etcdWorld) tenant(ns, name string, replicas int, ready int, args ...any) {
	f := w.p.wl
	f.mu.Lock()
	defer f.mu.Unlock()
	m := func() map[string]any { return map[string]any{"name": name, "namespace": ns, "uid": w.uid()} }
	f.objs["/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/"+ns+"/kamajicontrolplanes/"+name] = map[string]any{"metadata": m(),
		"spec": map[string]any{"apiServer": map[string]any{"extraArgs": args}, "addons": map[string]any{"konnectivity": map[string]any{}}}}
	f.objs["/apis/kamaji.clastix.io/v1alpha1/namespaces/"+ns+"/tenantcontrolplanes/"+name] = map[string]any{"metadata": m(),
		"spec": map[string]any{"dataStore": "default", "controlPlane": map[string]any{"deployment": map[string]any{"replicas": float64(replicas), "extraArgs": map[string]any{"apiServer": args}}}}}
	blind := w.blind
	for range 12 {
		w.tick()
	}
	felt := w.broken
	for i, path := range w.apiPods(ns, name) { // the ones that are not Ready
		if i >= ready {
			f.objs[path]["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}, "never": true}
		}
	}
	w.tick()
	w.broken, w.blind = felt, blind
}

func (w *etcdWorld) apiPods(ns, name string) []string {
	var out []string
	for _, path := range w.under(seedNS + ns + "/pods/") {
		if o := w.get(path); str(o, "metadata", "labels", kamajiName) == name && str(o, "status", "phase") != "Failed" { // which its ReplicaSet does not count
			out = append(out, path)
		}
	}
	return out
}

// under are the paths below prefix, from a sorted list made once for each step and after each object rollout adds.
func (w *etcdWorld) under(prefix string) []string {
	if w.paths == nil {
		w.paths = slices.Sorted(maps.Keys(w.p.wl.objs))
	}
	from, _ := slices.BinarySearch(w.paths, prefix)
	to := from
	for to < len(w.paths) && strings.HasPrefix(w.paths[to], prefix) {
		to++
	}
	return slices.DeleteFunc(slices.Clone(w.paths[from:to]), func(p string) bool { return w.get(p) == nil })
}

// kamaji is the provider (arguments), Kamaji (the Deployment), the Deployment controller and the Service.
func (w *etcdWorld) kamaji() {
	objs := w.p.wl.objs
	const tcps = "/apis/kamaji.clastix.io/v1alpha1/namespaces/"
	for _, path := range w.under(tcps) {
		t := objs[path]
		ns, name := str(t, "metadata", "namespace"), str(t, "metadata", "name")
		kcp := objs["/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/"+ns+"/kamajicontrolplanes/"+name]
		if ns == "" || kcp == nil {
			continue // another test's object
		}
		if deleting(t) { // Kamaji finishes no deletion of a paused one
			if !annotated(t, kamajiPaused) {
				for _, p := range slices.Concat(w.apiPods(ns, name), w.under("/apis/apps/v1/namespaces/"+ns+"/replicasets/"+name+"-"),
					[]string{"/apis/apps/v1/namespaces/" + ns + "/deployments/" + name, seedNS + ns + "/services/" + name, "/apis/discovery.k8s.io/v1/namespaces/" + ns + "/endpointslices/" + name, path}) {
					delete(objs, p)
				}
				w.paths = nil
			}
			continue
		}
		deployment := dig(t, "spec", "controlPlane", "deployment").(map[string]any)
		deployment["extraArgs"] = map[string]any{"apiServer": dig(kcp, "spec", "apiServer", "extraArgs")}
		t["spec"].(map[string]any)["addons"] = dig(kcp, "spec", "addons")
		dpath := "/apis/apps/v1/namespaces/" + ns + "/deployments/" + name
		d := objs[dpath]
		service := seedNS + ns + "/services/" + name
		if !annotated(t, kamajiPaused) {
			objs[service] = map[string]any{"metadata": map[string]any{"name": name, "namespace": ns}, "spec": map[string]any{"selector": map[string]any{kamajiName: name},
				"ports": []any{map[string]any{"name": "kube-apiserver", "port": 6443, "targetPort": 6443}, map[string]any{"name": agentPort, "port": 8132, "targetPort": 8132}}}}
			if d == nil {
				d = map[string]any{"metadata": map[string]any{"name": name, "namespace": ns, "uid": w.uid(), "annotations": map[string]any{}, "ownerReferences": []any{map[string]any{"uid": dig(t, "metadata", "uid")}}}, "spec": map[string]any{}, "status": map[string]any{}}
				objs[dpath] = d
			}
			endpoints, _ := dig(objs[dataStore], "spec", "endpoints").([]any)
			if len(endpoints) == 0 {
				endpoints = []any{etcdClient(etcdNS, 0)}
			}
			urls := []string{}
			for _, e := range endpoints {
				urls = append(urls, "https://"+e.(string))
			}
			args := []any{"--etcd-servers=" + strings.Join(urls, ",")}
			extra, _ := dig(kcp, "spec", "apiServer", "extraArgs").([]any)
			spec := d["spec"].(map[string]any)
			spec["replicas"] = deployment["replicas"]
			spec["strategy"] = map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "100%", "maxUnavailable": 0.0}} // Kamaji's default
			if s := dig(kcp, "spec", "deployment", "strategy"); s != nil {
				spec["strategy"] = s
			}
			c := map[string]any{"name": "kube-apiserver", "args": append(args, extra...)}
			if app := w.requests[ns+"/"+name]; app != "" {
				c["resources"] = dig(objs[appsPath+app], "spec", "source", "helm", "valuesObject", "kamajiControlPlane", "resources", "apiServer")
			}
			spec["template"] = map[string]any{"metadata": map[string]any{"labels": map[string]any{kamajiName: name}}, "spec": map[string]any{"containers": []any{c}}}
		}
		if d != nil {
			w.rollout(ns, name, d)
			if !annotated(t, kamajiPaused) {
				t["status"] = map[string]any{"kubernetesResources": map[string]any{"version": map[string]any{"status": kamajiSays(d)}}}
			}
		}
	}
}

// kamajiSays is the status Kamaji 26.12.4 computes for a control plane whose version does not change
// (KubernetesDeploymentResource.computeStatus).
func kamajiSays(d map[string]any) string {
	n := func(f string) float64 { return number(dig(d, "status", f)) }
	want := number(dig(d, "spec", "replicas"))
	switch {
	case n("readyReplicas") == 0:
		return "NotReady"
	case n("unavailableReplicas") > 0 || n("updatedReplicas") != want || n("readyReplicas") != want || n("replicas") != want:
		return "Unknown"
	}
	return "Ready"
}

// rollout is the Deployment controller of Kubernetes 1.36 (rolling.go, sync.go) with a maxSurge of 100% or a number, its
// ReplicaSets, the kubelets and the EndpointSlice of the Service.
func (w *etcdWorld) rollout(ns, name string, d map[string]any) {
	objs, want := w.p.wl.objs, int(number(dig(d, "spec", "replicas")))
	const revision = "deployment.kubernetes.io/revision"
	at := d["metadata"].(map[string]any)["annotations"].(map[string]any)
	sets := "/apis/apps/v1/namespaces/" + ns + "/replicasets/" + name + "-"
	template := dig(d, "spec", "template").(map[string]any)
	hash, paused := sumOf(template), dig(d, "spec", "paused") == true
	if objs[sets+hash] == nil && !paused { // a paused Deployment starts nothing new, and keeps its revision
		w.paths = nil
		own := maps.Clone(template)
		own["metadata"] = map[string]any{"labels": map[string]any{kamajiName: name, "pod-template-hash": hash}}
		objs[sets+hash] = map[string]any{"metadata": map[string]any{"name": name + "-" + hash, "namespace": ns, "creationTimestamp": time.Now().Add(time.Duration(w.clock) * time.Millisecond).UTC().Format(microTime), "labels": map[string]any{"pod-template-hash": hash}, "annotations": map[string]any{revision: hash},
			"ownerReferences": []any{map[string]any{"uid": dig(d, "metadata", "uid")}}}, "spec": map[string]any{"replicas": 0, "template": own}, "made": w.clock}
	}
	newest := objs[sets+hash] // nil: paused before it was made
	if newest != nil {        // the new set alone follows the Deployment's minReadySeconds
		at[revision] = hash
		newest["spec"].(map[string]any)["minReadySeconds"] = number(dig(d, "spec", "minReadySeconds"))
	}
	var all, old []map[string]any
	for _, path := range w.under(sets) {
		all = append(all, objs[path])
		if path != sets+hash {
			old = append(old, objs[path])
		}
	}
	byAge := func(a, b map[string]any) int { return a["made"].(int) - b["made"].(int) }
	slices.SortStableFunc(all, byAge)
	slices.SortStableFunc(old, byAge)
	hashOf := func(set map[string]any) string { return str(set, "metadata", "labels", "pod-template-hash") }
	isReady := func(path string) bool { return condition(objs[path], "Ready") == "True" }
	of := func(h string) (out []string) {
		for _, path := range w.apiPods(ns, name) {
			if str(objs[path], "metadata", "labels", "pod-template-hash") == h {
				out = append(out, path)
			}
		}
		return out
	}
	// The pods of the last step get Ready now, unless the cluster is stuck, or only a part of the new ones can.
	last, up := "", 0
	if len(all) > 0 {
		last = hashOf(all[len(all)-1])
	}
	for _, path := range of(last) {
		up += btoi(isReady(path))
	}
	for _, path := range w.apiPods(ns, name) {
		st, _ := objs[path]["status"].(map[string]any)
		isNew := str(objs[path], "metadata", "labels", "pod-template-hash") == last
		most, some := w.partly[ns+"/"+name]
		if isReady(path) || st["never"] == true || w.clock-int(number(st["born"])) <= 6 || (isNew && (w.stuck[ns+"/"+name] || some && up >= most)) ||
			w.bad != "" && strings.Contains(jsonOf(objs[path]["spec"]), w.bad) {
			continue
		}
		up += btoi(isNew)
		objs[path]["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "readyAt": w.now}
	}
	available := func(set map[string]any) (n int) {
		for _, path := range of(hashOf(set)) {
			if isReady(path) && w.now-number(dig(objs[path], "status", "readyAt")) >= number(dig(set, "spec", "minReadySeconds")) {
				n++
			}
		}
		return n
	}
	whole := func(set map[string]any) int { return int(number(dig(set, "spec", "replicas"))) }
	surge := want // 100%
	if s := dig(d, "spec", "strategy", "rollingUpdate", "maxSurge"); s != "100%" {
		surge = int(number(s))
	}
	scaleTo := func(set map[string]any, n int) {
		set["spec"].(map[string]any)["replicas"], set["max"] = float64(n), want+surge
	}
	total := func() (n int) {
		for _, set := range all {
			n += whole(set)
		}
		return n
	}
	// scaleDown takes up to most pods from the old sets, the oldest first.
	scaleDown := func(most int, of func(set map[string]any) int) (done int) {
		for _, set := range old {
			n := max(0, min(most-done, of(set), whole(set)))
			scaleTo(set, whole(set)-n)
			done += n
		}
		return done
	}
	var active []map[string]any
	for _, set := range all {
		if whole(set) > 0 {
			active = append(active, set)
		}
	}
	switch {
	case paused && len(active) == 1: // scale, FindActiveOrLatest
		scaleTo(active[0], want)
	case paused && newest != nil && whole(newest) == want && available(newest) == want: // scale, IsSaturated
		scaleDown(total(), whole)
	case paused && len(active) > 1: // scale, in proportion: also a paused one stops pods, the older ones first, where the strategy allows fewer
		add, done, size := want+surge-total(), 0, make([]int, len(active))
		slices.SortStableFunc(active, func(a, b map[string]any) int {
			newerFirst := byAge(b, a)
			if add < 0 {
				newerFirst = -newerFirst
			}
			return cmp.Or(whole(b)-whole(a), newerFirst)
		})
		for i, set := range active {
			share := 0
			if add != done {
				share = int(math.Round(float64(whole(set)*(want+surge))/float64(set["max"].(int)))) - whole(set) // GetReplicaSetProportion
				if add > 0 {
					share = min(share, add-done)
				} else {
					share = max(share, add-done)
				}
			}
			size[i], done = whole(set)+share, done+share
		}
		size[0] = max(0, size[0]+add-done)
		for i, set := range active {
			scaleTo(set, size[i])
		}
	case !paused: // rolloutRolling
		least := want - int(number(dig(d, "spec", "strategy", "rollingUpdate", "maxUnavailable")))
		if n := whole(newest); n < want {
			scaleTo(newest, n+max(0, min(want+surge-total(), want-n)))
		}
		if most := total() - least - (whole(newest) - available(newest)); most > 0 {
			scaleDown(most, func(set map[string]any) int { return whole(set) - available(set) })
			serving := 0
			for _, set := range all {
				serving += min(available(set), whole(set))
			}
			scaleDown(serving-least, whole)
		}
	}
	for _, set := range all {
		h := hashOf(set)
		pods, scale := of(h), whole(set)
		slices.SortStableFunc(pods, func(a, b string) int { return cmp.Compare(btoi(isReady(b)), btoi(isReady(a))) }) // one that is not Ready goes first
		for n := len(pods); n < scale; n++ {
			uid := w.uid()
			objs[seedNS+ns+"/pods/"+name+"-"+uid] = map[string]any{"metadata": map[string]any{"name": name + "-" + uid, "namespace": ns, "uid": uid, "labels": map[string]any{kamajiName: name, kamajiPods: "deployment", "pod-template-hash": h}},
				"spec": dig(set, "spec", "template", "spec"), "status": map[string]any{"born": w.clock}}
			w.paths = nil
		}
		for n := len(pods); n > scale; n-- {
			w.gone(objs[pods[n-1]])
			delete(objs, pods[n-1])
		}
	}
	pods, ready, free := w.apiPods(ns, name), 0, 0
	for _, path := range pods {
		ready += btoi(isReady(path))
	}
	for _, set := range all {
		free += available(set)
	}
	d["status"] = map[string]any{"replicas": len(pods), "updatedReplicas": len(of(hash)), "readyReplicas": ready, "availableReplicas": free, "unavailableReplicas": len(pods) - free}
	slice := "/apis/discovery.k8s.io/v1/namespaces/" + ns + "/endpointslices/" + name
	if w.slowSlices && objs[slice] != nil && w.clock%20 != 0 {
		return
	}
	var endpoints []any
	only := str(objs[seedNS+ns+"/services/"+name], "spec", "selector", podHash)
	for _, path := range w.apiPods(ns, name) {
		if isReady(path) && (only == "" || only == str(objs[path], "metadata", "labels", podHash)) {
			endpoints = append(endpoints, map[string]any{"targetRef": map[string]any{"uid": dig(objs[path], "metadata", "uid")}})
		}
	}
	if before, _ := dig(objs[slice], "endpoints").([]any); len(before) > 0 && len(endpoints) == 0 {
		w.broken = append(w.broken, name+" has no API server in its Service")
	}
	defer w.dial(ns, name, want)
	objs[slice] = map[string]any{"metadata": map[string]any{"name": name, "namespace": ns, "labels": map[string]any{"kubernetes.io/service-name": name}}, "endpoints": endpoints}
}

// older makes the ReplicaSets, and the slices for the agents, older by d.
func (w *etcdWorld) older(d time.Duration) {
	w.p.wl.mu.Lock()
	defer w.p.wl.mu.Unlock()
	for path, o := range w.p.wl.objs {
		if strings.Contains(path, "/replicasets/") || strings.HasSuffix(path, agentSlice) {
			at, _ := time.Parse(time.RFC3339, str(o, "metadata", "creationTimestamp"))
			o["metadata"].(map[string]any)["creationTimestamp"] = at.Add(-d).Format(microTime)
		}
	}
}

// dial is one round of the konnectivity agents: each finds one server more through the Service, while they have fewer than there are
// replicas, or with agentFlag always.
func (w *etcdWorld) dial(ns, name string, replicas int) {
	if w.noAgents {
		return
	}
	named, found := map[any]bool{}, map[any]bool{}
	for i, slice := range []string{name, name + agentSlice} {
		endpoints, _ := w.get("/apis/discovery.k8s.io/v1/namespaces/" + ns + "/endpointslices/" + slice)["endpoints"].([]any)
		for _, e := range endpoints {
			found[dig(e, "targetRef", "uid")] = true
			if i == 0 {
				named[dig(e, "targetRef", "uid")] = true
			}
		}
	}
	args, _ := dig(w.get(planePath(ns, name)), "spec", "addons", "konnectivity", "agent", "extraArgs").([]any)
	pods, have := w.apiPods(ns, name), 0
	for _, path := range pods {
		have += btoi(w.get(path)["agent"] == true)
	}
	for _, path := range pods {
		pod := w.get(path)
		if uid := dig(pod, "metadata", "uid"); pod["agent"] != true {
			if named[uid] && have > 0 {
				w.blind = append(w.blind, str(pod, "metadata", "name")+" has no agent and is in the Service")
			}
			if found[uid] && (have < replicas || slices.Contains(args, any(agentFlag))) {
				pod["agent"] = true
				return
			}
		}
	}
}
