//go:build autoscaler

package autoscaler

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// patience is how many seconds in a row a request may fail before the test does.
const patience = 20

const (
	repo  = "../.."
	chart = repo + "/deploy/charts/proxmox-kamaji-cluster"

	certManagerURL = "https://github.com/cert-manager/cert-manager/releases/download/v1.21.3/cert-manager.yaml"
	certManagerSum = "c04a51295adda2b1a775146751f973e787190778c7f35180861d9678876e5c74"
)

type object = map[string]any

// at reads a nested field; a list is indexed by an int.
func at(v any, path ...any) any {
	for _, k := range path {
		switch key := k.(type) {
		case string:
			m, _ := v.(object)
			v = m[key]
		case int:
			l, _ := v.([]any)
			if key >= len(l) {
				return nil
			}
			v = l[key]
		}
	}
	return v
}

func text(v any, path ...any) string { s, _ := at(v, path...).(string); return s }

func number(v any, path ...any) int {
	switch n := at(v, path...).(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return -1
}

func run(t *testing.T, stdin string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, errs.String())
	}
	return out.String(), nil
}

func documents(t *testing.T, raw string) []object {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var docs []object
	for {
		var d object
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return docs
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(d) > 0 {
			docs = append(docs, d)
		}
	}
}

func jsonList(t *testing.T, items []object) string {
	t.Helper()
	raw, err := json.Marshal(object{"apiVersion": "v1", "kind": "List", "items": items})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// download is the file behind url, which must have the sha256 sum: from the cache directory or, once, from upstream.
func download(t *testing.T, url, sum string) string {
	t.Helper()
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "proxcloud-autoscaler-test", sum)
	good := func(raw []byte) bool { return fmt.Sprintf("%x", sha256.Sum256(raw)) == sum }
	if raw, err := os.ReadFile(path); err == nil && good(raw) {
		return string(raw)
	}
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || !good(raw) {
		t.Fatalf("%s: %s, %v, or not the content pinned as sha256 %s", url, resp.Status, err, sum)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// component is a provider's component file at the version and sha256 the platform installs it with: the pins of
// deploy/clusterctl/Dockerfile, with clusterctl's ${NAME:=default} variables set to their defaults.
func component(t *testing.T, urlPart string) []object {
	t.Helper()
	raw, err := os.ReadFile(repo + "/deploy/clusterctl/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	pin := regexp.MustCompile(`(?m)^ADD --checksum=sha256:([0-9a-f]{64}) \\\n\s+(https://\S*`+urlPart+`)\s`).FindAllStringSubmatch(string(raw), -1)
	if len(pin) != 1 {
		t.Fatalf("%d pins of %s in deploy/clusterctl/Dockerfile", len(pin), urlPart)
	}
	return documents(t, regexp.MustCompile(`\$\{\w+:=([^}]*)\}`).ReplaceAllString(download(t, pin[0][2], pin[0][1]), "$1"))
}

// crds are the CustomResourceDefinitions of a provider that does not run here. Without its conversion webhook: only
// the stored version is used.
func crds(docs []object) []object {
	var out []object
	for _, d := range docs {
		if d["kind"] != "CustomResourceDefinition" {
			continue
		}
		delete(d["spec"].(object), "conversion")
		delete(d["metadata"].(object), "annotations")
		out = append(out, d)
	}
	return out
}

// cluster is one kind cluster that is both sides at once: the management cluster (Cluster API, the chart's objects,
// the autoscaler) and the cluster the autoscaler scales, whose workers are Node objects without a machine.
type cluster struct {
	t          *testing.T
	name       string
	version    string // Kubernetes, as in "1.36.4"
	kubeconfig string
	api        string // kubectl proxy

	mu     sync.Mutex
	held   bool           // no machine starts: hold
	fixed  map[string]int // MachineDeployments whose replicas must never change, and what they are
	broken error          // a replica count that changed, or what the fake provider still could not do after patience
}

// start makes the cluster from a kind node image and installs what the chart's objects need. It is deleted at the end
// of the test, unless AUTOSCALER_KEEP is set.
func start(t *testing.T, image string) *cluster {
	t.Helper()
	for _, tool := range []string{"kind", "kubectl", "helm", "docker"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("this test needs %s", tool)
		}
	}
	version := regexp.MustCompile(`:v([0-9.]+)@`).FindStringSubmatch(image)[1]
	c := &cluster{t: t, version: version, name: fmt.Sprintf("pc-autoscaler-%d", os.Getpid()),
		kubeconfig: filepath.Join(t.TempDir(), "kubeconfig"), fixed: map[string]int{}}
	if os.Getenv("AUTOSCALER_KEEP") == "" {
		t.Cleanup(func() { _, _ = run(t, "", "kind", "delete", "cluster", "--name", c.name) })
	}
	if _, err := run(t, "", "kind", "create", "cluster", "--name", c.name, "--image", image, "--kubeconfig", c.kubeconfig, "--wait", "180s"); err != nil {
		t.Fatal(err)
	}
	c.proxy()

	c.apply(documents(t, download(t, certManagerURL, certManagerSum)))
	for _, d := range []string{"cert-manager", "cert-manager-cainjector", "cert-manager-webhook"} {
		c.kubectl("-n", "cert-manager", "rollout", "status", "deployment/"+d, "--timeout=5m")
	}
	c.apply(crds(component(t, "infrastructure-components.yaml")))
	c.apply(crds(component(t, "bootstrap-components.yaml")))
	c.apply(crds(component(t, "kamaji/releases/download/v[0-9.]+/control-plane-components.yaml")))
	core := component(t, "core-components.yaml")
	c.eventually(3*time.Minute, "Cluster API is accepted (cert-manager's webhook answers)", func() string {
		_, err := c.try(jsonList(t, core), "apply", "--server-side", "-f", "-")
		return errText(err)
	})
	// In the platform its providers read the infrastructure and control plane objects with rights of their own; the core
	// controller gets them from their aggregated ClusterRoles, which come with the providers that do not run here.
	c.apply([]object{{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": object{"name": "capi-test"},
		"roleRef":  object{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "cluster-admin"},
		"subjects": []any{object{"kind": "ServiceAccount", "name": "capi-manager", "namespace": "capi-system"}}}})
	c.kubectl("-n", "capi-system", "rollout", "status", "deployment/capi-controller-manager", "--timeout=5m")
	c.kubectl("create", "namespace", namespace)

	// The manager is rolled out before kube-proxy sends the webhook's Service to it: the first object would be refused.
	probe := jsonList(t, []object{{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "Cluster", "metadata": object{"name": "probe", "namespace": namespace}, "spec": object{}}})
	c.eventually(time.Minute, "Cluster API's webhook answers", func() string {
		if _, err := c.try(probe, "apply", "--dry-run=server", "-f", "-"); err != nil && strings.Contains(err.Error(), "failed to call webhook") {
			return err.Error()
		}
		return ""
	})

	// Both sides are this cluster: its admin's certificate under the names Cluster API and the chart read.
	raw, err := run(t, "", "kind", "get", "kubeconfig", "--name", c.name)
	if err != nil {
		t.Fatal(err)
	}
	inside := regexp.MustCompile(`server: \S+`).ReplaceAllString(raw, "server: https://kubernetes.default.svc:443")
	encoded := base64.StdEncoding.EncodeToString([]byte(inside))
	c.apply([]object{
		{"apiVersion": "v1", "kind": "Secret", "metadata": object{"name": release + "-kubeconfig", "namespace": namespace,
			"labels": object{"cluster.x-k8s.io/cluster-name": release}}, "type": "cluster.x-k8s.io/secret", "data": object{"value": encoded}},
		{"apiVersion": "v1", "kind": "Secret", "metadata": object{"name": release + "-kamaji-cp-admin-kubeconfig", "namespace": namespace}, "data": object{"admin.svc": encoded}},
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.provide(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return c
}

func (c *cluster) proxy() {
	cmd := exec.Command("kubectl", "--kubeconfig", c.kubeconfig, "proxy", "--port=0")
	out, err := cmd.StdoutPipe()
	if err != nil {
		c.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		c.t.Fatal(err)
	}
	c.api = "http://" + strings.TrimSpace(line[strings.LastIndex(line, " ")+1:])
}

func (c *cluster) try(stdin string, args ...string) (string, error) {
	return run(c.t, stdin, "kubectl", append([]string{"--kubeconfig", c.kubeconfig}, args...)...)
}

func (c *cluster) kubectl(args ...string) string {
	c.t.Helper()
	out, err := c.try("", args...)
	if err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *cluster) apply(objs []object) {
	c.t.Helper()
	if _, err := c.try(jsonList(c.t, objs), "apply", "--server-side", "--force-conflicts", "-f", "-"); err != nil {
		c.t.Fatal(err)
	}
}

// request is one call of the API server; a missing object is no error (nil, nil).
func (c *cluster) request(method, path, contentType string, body any) (object, error) {
	var in io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.api+path, in)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict {
		return nil, nil // gone, or changed since: the next look sees it
	}
	if resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s %s: %s %.500s", method, path, resp.Status, raw)
	}
	var out object
	return out, json.Unmarshal(raw, &out)
}

// get tries again for a while: the API server answers 429 while it sets up the watch cache of a new kind.
func (c *cluster) get(path string) object {
	c.t.Helper()
	for try := 0; ; try++ {
		o, err := c.request("GET", path, "", nil)
		if err == nil {
			return o
		}
		if try == patience {
			c.t.Fatal(err)
		}
		time.Sleep(time.Second)
	}
}

func errText(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}

// eventually asks until nothing is wrong (""), and fails with the last answer.
func (c *cluster) eventually(limit time.Duration, what string, wrong func() string) {
	c.t.Helper()
	end := time.Now().Add(limit)
	for {
		last := wrong()
		if last == "" {
			c.t.Logf("%s: %s", time.Now().Format("15:04:05"), what)
			return
		}
		c.mu.Lock()
		broken := c.broken
		c.mu.Unlock()
		if broken != nil {
			c.t.Fatalf("%s: %v", what, broken)
		}
		if time.Now().After(end) {
			logs, _ := c.try("", "-n", namespace, "logs", "deployment/"+release+"-autoscaler", "--tail=60")
			c.t.Fatalf("not after %s: %s\n%s\nthe autoscaler's last lines:\n%s", limit, what, last, logs)
		}
		time.Sleep(time.Second)
	}
}

const (
	infra     = "/apis/infrastructure.cluster.x-k8s.io/v1alpha2/namespaces/" + namespace
	capi      = "/apis/cluster.x-k8s.io/v1beta2/namespaces/" + namespace
	bootstrap = "/apis/bootstrap.cluster.x-k8s.io/v1beta2/namespaces/" + namespace
	kamajiCP  = "/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/" + namespace + "/kamajicontrolplanes"
	leases    = "/apis/coordination.k8s.io/v1/namespaces/kube-node-lease/leases"
	merge     = "application/merge-patch+json"
	plain     = "application/json"
)

// provide plays what does not run here until ctx ends: the infrastructure, bootstrap and control plane providers for
// the release's cluster (a cloned machine is a Node object with the labels and taints its kubelet would register), and
// the kubelets of those nodes. It also watches the MachineDeployments nobody may scale.
func (c *cluster) provide(ctx context.Context) {
	for failed := 0; ctx.Err() == nil; time.Sleep(time.Second) {
		err := c.provideOnce()
		if failed++; err == nil {
			failed = 0
		}
		c.mu.Lock()
		if failed > patience && c.broken == nil {
			c.broken = err
		}
		c.mu.Unlock()
	}
}

// hold keeps every new machine from starting, or lets them.
func (c *cluster) hold(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held = on
}

// ready is what the kubelet of a fake node says about it.
func (c *cluster) ready(node string, yes bool) {
	c.t.Helper()
	status := map[bool]string{true: "True", false: "False"}[yes]
	now := time.Now().UTC().Format(time.RFC3339)
	c.kubectl("patch", "node", node, "--subresource=status", "--type=strategic", "-p", fmt.Sprintf(
		`{"status":{"conditions":[{"type":"Ready","status":%q,"reason":"Fake","lastHeartbeatTime":%q,"lastTransitionTime":%q}]}}`, status, now, now))
}

func (c *cluster) provideOnce() error {
	c.mu.Lock()
	held := c.held
	c.mu.Unlock()
	var errs []error
	call := func(method, path, contentType string, body any) object {
		o, err := c.request(method, path, contentType, body)
		if err != nil {
			errs = append(errs, err)
		}
		return o
	}
	items := func(path string) []any { l, _ := call("GET", path, "", nil)["items"].([]any); return l }

	if at(call("GET", infra+"/proxmoxclusters/"+release, "", nil), "status", "initialization", "provisioned") == nil {
		call("PATCH", infra+"/proxmoxclusters/"+release, merge, object{"spec": object{"controlPlaneEndpoint": object{"host": "192.0.2.10", "port": 6443}}})
		call("PATCH", infra+"/proxmoxclusters/"+release+"/status", merge, object{"status": object{"initialization": object{"provisioned": true}}})
		call("PATCH", kamajiCP+"/"+release+"-kamaji-cp/status", merge, object{"status": object{"ready": true, "externalManagedControlPlane": true,
			"version": "v" + c.version, "initialization": object{"controlPlaneInitialized": true}}})
	}
	ofRelease := "?labelSelector=cluster.x-k8s.io%2Fcluster-name%3D" + release
	configs := map[string]any{}
	for _, k := range items(bootstrap + "/kubeadmconfigs" + ofRelease) {
		name := text(k, "metadata", "name")
		configs[name] = k
		if text(k, "status", "dataSecretName") == "" {
			call("PATCH", bootstrap+"/kubeadmconfigs/"+name+"/status", merge, object{"status": object{"dataSecretName": name, "initialization": object{"dataSecretCreated": true}}})
		}
	}
	for _, m := range items(infra + "/proxmoxmachines" + ofRelease) {
		name := text(m, "metadata", "name")
		config := configs[name]
		if text(m, "spec", "providerID") != "" || at(m, "metadata", "deletionTimestamp") != nil || config == nil || held {
			continue
		}
		id := "proxmox://" + text(m, "metadata", "uid")
		labels := object{"kubernetes.io/hostname": name, "kubernetes.io/os": "linux", "kubernetes.io/arch": "amd64"}
		registration := at(config, "spec", "joinConfiguration", "nodeRegistration")
		args, _ := at(registration, "kubeletExtraArgs").([]any)
		for _, a := range args {
			if text(a, "name") == "node-labels" {
				for _, l := range strings.Split(text(a, "value"), ",") {
					k, v, _ := strings.Cut(l, "=")
					labels[k] = v
				}
			}
		}
		node := call("POST", "/api/v1/nodes", plain, object{"metadata": object{"name": name, "labels": labels, "annotations": object{"test/fake": "true"}},
			"spec": object{"providerID": id, "taints": at(registration, "taints")}})
		// Every kubelet makes one. From 1.37 the autoscaler gives up its whole look at the cluster for a Node without it.
		call("POST", "/apis/storage.k8s.io/v1/csinodes", plain, object{"metadata": object{"name": name, "ownerReferences": []any{
			object{"apiVersion": "v1", "kind": "Node", "name": name, "uid": text(node, "metadata", "uid")}}}, "spec": object{"drivers": []any{}}})
		size := object{"cpu": "4", "memory": "7600Mi", "pods": "110", "ephemeral-storage": "40Gi"}
		var conditions []any
		now := time.Now().UTC().Format(time.RFC3339)
		for kind, status := range map[string]string{"Ready": "True", "MemoryPressure": "False", "DiskPressure": "False", "PIDPressure": "False"} {
			conditions = append(conditions, object{"type": kind, "status": status, "reason": "Fake", "lastHeartbeatTime": now, "lastTransitionTime": now})
		}
		call("PATCH", "/api/v1/nodes/"+name+"/status", "application/strategic-merge-patch+json",
			object{"status": object{"capacity": size, "allocatable": size, "conditions": conditions}})
		call("PATCH", infra+"/proxmoxmachines/"+name, merge, object{"spec": object{"providerID": id}})
		call("PATCH", infra+"/proxmoxmachines/"+name+"/status", merge, object{"status": object{"initialization": object{"provisioned": true}}})
	}

	fake := map[string]bool{}
	for _, n := range items("/api/v1/nodes") {
		if text(n, "metadata", "annotations", "test/fake") == "" {
			continue
		}
		name := text(n, "metadata", "name")
		fake[name] = true
		spec := object{"holderIdentity": name, "leaseDurationSeconds": 40, "renewTime": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")}
		if call("PATCH", leases+"/"+name, merge, object{"spec": spec}) == nil {
			call("POST", leases, plain, object{"metadata": object{"name": name}, "spec": spec})
		}
	}
	for _, p := range items("/api/v1/pods") {
		if !fake[text(p, "spec", "nodeName")] {
			continue
		}
		path := "/api/v1/namespaces/" + text(p, "metadata", "namespace") + "/pods/" + text(p, "metadata", "name")
		if at(p, "metadata", "deletionTimestamp") != nil {
			call("DELETE", path, plain, object{"apiVersion": "v1", "kind": "DeleteOptions", "gracePeriodSeconds": 0})
		} else if text(p, "status", "phase") != "Running" {
			call("PATCH", path+"/status", merge, object{"status": object{"phase": "Running", "conditions": []any{object{"type": "Ready", "status": "True"}, object{"type": "PodScheduled", "status": "True"}}}})
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for name, want := range c.fixed {
		if o := call("GET", capi+"/machinedeployments/"+name, "", nil); o != nil && number(o, "spec", "replicas") != want && c.broken == nil {
			c.broken = fmt.Errorf("%s has %d replicas, nobody may change its %d", name, number(o, "spec", "replicas"), want)
		}
	}
	return errors.Join(errs...)
}
