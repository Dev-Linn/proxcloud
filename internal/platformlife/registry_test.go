package platformlife

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

const (
	registryHost    = "registry.example.org"
	registryAddress = "10.200.200.206"
	registryCFToken = "cf-registry-0123456789abcdef0123456789"

	registryNS     = seedNS + "registry"
	registryAppObj = appsPath + ClusterName + "-registry"
	registryCert   = "/apis/cert-manager.io/v1/namespaces/registry/certificates/registry"
	registryIssuer = "/apis/cert-manager.io/v1/namespaces/registry/issuers/registry-acme"
)

// registryBOM is this build's BOM with the registry's component, which no release names yet, for the rest of the test.
func registryBOM(t *testing.T) *BOM {
	t.Helper()
	return withCurrentBOM(t, addRegistry).BOM
}

func addRegistry(b *BOM) {
	b.Components = append(b.Components, Component{Name: "registry", Cluster: ClusterWorkload, Wave: 4, Install: InstallApplication, Namespace: "registry", Group: GroupSystem,
		Stateful: true, Feature: FeatureRegistry, Chart: Chart{Repo: ownRepo + "charts", Name: registryChart, Version: "0.1.0", Digest: "sha256:" + strings.Repeat("e", 64)}})
}

func withRegistry() *RegistrySpec {
	return &RegistrySpec{Enabled: true, Host: registryHost, Address: registryAddress, SizeGiB: 100, PortalURL: "https://portal.example.org",
		TLS: &StoreTLS{Mode: StoreTLSACMEDnsCF, ACMEEmail: "ops@example.org"}}
}

// registryAnswers makes the registry answer what a run and the Check ask of it.
func registryAnswers(t *testing.T, ends time.Time, err error) (asked *[]string) {
	t.Helper()
	probe, used, lookup := probeRegistry, usedOfRegistry, lookupHost
	t.Cleanup(func() { probeRegistry, usedOfRegistry, lookupHost = probe, used, lookup })
	asked = &[]string{}
	probeRegistry = func(_ context.Context, host, address string) (time.Time, error) {
		*asked = append(*asked, host+" "+address)
		return ends, err
	}
	usedOfRegistry = registryUse(50, 0.5)
	lookupHost = func(context.Context, string) ([]string, error) { return []string{registryAddress}, nil }
	return asked
}

// registryUse is a volume of 100 bytes with free of them left, and share of what is scarcer.
func registryUse(free int64, share float64) func(context.Context, string, string, *RegistrySecrets) (registryVolumeUse, error) {
	return func(context.Context, string, string, *RegistrySecrets) (registryVolumeUse, error) {
		return registryVolumeUse{SizeBytes: 100, FreeBytes: free, FreeShare: &share}, nil
	}
}

const registryPVC = registryNS + "/persistentvolumeclaims/"

// disk puts a claim of namespace registry and the volume it is bound to on the platform cluster, and the disk on Proxmox.
func (p *platform) disk(claim, vol string) {
	c := meta(claim, nil)
	c["metadata"].(map[string]any)["uid"] = "uid-" + vol
	c["spec"] = map[string]any{"volumeName": "pvc-" + vol, "resources": map[string]any{"requests": map[string]any{"storage": "100Gi"}}}
	p.wl.put(registryPVC+claim, c)
	v := meta("pvc-"+vol, nil)
	v["spec"] = map[string]any{"claimRef": map[string]any{"namespace": "registry", "name": claim, "uid": "uid-" + vol},
		"csi": map[string]any{"driver": csiDriver, "volumeHandle": "lab/pve1/local-lvm/vm-9999-pvc-" + vol}}
	p.wl.put("/api/v1/persistentvolumes/pvc-"+vol, v)
	p.pve.disks = append(p.pve.disks, "vm-9999-pvc-"+vol)
}

// registryVolumes are the recorded volumes of the registry, by their disks.
func registryVolumes(in *Installation) (out []string) {
	for _, v := range in.Status.Volumes {
		if v.Component == FeatureRegistry {
			out = append(out, v.Handle[strings.LastIndex(v.Handle, "/")+1:])
		}
	}
	return out
}

func TestValidateRegistryComponent(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Component)
		want string
	}{
		"as the design has it": {func(*Component) {}, ""},
		"no feature":           {func(c *Component) { c.Feature = "" }, "with that feature"},
		"another name":         {func(c *Component) { c.Name = "images" }, "application registry"},
		"another namespace":    {func(c *Component) { c.Namespace = "images" }, "the only one its chart runs in"},
		"not stateful":         {func(c *Component) { c.Stateful = false }, "stateful"},
		"another group":        {func(c *Component) { c.Group = "kamaji" }, "in group system"},
		"another chart":        {func(c *Component) { c.Chart.Name = "zot" }, "pinned proxcloud-registry chart"},
		"another repository":   {func(c *Component) { c.Chart.Repo = "https://charts.example.org" }, "from our chart repository"},
		"before the pool":      {func(c *Component) { c.Wave = 3 }, "must follow platform (wave 3)"},
	} {
		b := embedded(t)
		addRegistry(b)
		tc.edit(&b.Components[len(b.Components)-1])
		if err := b.Validate(); (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	b := embedded(t)
	addRegistry(b)
	comp(t, b, ClusterWorkload, "sandbox").Namespace = "registry"
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), `registry shares namespace "registry" with workload component "sandbox"`) {
		t.Errorf("a shared namespace: %v", err)
	}
}

func TestValidateRegistry(t *testing.T) {
	is := newTestIssuer(t)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: is.cert.Raw}))
	store := storeRunInstallation(t).Spec.ObjectStore
	for name, tc := range map[string]struct {
		edit func(*Installation, *RegistrySpec)
		want string
	}{
		"complete":              {func(*Installation, *RegistrySpec) {}, ""},
		"off, whatever it says": {func(_ *Installation, r *RegistrySpec) { *r = RegistrySpec{Host: "X"} }, ""},
		"no mode is ACME":       {func(_ *Installation, r *RegistrySpec) { r.TLS.Mode = "" }, ""},
		"upload":                {func(_ *Installation, r *RegistrySpec) { r.TLS = &StoreTLS{Mode: StoreTLSUpload} }, ""},
		"a slash after the URL": {func(_ *Installation, r *RegistrySpec) { r.PortalURL += "/" }, ""},
		"a portal of a site CA": {func(_ *Installation, r *RegistrySpec) { r.PortalCA = ca }, ""},
		"beside a store":        {func(in *Installation, _ *RegistrySpec) { in.Spec.ObjectStore = store }, ""},
		"no host":               {func(_ *Installation, r *RegistrySpec) { r.Host = "" }, "spec.registry.host"},
		"an upper-case host":    {func(_ *Installation, r *RegistrySpec) { r.Host = "Registry.example.org" }, "in lower case"},
		"a host with a port":    {func(_ *Installation, r *RegistrySpec) { r.Host += ":5000" }, "spec.registry.host"},
		"the store's host":      {func(in *Installation, r *RegistrySpec) { in.Spec.ObjectStore, r.Host = store, store.Host }, "is spec.objectStore.host"},
		"no address":            {func(_ *Installation, r *RegistrySpec) { r.Address = "" }, "is not an IPv4 address"},
		"outside the pool":      {func(_ *Installation, r *RegistrySpec) { r.Address = "10.200.200.150" }, "outside spec.clusters[0].metallbRange"},
		"the store's address":   {func(in *Installation, r *RegistrySpec) { in.Spec.ObjectStore, r.Address = store, store.GatewayIP }, "is already spec.objectStore.gatewayIP"},
		"ArgoCD's address": {func(in *Installation, r *RegistrySpec) {
			in.Spec.Access.ArgoCD = &ArgoCDAccess{Address: r.Address, Sources: []string{"192.0.2.0/24"}}
		}, "is already spec.access.argocd.address"},
		"sandbox-proxy's": {func(in *Installation, r *RegistrySpec) {
			in.Spec.Sandbox, r.Address = sharedSandbox(), sharedSandbox().ProxyAddress
		}, "is already spec.sandbox.proxyAddress"},
		"no size":                {func(_ *Installation, r *RegistrySpec) { r.SizeGiB = 0 }, "sizeGiB 0"},
		"a quota over the half":  {func(_ *Installation, r *RegistrySpec) { r.DefaultQuotaGiB = 51 }, "half of sizeGiB"},
		"the default quota":      {func(_ *Installation, r *RegistrySpec) { r.SizeGiB = 19 }, "defaultQuotaGiB 10"},
		"a negative quota":       {func(_ *Installation, r *RegistrySpec) { r.DefaultQuotaGiB = -1 }, "defaultQuotaGiB -1"},
		"no portal":              {func(_ *Installation, r *RegistrySpec) { r.PortalURL = "" }, "spec.registry.portalURL"},
		"plain http":             {func(_ *Installation, r *RegistrySpec) { r.PortalURL = "http://portal.example.org" }, "spec.registry.portalURL"},
		"a path":                 {func(_ *Installation, r *RegistrySpec) { r.PortalURL += "/api" }, "without a path"},
		"text for a certificate": {func(_ *Installation, r *RegistrySpec) { r.PortalCA = "x" }, "spec.registry.portalCA"},
		"text after it":          {func(_ *Installation, r *RegistrySpec) { r.PortalCA = ca + "x" }, "spec.registry.portalCA"},
		"no email":               {func(_ *Installation, r *RegistrySpec) { r.TLS = nil }, "needs a contact email"},
		"an email with upload":   {func(_ *Installation, r *RegistrySpec) { r.TLS.Mode = StoreTLSUpload }, "only mode acme-dns-cloudflare"},
		"a CA of its own":        {func(_ *Installation, r *RegistrySpec) { r.TLS = &StoreTLS{Mode: StoreTLSInternal} }, "publicly trusted certificate"},
	} {
		in := validInstallation(t)
		in.Spec.Registry = withRegistry()
		tc.edit(in, in.Spec.Registry)
		if err := in.Validate(); (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// A login in the URL is not repeated.
	in := validInstallation(t)
	in.Spec.Registry = withRegistry()
	in.Spec.Registry.PortalURL = "https://admin:plant-password@portal.example.org"
	if err := in.Validate(); err == nil || strings.Contains(err.Error(), "plant-password") {
		t.Errorf("a login in the URL: %v", err)
	}
	// An address a run gave to ArgoCD is not free on the save that takes it, and is no news on a later one.
	in.Spec.Registry = withRegistry()
	in.Status.ArgoCDURL = "https://" + registryAddress
	if err := in.ValidateForSave(&Spec{}); err == nil || !strings.Contains(err.Error(), "has until an apply moves it") {
		t.Errorf("an address ArgoCD still has: %v", err)
	}
	if err := in.ValidateForSave(&Spec{Registry: withRegistry()}); err != nil {
		t.Errorf("the same address, stored before: %v", err)
	}
}

// A BOM that has the registry changes nothing for an installation whose settings do not ask for it: every rendered byte
// is what it was. One that asks gets the Application and nothing else.
func TestRegistryRender(t *testing.T) {
	without, full := embedded(t), embedded(t)
	addRegistry(full)
	base := renderAll(t, without.For(Spec{}), renderInput())
	for name, r := range map[string]*RegistrySpec{"no block": nil, "switched off": {Host: registryHost}} {
		in := renderInput()
		in.Registry = (&Installation{Spec: Spec{Registry: r}}).renderRegistry(nil)
		if got := renderAll(t, full.For(Spec{Registry: r}), in); !reflect.DeepEqual(got, base) {
			t.Errorf("%s: an installation without a registry renders something else", name)
		}
	}
	for _, mode := range []string{StoreTLSACMEDnsCF, StoreTLSUpload} {
		in := validInstallation(t)
		in.Spec.Registry = withRegistry()
		if mode == StoreTLSUpload {
			in.Spec.Registry.TLS = &StoreTLS{Mode: mode}
		}
		ri := renderInput()
		ri.Registry = in.renderRegistry(nil)
		ri.Registry.PublicKey = "-----BEGIN PUBLIC KEY-----\nTEST\n-----END PUBLIC KEY-----\n"
		got := renderAll(t, full.For(in.Spec), ri)
		if len(got.apps) != len(base.apps)+1 {
			t.Fatalf("%s: %d Applications, %d without", mode, len(got.apps), len(base.apps))
		}
		golden(t, "render-registry-"+mode+".golden.yaml", yamlDoc(t, got.apps[len(got.apps)-1]))
		got.apps = got.apps[:len(got.apps)-1]
		if !reflect.DeepEqual(got, base) {
			t.Errorf("%s: the registry changed more than its Application", mode)
		}
	}
	// What was built stays in the render: the class is immutable, whatever the settings and this release say later.
	in := validInstallation(t)
	in.Spec.Registry, in.Spec.Storage.Boot = withRegistry(), "new-lvm"
	in.Status.Registry = &RegistryStatus{Storage: "local-lvm", DiskMBps: 55, DiskIOPS: 555}
	if v := registryChartValues(in.renderRegistry(nil))["storage"]; !reflect.DeepEqual(v, map[string]any{"proxmoxStorage": "local-lvm", "sizeGiB": 100, "diskMBps": 55, "diskIOPS": 555}) {
		t.Errorf("a registry that runs would get another class: %v", v)
	}
}

// The chart of this tree renders with the values a run gives it, in both ways to a certificate, and takes the key the run
// makes. Its image of the front is pinned with its first tag.
func TestRegistryChartTakesTheValues(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	is := newTestIssuer(t)
	keys, err := newRegistryKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{StoreTLSACMEDnsCF, StoreTLSUpload} {
		in := validInstallation(t)
		in.Spec.Registry = withRegistry()
		in.Spec.Registry.PortalURL += ":8443/"
		in.Spec.Registry.PortalCA = "a note before it\n" + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: is.cert.Raw}))
		if mode == StoreTLSUpload {
			in.Spec.Registry.TLS = &StoreTLS{Mode: mode}
		}
		if err := in.Validate(); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(t.TempDir(), "values.yaml")
		if err := os.WriteFile(f, yamlDoc(t, registryChartValues(in.renderRegistry(&Secrets{Registry: keys}))), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(helm, "template", "registry", "../../deploy/charts/"+registryChart, "-n", FeatureRegistry, "-f", f,
			"--set", "images.front=registry.invalid/front@sha256:"+strings.Repeat("a", 64)).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", mode, err, out)
		}
		kinds := map[string]map[string]any{}
		for _, o := range yamlObjects(t, out) {
			kinds[str(o, "kind")] = o
		}
		if kinds["StorageClass"] == nil || str(kinds["StorageClass"], "metadata", "name") != registryClass || kinds["Deployment"] == nil {
			t.Errorf("%s: objects %v", mode, keysOf(kinds))
		}
		if (kinds["Certificate"] != nil) != (mode == StoreTLSACMEDnsCF) || (kinds["Issuer"] != nil) != (mode == StoreTLSACMEDnsCF) {
			t.Errorf("%s: a certificate of cert-manager's: %v", mode, kinds["Certificate"])
		}
		if mode == StoreTLSACMEDnsCF { // what the run writes and deletes by name is what the chart calls it
			ref := dig(kinds["Issuer"], "spec", "acme", "solvers").([]any)[0]
			if str(kinds["Certificate"], "metadata", "name") != "registry" || str(kinds["Issuer"], "metadata", "name") != "registry-acme" || str(kinds["Certificate"], "spec", "secretName") != registryTLSSecret ||
				!strings.Contains(jsonOf(ref), `"key":"`+storeACMETokenKey+`","name":"`+registryACMESecret+`"`) {
				t.Errorf("the chart's names: %v %v", kinds["Certificate"], ref)
			}
		}
	}
}

// Before its BOM has the registry a platform is refused it, with the way there; a PUT without the block keeps it; what a
// run took on stays, and with a registered provider the name and the address too.
func TestRegistryOnAnInstalledPlatform(t *testing.T) {
	in := validInstallation(t)
	in.Spec.Registry = withRegistry()
	if got := in.RegistryProblems(); len(got) != 1 || !strings.Contains(got[0], "has no container registry. Leave the block out") {
		t.Errorf("this release: %v", got)
	}
	registryBOM(t)
	if got := in.RegistryProblems(); got != nil {
		t.Errorf("a new installation on a release that has it: %v", got)
	}
	old, _ := Lookup(previousSHA256["0.17.0"])
	ref, cur := refOf(old), embedded(t)
	in.Status.BOM = &ref
	if got := in.RegistryProblems(); len(got) != 1 || !strings.Contains(got[0], "(release 0.17.0) has no container registry. Upgrade the platform to release "+cur.Release+" first") {
		t.Errorf("a platform of 0.17.0: %v", got)
	}
	in.Spec.Registry.Enabled = false
	if got := in.RegistryProblems(); got != nil {
		t.Errorf("switched off: %v", got)
	}

	stored, next := Spec{Registry: withRegistry()}, Spec{}
	if KeepRegistry(&stored, &next); !reflect.DeepEqual(next.Registry, withRegistry()) {
		t.Errorf("a spec without the block: %+v", next.Registry)
	}
	next = Spec{Registry: &RegistrySpec{}}
	if KeepRegistry(&stored, &next); next.Registry.enabled() {
		t.Error("a block that switches it off is kept on")
	}

	for name, tc := range map[string]struct {
		status *RegistryStatus
		edit   func(*Spec)
		want   string
	}{
		"off before a run":          {nil, func(s *Spec) { s.Registry = nil }, ""},
		"off after one began":       {&RegistryStatus{SizeGiB: 100}, func(s *Spec) { s.Registry.Enabled = false }, "does not switch one off"},
		"left out after one began":  {&RegistryStatus{SizeGiB: 100}, func(s *Spec) { s.Registry = nil }, "does not switch one off"},
		"larger":                    {&RegistryStatus{SizeGiB: 100, Applied: true}, func(s *Spec) { s.Registry.SizeGiB = 200 }, "spec.registry.sizeGiB (a run made the volume with 100 GiB"},
		"larger, before the volume": {&RegistryStatus{SizeGiB: 100}, func(s *Spec) { s.Registry.SizeGiB = 200 }, ""},
		"another host, not serving": {&RegistryStatus{SizeGiB: 100, Host: registryHost}, func(s *Spec) { s.Registry.Host = "images.example.org" }, ""},
		"another host":              {&RegistryStatus{SizeGiB: 100, Host: registryHost, Address: registryAddress, QuotaGiB: 10}, func(s *Spec) { s.Registry.Host = "images.example.org" }, "spec.registry.host"},
		"another address":           {&RegistryStatus{SizeGiB: 100, Host: registryHost, Address: registryAddress, QuotaGiB: 10}, func(s *Spec) { s.Registry.Address = "10.200.200.210" }, "spec.registry.address"},
		"another certificate, quota and portal": {&RegistryStatus{SizeGiB: 100, Host: registryHost, Address: registryAddress, QuotaGiB: 10}, func(s *Spec) {
			s.Registry.TLS, s.Registry.DefaultQuotaGiB, s.Registry.PortalURL = &StoreTLS{Mode: StoreTLSUpload}, 20, "https://p.example.org"
		}, ""},
	} {
		had, want := validInstallation(t), validInstallation(t)
		had.Spec.Registry, want.Spec.Registry = withRegistry(), withRegistry()
		had.Status.Registry, had.Status.Providers = tc.status, &ProviderIDs{Registry: "svc-r"} // the row stays after a Remove
		tc.edit(&want.Spec)
		got := FixedChanges(had, want)
		if (tc.want == "") != (len(got) == 0) || len(got) > 0 && !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: %v, want %q", name, got, tc.want)
		}
	}

	// A volume that is recorded fixes the size also before the registry ran.
	had, want := validInstallation(t), validInstallation(t)
	had.Spec.Registry, want.Spec.Registry = withRegistry(), withRegistry()
	had.Status.Registry, had.Status.Volumes, want.Spec.Registry.SizeGiB = &RegistryStatus{SizeGiB: 100}, []Volume{{Component: "registry"}}, 50
	if got := FixedChanges(had, want); len(got) != 1 || !strings.Contains(got[0], "spec.registry.sizeGiB") {
		t.Errorf("another size with a volume: %v", got)
	}

	// An upgrade to the first release that has it: one row that says nothing happens where the settings do not ask.
	with := embedded(t)
	addRegistry(with)
	if rows := Classify(embedded(t), with); len(rows) != 1 || rows[0].Name != "registry" || rows[0].Class != ClassAdded || rows[0].Blocking != "" || !strings.Contains(rows[0].Impact, "spec.registry): nothing is synced for it") {
		t.Errorf("the upgrade that brings it: %+v", rows)
	}

	// The Check counts its memory where it runs.
	in = validInstallation(t)
	before := in.optionalMiB(GroupSystem)
	in.Spec.Registry = withRegistry()
	if got := in.optionalMiB(GroupSystem) - before; got != statefulComponentMiB {
		t.Errorf("the registry counts %d MiB", got)
	}
}

// The certificate: one that a public authority signed for exactly this host, or a stored token.
func TestRegistryCertificates(t *testing.T) {
	now, is, other := time.Now(), newTestIssuer(t), newTestIssuer(t)
	publicRoots = x509.NewCertPool()
	publicRoots.AddCert(is.cert)
	t.Cleanup(func() { publicRoots = nil })
	keys := testCertKeys(t)
	seal := func(is *testIssuer, names ...string) (*OperatorCertificate, error) {
		chain, key := is.issue(t, names, now.Add(-time.Hour), now.AddDate(0, 6, 0), false)
		return SealCertificate(keys, inID, CertRegistry, registryHost, chain, key, now)
	}
	good, err := seal(is, registryHost)
	if err != nil {
		t.Fatalf("a public certificate for the host: %v", err)
	}
	if _, err := seal(is, "*.example.org"); err != nil {
		t.Errorf("a wildcard that covers the host: %v", err)
	}
	for name, tc := range map[string]struct {
		is    *testIssuer
		names string
		want  string
	}{
		"a private CA": {other, registryHost, "is not publicly trusted"},
		"another host": {is, "s3.example.org", "does not name " + registryHost},
		"hosts below":  {is, "*." + registryHost, "does not name " + registryHost},
	} {
		if _, err := seal(tc.is, tc.names); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another use takes a private CA as before.
	chain, key := other.issue(t, []string{"s3.example.org"}, now.Add(-time.Hour), now.AddDate(0, 6, 0), false)
	if _, err := SealCertificate(keys, inID, CertStore, "s3.example.org", chain, key, now); err != nil {
		t.Errorf("the gateway's certificate of a private CA: %v", err)
	}

	in := validInstallation(t)
	in.Spec.Registry = withRegistry()
	acme := func(sec *Secrets) string { return strings.Join(in.RegistryTLSProblems(sec, now), "; ") }
	if why := acme(nil); !strings.Contains(why, "no Cloudflare API token is stored for the zone of "+registryHost) {
		t.Errorf("no token: %q", why)
	}
	shared := &Secrets{StoreACME: &StoreACME{CloudflareToken: "of the gateway"}}
	if why := acme(shared); why != "" || shared.registryToken() != "of the gateway" {
		t.Errorf("the gateway's token: %q", why)
	}
	shared.Registry = &RegistrySecrets{CloudflareToken: registryCFToken}
	if shared.registryToken() != registryCFToken {
		t.Error("the registry's own token does not go first")
	}
	in.Spec.Registry.TLS = &StoreTLS{Mode: StoreTLSUpload}
	if why := acme(shared); !strings.Contains(why, "no certificate of yours is stored for the registry") {
		t.Errorf("no certificate: %q", why)
	}
	if why := acme(&Secrets{Certificates: map[string]*OperatorCertificate{CertRegistry: good}}); why != "" {
		t.Errorf("a stored certificate: %q", why)
	}
	in.Spec.Registry.Host = "images.example.org"
	if why := acme(&Secrets{Certificates: map[string]*OperatorCertificate{CertRegistry: good}}); !strings.Contains(why, "does not name images.example.org") {
		t.Errorf("a certificate for another host: %q", why)
	}
	// The host of the saved block, also before it is enabled: the save that enables it needs the certificate.
	for _, enabled := range []bool{true, false} {
		in.Spec.Registry.Enabled = enabled
		if d, ok := in.CertificateDomain(CertRegistry); !ok || d != "images.example.org" {
			t.Errorf("enabled %v: the upload is checked for %q", enabled, d)
		}
	}
	for _, host := range []string{"", "Images.example.org", "images.example.org:5000"} { // no save has checked them
		in.Spec.Registry.Host = host
		if d, ok := in.CertificateDomain(CertRegistry); ok {
			t.Errorf("a certificate is taken for %q", d)
		}
	}
}

// The keys: made once, sealed each, read back by the provider's own reader; the chart gets the public half.
func TestRegistryKeys(t *testing.T) {
	keys, err := newRegistryKeys(&RegistrySecrets{CloudflareToken: registryCFToken})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := newRegistryKeys(keys); !reflect.DeepEqual(again, keys) || again == keys {
		t.Error("the keys change when they are there")
	}
	in := renderInput()
	in.Registry = &RenderRegistry{RegistryStatus: RegistryStatus{Host: registryHost, QuotaGiB: 10}}
	body := RegistryProviderBody(in, keys, true)
	es := &externalservice.ExternalService{Config: body["config"].(map[string]any), Secret: body["secret"]}
	cfg, err := es.RegistryConfig()
	if err != nil || cfg.Host != registryHost || cfg.QuotaBytes != 10<<30 || len(cfg.PullKey) != 32 || !cfg.Functions || !es.IsRegistry() {
		t.Fatalf("the provider reads %+v: %v", cfg, err)
	}
	block, _ := pem.Decode([]byte(keys.publicKey()))
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil || !cfg.SigningKey.Public().(ed25519.PublicKey).Equal(pub) {
		t.Errorf("the chart's key is not the public half of the provider's: %v", err)
	}
	var s Store
	sealed := s.seal(Secrets{Registry: keys}, func(v string) string { return "E:" + v }).Registry
	if *sealed != (RegistrySecrets{SigningKey: "E:" + keys.SigningKey, PullKey: "E:" + keys.PullKey, CloudflareToken: "E:" + registryCFToken}) || strings.HasPrefix(keys.PullKey, "E:") {
		t.Error("a key is stored as it is, or sealing changed the input")
	}
	// The row a run adopts keeps what the operator set, and gets what the settings say.
	row := map[string]any{"_id": "r1", "name": "Our images", "status": "PUBLIC", "config": map[string]any{"provider": "registry", ProviderMarker: in.ID, "attachToNewProjects": true,
		"registry": map[string]any{"host": "old.example.org", "defaultQuotaGiB": 5, "functions": true}}}
	got, err := AdoptProvider([]map[string]any{row}, RegistryProviderBody(in, keys, false))
	if err != nil || got == nil || got["name"] != "Our images" || dig(got, "config", "attachToNewProjects") != true ||
		!reflect.DeepEqual(dig(got, "config", "registry"), map[string]any{"host": registryHost, "defaultQuotaGiB": 10, "functions": false}) {
		t.Errorf("adopted: %v %v", got, err)
	}
}

// registryPlatform is a platform that a run installed without a registry, and then asks for one.
func registryPlatform(t *testing.T) *platform {
	t.Helper()
	registryBOM(t)
	p := newPlatform(t, RunApply)
	p.r.CertificateKeys = testCertKeys(t)
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the installing run: %s", end)
	}
	_, in, sec := p.state.snapshot()
	if p.seed.obj(registryAppObj) != nil || in.Status.Registry != nil || sec.Registry != nil || p.wl.obj(registryNS) != nil {
		t.Fatalf("an installation without a registry: %+v", in.Status.Registry)
	}
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Spec.Registry = withRegistry()
		sec.StoreACME = &StoreACME{Provider: "cloudflare", CloudflareToken: "cf-of-the-gateway-0123456789"}
		sec.Registry = &RegistrySecrets{CloudflareToken: registryCFToken}
	})
	return p
}

// registryArgo renders the chart's two cert-manager objects as ArgoCD puts them on the platform cluster, without a prune.
func (p *platform) registryArgo() {
	p.seed.argo = func(app map[string]any) map[string]map[string]any {
		if str(app, "metadata", "name") != ClusterName+"-registry" {
			return nil
		}
		for path, name := range map[string]string{registryCert: "registry", registryIssuer: "registry-acme"} {
			if str(app, "spec", "source", "helm", "valuesObject", "tls", "mode") == StoreTLSACMEDnsCF {
				p.wl.put(path, meta(name, nil))
			}
		}
		return nil
	}
}

func (p *platform) registryApplyEnds(t *testing.T, want string) (*Installation, *Secrets) {
	t.Helper()
	p.start(t, "", "")
	if end := p.until(30); end != want {
		t.Fatalf("the apply ends %s, want %s: %+v\n%+v", end, want, p.stage(stageWorkloadPlatform), p.stage(stageRegister))
	}
	_, in, sec := p.state.snapshot()
	return in, sec
}

// A registry added to a platform that runs: the plan names it, the apply makes the keys, the solver's token and the
// Application, registers one provider once the registry answers and applies the attach choice to it alone; no sandbox
// machine is touched, no key is in a message, and the next apply changes nothing.
func TestApplyAddsTheRegistry(t *testing.T) {
	p := registryPlatform(t)
	asked := registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	var attached []string
	p.r.Attach = func(_ context.Context, _, service, choice, _ string) (bool, string, error) {
		attached = append(attached, service+"="+choice)
		return true, "note", nil
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Spec.Tenants.Attach, in.Status.TenantsAttach = AttachAll, AttachAll
	})
	fenced := false
	p.r.FenceSandbox = func(context.Context, string) error { fenced = true; return nil }
	_, in, _ := p.state.snapshot()
	plan, err := PlanFor(in, "")
	if err != nil || len(plan.Changes) != 1 || plan.Changes[0].Name != "registry" || plan.Changes[0].Class != ClassAdded || plan.Changes[0].To != registryHost+" at "+registryAddress+", 100 GiB" ||
		!strings.Contains(plan.Changes[0].Impact, "cannot be switched off") || strings.Contains(plan.Changes[0].Impact, "sandbox machine") {
		t.Fatalf("the plan: %+v %v", plan.Changes, err)
	}
	registers := len(p.registers)
	p.disk(registryClaim, "reg")
	p.disk("another", "other") // nothing of the chart's
	in, sec := p.registryApplyEnds(t, "complete")

	if got := *in.Status.Registry; got != (RegistryStatus{Host: registryHost, Address: registryAddress, SizeGiB: 100, Storage: "local-lvm", DiskMBps: 100, DiskIOPS: 1000,
		TLSMode: StoreTLSACMEDnsCF, QuotaGiB: 10, PortalURL: "https://portal.example.org", Applied: true}) {
		t.Errorf("the record: %+v", got)
	}
	app := p.seed.obj(registryAppObj)
	if str(app, "spec", "source", "helm", "valuesObject", "passPublicKey") != sec.Registry.publicKey() || sec.Registry.publicKey() == "" || dig(app, "spec", "syncPolicy", "automated", "prune") != false {
		t.Errorf("the Application: %v", app)
	}
	if s := p.wl.obj(registryNS + "/secrets/registry-acme-cloudflare"); str(s, "data", "api-token") != b64(registryCFToken) {
		t.Errorf("the solver's token: %v", s)
	}
	if p.wl.obj(registryNS+"/secrets/registry-tls") != nil {
		t.Error("the run wrote the certificate cert-manager is to write")
	}
	var bodies []map[string]any
	for _, b := range p.registers[registers:] {
		if str(b, "config", "provider") == "registry" {
			bodies = append(bodies, b)
		}
	}
	if len(bodies) != 1 || dig(bodies[0], "config", "registry", "functions") != false || str(bodies[0], "secret", "signingKey") != sec.Registry.SigningKey || in.Status.Providers.Registry != "svc-registry" {
		t.Errorf("%d registrations of the registry, provider %q", len(bodies), in.Status.Providers.Registry)
	}
	if !slices.Equal(attached, []string{"svc-registry=all"}) || in.Status.RegistryAttach != AttachAll {
		t.Errorf("attached %v, recorded %q", attached, in.Status.RegistryAttach)
	}
	if !slices.Equal(*asked, []string{registryHost + " " + registryAddress}) {
		t.Errorf("the registry was asked as %v", *asked)
	}
	if len(p.sites) != 0 || fenced {
		t.Error("a site without functions had its sandbox machines touched")
	}
	if !slices.Equal(registryVolumes(in), []string{"vm-9999-pvc-reg"}) {
		t.Errorf("the recorded volume: %+v", in.Status.Volumes)
	}
	key := strings.Split(sec.Registry.SigningKey, "\n")[1]
	p.leaks(t, sec.Registry.PullKey, key, registryCFToken)
	run := &Run{Message: "the answer quotes " + key + " and " + sec.Registry.PullKey + " and " + sec.Registry.CloudflareToken}
	if (&acq{sec: sec}).scrub(run); run.Message != "the answer quotes [redacted] and [redacted] and [redacted]" {
		t.Errorf("a message keeps a key: %s", run.Message)
	}

	if plan, err := PlanFor(in, ""); err != nil || len(plan.Changes) != 0 {
		t.Errorf("the plan after it: %+v %v", plan.Changes, err)
	}
	attached = nil
	if _, again := p.registryApplyEnds(t, "complete"); *again.Registry != *sec.Registry || len(attached) != 0 {
		t.Errorf("the next apply: other keys, or attached again (%v)", attached)
	}

	// Changes of one that runs: the plan says what each does, and the apply takes them.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Spec.Registry.PortalURL, in.Spec.Registry.DefaultQuotaGiB = "https://new.example.org", 20
	})
	_, in, _ = p.state.snapshot()
	if plan, err = PlanFor(in, ""); err != nil || len(plan.Changes) != 1 || plan.Changes[0].Class != ClassChart ||
		plan.Changes[0].From != "portalURL https://portal.example.org, quota 10 GiB" || plan.Changes[0].To != "portalURL https://new.example.org, quota 20 GiB" ||
		!strings.Contains(plan.Changes[0].Impact, "pushes and pulls fail until it is back") {
		t.Errorf("the plan of a change: %+v %v", plan.Changes, err)
	}
	in, _ = p.registryApplyEnds(t, "complete")
	last := p.registers[len(p.registers)-1]
	// A registry that is away during a later apply is a warning of it: an upgrade must be able to end.
	registryAnswers(t, time.Time{}, errors.New("connection refused"))
	away, _ := p.registryApplyEnds(t, "complete")
	if it := item(p.stage(stageRegister), "registry-ready"); it == nil || it.State != "warn" || !strings.Contains(it.Message, "connection refused") || away.Status.Providers.Registry != "svc-registry" {
		t.Errorf("a registry that is away: %+v", p.stage(stageRegister))
	}
	if in.Status.Registry.QuotaGiB != 20 || dig(last, "config", "registry", "defaultQuotaGiB") != 20 {
		t.Errorf("the changed quota: %+v, %v", in.Status.Registry, last["config"])
	}
}

// The registry's failures hold the run at the registry, say why, and leave every other provider in place.
func TestApplyWaitsForTheRegistry(t *testing.T) {
	p := registryPlatform(t)
	registryAnswers(t, time.Time{}, errors.New("connection refused"))
	p.start(t, "", "")
	for range 6 {
		p.once()
	}
	s := p.stage(stageRegister)
	if _, in, _ := p.state.snapshot(); s.State != StageWaiting || !strings.Contains(s.Message, "does not answer the portal at "+registryAddress+" yet: connection refused") || in.Status.Providers.Registry != "" || in.Status.Providers.Kubernetes == "" {
		t.Errorf("a registry that does not answer: %+v", s)
	}
	// It runs, and nobody can use it: the plan still has the whole row, and the name can be corrected. The row an earlier
	// Remove left does not count.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Providers.Registry = "svc-of-before" })
	_, in, _ := p.state.snapshot()
	next := *in
	next.Spec.Registry = withRegistry()
	next.Spec.Registry.Host = "images.example.org"
	if plan, err := PlanFor(in, ""); err != nil || !in.Status.Registry.Applied || len(plan.Changes) != 1 || plan.Changes[0].Class != ClassAdded || FixedChanges(in, &next) != nil {
		t.Errorf("up and not registered: %+v %v, fixed %v", plan.Changes, err, FixedChanges(in, &next))
	}
	registryAnswers(t, time.Time{}, fmt.Errorf("%w (503: UNAVAILABLE)", errRegistryPortal))
	p.once()
	if s := p.stage(stageRegister); !strings.Contains(s.Message, "It asks the portal at https://portal.example.org (spec.registry.portalURL)") {
		t.Errorf("a portal the registry does not reach: %+v", s)
	}

	// ArgoCD waits for the certificate: the message carries cert-manager's reason.
	p = registryPlatform(t)
	p.seed.unsynced[ClusterName+"-registry"] = true
	cert, challenge := meta("registry", nil), meta("registry-1", nil)
	cert["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False", "message": "Issuing certificate as Secret does not exist"}}}
	challenge["status"] = map[string]any{"reason": "Found no Zones for domain registry.example.org."}
	p.wl.put(registryCert, cert)
	p.start(t, "", "")
	for range 4 {
		p.once()
	}
	if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "Waiting for pc-platform-registry (") || !strings.Contains(s.Message, "is not there yet: Issuing certificate as Secret does not exist") {
		t.Errorf("an order that runs: %+v", s)
	}
	// The record says that a run began, not that a registry runs: the plan still names all of it.
	_, in, _ = p.state.snapshot()
	if plan, err := PlanFor(in, ""); err != nil || in.Status.Registry == nil || in.Status.Registry.Applied || len(plan.Changes) != 1 || plan.Changes[0].Class != ClassAdded {
		t.Errorf("the plan of a registry that is not up yet: %+v %v, record %+v", plan.Changes, err, in.Status.Registry)
	}
	p.wl.put("/apis/acme.cert-manager.io/v1/namespaces/registry/challenges/registry-1", challenge)
	p.once()
	if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "The certificate for "+registryHost+" is not there yet: Found no Zones for domain registry.example.org.") {
		t.Errorf("a token that does not reach the zone: %+v", s)
	}
}

// The quota is the provider's and no value of the chart: a run that ends after the wave and before the provider has it
// leaves the change in the plan.
func TestRegistryQuotaIsRecordedWithTheProvider(t *testing.T) {
	p := registryPlatform(t)
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	p.registryApplyEnds(t, "complete")
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Registry.DefaultQuotaGiB = 20 })
	register := p.r.Register
	p.r.Register = func(ctx context.Context, body map[string]any) (string, error) {
		if str(body, "config", "provider") == "registry" {
			return "", fmt.Errorf("%w: refused", ErrProviderConflict)
		}
		return register(ctx, body)
	}
	in, _ := p.registryApplyEnds(t, "fail:"+CodeProviderConflict)
	if plan, err := PlanFor(in, ""); err != nil || len(plan.Changes) != 1 || plan.Changes[0].From != "quota 10 GiB" || plan.Changes[0].To != "quota 20 GiB" {
		t.Errorf("the provider still has the old quota, and the plan says %+v %v", plan.Changes, err)
	}
	p.r.Register = register
	in, _ = p.registryApplyEnds(t, "complete")
	if plan, err := PlanFor(in, ""); err != nil || len(plan.Changes) != 0 || in.Status.Registry.QuotaGiB != 20 {
		t.Errorf("registered: %+v %v", plan.Changes, err)
	}
}

// rotating stores another Cloudflare token of the registry before every write of a run, as an operator may at any time.
type rotating struct {
	RunState
	t *testing.T
	p *platform
	n int
}

func (r *rotating) Mutate(ctx context.Context, id string, fn func(*Run, *Installation, *Secrets) error) error {
	r.n++
	token := fmt.Sprintf("cf-rotated-%020d", r.n)
	r.p.mutate(func(_ *Run, _ *Installation, sec *Secrets) { sec.Registry.CloudflareToken = token })
	err := r.RunState.Mutate(ctx, id, fn)
	if _, _, sec := r.p.state.snapshot(); sec.Registry.CloudflareToken != token {
		r.t.Errorf("write %d of the run put another token in the place of the one just stored", r.n)
	}
	return err
}

// The run makes its two keys beside what is stored at that moment.
func TestRegistryKeysKeepATokenStoredMeanwhile(t *testing.T) {
	p := registryPlatform(t)
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	p.start(t, "", "")
	p.r.State = &rotating{RunState: p.r.State, t: t, p: p}
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s", end)
	}
	if _, _, sec := p.state.snapshot(); sec.Registry.SigningKey == "" || sec.Registry.PullKey == "" {
		t.Error("no keys")
	}
}

// Before there is a volume its size can be corrected, or a claim the storage has no room for would hold every later apply.
// The claim that waits is deleted once the Application asks for the new size, never one with a volume.
func TestRegistryAnotherSizeBeforeTheVolume(t *testing.T) {
	p := registryPlatform(t)
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	waits := func(size string) map[string]any {
		c := meta(registryClaim, nil)
		c["metadata"].(map[string]any)["uid"] = "uid-" + size
		c["spec"] = map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": size}}}
		return c
	}
	p.seed.unsynced[ClusterName+"-registry"] = true
	p.start(t, "", "")
	for range 4 {
		p.once()
	}
	p.wl.put(registryPVC+registryClaim, waits("100Gi"))
	p.mutate(func(r *Run, in *Installation, _ *Secrets) { in.Spec.Registry.SizeGiB = 1024 })
	asked := false
	p.wl.onDelete = func(path string, _ map[string]any) {
		if path == registryPVC+registryClaim {
			asked = dig(p.seed.obj(registryAppObj), "spec", "source", "helm", "valuesObject", "storage", "sizeGiB") == float64(1024)
		}
	}
	p.once()
	if _, in, _ := p.state.snapshot(); p.wl.obj(registryPVC+registryClaim) == nil || in.Status.Registry.SizeGiB != 100 {
		t.Fatal("the claim went before the Application asks for the new size: ArgoCD would make the old one again")
	}
	p.once()
	if _, in, _ := p.state.snapshot(); p.wl.obj(registryPVC+registryClaim) != nil || !asked || in.Status.Registry.SizeGiB != 1024 {
		t.Fatalf("the claim that waits with the old size is still there: %+v", in.Status.Registry)
	}
	p.wl.put(registryPVC+registryClaim, waits("1Ti")) // ArgoCD's, as the API server writes 1024Gi
	p.once()
	if p.wl.obj(registryPVC+registryClaim) == nil {
		t.Error("the claim with the new size was deleted")
	}
	// The volume came between the save of another size and the run.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Registry.SizeGiB = 50 })
	p.wl.drop(registryPVC + registryClaim)
	p.disk(registryClaim, "reg")
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Registry.SizeGiB = 100 })
	if end := p.until(4); end != "fail:"+CodeComponentUnhealthy || p.wl.obj(registryPVC+registryClaim) == nil || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "set spec.registry.sizeGiB back to 100") {
		t.Errorf("a claim with a volume: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
}

// A token taken away after the save stops the run before anything of the registry is applied, and the two keys do not
// stand in for it.
func TestApplyRefusesARegistryWithoutACertificate(t *testing.T) {
	p := registryPlatform(t)
	p.mutate(func(_ *Run, _ *Installation, sec *Secrets) { sec.StoreACME, sec.Registry = nil, nil })
	p.registryApplyEnds(t, "fail:"+CodeComponentUnhealthy)
	if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "no Cloudflare API token is stored for the zone of "+registryHost) || p.seed.obj(registryAppObj) != nil {
		t.Errorf("without a token: %+v", s)
	}
}

// What is there without a record is not the platform's: the run stops before any Application and records nothing.
func TestApplyRefusesAForeignRegistry(t *testing.T) {
	lb := meta("web", nil)
	lb["metadata"].(map[string]any)["namespace"] = "shop"
	lb["spec"] = map[string]any{"type": "LoadBalancer"}
	lb["status"] = map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": registryAddress}}}}
	for name, tc := range map[string]struct {
		path string
		obj  map[string]any
		want string
	}{
		"a namespace":                         {registryNS, meta("registry", nil), "Namespace registry is on the platform cluster already and no run made it"},
		"a registry of a run the record lost": {registryNS, meta("registry", map[string]any{"app.kubernetes.io/managed-by": ManagedBy}), "do not delete namespace registry, their volume goes with it"},
		"a class":                             {"/apis/storage.k8s.io/v1/storageclasses/std-registry", meta("std-registry", nil), "StorageClass std-registry is on the platform cluster already"},
		"a customer's Service":                {"/api/v1/namespaces/shop/services/web", lb, "spec.registry.address " + registryAddress + " is taken: Service shop/web"},
	} {
		p := registryPlatform(t)
		registryAnswers(t, time.Time{}, nil)
		p.wl.put(tc.path, tc.obj)
		p.start(t, "", "")
		end := p.until(30)
		_, in, _ := p.state.snapshot()
		if s := p.stage(stageWorkloadPlatform); !strings.HasPrefix(end, "fail:") || !strings.Contains(s.Message, tc.want) || in.Status.Registry != nil || p.seed.obj(registryAppObj) != nil {
			t.Errorf("%s: %s, record %v: %+v", name, end, in.Status.Registry, s)
		}
		p.wl.drop(tc.path)
		if in, _ := p.registryApplyEnds(t, "complete"); in.Status.Registry == nil {
			t.Errorf("%s: gone, and the Retry built nothing", name)
		}
	}
}

// A claim of the operator's in a namespace of that name is not the platform's: the refused apply does not record its disk,
// and an approved Remove, with the registry in the settings or taken out again, leaves it.
func TestForeignRegistryClaimSurvivesARemove(t *testing.T) {
	p := registryPlatform(t)
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	foreign := func(p *platform) {
		p.wl.put(registryNS, meta("registry", nil))
		p.disk(registryClaim, "theirs") // even of the chart's own name
		p.disk("data", "theirs-too")
	}
	foreign(p)
	in, _ := p.registryApplyEnds(t, "fail:"+CodeComponentUnhealthy)
	if got := registryVolumes(in); len(got) != 0 {
		t.Fatalf("the refused apply recorded %v", got)
	}
	for _, on := range []bool{true, false} {
		p := removal(t)
		foreign(p)
		p.mutate(func(r *Run, now *Installation, _ *Secrets) {
			now.Spec.Registry, now.Status.Volumes, r.DeleteData = withRegistry(), in.Status.Volumes, true
			now.Spec.Registry.Enabled = on
		})
		p.only(StageRemoveCluster)
		p.once() // reads the volumes again
		if _, in, _ := p.state.snapshot(); len(registryVolumes(in)) != 0 {
			t.Errorf("enabled %v: the Remove recorded %v", on, registryVolumes(in))
		}
		for _, k := range p.seed.paths(capiNS + "machines/") {
			p.seed.drop(k)
		}
		if end := p.until(8); end != "complete" || !slices.Contains(p.pve.disks, "vm-9999-pvc-theirs") || !slices.Contains(p.pve.disks, "vm-9999-pvc-theirs-too") {
			t.Errorf("enabled %v: %s, the disks left are %v", on, end, p.pve.disks)
		}
	}

	// In the platform's own namespace too only the disk the chart's claim is bound to; one that is recorded stays so.
	p = registryPlatform(t)
	p.wl.put(registryNS, meta("registry", map[string]any{"app.kubernetes.io/managed-by": ManagedBy}))
	p.disk(registryClaim, "before") // its claim is gone, the next one is bound to another disk
	p.disk(registryClaim, "now")
	_, now, _ := p.state.snapshot()
	kc, err := kamajik8s.BuildKubeconfig("wl", p.wl.url, []byte(p.wl.caPEM()), wlAdmin)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := kamajik8s.New(kc)
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := Current()
	for _, want := range [][]string{{"vm-9999-pvc-now"}, {"vm-9999-pvc-before", "vm-9999-pvc-now"}} {
		vols, err := platformVolumes(t.Context(), cur.BOM, now, wl)
		if got := registryVolumes(&Installation{Status: Status{Volumes: vols}}); err != nil || !slices.Equal(got, want) {
			t.Errorf("listed %v %v, want %v", got, err, want)
		}
		now.Status.Volumes = []Volume{{Handle: "lab/pve1/local-lvm/vm-9999-pvc-before", Component: "registry", PVC: "registry/registry-data"}}
	}
}

// From ACME to the operator's certificate: ArgoCD never prunes the registry, so the run itself deletes the Certificate and
// the Issuer once the Application no longer renders them, writes the uploaded certificate, and only then does the
// Application read Synced. Back to ACME the token comes again.
func TestRegistryLeavesACME(t *testing.T) {
	p := registryPlatform(t)
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	p.registryArgo()
	p.registryApplyEnds(t, "complete")
	if p.wl.obj(registryCert) == nil || p.wl.obj(registryIssuer) == nil {
		t.Fatal("the fake ArgoCD made no Certificate: the test proves nothing")
	}
	// ArgoCD's comparison: OutOfSync while an object it made is there and no longer rendered.
	p.seed.onRead = func(path string) {
		app := p.seed.objs[registryAppObj]
		if path != registryAppObj || app == nil {
			return
		}
		left := str(app, "spec", "source", "helm", "valuesObject", "tls", "mode") == StoreTLSUpload && (p.wl.obj(registryCert) != nil || p.wl.obj(registryIssuer) != nil)
		app["status"].(map[string]any)["sync"].(map[string]any)["status"] = map[bool]string{true: "OutOfSync", false: "Synced"}[left]
	}
	is := newTestIssuer(t)
	publicRoots = x509.NewCertPool()
	publicRoots.AddCert(is.cert)
	t.Cleanup(func() { publicRoots = nil })
	now := time.Now()
	chain, key := is.issue(t, []string{registryHost}, now.Add(-time.Hour), now.AddDate(0, 6, 0), false)
	_, in, _ := p.state.snapshot()
	cert, err := SealCertificate(p.r.CertificateKeys, in.ID, CertRegistry, registryHost, chain, key, now)
	if err != nil {
		t.Fatal(err)
	}
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Spec.Registry.TLS, sec.Certificates = &StoreTLS{Mode: StoreTLSUpload}, map[string]*OperatorCertificate{CertRegistry: cert}
	})
	_, in, _ = p.state.snapshot()
	if plan, err := PlanFor(in, ""); err != nil || len(plan.Changes) != 1 || plan.Changes[0].To != "certificate upload" || !strings.Contains(plan.Changes[0].Impact, "deletes the objects that renew the certificate") {
		t.Errorf("the plan: %+v %v", plan.Changes, err)
	}
	// While the Application still renders them they stay: ArgoCD would make them again, and cert-manager would write over
	// a certificate written beside them.
	p.wl.onDelete = func(path string, _ map[string]any) {
		if app := p.seed.obj(registryAppObj); strings.Contains(path, "cert-manager.io") && str(app, "spec", "source", "helm", "valuesObject", "tls", "mode") != StoreTLSUpload {
			t.Errorf("%s was deleted before the Application changed", path)
		}
	}
	// One that does not open with the portal's key ends nothing: the renewal stays.
	broken := *cert
	broken.Sealed = b64("no blob")
	p.mutate(func(_ *Run, _ *Installation, sec *Secrets) { sec.Certificates[CertRegistry] = &broken })
	p.start(t, "", "")
	p.seed.mu.Lock()
	dig(p.seed.objs[registryAppObj], "spec", "source", "helm", "valuesObject", "tls").(map[string]any)["mode"] = StoreTLSUpload // an earlier run came that far
	p.seed.mu.Unlock()
	if end := p.until(30); end != "fail:"+CodeComponentUnhealthy || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "does not open") || p.wl.obj(registryCert) == nil || p.wl.obj(registryIssuer) == nil {
		t.Errorf("a certificate that does not open: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	p.mutate(func(_ *Run, _ *Installation, sec *Secrets) { sec.Certificates[CertRegistry] = cert })
	in, _ = p.registryApplyEnds(t, "complete")
	tlsSecret := p.wl.obj(registryNS + "/secrets/registry-tls")
	if p.wl.obj(registryCert) != nil || p.wl.obj(registryIssuer) != nil || p.wl.obj(registryNS+"/secrets/registry-acme-cloudflare") != nil {
		t.Error("what renewed the certificate is still there")
	}
	if str(tlsSecret, "type") != "kubernetes.io/tls" || str(tlsSecret, "data", "tls.crt") != b64(chain) || str(tlsSecret, "data", "tls.key") != b64(key) || in.Status.Registry.TLSMode != StoreTLSUpload {
		t.Errorf("the uploaded certificate is not served: %v, %+v", str(tlsSecret, "type"), in.Status.Registry)
	}
	p.leaks(t, strings.Split(key, "\n")[1])

	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Registry.TLS = withRegistry().TLS })
	if in, _ = p.registryApplyEnds(t, "complete"); p.wl.obj(registryNS+"/secrets/registry-acme-cloudflare") == nil || p.wl.obj(registryCert) == nil || in.Status.Registry.TLSMode != StoreTLSACMEDnsCF {
		t.Error("back to ACME: no token or no Certificate")
	}
}

// With functions the run opens the firewall of the sandbox machines after the provider is there, by itself, and only then
// tells the provider that functions can use it. A pass that does not end holds the run and is no loss for functions. The
// opening stays when functions go.
func TestRegistryOpensTheSandboxMachines(t *testing.T) {
	sb := withFunctions(sharedSandbox(), portalURL)
	sandboxBOM(t)
	p := sandboxPlatform(t, RunApply, sb)
	cur, _ := Current()
	addRegistry(cur.BOM)
	p.functions()
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Spec.Registry, sec.Registry = withRegistry(), &RegistrySecrets{CloudflareToken: registryCFToken}
	})
	opened := func(s *SandboxSite) string { return str(s.Config, "registry", "address") }
	busy, provider := true, ""
	p.r.FenceSandbox = func(_ context.Context, service string) error {
		_, in, _ := p.state.snapshot()
		if provider = in.Status.Providers.Registry; service != in.ServiceID || opened(p.sites[len(p.sites)-1]) != registryAddress {
			t.Errorf("the pass over %s came before the provider's setting", service)
		}
		if busy {
			return errors.New("a provider sync is running")
		}
		return nil
	}
	p.upTo(stageSeedPlatform)
	for range 12 {
		p.once()
	}
	s := p.stage(stageRegister)
	if _, in, _ := p.state.snapshot(); s.State != StageWaiting || !strings.Contains(s.Message, "a provider sync is running. Functions and sandboxes start as before.") || in.Status.Registry.Sandboxes || provider != "svc-registry" {
		t.Fatalf("a pass that waits: %+v, provider %q", s, provider)
	}
	if left := time.Until(*s.Deadline); left < 15*time.Minute {
		t.Errorf("a sync may take 14 minutes, and the stage ends in %s", left)
	}
	for _, site := range p.sites[:1] {
		if opened(site) != "" {
			t.Error("stage cluster opened the machines before there was a registry")
		}
	}
	if last := p.registers[len(p.registers)-1]; str(last, "config", "provider") != "registry" || dig(last, "config", "registry", "functions") != false {
		t.Errorf("functions were offered the registry before every machine is open: %v", last["config"])
	}
	busy = false
	if end := p.until(5); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageRegister))
	}
	_, in, _ := p.state.snapshot()
	if last := p.registers[len(p.registers)-1]; !in.Status.Registry.Sandboxes || dig(last, "config", "registry", "functions") != true {
		t.Errorf("the machines are open: %+v, %v", in.Status.Registry, last["config"])
	}
	// The next apply writes the same setting from its first stage on, and fences nothing again.
	p.sites = nil
	p.r.FenceSandbox = func(context.Context, string) error { t.Error("fenced again"); return nil }
	p.newApply("pr-2")
	if end := p.until(30); end != "complete" || len(p.sites) == 0 || slices.ContainsFunc(p.sites, func(s *SandboxSite) bool { return opened(s) != registryAddress }) {
		t.Fatalf("the next apply: %s, %d writes", end, len(p.sites))
	}
	// Functions go, the sandboxes stay: an opening taken away would refuse every sandbox until all machines had changed.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox.Functions.Enabled = false })
	p.sites = nil
	p.newApply("pr-3")
	if end := p.until(30); end != "complete" || slices.ContainsFunc(p.sites, func(s *SandboxSite) bool { return opened(s) != registryAddress }) {
		t.Fatalf("without functions: %s: %+v", end, p.stage(stageCluster))
	}
	if last := p.registers[len(p.registers)-1]; dig(last, "config", "registry", "functions") != false {
		t.Errorf("a provider without functions says it has them: %v", last["config"])
	}
	// The pool goes, and what was done to its machines is not said of the next ones: without functions they get no
	// opening, and functions wait for a pass over them.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox = &SandboxSpec{Placement: SandboxOff} })
	p.machineGone()
	p.newApply("pr-4")
	if end := p.until(30); end != "complete" {
		t.Fatalf("sandboxes off: %s: %+v", end, p.stage(stageCluster))
	}
	if _, in, _ = p.state.snapshot(); in.Status.Sandbox != nil || in.Status.Registry.Sandboxes {
		t.Fatalf("sandboxes are off, and the record says %+v", in.Status.Registry)
	}
	p.sandboxMachine()
	p.sandboxIdentities(p.wl)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox = sharedSandbox() })
	p.sites = nil
	p.newApply("pr-5")
	if end := p.until(30); end != "complete" || len(p.sites) == 0 || slices.ContainsFunc(p.sites, func(s *SandboxSite) bool { return opened(s) != "" }) {
		t.Fatalf("a new pool without functions: %s, %d writes: %+v", end, len(p.sites), p.stage(stageCluster))
	}
	passes := 0
	p.r.FenceSandbox = func(context.Context, string) error { passes++; return nil }
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Spec.Sandbox = withFunctions(in.Spec.Sandbox, portalURL)
	})
	p.newApply("pr-6")
	if end := p.until(30); end != "complete" || passes != 1 {
		t.Fatalf("functions on the new pool: %s, %d passes", end, passes)
	}
}

// Both placements get the opening, and only with functions or once it was made; nothing else of the setting changes.
func TestRegistryOpeningByPlacement(t *testing.T) {
	for _, sb := range []*SandboxSpec{sharedSandbox(), separateSandbox()} {
		in := validInstallation(t)
		in.Spec.Sandbox, in.Spec.Registry = sb, withRegistry()
		steps := []struct {
			what string
			do   func()
			open bool
		}{
			{"nothing built", func() {}, false},
			{"built, no functions", func() {
				in.Status.Registry, in.Status.Providers = &RegistryStatus{Address: registryAddress, QuotaGiB: 10}, &ProviderIDs{Registry: "r"}
			}, false},
			{"functions", func() { withFunctions(sb, "https://192.0.2.9") }, true},
			{"functions, not registered", func() { in.Status.Registry.QuotaGiB = 0 }, false},
			{"functions gone, never opened", func() { in.Status.Registry.QuotaGiB, sb.Functions = 10, nil }, false},
			{"functions gone, opened", func() { in.Status.Registry.Sandboxes = true }, true},
		}
		base := map[string]any(nil)
		for _, s := range steps {
			s.do()
			ri := renderInput()
			ri.Sandbox = &RenderSandbox{Mode: sb.Placement, NodeRange: sb.NodeRange, ProxyAddress: sb.ProxyAddress, Registry: in.registryOpening()}
			cfg := SandboxSiteConfig(ri)
			if reg, open := cfg["registry"]; open != s.open || open && !reflect.DeepEqual(reg, map[string]any{"address": registryAddress, "port": 443}) {
				t.Errorf("%s, %s: %v", sb.Placement, s.what, cfg["registry"])
			}
			if delete(cfg, "registry"); base == nil {
				base = cfg
			} else if !reflect.DeepEqual(cfg, base) {
				t.Errorf("%s, %s: more than the registry changed: %v", sb.Placement, s.what, cfg)
			}
		}
	}
}

// A Remove deletes the images only with the approval, at its start and at every look; object storage switched off with the
// same approval leaves the registry's volume, record and certificate as they are.
func TestRegistryDataNeedsTheApproval(t *testing.T) {
	in := validInstallation(t)
	if err := in.dataRefusal(RunRemove, false); err != nil {
		t.Fatalf("no registry: %v", err)
	}
	for name, st := range map[string]Status{
		"a record":            {Registry: &RegistryStatus{Host: registryHost}},
		"a volume, no record": {Volumes: []Volume{{Component: "registry"}}},
	} {
		in.Status = st
		if err := in.dataRefusal(RunRemove, false); !errors.Is(err, ErrRegistryPreserved) || !strings.Contains(err.Error(), DeleteDataApproval) || dataRefusalCode(err) != CodeRegistryPreserved {
			t.Errorf("%s: %v", name, err)
		}
		if in.dataRefusal(RunRemove, true) != nil || in.dataRefusal(RunApply, false) != nil {
			t.Errorf("%s: refused with the approval, or an apply", name)
		}
	}
	in.Status.StoreBootstrapDone = true
	if err := in.dataRefusal(RunRemove, false); !errors.Is(err, ErrRegistryPreserved) || !errors.Is(err, ErrObjectStorePreserved) || dataRefusalCode(err) != CodeObjectStorePreserved {
		t.Errorf("both: %v", err)
	}
	if isStoreComponent("registry") || !asksForDeleteData("registry") || !asksForDeleteData(objectStoreInternal) || asksForDeleteData("kamaji-etcd") {
		t.Error("the two lists of components")
	}

	// A volume the record does not name is found on the cluster and refused as well.
	registryBOM(t)
	p := removal(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Registry = withRegistry() })
	p.wl.put(registryNS, meta("registry", map[string]any{"app.kubernetes.io/managed-by": ManagedBy}))
	p.disk(registryClaim, "reg")
	if end := p.until(4); end != "fail:"+CodeRegistryPreserved || p.disabled != 0 {
		t.Errorf("a volume no run recorded: %s, %d providers disabled", end, p.disabled)
	}
	// A Remove an earlier portal queued without the approval ends before it touches anything.
	p = removal(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Registry = &RegistryStatus{Host: registryHost} })
	if end := p.once(); end != "fail:"+CodeRegistryPreserved || p.disabled != 0 || len(p.pve.writes) != 0 || p.k8sWrites() != 0 {
		t.Errorf("a queued Remove without the approval: %s, %d providers disabled", end, p.disabled)
	}
	// With the approval, on a cluster that no longer lists it: the recorded volume goes.
	p = removal(t)
	p.pve.disks = append(p.pve.disks, "vm-9999-pvc-reg")
	p.mutate(func(r *Run, in *Installation, _ *Secrets) {
		in.Spec.Registry, in.Status.Registry, r.DeleteData = withRegistry(), &RegistryStatus{Host: registryHost, SizeGiB: 100}, true
		in.Status.Volumes = append(in.Status.Volumes, Volume{Handle: "lab/pve1/local-lvm/vm-9999-pvc-reg", Component: "registry", PVC: "registry/registry-data"})
	})
	p.only(StageRemoveCluster)
	p.seed.mu.Lock()
	for k := range p.seed.objs {
		if strings.HasPrefix(k, capiNS+"machines/") {
			delete(p.seed.objs, k)
		}
	}
	p.seed.mu.Unlock()
	if end := p.until(8); end != "complete" || slices.Contains(p.pve.disks, "vm-9999-pvc-reg") {
		t.Errorf("with the approval: %s, disks %v: %+v", end, p.pve.disks, p.stage(StageRemoveCluster))
	}

	// Object storage off, with the registry beside it.
	p = registryPlatform(t)
	registryAnswers(t, time.Now().AddDate(0, 2, 0), nil)
	p.pve.disks = append(p.pve.disks, "vm-9999-pvc-store")
	p.disk(registryClaim, "reg")
	built, sec := p.registryApplyEnds(t, "complete")
	p.start(t, "", "")
	kept := &OperatorCertificate{KeyID: "k"}
	p.mutate(func(r *Run, in *Installation, sec *Secrets) {
		in.Spec.ObjectStore, r.DeleteData = &ObjectStoreSpec{}, true
		in.Status.Components = append(in.Status.Components, ComponentStatus{Name: objectStoreTenant, Cluster: ClusterWorkload})
		in.Status.Volumes = append(in.Status.Volumes, Volume{Component: objectStoreTenant, Handle: "lab/pve1/local-lvm/vm-9999-pvc-store"})
		sec.Certificates = map[string]*OperatorCertificate{CertRegistry: kept}
	})
	p.seed.put(appsPath+ClusterName+"-"+objectStoreTenant, meta(ClusterName+"-"+objectStoreTenant, nil))
	if end := p.until(30); end != "complete" {
		t.Fatalf("object storage off: %s: %+v", end, p.stage(stageCluster))
	}
	_, now, secNow := p.state.snapshot()
	if slices.Contains(p.pve.disks, "vm-9999-pvc-store") {
		t.Fatal("the store's volume is still there: the test proves nothing")
	}
	if !slices.Contains(p.pve.disks, "vm-9999-pvc-reg") || *now.Status.Registry != *built.Status.Registry || p.seed.obj(registryAppObj) == nil || *secNow.Registry != *sec.Registry || secNow.Certificates[CertRegistry] == nil ||
		!slices.ContainsFunc(now.Status.Volumes, func(v Volume) bool { return v.Component == "registry" }) || now.Status.Providers.Registry == "" {
		t.Errorf("the registry was touched: disks %v, status %+v", p.pve.disks, now.Status.Registry)
	}
}

// The registry as the portal asks it: a certificate that verifies, the 401 that starts a login, and a portal behind it.
func TestAskRegistry(t *testing.T) {
	is, now := newTestIssuer(t), time.Now()
	ends := now.AddDate(0, 3, 0).Truncate(time.Second)
	chain, key := is.issue(t, []string{registryHost}, now.Add(-time.Hour), ends, false)
	pair, err := tls.X509KeyPair([]byte(chain), []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	keys, _ := newRegistryKeys(nil)
	base, portal := http.StatusUnauthorized, http.StatusUnauthorized
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, _ := r.BasicAuth()
		switch r.Host + r.URL.Path {
		case registryHost + "/v2/":
			w.WriteHeader(base)
		case registryHost + "/token":
			if password != noRegistryToken || len(password) != 44 || r.URL.Query().Get("service") != registryHost {
				t.Errorf("the login %q for %s", password, r.URL)
			}
			w.WriteHeader(portal)
			fmt.Fprint(w, `{"errors":[{"code":"UNAVAILABLE"}]}`)
		case registryHost + "/usage":
			var claims struct {
				Aud    string `json:"aud"`
				Portal struct {
					Kind string `json:"kind"`
				} `json:"proxcloud"`
			}
			part := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
			body, _ := base64.RawURLEncoding.DecodeString(part[1])
			if _ = json.Unmarshal(body, &claims); claims.Aud != registryHost || claims.Portal.Kind != "portal" {
				t.Errorf("the pass: %s", body)
			}
			fmt.Fprint(w, `{"measuredAt":"2026-12-25T00:00:00Z","projects":{},"volume":{"sizeBytes":100,"freeBytes":70,"freeShare":0.15}}`)
		default:
			t.Errorf("asked %s%s", r.Host, r.URL.Path)
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(is.cert)
	c := registryClient(srv.Listener.Addr().String(), roots)
	if got, err := askRegistry(t.Context(), c, registryHost); err != nil || !got.Equal(ends) {
		t.Errorf("a registry that works: ends %s, %v", got, err)
	}
	if use, err := registryUsed(t.Context(), c, registryHost, keys); err != nil || use.SizeBytes != 100 || use.FreeBytes != 70 || *use.FreeShare != 0.15 {
		t.Errorf("used %+v, %v", use, err)
	}
	if _, err := registryUsed(t.Context(), c, registryHost, nil); err == nil {
		t.Error("a volume read without a key")
	}
	portal = http.StatusServiceUnavailable
	if _, err := askRegistry(t.Context(), c, registryHost); !errors.Is(err, errRegistryPortal) || !strings.Contains(err.Error(), "UNAVAILABLE") {
		t.Errorf("a portal that is away: %v", err)
	}
	base = http.StatusOK
	if _, err := askRegistry(t.Context(), c, registryHost); err == nil || errors.Is(err, errRegistryPortal) || !strings.Contains(err.Error(), "answers 200") {
		t.Errorf("something else at that address: %v", err)
	}
	var untrusted *tls.CertificateVerificationError
	if _, err := askRegistry(t.Context(), registryClient(srv.Listener.Addr().String(), nil), registryHost); !errors.As(err, &untrusted) {
		t.Errorf("a certificate no public authority signed: %v", err)
	}
}

// The rows are part of the Check a run starts with, and the settings row says what is missing.
func TestRegistryIsInTheCheck(t *testing.T) {
	registryAnswers(t, time.Time{}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	c, err := pve.New(pve.Config{APIURL: srv.URL, TokenID: "proxcloud@pve!platform", Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	in := validInstallation(t)
	in.Spec.Registry = withRegistry()
	pf := Preflight{Installation: in, Site: Site{CIDRPool: "10.100.0.0/16"}, Portal: &pve.Service{C: c}}
	rows := checkMap(pf.Run(t.Context()))
	if rows["registry-copy"].Status != CheckWarn || rows["registry-dns"].Status != CheckOK {
		t.Errorf("no rows of the registry: %+v", rows)
	}
	if s := rows["spec"]; s.Status != CheckFail || !strings.Contains(s.Message, "has no container registry") || !strings.Contains(s.Message, "no Cloudflare API token is stored") {
		t.Errorf("the settings row: %+v", s)
	}
	registryBOM(t)
	pf.Registry = &RegistrySecrets{CloudflareToken: registryCFToken}
	if s := checkMap(pf.Run(t.Context()))["spec"]; s.Status != CheckOK {
		t.Errorf("with a token, on a release that has it: %+v", s)
	}
}

func TestRegistryChecks(t *testing.T) {
	const day = 24 * time.Hour
	registryAnswers(t, time.Now().Add(60*day), nil)
	fake := newFakeSeed(t, staticCA(t), func() string { return "" })
	fake.sa = wlAdmin
	kc, err := kamajik8s.BuildKubeconfig("wl", fake.url, []byte(fake.caPEM()), wlAdmin)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := kamajik8s.New(kc)
	if err != nil {
		t.Fatal(err)
	}
	const giB = int64(1) << 30
	avail, total := 200*giB, 400*giB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := any([]any{map[string]any{"storage": "local-lvm", "type": "lvmthin", "content": "images"}})
		if strings.HasSuffix(r.URL.Path, "/nodes/pve1/storage") {
			data = []any{map[string]any{"storage": "local-lvm", "type": "lvmthin", "content": "images", "active": 1, "enabled": 1, "total": total, "avail": avail, "used": total - avail}}
		} else if !strings.HasSuffix(r.URL.Path, "/storage") || strings.Contains(r.URL.Path, "/nodes/") {
			t.Errorf("asked %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()
	es := &externalservice.ExternalService{Config: map[string]any{"provider": "proxmox", "apiUrl": srv.URL}}
	capi, err := TokenClient(es, &TokenCredential{TokenID: pve.CAPITokenID, Secret: "x"})
	if err != nil {
		t.Fatal(err)
	}
	in := validInstallation(t)
	pf := Preflight{Installation: in, Workload: wl, CAPI: capi}
	if rows := pf.registryChecks(t.Context(), in); rows != nil {
		t.Fatalf("no registry: %+v", rows)
	}
	in.Spec.Registry = withRegistry()
	check := func(what string, want map[string]string) map[string]Check {
		t.Helper()
		rows, got := checkMap(pf.registryChecks(t.Context(), in)), map[string]string{}
		for id, c := range rows {
			got[strings.TrimPrefix(id, "registry-")] = c.Status
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v\n%+v", what, got, want, rows)
		}
		return rows
	}
	free := map[string]string{"copy": "warn", "namespace": "ok", "address": "ok", "dns": "ok", "space": "ok"}
	check("before it is built", free)
	// 200 free of 400: 140 of them leave exactly 15 %, one more does not.
	in.Spec.Registry.SizeGiB = 140
	check("the last size that fits", free)
	in.Spec.Registry.SizeGiB = 141
	free["space"] = "fail"
	check("one GiB more", free)
	in.Spec.Registry.SizeGiB = 100
	in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true, TenantSizeGiB: 30, InternalCapacityGiB: 20, StorageProfile: "std"}
	check("with the two stores of the same apply", free)
	// The stores run: their space is taken already, and what all three may grow to is a warning.
	in.Status.Components, free["space"] = []ComponentStatus{{Name: objectStoreTenant}}, "ok"
	check("beside stores that run", free)
	in.Spec.ObjectStore.TenantSizeGiB, free["space"] = 281, "warn"
	if rows := check("more promised than there is", free); !strings.Contains(rows["registry-space"].Message, "401 GiB at their full size") {
		t.Errorf("%+v", rows["registry-space"])
	}
	in.Spec.ObjectStore, in.Status.Components, free["space"] = nil, nil, "ok"

	lb := meta("web", nil)
	lb["metadata"].(map[string]any)["namespace"] = "shop"
	lb["spec"], lb["status"] = map[string]any{"type": "LoadBalancer"}, map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": registryAddress}}}}
	fake.put("/api/v1/namespaces/shop/services/web", lb)
	free["address"] = "fail"
	check("an address a customer has", free)
	fake.drop("/api/v1/namespaces/shop/services/web")
	free["address"] = "ok"
	fake.put(registryNS, meta("registry", nil)) // a run would stop at it, after it changed the machines
	free["namespace"] = "fail"
	if rows := check("a namespace of the operator's", free); !strings.Contains(rows["registry-namespace"].Message, "Namespace registry is on the platform cluster already and no run made it") {
		t.Errorf("%+v", rows["registry-namespace"])
	}
	fake.drop(registryNS)
	free["namespace"] = "ok"
	lookupHost = func(context.Context, string) ([]string, error) { return []string{"203.0.113.7"}, nil }
	free["dns"] = "warn"
	if rows := check("a public address in DNS", free); !strings.Contains(rows["registry-dns"].Message, "203.0.113.7") || !strings.Contains(rows["registry-dns"].Message, "sandbox machines among them, must get the inside address") {
		t.Errorf("%+v", rows["registry-dns"])
	}
	lookupHost = func(context.Context, string) ([]string, error) { return []string{registryAddress}, nil }
	free["dns"] = "ok"
	in.Spec.Registry.TLS = &StoreTLS{Mode: StoreTLSUpload}
	pf.Certificates = map[string]*OperatorCertificate{CertRegistry: {LBCertificate: pve.LBCertificate{NotAfter: time.Now().Add(29 * day)}}}
	free["tls"] = "warn"
	check("a certificate of yours that ends in 29 days", free)
	pf.Certificates[CertRegistry].NotAfter = time.Now().Add(31 * day)
	delete(free, "tls")
	check("in 31 days", free)

	// A run took it on and did not get to the provider: the namespace is its own, the address may still be taken.
	in.Status.Registry = &RegistryStatus{Host: registryHost, Address: registryAddress, SizeGiB: 100, Storage: "local-lvm"}
	delete(free, "namespace")
	check("begun", free)

	// Built: nothing fails any more, so that a run can repair it.
	in.Status.Registry, in.Status.Providers, avail = &RegistryStatus{Host: registryHost, Address: registryAddress, SizeGiB: 100, Storage: "local-lvm", QuotaGiB: 10, PortalURL: "https://portal.example.org"}, &ProviderIDs{Registry: "r"}, 0
	built := map[string]string{"copy": "warn", "dns": "ok", "space": "ok", "ready": "ok", "tls": "ok", "volume": "ok"}
	check("a registry that runs", built)
	usedOfRegistry = registryUse(19, 0.19)
	built["volume"] = "warn"
	if rows := check("81 % full", built); rows["registry-volume"].Message != "81 % of the registry's 100 GiB are in use. With less than 10 % free no new push begins; one that runs may finish, and pulls go on. Ask the projects to delete images, or lower the default quota." {
		t.Errorf("%+v", rows["registry-volume"])
	}
	usedOfRegistry = registryUse(70, 0.15) // the bytes are there, the inodes are not
	if rows := check("85 % of the files", built); !strings.HasPrefix(rows["registry-volume"].Message, "30 % of the registry's 100 GiB are in use. It runs out of files first: 85 % of the files") {
		t.Errorf("%+v", rows["registry-volume"])
	}
	registryAnswers(t, time.Now().Add(29*day), nil)
	built["volume"], built["tls"] = "ok", "warn"
	check("a served certificate that ends in 29 days", built)
	registryAnswers(t, time.Now().Add(60*day), errRegistryPortal)
	delete(built, "volume")
	built["ready"], built["tls"] = "warn", "ok"
	if rows := check("no portal behind it", built); !strings.Contains(rows["registry-ready"].Message, "https://portal.example.org (spec.registry.portalURL)") {
		t.Errorf("%+v", rows["registry-ready"])
	}
	registryAnswers(t, time.Time{}, &tls.CertificateVerificationError{Err: errors.New("unknown authority")})
	built["tls"] = "warn"
	check("a certificate that does not verify", built)
	registryAnswers(t, time.Time{}, errors.New("no route"))
	delete(built, "tls")
	check("a registry that is away", built)
}
