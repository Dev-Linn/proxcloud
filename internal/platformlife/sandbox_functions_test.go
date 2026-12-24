package platformlife

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const (
	wakeSecretPath = seedNS + "sandbox-system/secrets/sandbox-proxy-wake"
	portalURL      = "https://portal.example.org:8443"
)

// functionsBOM is sandboxBOM, which pins a sandbox chart with functions from 0.13.0 on
// (TestFunctionsNeedTheChartThisBuildPins): every test of functions that are built runs against the real pin, and stops
// here when a BOM change takes the offer away. Call it before sandboxPlatform.
func functionsBOM(t *testing.T) Embedded {
	t.Helper()
	cur := sandboxBOM(t)
	if v := cur.Feature(FeatureSandbox).Chart.Version; !SandboxChartHasFunctions(v) {
		t.Fatalf("release %s offers no functions: its BOM pins sandbox chart %s, and they need %s or newer", cur.Release, v, FunctionsChartVersion)
	}
	return cur
}

// syncOldWithCurrentKubernetes returns an own copy of old that takes this build's Kubernetes pins, k3s, kube-vip and
// third-party charts (takeThirdParty), keeping the sandbox chart's own pin and moving it alone: a chart-move test renders old's chart
// with the same values (kubernetesVersion among them) as this build's, and the pair gate refuses a move that replaces
// machines beside a third-party chart. When old is an embedded previous BOM the copy is what Previous() and Lookup()
// answer for the rest of the test (overridePrevious).
func syncOldWithCurrentKubernetes(t *testing.T, old, cur Embedded) Embedded {
	t.Helper()
	own := Embedded{SHA256: old.SHA256, BOM: copyBOM(old.BOM)}
	own.Kubernetes, own.Seed.K3s, own.Images.KubeVip = cur.Kubernetes, cur.Seed.K3s, cur.Images.KubeVip
	takeThirdParty(own.BOM, cur.BOM)
	if prev, err := Previous(); err == nil && slices.ContainsFunc(prev, func(b Embedded) bool { return b.Release == old.Release && b.SHA256 == old.SHA256 }) {
		overridePrevious(t, old.Release, own)
	}
	return own
}

// takeThirdParty gives b every allow-listed third-party chart (thirdPartyMoves) of cur that b has, with its values: a
// pair of the two then moves none.
func takeThirdParty(b, cur *BOM) {
	for i := range b.Components {
		if c := &b.Components[i]; thirdPartyMove(c) {
			now := compBOM(cur, c.Cluster, c.Name)
			c.Chart, c.Values = now.Chart, now.Values
		}
	}
}

// bom0120 is the BOM of 0.12.0, the release a site runs before this one: it pins sandbox chart 0.1.0, the last without
// functions. It is an own copy (syncOldWithCurrentKubernetes, bom0120's reason): the 0.12.0 of the rounds below takes
// this build's Kubernetes pins, k3s, kube-vip and third-party charts, and keeps its sandbox chart's 0.1.0, which moves
// alone.
func bom0120(t *testing.T) Embedded {
	t.Helper()
	old, ok := Lookup(previousSHA256["0.12.0"])
	if !ok || old.Feature(FeatureSandbox) == nil || old.Feature(FeatureSandbox).Chart.Version != "0.1.0" {
		t.Fatal("this build does not embed the 0.12.0 BOM with sandbox chart 0.1.0")
	}
	// The pair gate: a move that replaces machines plans no third-party chart, and kube-vip moves only with a node
	// image. This build's BOM names another Kubernetes, kube-vip and third-party charts than 0.12.0, so the only plan
	// these tests can make of 0.12.0 moves none of them: 0.12.0 with this build's Kubernetes pins, k3s, kube-vip and
	// third-party charts. The sandbox chart moves alone beside that.
	return syncOldWithCurrentKubernetes(t, old, functionsBOM(t))
}

func withFunctions(sb *SandboxSpec, url string) *SandboxSpec {
	sb.Functions = &SandboxFunctions{Enabled: true, PortalURL: url}
	return sb
}

// fakeFunctions is the portal's side of functions as a run calls it: whether the provider holds a function record,
// the functions it records as running, and the provider's wake token.
type fakeFunctions struct {
	exist   bool
	running map[string]int // function id: instances with an open interval
	calls   []string       // every call, in order
	token   string         // the provider's secret.functionWakeToken
}

func (p *platform) functions() *fakeFunctions {
	f := &fakeFunctions{running: map[string]int{}}
	p.r.FunctionsExist = func(_ context.Context, id string) (bool, error) {
		f.calls = append(f.calls, "exist "+id)
		return f.exist, nil
	}
	p.r.EndFunctions = func(_ context.Context, id string) error {
		f.calls = append(f.calls, "end "+id)
		clear(f.running)
		return nil
	}
	p.r.FunctionWakeToken = func(_ context.Context, _ *Installation, id, token string) error {
		f.calls = append(f.calls, "token "+id)
		f.token = token
		return nil
	}
	return f
}

// newApply makes the next acquisition another apply of the same installation: a run of its own, from stage cluster,
// started without rotateFunctionWakeToken.
func (p *platform) newApply(id string) {
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.ID, run.RotateFunctionWake = id, false })
	for _, s := range []string{stageCluster, stageWorkloadAccess, stageWorkloadPlatform, stageRegister, stageDone} {
		p.again(s)
	}
}

// The sandbox chart has functions from 0.2.0 on. This build's BOM pins 0.2.7 (pending until its tag publishes it), and may
// move a platform there from 0.1.0, from 0.2.1 (the pin of the candidate 0.13.0-rc.1), from 0.2.2 (the pin of every
// release from 0.13.0-rc.2 to 0.14.2), from 0.2.3 (the pin of 0.14.3), from 0.2.4 (the pin of 0.15.0-rc.1), from
// 0.2.5 (the pin of 0.15.0-rc.2 to 0.15.3) and from 0.2.6 (the pin of 0.16.0-rc.1 to 0.16.1) and from nothing else: a new installation and
// one this BOM installed are taken the block. Every BOM before 0.13.0-rc.1 pins 0.1.0 or no sandbox chart: under each
// of them the save refuses the block, and under 0.12.0 it names the upgrade to this release. The kept BOM of
// 0.13.0-rc.1 pins 0.2.1, which has functions too, those of 0.13.0-rc.2, 0.13.0, 0.14.0-rc.1, 0.14.0, 0.14.1-rc.1,
// 0.14.1 and 0.14.2 pin 0.2.2, that of 0.14.3 pins 0.2.3, that of 0.15.0-rc.1 pins 0.2.4, those of 0.15.0-rc.2,
// 0.15.0, 0.15.1, 0.15.2-rc.1, 0.15.2, 0.15.3-rc.1 and 0.15.3 pin 0.2.5, those of 0.16.0-rc.1, 0.16.0 and
// 0.16.1 pin 0.2.6, and those of 0.17.0-rc.1 and 0.17.0 pin 0.2.7, this build's own: these twenty-two kept BOMs accept the
// functions block.
// Without the tick the block changes nothing of what a BOM takes.
func TestFunctionsNeedTheChartThisBuildPins(t *testing.T) {
	for v, want := range map[string]bool{"0.1.0": false, "0.1.99": false, "0.2.0": true, "0.2.1": true, "0.10.0": true, "1.0.0": true, "": false, "0.2": false, "v": false, "0.2.0-rc.1": false} {
		if SandboxChartHasFunctions(v) != want {
			t.Errorf("chart %q has functions: %v, want %v", v, !want, want)
		}
	}
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	if c := cur.Feature(FeatureSandbox); c == nil || c.Chart.Version != "0.2.7" ||
		!slices.Equal(c.UpgradeFrom, []string{"0.1.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6"}) {
		t.Fatalf("the sandbox chart this build pins: %+v", c)
	}
	in := validInstallation(t)
	in.Spec.Sandbox = withFunctions(sharedSandbox(), portalURL)
	for _, ref := range []*BOMRef{nil, {Release: cur.Release, SHA256: cur.SHA256}} {
		in.Status.BOM = ref
		if probs := in.SandboxProblems(); probs != nil {
			t.Errorf("this build's BOM (%+v) refuses spec.sandbox.functions: %v", ref, probs)
		}
	}
	takes := map[string]bool{"0.13.0-rc.1": true, "0.13.0-rc.2": true, "0.13.0": true, "0.14.0-rc.1": true, "0.14.0": true, "0.14.1-rc.1": true, "0.14.1": true, "0.14.2": true, "0.14.3": true, "0.15.0-rc.1": true, "0.15.0-rc.2": true, "0.15.0": true, "0.15.1": true, "0.15.2-rc.1": true, "0.15.2": true, "0.15.3-rc.1": true, "0.15.3": true, "0.16.0-rc.1": true, "0.16.0": true, "0.16.1": true, "0.17.0-rc.1": true, "0.17.0": true}
	for release, sha := range previousSHA256 {
		in.Status.BOM = &BOMRef{Release: release, SHA256: sha}
		if probs := in.SandboxProblems(); (len(probs) == 0) != takes[release] {
			t.Errorf("the BOM of %s takes spec.sandbox.functions = %v, want %v: %v", release, len(probs) == 0, takes[release], probs)
		}
	}
	old := refOf(bom0120(t))
	in.Status.BOM = &old
	if probs := in.SandboxProblems(); len(probs) != 1 || !strings.Contains(probs[0], "(release 0.12.0) pins sandbox chart 0.1.0, which has no functions") ||
		!strings.Contains(probs[0], "Upgrade the platform to release "+cur.Release+" first") {
		t.Fatalf("under the BOM of 0.12.0: %v", probs)
	}
	in.Spec.Sandbox.Functions.Enabled = false
	if probs := in.SandboxProblems(); probs != nil {
		t.Fatalf("functions not enabled, under the BOM of 0.12.0: %v", probs)
	}
}

// offerSeparate lets the code of functions with placement separate run in a test, as the release that offers them will.
func offerSeparate(t *testing.T) {
	SeparateFunctions = true
	t.Cleanup(func() { SeparateFunctions = false })
}

// This release offers functions with placement shared only (owner item A): the save and the Check's spec row refuse
// separate with the tick, and say what to do; separate without the tick, and shared, are not refused for it.
func TestFunctionsAreSharedOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		sb      *SandboxSpec
		refused bool
	}{
		"separate with functions": {withFunctions(separateSandbox(), "https://192.168.50.10:8443"), true},
		"separate, not enabled":   {separateSandbox(), false},
		"shared with functions":   {withFunctions(sharedSandbox(), portalURL), false},
	} {
		in := validInstallation(t)
		in.Spec.Sandbox = tc.sb
		err := in.Validate()
		if got := err != nil && strings.Contains(err.Error(), "offers functions with placement shared only") && strings.Contains(err.Error(), "Set placement shared for functions"); got != tc.refused || (!tc.refused && err != nil) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateFunctions(t *testing.T) {
	offerSeparate(t)
	ca, key, err := selfSignedWildcard("portal.example.org", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want string
		sb         *SandboxSpec
		fn         *SandboxFunctions
	}{
		{"no block", "", sharedSandbox(), nil},
		{"not enabled: the URL is not read", "", sharedSandbox(), &SandboxFunctions{PortalURL: "nonsense"}},
		{"a name", "", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://portal.example.org"}},
		{"a port and a path", "", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://portal.example.org:8443/portal/"}},
		{"with its certificate", "", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: portalURL, PortalCA: ca + ca}},
		{"no URL", "portalURL \"\" is empty", sharedSandbox(), &SandboxFunctions{Enabled: true}},
		{"no scheme", "is not an https URL", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "portal.example.org"}},
		{"plain http: the token would cross in the clear", "is not an https URL", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "http://portal.example.org"}},
		{"a query", "a login, a query or a fragment", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://portal.example.org/?a=b"}},
		{"a login", "a login, a query or a fragment", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://u:p@portal.example.org"}},
		{"port 0", "names no port", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://portal.example.org:0"}},
		{"not a certificate", "portalCA is not PEM certificates", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: portalURL, PortalCA: "nonsense"}},
		{"a key beside the certificate", "portalCA is not PEM certificates", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: portalURL, PortalCA: ca + key}},
		{"a certificate that is not read while off is still checked", "portalCA is not PEM certificates", sharedSandbox(), &SandboxFunctions{PortalCA: "nonsense"}},
		{"too large", "portalCA is not PEM certificates", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: portalURL, PortalCA: strings.Repeat(ca, 200)}},
		{"shared takes an address too", "", sharedSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://10.200.200.70"}},
		{"separate: an address", "", separateSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://192.168.50.10:8443"}},
		{"separate: a name", "its host is an IPv4 address", separateSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://portal.example.org"}},
		{"separate: IPv6", "its host is an IPv4 address", separateSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://[2001:db8::1]"}},
		{"separate: inside the sandbox range", "the portal answers at an address of its own", separateSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://10.200.200.70"}},
		{"separate: the proxy address", "the portal answers at an address of its own", separateSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://10.200.200.150"}},
		{"separate: inside the MetalLB range", "the portal answers at an address of its own", separateSandbox(), &SandboxFunctions{Enabled: true, PortalURL: "https://10.200.200.205"}},
		{"placement off: nothing is read", "", &SandboxSpec{Placement: SandboxOff}, &SandboxFunctions{Enabled: true, PortalURL: "nonsense", PortalCA: "nonsense"}},
	} {
		in := validInstallation(t)
		in.Spec.Sandbox = tc.sb
		in.Spec.Sandbox.Functions = tc.fn
		err := in.Validate()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || strings.Count(err.Error(), "spec.sandbox.functions") != 1):
			t.Errorf("%s: %v, want one problem with %q", tc.name, err, tc.want)
		}
		// A login someone put into the URL is refused, and the refusal does not repeat its password.
		if err != nil && strings.Contains(err.Error(), "u:p@") {
			t.Errorf("%s: the problem repeats the login of the URL: %v", tc.name, err)
		}
	}
}

// A PUT whose sandbox block names no functions keeps the stored ones; enabled false is the explicit off, and it is
// "functions switched off" only for functions a run built on sandboxes that stay.
func TestFunctionsKeepAndSwitchedOff(t *testing.T) {
	old := validInstallation(t)
	old.Spec.Sandbox = withFunctions(sharedSandbox(), portalURL)
	next := validInstallation(t)
	next.Spec.Sandbox = sharedSandbox()
	next.Spec.Sandbox.Count = 2
	if KeepSandbox(&old.Spec, &next.Spec); next.Spec.functions() == nil || next.Spec.Sandbox.Functions.PortalURL != portalURL || next.Spec.Sandbox.Count != 2 {
		t.Fatalf("a block without functions: %+v", next.Spec.Sandbox)
	}
	next.Spec.Sandbox.Functions = &SandboxFunctions{}
	if KeepSandbox(&old.Spec, &next.Spec); next.Spec.functions() != nil {
		t.Fatal("enabled false is explicit and stays")
	}
	off := &Spec{Sandbox: &SandboxSpec{Placement: SandboxOff}}
	if KeepSandbox(&old.Spec, off); off.Sandbox.Functions != nil {
		t.Fatal("placement off reads nothing else, and keeps nothing")
	}
	plain := validInstallation(t)
	plain.Spec.Sandbox = sharedSandbox()
	keep := validInstallation(t)
	keep.Spec.Sandbox = sharedSandbox()
	if KeepSandbox(&plain.Spec, &keep.Spec); keep.Spec.Sandbox.Functions != nil {
		t.Fatal("nothing stored, nothing kept")
	}

	old.Status.Providers = &ProviderIDs{Sandbox: "svc-sandbox"}
	if _, off := FunctionsSwitchedOff(old, next); off {
		t.Error("saved and never built: nothing is switched off")
	}
	old.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, Functions: &FunctionsStatus{PortalURL: portalURL, TokenVersion: "pr-1"}}
	if id, off := FunctionsSwitchedOff(old, next); !off || id != "svc-sandbox" {
		t.Errorf("built, then enabled false: %q %v", id, off)
	}
	if _, off := FunctionsSwitchedOff(old, old); off {
		t.Error("functions that stay")
	}
	gone := validInstallation(t)
	gone.Spec.Sandbox = &SandboxSpec{Placement: SandboxOff}
	if _, off := FunctionsSwitchedOff(old, gone); off {
		t.Error("sandboxes switched off as a whole are SandboxSwitchedOff's")
	}
	if id, off := SandboxSwitchedOff(old, gone); !off || id != "svc-sandbox" {
		t.Errorf("sandboxes off: %q %v", id, off)
	}
}

// What the renders give for functions, as files to review. The block is in the chart's values of both placements only
// with the version of a token a run wrote; before that, and without the tick, every render is the one without
// functions. The fence input names the portal only with placement separate. The provider body carries no wake token
// of either kind. `go test ./internal/platformlife -run TestFunctionsRenderGolden -update` rewrites the files.
func TestFunctionsRenderGolden(t *testing.T) {
	fixedSandboxPins(t)
	b := embedded(t)
	addSandbox(b)
	b.Feature(FeatureSandbox).Chart.Version = FunctionsChartVersion
	b.Release = "0.0.0-synthetic"
	sandboxApp := func(in RenderInput) map[string]any {
		t.Helper()
		spec := validInstallation(t).Spec
		spec.Sandbox = sharedSandbox()
		for _, a := range renderAll(t, b.For(spec), in).apps {
			if str(a, "metadata", "name") == "pc-platform-sandbox" {
				return a
			}
		}
		t.Fatal("no Application of the sandbox chart")
		return nil
	}
	without := func(app map[string]any, path ...string) map[string]any {
		var out map[string]any
		raw, _ := json.Marshal(app)
		_ = json.Unmarshal(raw, &out)
		delete(dig(out, path...).(map[string]any), "functions")
		return out
	}
	values := []string{"spec", "source", "helm", "valuesObject"}

	// Shared.
	plain := sandboxRender(sharedSandbox())
	in := sandboxRender(sharedSandbox())
	in.Sandbox.Functions = &RenderFunctions{WakeURL: "https://portal.example.org/api/v1/internal/functions", PortalCA: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"}
	if !sameJSON(sandboxApp(plain), sandboxApp(in)) {
		t.Error("shared: functions are rendered before a token's Secret is on the cluster")
	}
	in.Sandbox.Functions.TokenVersion = "pr-0123456789abcdef"
	app := sandboxApp(in)
	golden(t, "render-sandbox-shared-functions.golden.yaml", yamlDoc(t, map[string]any{"application": app, "site": SandboxSiteConfig(in)}))
	fn, _ := dig(app, append(values, "functions")...).(map[string]any)
	if len(fn) != 4 || fn["enabled"] != true || fn["wakeURL"] != in.Sandbox.Functions.WakeURL || fn["wakeTokenVersion"] != "pr-0123456789abcdef" || fn["portalCA"] != in.Sandbox.Functions.PortalCA {
		t.Errorf("the functions block: %v", fn)
	}
	if !sameJSON(without(app, values...), sandboxApp(plain)) {
		t.Error("shared: functions change more of the Application than its functions block")
	}
	if dig(app, append(values, "proxy", "wakeURL")...) != nil {
		t.Error("the sandbox wake URL (autoResume) is rendered")
	}
	if !sameJSON(SandboxSiteConfig(in), SandboxSiteConfig(plain)) {
		t.Errorf("shared: the fence input changes with functions: %v", SandboxSiteConfig(in))
	}

	// Separate.
	plain = sandboxRender(separateSandbox())
	in = sandboxRender(separateSandbox())
	in.Sandbox.Functions = &RenderFunctions{WakeURL: "https://198.51.100.10:8443/api/v1/internal/functions", PortalAddress: "198.51.100.10", PortalPort: 8443}
	base, err := SandboxApplication(b, plain)
	if err != nil {
		t.Fatal(err)
	}
	if early, _ := SandboxApplication(b, in); !sameJSON(base, early) {
		t.Error("separate: functions are rendered before a token's Secret is in pc-sandbox")
	}
	in.Sandbox.Functions.TokenVersion = "pr-0123456789abcdef"
	sapp, err := SandboxApplication(b, in)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "render-sandbox-separate-functions.golden.yaml", yamlDoc(t, map[string]any{"application": sapp, "site": SandboxSiteConfig(in)}))
	addon := append(values, "addons", "sandbox", "values")
	if fn, _ := dig(sapp, append(addon, "functions")...).(map[string]any); fn["enabled"] != true || fn["wakeTokenVersion"] != "pr-0123456789abcdef" {
		t.Errorf("separate: the add-on's functions block: %v", fn)
	}
	if !sameJSON(without(sapp, addon...), base) {
		t.Error("separate: functions change more of the Application than the add-on's functions block")
	}
	site := SandboxSiteConfig(in)
	if p, _ := site["portal"].(map[string]any); p["address"] != "198.51.100.10" || p["port"] != 8443 {
		t.Errorf("separate: the fence input's portal: %v", site["portal"])
	}
	// As the provider's sync reads it for the fence and the isolation rules: one more endpoint, with separate only.
	read := func(in RenderInput) []string {
		return (&externalservice.ExternalService{Config: map[string]any{"sandbox": SandboxSiteConfig(in)}}).PVESandboxEndpoints()
	}
	if got, want := read(in), append(read(plain), "198.51.100.10:8443"); !slices.Equal(got, want) || slices.Contains(read(plain), "198.51.100.10:8443") {
		t.Errorf("the endpoints the fence opens: %v with functions, %v without", got, read(plain))
	}
	shared := sandboxRender(sharedSandbox())
	shared.Sandbox.Functions = &RenderFunctions{WakeURL: "https://198.51.100.10/api/v1/internal/functions", TokenVersion: "pr-1", PortalAddress: "198.51.100.10", PortalPort: 443}
	if got := read(shared); !slices.Equal(got, read(sandboxRender(sharedSandbox()))) {
		t.Errorf("shared: the fence opens %v", got)
	}
	delete(site, "portal")
	if !sameJSON(site, SandboxSiteConfig(plain)) {
		t.Error("separate: functions change more of the fence input than the portal")
	}
	// The body a run registers the sandbox provider with: the kubeconfig and no wake token. The functions' token
	// goes through Runner.FunctionWakeToken alone, and the sandbox wake token is never written.
	body, err := SandboxProviderBody(in, "svc-pve", "KUBECONFIG")
	if err != nil {
		t.Fatal(err)
	}
	if secret, _ := body["secret"].(map[string]any); len(secret) != 1 || secret["kubeconfig"] != "KUBECONFIG" || dig(body, "config", "sandbox", "functions") != nil {
		t.Errorf("the provider body: secret keys %v, functions %v", keysOf(body["secret"]), dig(body, "config", "sandbox", "functions"))
	}
}

// The token is sealed at rest like every other secret of an installation, and opens again; its version is not secret.
func TestFunctionWakeTokenIsSealed(t *testing.T) {
	enc := textcrypt.New("test-key")
	s := &Store{enc: enc}
	plain := Secrets{ID: "pi-1", FunctionWake: &FunctionWake{Token: strings.Repeat("ab", 32), Version: "pr-1"}}
	sealed := s.seal(plain, enc.Encrypt)
	raw, _ := json.Marshal(sealed)
	if strings.Contains(string(raw), plain.FunctionWake.Token) || sealed.FunctionWake.Version != "pr-1" || plain.FunctionWake.Token != strings.Repeat("ab", 32) {
		t.Fatalf("stored: %s", raw)
	}
	if open := s.seal(sealed, enc.Decrypt); *open.FunctionWake != *plain.FunctionWake {
		t.Fatalf("opened: %+v", open.FunctionWake)
	}
	if none := s.seal(Secrets{ID: "pi-1"}, enc.Encrypt); none.FunctionWake != nil {
		t.Fatal("a token appeared")
	}
	// And no message of a run may carry it: an error of a cluster that quotes the Secret it refused is redacted.
	x := &acq{sec: &plain}
	if got := x.redact("secrets \"sandbox-proxy-wake\" is invalid: " + plain.FunctionWake.Token); strings.Contains(got, plain.FunctionWake.Token) || !strings.Contains(got, "[redacted]") {
		t.Fatalf("a message carries the token: %s", got)
	}
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// proxyTemplateHash renders this tree's sandbox chart with the values of an Application of it and returns the sha256 of
// sandbox-proxy's pod template: what ArgoCD replaces the proxy's replicas on when it changes.
func proxyTemplateHash(t *testing.T, values any) string {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "values.json")
	if err := os.WriteFile(f, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", "sandbox", "../../deploy/charts/proxcloud-sandbox", "-n", sandboxNamespace, "-f", f).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	for _, o := range yamlObjects(t, out) {
		if o["kind"] == "Deployment" && str(o, "metadata", "name") == "sandbox-proxy" {
			tpl, _ := json.Marshal(dig(o, "spec", "template"))
			sum := sha256.Sum256(tpl)
			return hex.EncodeToString(sum[:])
		}
	}
	t.Fatal("the chart renders no Deployment sandbox-proxy")
	return ""
}

// An apply with functions, placement shared: the token is 32 random bytes, sealed in the installation's secrets,
// written as its own key of Secret sandbox-proxy-wake on the platform cluster, in the chart's values only as the
// version, and given to the provider in stage register. It is in no Application, no message and no record. A look
// again in the same run keeps token and version, and so do the next applies: the Application and sandbox-proxy's pod
// template stay byte-equal, so the proxy is not replaced (spike S1-a: every replacement cuts open streams). Only an
// apply started with rotateFunctionWakeToken replaces both, and its Retry keeps what it minted; the version changes
// when and only when the token does. Functions are switched off only when the provider holds no function.
func TestApplyBuildsTheFunctionSide(t *testing.T) {
	functionsBOM(t)
	p := sandboxPlatform(t, RunApply, withFunctions(sharedSandbox(), portalURL))
	fns := p.functions()
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s: %+v\n%+v\n%s", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform), p.logs)
	}
	built := func() (token, version string) {
		t.Helper()
		_, in, sec := p.state.snapshot()
		wake, st := sec.FunctionWake, in.Status.Sandbox
		if wake == nil || !hex64.MatchString(wake.Token) || wake.Version == "" || strings.Contains(wake.Token, wake.Version) {
			t.Fatalf("the sealed token: %+v", wake)
		}
		secret := p.wl.obj(wakeSecretPath)
		if data, _ := secret["data"].(map[string]any); secret == nil || secret["type"] != "Opaque" || len(data) != 1 || data["PROXCLOUD_FUNCTION_WAKE_TOKEN"] != b64(wake.Token) {
			t.Fatalf("Secret sandbox-proxy-wake holds the functions' token under its own key and nothing else: %v", keysOf(secret["data"]))
		}
		app := p.seed.obj(sandboxApp)
		fn, _ := dig(app, "spec", "source", "helm", "valuesObject", "functions").(map[string]any)
		if len(fn) != 4 || fn["enabled"] != true || fn["wakeURL"] != portalURL+"/api/v1/internal/functions" || fn["portalCA"] != "" || fn["wakeTokenVersion"] != wake.Version {
			t.Fatalf("the chart's functions block: %v (version %s)", fn, wake.Version)
		}
		if st.Functions == nil || *st.Functions != (FunctionsStatus{PortalURL: portalURL, TokenVersion: wake.Version}) {
			t.Fatalf("status %+v", st.Functions)
		}
		if fns.token != wake.Token {
			t.Fatal("the provider does not hold the token of the Secret")
		}
		// In no object of the seed (the Applications), no message, no record, no log.
		p.seed.mu.Lock()
		objs, _ := json.Marshal(p.seed.objs)
		p.seed.mu.Unlock()
		if strings.Contains(string(objs), wake.Token) {
			t.Fatal("the token is in an object of the seed")
		}
		p.leaks(t, wake.Token)
		return wake.Token, wake.Version
	}
	token, version := built()
	// The provider got it after the chart's wave, in stage register, and the registration body carries no token:
	// secret.proxyWakeToken stays unset, which is what keeps autoResume refused.
	if !slices.Equal(fns.calls, []string{"token svc-sandbox"}) {
		t.Errorf("calls %v", fns.calls)
	}
	for _, body := range p.registers {
		if raw, _ := json.Marshal(body); strings.Contains(string(raw), "WakeToken") || strings.Contains(string(raw), token) {
			t.Errorf("a registration body carries a wake token: %v", keysOf(body["secret"]))
		}
	}
	// With placement shared no sandbox machine may reach the portal: the fence input names none.
	for _, s := range p.sites {
		if s.Config["portal"] != nil {
			t.Fatalf("shared: the fence input names the portal: %v", s.Config["portal"])
		}
	}

	// The same run again (a Retry of a stage, a second look): nothing is minted.
	for _, id := range []string{stageCluster, stageWorkloadPlatform, stageRegister} {
		p.again(id)
	}
	if end := p.until(30); end != "complete" {
		t.Fatalf("the same run again: %s", end)
	}
	if tok, ver := built(); tok != token || ver != version {
		t.Fatal("a second look of the same run changed the token or its version")
	}
	// Two applies in a row that change nothing: the same token and version, the same Application, and the same pod
	// template of sandbox-proxy, so nothing replaces its replicas.
	values := func() any { return dig(p.seed.obj(sandboxApp), "spec", "source", "helm", "valuesObject") }
	spec, hash := p.seed.obj(sandboxApp)["spec"], proxyTemplateHash(t, values())
	for _, id := range []string{"pr-2", "pr-3"} {
		p.newApply(id)
		if end := p.until(30); end != "complete" {
			t.Fatalf("apply %s: %s: %+v", id, end, p.stage(stageWorkloadPlatform))
		}
		if tok, ver := built(); tok != token || ver != version {
			t.Fatalf("apply %s replaced the token (version %s then %s)", id, version, ver)
		}
		if !sameJSON(p.seed.obj(sandboxApp)["spec"], spec) || proxyTemplateHash(t, values()) != hash {
			t.Fatalf("apply %s changed the sandbox chart's Application or sandbox-proxy's pod template", id)
		}
	}
	// An apply started with rotateFunctionWakeToken: a new token and a new version, the proxy's pod template changes
	// with it, and the provider follows in stage register.
	p.newApply("pr-rotate")
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.RotateFunctionWake = true })
	if end := p.until(30); end != "complete" {
		t.Fatalf("the rotation: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	token2, version2 := built()
	if token2 == token || version2 != "pr-rotate" || proxyTemplateHash(t, values()) == hash {
		t.Fatalf("the rotation: token changed %v, version %s then %s", token2 != token, version, version2)
	}
	// The next apply, a Retry of it or any other, keeps what the rotation minted.
	p.newApply("pr-after")
	if end := p.until(30); end != "complete" {
		t.Fatalf("after the rotation: %s", end)
	}
	if tok, ver := built(); tok != token2 || ver != version2 {
		t.Fatal("the apply after a rotation replaced the token again")
	}
	// Another portalCA: the token stays, the run records the new one (what the plan compares), and the proxy's pod
	// template changes through the chart's checksum annotation; the CA taken back out returns to the template before.
	caPEM, _, err := selfSignedWildcard("portal.example.org", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hash2 := proxyTemplateHash(t, values())
	for _, step := range []struct{ id, ca string }{{"pr-ca", caPEM}, {"pr-ca-out", ""}} {
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox.Functions.PortalCA = step.ca })
		p.newApply(step.id)
		if end := p.until(30); end != "complete" {
			t.Fatalf("apply %s: %s", step.id, end)
		}
		_, in, sec := p.state.snapshot()
		if f := in.Status.Sandbox.Functions; f == nil || f.PortalCA != portalCASum(step.ca) || f.TokenVersion != version2 || sec.FunctionWake.Token != token2 {
			t.Fatalf("apply %s: status %+v", step.id, f)
		}
		if changed := proxyTemplateHash(t, values()) != hash2; changed != (step.ca != "") {
			t.Fatalf("apply %s: the proxy's pod template changed %v", step.id, changed)
		}
	}

	// Off while the sandbox provider's functions block is on: refused in stage cluster before the records are asked,
	// since a project may create a function until the objects are gone (review of #512, owner item 3).
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Sandbox.Functions.Enabled = false })
	pveES := p.r.Provider
	p.r.Provider = func(ctx context.Context, id string) (*externalservice.ExternalService, error) {
		if id == "svc-sandbox" {
			return &externalservice.ExternalService{ID: id, Type: externalservice.TypeCloud, Status: "DISABLED",
				Config: map[string]any{"provider": "sandbox", "sandbox": map[string]any{"functions": map[string]any{"enabled": true}}}}, nil
		}
		return pveES(ctx, id)
	}
	fns.calls = nil
	p.newApply("pr-block")
	if end := p.until(30); end != "fail:"+CodeSandboxRefused || !strings.Contains(p.stage(stageCluster).Message, "functions block of the sandbox provider is on") || len(fns.calls) != 0 {
		t.Fatalf("off with the provider's block on: %s %+v, calls %v", end, p.stage(stageCluster), fns.calls)
	}
	if tok, _ := built(); tok != token2 {
		t.Fatal("a refused off changed the token")
	}
	p.r.Provider = pveES
	// Off while the provider holds a function: refused in stage cluster, and nothing is taken away.
	fns.exist, fns.running["fn-0123456789abcdef"] = true, 1
	p.newApply("pr-3")
	if end := p.until(30); end != "fail:"+CodeSandboxRefused || !strings.Contains(p.stage(stageCluster).Message, "still holds functions") {
		t.Fatalf("off with a function: %s %+v", end, p.stage(stageCluster))
	}
	if tok, _ := built(); tok != token2 || len(fns.running) != 1 {
		t.Fatal("a refused off changed something")
	}
	// A build that cannot read the records does not switch functions off either.
	p.r.FunctionsExist = nil
	p.newApply("pr-4")
	if end := p.until(30); end != "fail:"+CodeSandboxRefused || p.wl.obj(wakeSecretPath) == nil {
		t.Fatalf("off without a read of the records: %s", end)
	}
	// No function left: the intervals are ended (none is open), the chart loses the block, and the token goes from
	// the provider, the cluster, the secrets and the record.
	fns = p.functions()
	p.newApply("pr-5")
	if end := p.until(30); end != "complete" {
		t.Fatalf("off: %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
	}
	_, in, sec := p.state.snapshot()
	if sec.FunctionWake != nil || in.Status.Sandbox == nil || in.Status.Sandbox.Functions != nil || p.wl.obj(wakeSecretPath) != nil || fns.token != "" ||
		dig(p.seed.obj(sandboxApp), "spec", "source", "helm", "valuesObject", "functions") != nil {
		t.Fatalf("off: sealed %v, status %+v, Secret %v, provider token set %v", sec.FunctionWake != nil, in.Status.Sandbox, p.wl.obj(wakeSecretPath) != nil, fns.token != "")
	}
	if !slices.Equal(fns.calls, []string{"exist svc-sandbox", "end svc-sandbox", "token svc-sandbox"}) {
		t.Errorf("off: calls %v", fns.calls)
	}
	// And with nothing built, an apply asks nothing about functions.
	fns = p.functions()
	p.newApply("pr-6")
	if end := p.until(30); end != "complete" || len(fns.calls) != 0 {
		t.Fatalf("without functions: %s, calls %v", end, fns.calls)
	}
}

// A record that asks for functions under a BOM whose sandbox chart has none, here the one 0.12.0 installed (the save
// refuses it, so only a record written past the save can): the run stops in stage cluster before it writes anything.
func TestFunctionsRunRefusedUnderAChartWithoutThem(t *testing.T) {
	from := refOf(bom0120(t))
	p := sandboxPlatform(t, RunApply, withFunctions(sharedSandbox(), portalURL))
	p.mutate(func(run *Run, in *Installation, _ *Secrets) { run.BOM, in.Status.BOM = from, &from })
	fns := p.functions()
	p.upTo(stageCluster)
	if end := p.until(5); end != "fail:"+CodeSandboxRefused || len(p.pve.writes) != 0 || len(fns.calls) != 0 || len(p.sites) != 0 {
		t.Fatalf("end %s, Proxmox writes %v, calls %v", end, p.pve.writes, fns.calls)
	}
	if s := p.stage(stageCluster); !strings.Contains(s.Message, "which has no functions") {
		t.Errorf("stage %+v", s)
	}
	_, _, sec := p.state.snapshot()
	if sec.FunctionWake != nil || p.wl.obj(wakeSecretPath) != nil {
		t.Error("a token was minted")
	}
}

// A record that asks for functions with placement separate (the save refuses it in this release): the run stops in
// stage cluster before it writes anything, and says that functions are offered with shared only.
func TestSeparateFunctionsRunRefused(t *testing.T) {
	functionsBOM(t)
	sb := withFunctions(separateSandbox(), "https://192.168.50.10:8443")
	sb.System.Nodes = []string{"pve1"}
	p := sandboxPlatform(t, RunApply, sb)
	fns := p.functions()
	p.upTo(stageCluster)
	if end := p.until(5); end != "fail:"+CodeSandboxRefused || len(p.pve.writes) != 0 || len(fns.calls) != 0 || len(p.sites) != 0 {
		t.Fatalf("end %s, Proxmox writes %v, calls %v", end, p.pve.writes, fns.calls)
	}
	if s := p.stage(stageCluster); !strings.Contains(s.Message, "offers functions with placement shared only") {
		t.Errorf("stage %+v", s)
	}
}

// Placement separate, as the release that offers it will build it: the token's Secret is written inside pc-sandbox,
// the cluster's Application carries the functions block (in addons.sandbox.values) only after it, and the fence input
// names the portal's address and port.
func TestApplyBuildsTheFunctionSideOfTheSeparateCluster(t *testing.T) {
	functionsBOM(t)
	offerSeparate(t)
	sb := withFunctions(separateSandbox(), "https://192.168.50.10:8443")
	sb.System.Nodes = []string{"pve1"}
	p := sandboxPlatform(t, RunApply, sb)
	fns := p.functions()
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	for _, name := range []string{"pc-sandbox-sandbox-pve1-x", "pc-sandbox-sandbox-system-pve1-x"} {
		m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
		m["status"] = map[string]any{"phase": "Running"}
		p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/"+name, m)
	}
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s: %+v\n%+v\n%s", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform), p.logs)
	}
	_, in, sec := p.state.snapshot()
	wake := sec.FunctionWake
	if wake == nil || !hex64.MatchString(wake.Token) {
		t.Fatalf("the sealed token: %+v", wake)
	}
	if data, _ := p.sbx.obj(wakeSecretPath)["data"].(map[string]any); len(data) != 1 || data["PROXCLOUD_FUNCTION_WAKE_TOKEN"] != b64(wake.Token) || p.wl.obj(wakeSecretPath) != nil {
		t.Fatal("the Secret is inside pc-sandbox, and not on the platform cluster")
	}
	app := p.seed.obj(appsPath + SandboxClusterName)
	fn, _ := dig(app, "spec", "source", "helm", "valuesObject", "addons", "sandbox", "values", "functions").(map[string]any)
	if fn["enabled"] != true || fn["wakeURL"] != "https://192.168.50.10:8443/api/v1/internal/functions" || fn["wakeTokenVersion"] != wake.Version || in.Status.Sandbox.Functions == nil {
		t.Fatalf("the add-on's functions block: %v, status %+v", fn, in.Status.Sandbox.Functions)
	}
	// Applied once without the block, before pc-sandbox answered, and again with it once the Secret was there.
	if n := len(p.seed.callsOfApply(SandboxClusterName)); n < 2 {
		t.Errorf("the cluster's Application was applied %d times", n)
	}
	if len(p.sites) == 0 {
		t.Fatal("no fence input was written")
	}
	for _, s := range p.sites {
		if portal, _ := s.Config["portal"].(map[string]any); portal["address"] != "192.168.50.10" || portal["port"] != 8443 {
			t.Fatalf("the fence input's portal: %v", s.Config["portal"])
		}
	}
	if fns.token != wake.Token {
		t.Error("the provider does not hold the token")
	}
	raw, _ := json.Marshal(app)
	if strings.Contains(string(raw), wake.Token) {
		t.Fatal("the Application carries the token")
	}
	p.leaks(t, wake.Token)
}

// Sandboxes switched off on a platform whose separate cluster runs functions, which is also how that cluster is
// rebuilt for another Kubernetes version: before the cluster's Application is deleted the run ends every running
// interval in the portal's records, so none is left open while the cluster is gone, and it stops when it cannot.
// The provider's token goes with the sandbox access.
func TestSandboxOffEndsTheFunctionsFirst(t *testing.T) {
	p := sandboxPlatform(t, RunApply, &SandboxSpec{Placement: SandboxOff})
	fns := p.functions()
	fns.exist, fns.running, fns.token = true, map[string]int{"fn-0123456789abcdef": 2, "fn-fedcba9876543210": 1}, "token-of-the-old-cluster"
	p.r.FunctionsExist, p.r.EndFunctions = nil, nil
	now := time.Now().UTC()
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate, NodeRange: "10.200.200.64/28", ProxyAddress: "10.200.200.150", Count: 1, BuiltAt: &now,
			Functions: &FunctionsStatus{PortalURL: "https://192.168.50.10", TokenVersion: "pr-0"}}
		in.Status.Providers = &ProviderIDs{Kubernetes: "svc-kamaji", Database: "svc-dbaas", Sandbox: "svc-sandbox"}
		sec.Sandbox = &TokenCredential{TokenID: "capmox@pve!pc-sandbox", Secret: "minted-0123456789"}
		sec.FunctionWake = &FunctionWake{Token: "token-of-the-old-cluster", Version: "pr-0"}
	})
	p.pve.pools, p.pve.tokens = []string{pve.SandboxPool}, []string{"capmox@pve!pc-sandbox"}
	app := meta(SandboxClusterName, nil)
	app["metadata"].(map[string]any)["finalizers"] = []any{resourcesFinalizer}
	p.seed.put(appsPath+SandboxClusterName, app)
	p.upTo(stageCluster)
	// No way to end the intervals: nothing is deleted.
	if end := p.until(5); end != "fail:"+CodeSandboxRefused || p.seed.obj(appsPath+SandboxClusterName) == nil || len(fns.running) != 2 {
		t.Fatalf("without EndFunctions: %s %+v", end, p.stage(stageCluster))
	}
	fns = p.functions()
	fns.running, fns.token = map[string]int{"fn-0123456789abcdef": 2, "fn-fedcba9876543210": 1}, "token-of-the-old-cluster"
	// The intervals are ended while the cluster's Application is still there, untouched.
	end, before := p.r.EndFunctions, []bool(nil)
	p.r.EndFunctions = func(ctx context.Context, id string) error {
		before = append(before, p.seed.obj(appsPath+SandboxClusterName) != nil && p.seed.deletes() == 0)
		return end(ctx, id)
	}
	p.again(stageCluster)
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s: %+v\n%s", end, p.stage(stageCluster), p.logs)
	}
	if len(before) == 0 || !before[0] || len(fns.running) != 0 || p.seed.obj(appsPath+SandboxClusterName) != nil {
		t.Fatalf("the intervals were ended before the cluster's Application was deleted: %v; running intervals left %d", before, len(fns.running))
	}
	_, in, sec := p.state.snapshot()
	if in.Status.Sandbox != nil || sec.FunctionWake != nil || fns.token != "" {
		t.Fatalf("status %+v, sealed token left %v, provider token left %v", in.Status.Sandbox, sec.FunctionWake != nil, fns.token != "")
	}
	// The function records are not asked about: off as a whole keeps them, for the sandboxes built again.
	if slices.Contains(fns.calls, "exist svc-sandbox") || fns.calls[0] != "end svc-sandbox" {
		t.Errorf("calls %v", fns.calls)
	}
	p.leaks(t, "token-of-the-old-cluster")
}

// Remove on a platform with functions: once its providers are disabled, and before anything of a cluster is deleted,
// every running interval is ended in the records. The token goes from the provider with the sandbox access.
func TestRemoveEndsTheFunctionsFirst(t *testing.T) {
	sandboxBOM(t)
	p := removal(t)
	fns := p.functions()
	fns.running, fns.token = map[string]int{"fn-0123456789abcdef": 1}, "token-of-the-removed-platform"
	p.mutate(func(_ *Run, in *Installation, sec *Secrets) {
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, Count: 1, Functions: &FunctionsStatus{PortalURL: portalURL, TokenVersion: "pr-0"}}
		in.Status.Providers.Sandbox = "svc-sandbox"
		sec.FunctionWake = &FunctionWake{Token: "token-of-the-removed-platform", Version: "pr-0"}
	})
	p.pve.pools = []string{pve.SandboxPool}
	end, before := p.r.EndFunctions, []bool(nil)
	p.r.EndFunctions = func(ctx context.Context, id string) error {
		before = append(before, p.disabled > 0 && p.seed.deletes() == 0)
		return end(ctx, id)
	}
	if end := p.once(); end != "defer:waiting_remove_cluster" {
		t.Fatalf("end %s: %+v", end, p.stage(StageRemoveCluster))
	}
	if len(before) == 0 || !before[0] || len(fns.running) != 0 || p.seed.deletes() == 0 {
		t.Fatalf("the intervals were ended after the providers were disabled and before any delete on the seed: %v; left %d; deletes %d", before, len(fns.running), p.seed.deletes())
	}
	p.seed.mu.Lock()
	for k := range p.seed.objs {
		if strings.HasPrefix(k, capiNS+"machines/") {
			delete(p.seed.objs, k)
		}
	}
	p.seed.mu.Unlock()
	if end := p.until(8); end != "complete" {
		t.Fatalf("end %s: %+v\n%s", end, p.stage(StageRemoveCluster), p.logs)
	}
	_, in, sec := p.state.snapshot()
	if in.Status.Sandbox != nil || sec.FunctionWake != nil || fns.token != "" {
		t.Fatalf("status %+v, sealed token left %v, provider token left %v", in.Status.Sandbox, sec.FunctionWake != nil, fns.token != "")
	}
	p.leaks(t, "token-of-the-removed-platform")
}

// The plan rows of functions on an installed platform: on (what is rendered, the token, where the proxy calls, and
// with separate the one address the fence opens), no row for functions that stay as they are (the token is kept and
// sandbox-proxy is not replaced), another portal URL, off, and what the row that deletes the sandboxes says of the
// functions on them.
func TestFunctionsPlanRows(t *testing.T) {
	b := functionsBOM(t)
	in := validInstallation(t)
	in.Status.BOM = &BOMRef{Release: b.Release, SHA256: b.SHA256}
	in.Status.Clusters = []ClusterStatus{{Name: ClusterName}}
	rows := func() map[string]PlanChange {
		t.Helper()
		p, err := PlanFor(in, "")
		if err != nil || len(p.Blocking) != 0 {
			t.Fatalf("plan: %+v %v", p.Blocking, err)
		}
		out := map[string]PlanChange{}
		for _, c := range p.Changes {
			out[c.Name] = c
		}
		return out
	}
	now := in.CreatedAt
	shared := &SandboxStatus{Placement: SandboxShared, NodeRange: "10.200.200.64/28", ProxyAddress: "10.200.200.210", Count: 1, Nodes: []string{"pve1"}, BuiltAt: &now}
	// Sandboxes built, no functions asked: nothing.
	in.Spec.Sandbox, in.Status.Sandbox = sharedSandbox(), shared
	if r := rows(); len(r) != 0 {
		t.Fatalf("no functions: %+v", r)
	}
	in.Spec.Sandbox.Functions = &SandboxFunctions{PortalURL: portalURL}
	if r := rows(); len(r) != 0 {
		t.Fatalf("functions not enabled: %+v", r)
	}
	// On, with sandboxes that stand.
	in.Spec.Sandbox = withFunctions(sharedSandbox(), portalURL)
	r := rows()
	c := r["sandbox-functions"]
	if len(r) != 1 || c.Class != ClassChart || c.Stage != stageWorkloadPlatform || c.From != "" || c.To != "on ("+portalURL+")" {
		t.Fatalf("on: %+v", r)
	}
	for _, want := range []string{"sandbox-system/sandbox-proxy-wake", "32 random bytes", "it is in no Application", portalURL + "/api/v1/internal/functions", "is cut once",
		"reads the Secrets", "A machine rotation does not wait for function instances", "<name>-<6 hex>.sbx.example.org", "Later applies keep the token and leave sandbox-proxy as it is",
		"rotateFunctionWakeToken"} {
		if !strings.Contains(c.Impact, want) {
			t.Errorf("on, shared: the row lacks %q: %s", want, c.Impact)
		}
	}
	if strings.Contains(c.Impact, "fence") {
		t.Errorf("shared opens nothing in the fence: %s", c.Impact)
	}
	// On, in the same apply that builds the sandboxes: the sandbox rows and the functions row.
	in.Status.Sandbox = nil
	if r := rows(); len(r) != 4 || r["sandbox-functions"].To == "" || r["sandbox"].Class != ClassMachines {
		t.Fatalf("sandboxes and functions in one apply: %+v", r)
	}
	// Separate: the fence opens the portal's address and port; a rotation waits; a rebuild stops functions.
	in.Spec.Sandbox = withFunctions(separateSandbox(), "https://192.168.50.10:8443")
	in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate, NodeRange: "10.200.200.64/28", ProxyAddress: "10.200.200.150", Count: 1, Nodes: []string{"pve1"},
		SystemCount: 1, SystemNodes: []string{"pve2"}, BuiltAt: &now}
	c = rows()["sandbox-functions"]
	for _, want := range []string{"the fence of the sandbox machines opens 192.168.50.10 port 8443 and nothing else new", "holds a machine rotation back", "A rebuild of pc-sandbox", "The sandbox chart on pc-sandbox"} {
		if !strings.Contains(c.Impact, want) {
			t.Errorf("on, separate: the row lacks %q: %s", want, c.Impact)
		}
	}
	// Built and kept as it is: no row. The apply keeps the token and renders the chart as before.
	in.Status.Sandbox.Functions = &FunctionsStatus{PortalURL: "https://192.168.50.10:8443", TokenVersion: "pr-1"}
	if c, ok := rows()["sandbox-functions"]; ok {
		t.Errorf("built, nothing changed: %+v", c)
	}
	// Another portalCA: the chart's checksum annotation replaces the proxy's replicas, so the plan says so; the same
	// one again has no row.
	in.Spec.Sandbox.Functions.PortalCA = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	if c = rows()["sandbox-functions"]; c.From != "on (portalCA none)" || !strings.HasPrefix(c.To, "on (portalCA ") || c.To == c.From ||
		!strings.Contains(c.Impact, "by the new spec.sandbox.functions.portalCA from then on, with the same wake token") || !strings.Contains(c.Impact, "is cut once") {
		t.Errorf("another portalCA: %+v", c)
	}
	in.Status.Sandbox.Functions.PortalCA = portalCASum(in.Spec.Sandbox.Functions.PortalCA)
	if c, ok := rows()["sandbox-functions"]; ok {
		t.Errorf("built with this portalCA, nothing changed: %+v", c)
	}
	// Another URL: the proxy calls there with the same token.
	in.Spec.Sandbox.Functions.PortalURL = "https://192.168.50.11"
	if c = rows()["sandbox-functions"]; c.From != "on (https://192.168.50.10:8443)" || c.To != "on (https://192.168.50.11)" ||
		!strings.Contains(c.Impact, "calls the portal at https://192.168.50.11/api/v1/internal/functions from then on, with the same wake token") ||
		!strings.Contains(c.Impact, "opens 192.168.50.11 port 443") || !strings.Contains(c.Impact, "is cut once") {
		t.Errorf("another URL: %+v", c)
	}
	// Off, sandboxes stay.
	in.Spec.Sandbox.Functions.Enabled = false
	if c = rows()["sandbox-functions"]; c.From != "on" || c.To != "off" || !strings.Contains(c.Impact, "Refused while the sandbox provider holds a function") {
		t.Errorf("off: %+v", c)
	}
	// Sandboxes off: the row that deletes the cluster says what happens to the functions on it, and only then.
	in.Spec.Sandbox = &SandboxSpec{Placement: SandboxOff}
	r = rows()
	if c = r["sandbox"]; !strings.Contains(c.Impact, "ends every running interval of every function") || !strings.Contains(c.Impact, "The function records stay") || r["sandbox-functions"].Name != "" {
		t.Errorf("sandboxes off with functions: %+v", r)
	}
	in.Status.Sandbox.Functions = nil
	if c = rows()["sandbox"]; strings.Contains(c.Impact, "unction") {
		t.Errorf("sandboxes off without functions names them: %s", c.Impact)
	}
}

// The upgrade a site makes to this release, on the real pairs: from the BOM of 0.12.0, from that of the candidate
// 0.13.0-rc.1, from that of 0.14.2, from that of 0.14.3, from that of 0.15.3 and from that of 0.16.1 to this build's. Every
// pair differs in the release line, in the tenant chart (to 0.2.0, record only) and in the sandbox chart, 0.1.0, 0.2.1,
// 0.2.2, 0.2.3, 0.2.5 or 0.2.6 to 0.2.7; the pairs of 0.12.0 and 0.13.0-rc.1 also in the platform chart (0.1.3 to 0.1.4: three rows
// of class chart in every plan). What the move does with the sandbox chart differs by installation, and the three plans
// of each pair are files to review (testdata/upgrade/<release>-to-<target>-sandbox-*; the file names keep the target
// each pair was first written for: 0.13.0 for the first two, 0.14.3 for that of 0.14.2, 0.15.0 for that of 0.14.3,
// 0.16.0 for that of 0.15.3, 0.17.0 for that of 0.16.1):
//
//   - none: no sandboxes. The release row, the tenant chart's and, where the pair has them, the platform chart's
//     rows: nothing of the sandbox chart runs there, so it has no row.
//   - shared: the Application pc-platform-sandbox moves. Every pair from 0.1.0 to 0.2.4 changes node-setup's init image
//     (the Go 1.27.5 runtime, which kills a timed-out exec, TestSandboxChartMoveFrom022To024ChangesOnlyTheImages), so
//     node-setup is replaced one node at a time, and sandbox-proxy's image, so the proxy's
//     replicas are replaced once, one at a time; from 0.1.0 the proxy also gets its drain
//     (TestSandboxChartMoveReplacesOnlyTheProxy; from 0.2.1 its image alone,
//     TestSandboxChartMoveFromTheCandidateChangesOnlyTheProxyImage). From every source but 0.2.3 the move adds the Role
//     and RoleBinding of the prepull read (RBAC alone). From 0.2.5 the move changes the CiliumNetworkPolicy
//     sandbox-warming-deny-all, which Cilium updates in place, and sandbox-proxy's image; from 0.2.6 that image alone
//     (TestSandboxChartMoveFrom025And026ReplacesOnlyTheProxy).
//   - separate: the add-on's version in the Application of pc-sandbox, upgraded in place inside that cluster.
//
// None of them has a machines row or a roll row, so the separate cluster does not refuse the move, and none has a row
// of functions: the move builds nothing of them. With placement separate the tick stays refused, before the move and
// after it; with shared it is refused under 0.12.0 (chart 0.1.0 has no functions) and taken under the others.
// `go test ./internal/platformlife -run TestSandboxChartMovePlansByPlacement -update` rewrites the files.
func TestSandboxChartMovePlansByPlacement(t *testing.T) {
	target := functionsBOM(t) // the pair: an old takes the target's Kubernetes pins (syncOldWithCurrentKubernetes)
	rc1, ok := Lookup(previousSHA256["0.13.0-rc.1"])
	if !ok || rc1.Feature(FeatureSandbox) == nil || rc1.Feature(FeatureSandbox).Chart.Version != "0.2.1" {
		t.Fatal("this build does not embed the 0.13.0-rc.1 BOM with sandbox chart 0.2.1")
	}
	rc1 = syncOldWithCurrentKubernetes(t, rc1, target)
	last, ok := Lookup(previousSHA256["0.14.2"])
	if !ok || last.Feature(FeatureSandbox) == nil || last.Feature(FeatureSandbox).Chart.Version != "0.2.2" {
		t.Fatal("this build does not embed the 0.14.2 BOM with sandbox chart 0.2.2")
	}
	last = syncOldWithCurrentKubernetes(t, last, target)
	for _, old := range []Embedded{bom0120(t), rc1} {
		t.Run(old.Release, func(t *testing.T) { sandboxChartMovePlans(t, old, "0.13.0") })
	}
	t.Run(last.Release, func(t *testing.T) { sandboxChartMovePlans(t, last, "0.14.3") })
	v0143, ok := Lookup(previousSHA256["0.14.3"])
	if !ok || v0143.Feature(FeatureSandbox) == nil || v0143.Feature(FeatureSandbox).Chart.Version != "0.2.3" {
		t.Fatal("this build does not embed the 0.14.3 BOM with sandbox chart 0.2.3")
	}
	v0143 = syncOldWithCurrentKubernetes(t, v0143, target)
	t.Run(v0143.Release, func(t *testing.T) { sandboxChartMovePlans(t, v0143, "0.15.0") })
	v0153, ok := Lookup(previousSHA256["0.15.3"])
	if !ok || v0153.Feature(FeatureSandbox) == nil || v0153.Feature(FeatureSandbox).Chart.Version != "0.2.5" {
		t.Fatal("this build does not embed the 0.15.3 BOM with sandbox chart 0.2.5")
	}
	v0153 = syncOldWithCurrentKubernetes(t, v0153, target)
	t.Run(v0153.Release, func(t *testing.T) { sandboxChartMovePlans(t, v0153, "0.16.0") })
	v0161, ok := Lookup(previousSHA256["0.16.1"])
	if !ok || v0161.Feature(FeatureSandbox) == nil || v0161.Feature(FeatureSandbox).Chart.Version != "0.2.6" {
		t.Fatal("this build does not embed the 0.16.1 BOM with sandbox chart 0.2.6")
	}
	v0161 = syncOldWithCurrentKubernetes(t, v0161, target)
	t.Run(v0161.Release, func(t *testing.T) { sandboxChartMovePlans(t, v0161, "0.17.0") })
}

// sandboxChartMovePlans plans the move from old to this build's pins under the release name target, with and without
// sandboxes built.
func sandboxChartMovePlans(t *testing.T, old Embedded, target string) {
	cur := functionsBOM(t)
	cur.Release = target // the "-dev" BOM is no target of an upgrade; the pins are the ones under test
	from, to := refOf(old), cur.Feature(FeatureSandbox).Chart.Version
	was := old.Feature(FeatureSandbox).Chart.Version
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	shared := &SandboxStatus{Placement: SandboxShared, NodeRange: "10.200.200.64/28", ProxyAddress: "10.200.200.210", Count: 1, Nodes: []string{"pve1"}, BuiltAt: &now}
	separate := &SandboxStatus{Placement: SandboxSeparate, NodeRange: "10.200.200.64/28", ProxyAddress: "10.200.200.150", Count: 1, Nodes: []string{"pve1"},
		SystemCount: 1, SystemNodes: []string{"pve2"}, BuiltAt: &now}
	// row plans the move for an installation of 0.12.0 and answers the sandbox chart's row (nil when there is none) and
	// the rows of the move. With a name the installation's settings are as built: the plan is that file, and the
	// apply has no row of its own.
	row := func(name string, edit func(*Installation)) (*PlanChange, []string) {
		t.Helper()
		in := validInstallation(t)
		in.Status.BOM = &from
		in.Status.Clusters = []ClusterStatus{{Name: ClusterName}}
		edit(in)
		p, err := PlanFor(in, "")
		up := p.Upgrade
		if err != nil || up == nil || !up.Allowed || len(up.Blocking) != 0 || up.Confirm != "upgrade lab to "+target || hasMachines(up.Changes) || p.Target != from {
			t.Fatalf("%s: the move: %+v, blocking %v: %v", name, up, p.Blocking, err)
		}
		var chart *PlanChange
		var rows []string
		for i, c := range up.Changes {
			rows = append(rows, strings.TrimPrefix(c.Cluster+"/", "/")+c.Name+" ("+c.Class+")")
			if strings.HasPrefix(c.Name, "roll/") || c.Class == ClassSeed || c.Class == ClassSite || strings.Contains(c.Name, "functions") {
				t.Errorf("%s: the move has the row %+v", name, c)
			}
			if c.Cluster == ClusterWorkload && c.Name == "sandbox" {
				chart = &up.Changes[i]
			}
		}
		if name != "" {
			if len(p.Changes) != 0 || len(p.Blocking) != 0 {
				t.Errorf("%s: the apply has rows of its own: %+v (blocking %v)", name, p.Changes, p.Blocking)
			}
			golden(t, filepath.Join("upgrade", old.Release+"-to-"+target+"-sandbox-"+name, "plan.golden.json"), planJSON(t, up))
		}
		return chart, rows
	}
	// The tenant chart's record (to 0.2.0; the database chart's to 0.6.2 too, the plugin and the three
	// rows of the platform chart, to 0.1.5, follow).
	// images.clusterctl and images.capmox too: every kept BOM pins clusterctl v1.14.4-1 or older and no provider image.
	platform := []string{"release (" + ClassRecordOnly + ")", "images.clusterctl (" + ClassProviderImage + ")", "images.capmox (" + ClassProviderImage + ")"}
	if old.TenantCharts.Kubernetes.Version != cur.TenantCharts.Kubernetes.Version {
		platform = append(platform, "tenantCharts.kubernetes ("+ClassRecordOnly+")")
	}
	platform = append(platform, "tenantCharts.database ("+ClassRecordOnly+")")
	if comp(t, old.BOM, ClusterWorkload, "platform").Chart.Version != comp(t, cur.BOM, ClusterWorkload, "platform").Chart.Version {
		platform = append(platform, "seed/capi ("+ClassChart+")")
	}
	// The platform's own cluster chart, 0.1.19 on every BOM these moves start from.
	platform = append(platform, "seed/"+ClusterName+" ("+ClassChart+")")
	// Added from a BOM without them (0.16.1 has all but the last).
	added := func(names ...string) {
		for _, name := range names {
			if !slices.ContainsFunc(old.Components, func(c Component) bool { return c.Cluster == ClusterWorkload && c.Name == name }) {
				platform = append(platform, "workload/"+name+" ("+ClassAdded+")")
			}
		}
	}
	added("barman-cloud")
	if comp(t, old.BOM, ClusterWorkload, "platform").Chart.Version != comp(t, cur.BOM, ClusterWorkload, "platform").Chart.Version {
		platform = append(platform, "workload/capi-tenant ("+ClassChart+")")
	}
	// The object store pair (feature objectstore, added from a BOM without it) and the gateway that fronts them.
	added(objectStoreTenant, objectStoreInternal)
	if comp(t, old.BOM, ClusterWorkload, "platform").Chart.Version != comp(t, cur.BOM, ClusterWorkload, "platform").Chart.Version {
		platform = append(platform, "workload/platform ("+ClassChart+")")
	}
	added(servicesGateway, "mariadb-operator")
	if c, rows := row("none", func(*Installation) {}); c != nil || !slices.Equal(rows, platform) {
		t.Errorf("no sandboxes: %v, with a row for a chart nothing renders: %+v", rows, c)
	}
	// Asked for and not built: this apply installs the chart; nothing is moved.
	if c, _ := row("", func(in *Installation) { in.Spec.Sandbox = sharedSandbox() }); c != nil {
		t.Errorf("sandboxes not built yet: %+v", c)
	}
	moved := append(slices.Clone(platform), "workload/sandbox ("+ClassChart+")")
	// From 0.2.6 the move changes the proxy's image alone: no node rolls.
	only := was == "0.2.6"
	says := func(impact string) bool {
		return strings.Contains(impact, "Running sandboxes stay, and no machine is replaced") && strings.Contains(impact, "its replicas are replaced one at a time") && strings.Contains(impact, "is cut once") &&
			strings.Contains(impact, "changes only the image of sandbox-proxy") == only && strings.Contains(impact, "node-setup's pods are replaced one node at a time") != only
	}
	c, rows := row("shared", func(in *Installation) { in.Spec.Sandbox, in.Status.Sandbox = sharedSandbox(), shared })
	if c == nil || !slices.Equal(rows, moved) || c.From != was || c.To != to || c.Stage != stageWorkloadPlatform || c.Wave == nil ||
		!strings.Contains(c.Impact, "The Application pc-platform-sandbox moves") || !says(c.Impact) {
		t.Errorf("shared: %v: %+v", rows, c)
	}
	c, rows = row("separate", func(in *Installation) { in.Spec.Sandbox, in.Status.Sandbox = separateSandbox(), separate })
	if c == nil || !slices.Equal(rows, moved) || c.From != was || c.To != to || c.Stage != stageWorkloadPlatform || c.Wave != nil ||
		!strings.Contains(c.Impact, "add-on of the cluster pc-sandbox") || !strings.Contains(c.Impact, "addonCharts.sandbox.version") || !strings.Contains(c.Impact, "in place") ||
		!says(c.Impact) || strings.Contains(c.Impact, "The Application pc-platform-sandbox") {
		t.Errorf("separate: %v: %+v", rows, c)
	}
	// Built, and the settings switch them off in this apply: the chart is deleted, not moved.
	if c, _ := row("", func(in *Installation) {
		in.Spec.Sandbox, in.Status.Sandbox = &SandboxSpec{Placement: SandboxOff}, shared
	}); c != nil {
		t.Errorf("sandboxes switched off: %+v", c)
	}
	// Separate and the functions tick: refused at the save on the BOM the platform leaves and on the one it moves to
	// (owner item A), each time with what to do. Shared is told to upgrade first where the chart it leaves has no
	// functions, and is taken after the move.
	for _, ref := range []BOMRef{from, refOf(cur)} {
		in := validInstallation(t)
		in.Status.BOM, in.Status.Sandbox = &ref, separate
		in.Spec.Sandbox = withFunctions(separateSandbox(), "https://192.168.50.10:8443")
		if err := in.Validate(); err == nil || !strings.Contains(err.Error(), "offers functions with placement shared only") || !strings.Contains(err.Error(), "Set placement shared for functions") {
			t.Errorf("separate with the tick on %s: %v", ref.Release, err)
		}
		in.Spec.Sandbox, in.Status.Sandbox = withFunctions(sharedSandbox(), portalURL), shared
		if probs := in.SandboxProblems(); in.Validate() != nil || (len(probs) != 0) != (ref == from && !SandboxChartHasFunctions(was)) {
			t.Errorf("shared with the tick on %s: %v %v", ref.Release, in.Validate(), probs)
		}
	}
}

// planJSON is the plan of a move as its golden file holds it: without the sha256 of this build's BOM file, which
// changes with every pin.
func planJSON(t *testing.T, up *Upgrade) []byte {
	t.Helper()
	shown := *up
	shown.To.SHA256 = ""
	raw, err := json.MarshalIndent(shown, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

// byKindName are the objects of a render by kind and name.
func byKindName(t *testing.T, helm, chart, release, namespace string, values any) map[string]map[string]any {
	t.Helper()
	f := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(f, yamlDoc(t, values), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", release, chart, "-n", namespace, "-f", f).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %s: %v\n%s", chart, err, out)
	}
	objs := map[string]map[string]any{}
	for _, o := range yamlObjects(t, out) {
		kind, _ := o["kind"].(string)
		objs[kind+"/"+str(o, "metadata", "name")] = o
	}
	return objs
}

// differing names the objects two renders do not share or render differently.
func differing(a, b map[string]map[string]any) (out []string) {
	for k, o := range a {
		if other, ok := b[k]; !ok || !sameJSON(o, other) {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// prepullRead are the two objects sandbox chart 0.2.3 adds in mode shared: the Role that lets the portal's identity
// list the pods of the chart's namespace, and its binding. RBAC alone: no pod is made or restarted for them.
var prepullRead = []string{"Role/proxcloud-sandbox-prepull", "RoleBinding/proxcloud-sandbox-prepull"}

// sandboxAppValues are the values a run writes into the Application of the sandbox chart with placement shared.
func sandboxAppValues(t *testing.T, b *BOM, in RenderInput) map[string]any {
	t.Helper()
	spec := validInstallation(t).Spec
	spec.Sandbox = sharedSandbox()
	for _, a := range renderAll(t, b.For(spec), in).apps {
		if str(a, "metadata", "name") == "pc-platform-sandbox" {
			v, _ := dig(a, "spec", "source", "helm", "valuesObject").(map[string]any)
			return v
		}
	}
	t.Fatalf("release %s renders no Application of the sandbox chart", b.Release)
	return nil
}

// runtime025 and proxy025 are the builds sandbox chart 0.2.5 pins (main a87bff35, Go 1.27.5 and x/net v0.64.0). The
// runtime's sandbox-init kills a command at its exec timeout (#665), as that of 0.2.4 (main e039f984, Go 1.27.4) does;
// every chart up to 0.2.3 pins the runtime of d26edd2e, and 0.2.2 to 0.2.4 the proxy of 72b8c7a.
const (
	runtime025 = "ghcr.io/mutex-solutions/proxcloud-sandbox-runtime:dev-a87bff3@sha256:f6c63b30d7d0a164183b2811ca1b50812986b5753f3b5bbcba65acef34abd218"
	proxy025   = "ghcr.io/mutex-solutions/proxcloud-sandbox-proxy:dev-a87bff3@sha256:d2d51b4d928605c5150a3569767f028541dc0cbc61fd32b6e9365400b81ff05b"
)

// chart024 is sandbox chart 0.2.4 as its tag published it (proxcloud-sandbox-v0.2.4, main 0b7d1b2c), the pin of the
// BOM of 0.15.0-rc.1, which this build does not embed.
var chart024 = Chart{Repo: "ghcr.io/mutex-solutions/charts", Name: "proxcloud-sandbox", Version: "0.2.4", Digest: "sha256:66e36fa6968c77a0be743b3b09a9674f3656417581434f2066945ee819d71f4b"}

// sameButRuntime says the DaemonSet node-setup of two renders differs in the image of its init container
// sandbox-runtime alone, which is runtime025 in the newer one: the same script and the same containerd config, so a
// node gets the new runtime file and containerd is not restarted. It sets the image back in is.
func sameButRuntime(t *testing.T, name string, was, is map[string]map[string]any) {
	t.Helper()
	runtime := func(ds map[string]any) map[string]any {
		inits, _ := dig(ds, "spec", "template", "spec", "initContainers").([]any)
		for _, c := range inits {
			if c := c.(map[string]any); c["name"] == "sandbox-runtime" {
				return c
			}
		}
		t.Fatalf("%s: node-setup has no init container sandbox-runtime", name)
		return nil
	}
	oldDS, ds := was["DaemonSet/node-setup"], is["DaemonSet/node-setup"]
	oldC, c := runtime(oldDS), runtime(ds)
	if oldC["image"] == runtime025 || c["image"] != runtime025 {
		t.Errorf("%s: the runtime: %v then %v, want the runtime of 0.2.5 in the new chart alone", name, oldC["image"], c["image"])
	}
	c["image"] = oldC["image"]
	if !sameJSON(oldDS, ds) {
		t.Errorf("%s: node-setup changes in more than its runtime image:\n%v\n%v", name, oldDS, ds)
	}
}

// sameButProxyImage says the Deployment sandbox-proxy of two renders differs in its image alone, which is a build after
// proxy025 in the newer one (chart 0.2.7): its replicas are replaced one at a time, with the drain the old ones already have. It sets the image
// back in is.
func sameButProxyImage(t *testing.T, name string, was, is map[string]map[string]any) {
	t.Helper()
	oldDep, dep := was["Deployment/sandbox-proxy"], is["Deployment/sandbox-proxy"]
	oldC := dig(oldDep, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	c := dig(dep, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	if now := fmt.Sprint(c["image"]); now == oldC["image"] || now == proxy025 || !strings.HasPrefix(now, strings.Split(proxy025, "dev-")[0]+"dev-") {
		t.Errorf("%s: the proxy image: %v then %s, want a newer build in the new chart", name, oldC["image"], now)
	}
	c["image"] = oldC["image"]
	if !sameJSON(oldDep, dep) {
		t.Errorf("%s: sandbox-proxy changes in more than its image:\n%v\n%v", name, oldDep, dep)
	}
}

// chart025 is sandbox chart 0.2.5 as its tag published it (proxcloud-sandbox-v0.2.5, main 32ad1ca5), the pin of the
// BOMs of 0.15.0-rc.2 to 0.15.3, which this build embeds whole; its digest is the published one.
var chart025 = Chart{Repo: "ghcr.io/mutex-solutions/charts", Name: "proxcloud-sandbox", Version: "0.2.5", Digest: "sha256:02e6d58d3941e71fc40050a81f0f810ec5292bbf6d4d0c5dc7d8a46471293b81"}

// sameButWarmingPolicy says the CiliumNetworkPolicy sandbox-warming-deny-all of two renders differs in its two empty
// rule lists alone: [] up to 0.2.5, which Cilium rejects, and one empty rule per direction in 0.2.6, which it accepts
// (#857). Cilium updates the policy in place: no pod is restarted. It sets the policy back in is.
func sameButWarmingPolicy(t *testing.T, name string, was, is map[string]map[string]any) {
	t.Helper()
	const key = "CiliumNetworkPolicy/sandbox-warming-deny-all"
	oldP, p := was[key], is[key]
	if oldP == nil || p == nil {
		t.Errorf("%s: %s: %v then %v, want the policy on both sides", name, key, oldP != nil, p != nil)
		return
	}
	oldSpec, _ := oldP["spec"].(map[string]any)
	spec, _ := p["spec"].(map[string]any)
	if !reflect.DeepEqual(oldSpec["ingress"], []any{}) || !reflect.DeepEqual(oldSpec["egress"], []any{}) ||
		!reflect.DeepEqual(spec["ingress"], []any{map[string]any{}}) || !reflect.DeepEqual(spec["egress"], []any{map[string]any{}}) {
		t.Errorf("%s: %s rules: ingress %#v -> %#v, egress %#v -> %#v, want [] -> [{}] in each direction", name, key,
			oldSpec["ingress"], spec["ingress"], oldSpec["egress"], spec["egress"])
	}
	spec["ingress"], spec["egress"] = oldSpec["ingress"], oldSpec["egress"]
	if !sameJSON(oldP, p) {
		t.Errorf("%s: %s changes in more than its two empty rule lists:\n%v\n%v", name, key, oldP, p)
	}
}

// What that move changes on a cluster, with the two charts as published (each by the digest its BOM pins) and the
// values a run writes under each BOM, no functions asked. It is the roll check of the pair for the sandbox chart, as
// TestUpgradeRollsNoMachine is for the platform's cluster chart, which this pair does not move (0.1.19 on both sides).
//
// Shared: the Application's values are the same under both BOMs, and of everything the chart renders the Deployment
// sandbox-proxy differs, in its image and its drain (5 s of preStop, DRAIN_TIMEOUT 120 s, a grace period of 135 s);
// the DaemonSet node-setup differs in its runtime image alone (sameButRuntime, charts 0.2.4 and 0.2.5), so it rolls one node at a
// time with the same script and no sandbox machine restarts containerd; and the Role and RoleBinding
// proxcloud-sandbox-prepull are new (chart 0.2.3, RBAC alone). The proxy's rollout keeps both replicas serving
// (maxUnavailable 0 by the Deployment's default of 25% of two, and a disruption budget of one), so the proxy is
// replaced once, one replica at a time. The replicas this move stops are those of chart 0.1.0, which have no drain: a
// stream open through one is cut about 20 s after its SIGTERM (spike S1-a), once. The replicas it starts drain, which
// is for every rollout after this one. Every other object is the same bytes: agent-sandbox; the RuntimeClass; the
// policies. The chart renders no Cluster API object, and the platform cluster's own chart renders the same machines
// for a platform with the sandbox group under both BOMs: nothing of the machines rolls.
//
// Separate: the values of pc-sandbox's Application differ in the add-on's version alone, and the cluster chart renders
// from them the same control plane, machine deployments and templates; only the add-on's HelmChartProxy differs, in
// its version. What the add-on controller then changes inside pc-sandbox is the shared comparison above, for the
// chart in mode separate; the in-place upgrade itself has not run on a lab (docs/managed-services.md).
func TestSandboxChartMoveReplacesOnlyTheProxy(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	old, cur := bom0120(t), functionsBOM(t)
	oldChart, newChart := old.Feature(FeatureSandbox).Chart, cur.Feature(FeatureSandbox).Chart
	values := func(b *BOM, sb *SandboxSpec) map[string]any {
		t.Helper()
		spec := validInstallation(t).Spec
		spec.Sandbox = sb
		for _, a := range renderAll(t, b.For(spec), sandboxRender(sb)).apps {
			if str(a, "metadata", "name") == "pc-platform-sandbox" {
				if rev := str(a, "spec", "source", "targetRevision"); rev != b.Feature(FeatureSandbox).Chart.Version {
					t.Fatalf("release %s: the Application names sandbox chart %s", b.Release, rev)
				}
				v, _ := dig(a, "spec", "source", "helm", "valuesObject").(map[string]any)
				return v
			}
		}
		t.Fatalf("release %s renders no Application of the sandbox chart", b.Release)
		return nil
	}
	isMachine := func(k string) bool {
		return slices.ContainsFunc([]string{"Machine", "Kubeadm", "Kamaji", "Proxmox", "Cluster/"}, func(p string) bool { return strings.HasPrefix(k, p) })
	}

	// Shared.
	before, after := values(old.BOM, sharedSandbox()), values(cur.BOM, sharedSandbox())
	if !sameJSON(before, after) || before["functions"] != nil {
		t.Fatalf("the sandbox chart's values change with the BOM, or carry functions nobody asked for:\n%v\n%v", before, after)
	}
	was := byKindName(t, helm, pinnedChart(t, oldChart), "sandbox", sandboxNamespace, before)
	is := byKindName(t, helm, pinnedChart(t, newChart), "sandbox", sandboxNamespace, after)
	if diff := differing(was, is); !slices.Equal(diff, append([]string{"CiliumNetworkPolicy/sandbox-warming-deny-all", "DaemonSet/node-setup", "Deployment/sandbox-proxy"}, prepullRead...)) {
		t.Fatalf("sandbox chart %s to %s changes %v, want the warming deny-all, node-setup, the Deployment sandbox-proxy and the two new objects of the prepull read alone (%d and %d objects)", oldChart.Version, newChart.Version, diff, len(was), len(is))
	}
	sameButWarmingPolicy(t, "shared", was, is)
	sameButRuntime(t, "shared", was, is)
	for k := range is {
		if isMachine(k) {
			t.Errorf("the sandbox chart renders %s", k)
		}
	}
	proxy := func(objs map[string]map[string]any) (dep, pod, container map[string]any) {
		dep, _ = objs["Deployment/sandbox-proxy"]["spec"].(map[string]any)
		pod, _ = dig(dep, "template", "spec").(map[string]any)
		cs, _ := pod["containers"].([]any)
		if len(cs) != 1 {
			t.Fatalf("sandbox-proxy has %d containers", len(cs))
		}
		return dep, pod, cs[0].(map[string]any)
	}
	oldDep, oldPod, oldC := proxy(was)
	dep, pod, c := proxy(is)
	if raw, _ := json.Marshal(c); oldC["image"] == c["image"] || oldPod["terminationGracePeriodSeconds"] != nil || pod["terminationGracePeriodSeconds"] != 135 ||
		dig(c, "lifecycle", "preStop", "sleep", "seconds") != 5 || !strings.Contains(string(raw), `{"name":"DRAIN_TIMEOUT","value":"120s"}`) || oldC["lifecycle"] != nil {
		t.Errorf("the proxy's drain: grace %v, container %s", pod["terminationGracePeriodSeconds"], raw)
	}
	// What is left of the two Deployments once the image and the drain are taken out is the same: nothing else of the
	// proxy changes, and its rollout is the one a site has seen before, both replicas kept serving.
	delete(pod, "terminationGracePeriodSeconds")
	delete(c, "lifecycle")
	c["image"] = oldC["image"]
	c["env"] = slices.DeleteFunc(c["env"].([]any), func(e any) bool { return e.(map[string]any)["name"] == "DRAIN_TIMEOUT" })
	if !sameJSON(oldDep, dep) || dep["replicas"] != 2 || dep["strategy"] != nil || dig(is["PodDisruptionBudget/sandbox-proxy"], "spec", "minAvailable") != 1 {
		t.Errorf("sandbox-proxy changes in more than its image and its drain, or no longer rolls one replica at a time with both serving:\n%v\n%v", oldDep, dep)
	}
	// The machines of a platform with the sandbox group, under each BOM's cluster chart and values.
	machines := func(b *BOM) map[string]any {
		t.Helper()
		v, err := ClusterValues(b, sandboxRender(sharedSandbox()))
		if err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(t.TempDir(), "cluster.yaml")
		if err := os.WriteFile(f, yamlDoc(t, v), 0o600); err != nil {
			t.Fatal(err)
		}
		return machineFacts(t, helm, clusterChart(t, helm, comp(t, b, ClusterSeed, ClusterName).Chart), f)
	}
	if facts := machines(cur.BOM); !reflect.DeepEqual(machines(old.BOM), facts) || !slices.ContainsFunc(slices.Collect(maps.Keys(facts)), func(k string) bool {
		return strings.HasPrefix(k, "MachineDeployment pc-platform-sandbox-")
	}) {
		t.Errorf("the platform cluster with the sandbox group renders other machines under %s than under %s", cur.Release, old.Release)
	}

	// Separate.
	sep := func(b *BOM) (map[string]any, map[string]map[string]any) {
		t.Helper()
		v, err := SandboxClusterValues(b, sandboxRender(separateSandbox()))
		if err != nil {
			t.Fatal(err)
		}
		return v, byKindName(t, helm, clusterChart(t, helm, b.TenantCharts.Kubernetes), SandboxClusterName, SandboxClusterName, v)
	}
	oldV, wasSep := sep(old.BOM)
	newV, isSep := sep(cur.BOM)
	if dig(oldV, "addonCharts", "sandbox", "version") != oldChart.Version || dig(newV, "addonCharts", "sandbox", "version") != newChart.Version {
		t.Fatalf("the add-on's version: %v then %v", dig(oldV, "addonCharts", "sandbox"), dig(newV, "addonCharts", "sandbox"))
	}
	dig(newV, "addonCharts", "sandbox").(map[string]any)["version"] = oldChart.Version
	if !sameJSON(oldV, newV) {
		t.Errorf("the values of pc-sandbox change in more than the add-on's version:\n%v\n%v", oldV, newV)
	}
	// The other change is the cluster chart's own (0.2.0): the arguments of the API server and of konnectivity.
	withoutPlaneArgs(isSep["KamajiControlPlane/pc-sandbox-kamaji-cp"])
	diff := differing(wasSep, isSep)
	if len(diff) != 1 || !strings.HasPrefix(diff[0], "HelmChartProxy/") || str(wasSep[diff[0]], "spec", "version") != oldChart.Version || str(isSep[diff[0]], "spec", "version") != newChart.Version {
		t.Fatalf("the cluster chart of pc-sandbox changes %v, want the sandbox add-on's HelmChartProxy alone", diff)
	}
	n := 0
	for k := range isSep {
		if isMachine(k) {
			n++
		}
	}
	if n < 5 {
		t.Errorf("the render of pc-sandbox has %d control plane and machine objects: the comparison saw too few", n)
	}
	isSep[diff[0]]["spec"].(map[string]any)["version"] = oldChart.Version
	if !sameJSON(wasSep[diff[0]], isSep[diff[0]]) {
		t.Errorf("the add-on's HelmChartProxy changes in more than its version")
	}
}

// The move a site of the candidate makes: 0.13.0-rc.1 pins sandbox chart 0.2.1, this build's BOM 0.2.7 (upgradeFrom
// lists 0.2.1). The two charts as published, with the values a run writes under each BOM (with functions and without),
// render every object the same but the Deployment sandbox-proxy, which differs in its image alone, the DaemonSet
// node-setup, which differs in its runtime image alone, and the Role and RoleBinding proxcloud-sandbox-prepull, which
// are new (RBAC alone): the replicas this move stops are those of 0.2.1, which drain. With placement separate the
// values of pc-sandbox differ in the add-on's version alone, and the add-on renders the same comparison inside
// pc-sandbox.
func TestSandboxChartMoveFromTheCandidateChangesOnlyTheProxyImage(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	old, ok := Lookup(previousSHA256["0.13.0-rc.1"])
	cur := functionsBOM(t)
	if ok {
		old = syncOldWithCurrentKubernetes(t, old, cur) // the pair gate (bom0120)
	}
	oldChart, newChart := old.Feature(FeatureSandbox).Chart, cur.Feature(FeatureSandbox).Chart
	if !ok || oldChart.Version != "0.2.1" || !slices.Contains(cur.Feature(FeatureSandbox).UpgradeFrom, oldChart.Version) {
		t.Fatalf("this build does not embed the 0.13.0-rc.1 BOM with sandbox chart 0.2.1, or does not move from it: %+v", cur.Feature(FeatureSandbox))
	}
	fns := sandboxRender(sharedSandbox())
	fns.Sandbox.Functions = &RenderFunctions{WakeURL: portalURL + "/api/v1/internal/functions", TokenVersion: "pr-0123456789abcdef"}
	for name, in := range map[string]RenderInput{"without functions": sandboxRender(sharedSandbox()), "with functions": fns} {
		before, after := sandboxAppValues(t, old.BOM, in), sandboxAppValues(t, cur.BOM, in)
		if !sameJSON(before, after) || (before["functions"] != nil) != (in.Sandbox.Functions != nil) {
			t.Fatalf("%s: the sandbox chart's values change with the BOM:\n%v\n%v", name, before, after)
		}
		was := byKindName(t, helm, pinnedChart(t, oldChart), "sandbox", sandboxNamespace, before)
		is := byKindName(t, helm, pinnedChart(t, newChart), "sandbox", sandboxNamespace, after)
		if diff := differing(was, is); !slices.Equal(diff, append([]string{"CiliumNetworkPolicy/sandbox-warming-deny-all", "DaemonSet/node-setup", "Deployment/sandbox-proxy"}, prepullRead...)) {
			t.Fatalf("%s: sandbox chart %s to %s changes %v, want the warming deny-all, node-setup, the Deployment sandbox-proxy and the two new objects of the prepull read alone", name, oldChart.Version, newChart.Version, diff)
		}
		sameButWarmingPolicy(t, name, was, is)
		sameButRuntime(t, name, was, is)
		sameButProxyImage(t, name, was, is)
	}
	oldV, err := SandboxClusterValues(old.BOM, sandboxRender(separateSandbox()))
	if err != nil {
		t.Fatal(err)
	}
	newV, err := SandboxClusterValues(cur.BOM, sandboxRender(separateSandbox()))
	if err != nil {
		t.Fatal(err)
	}
	if dig(oldV, "addonCharts", "sandbox", "version") != oldChart.Version || dig(newV, "addonCharts", "sandbox", "version") != newChart.Version {
		t.Fatalf("the add-on's version: %v then %v", dig(oldV, "addonCharts", "sandbox"), dig(newV, "addonCharts", "sandbox"))
	}
	dig(newV, "addonCharts", "sandbox").(map[string]any)["version"] = oldChart.Version
	if !sameJSON(oldV, newV) {
		t.Errorf("the values of pc-sandbox change in more than the add-on's version:\n%v\n%v", oldV, newV)
	}
}

// The move a site of 0.14.2 (or of any release from 0.13.0-rc.2 on) makes, whose BOM pins sandbox chart 0.2.2, that
// of a site of 0.14.3, whose BOM pins 0.2.3 (release/v0.14), and that of a site of 0.15.0-rc.1, whose BOM pins 0.2.4
// (chart024, by its published digest), to this build's 0.2.7 (upgradeFrom lists all of them). The charts as published,
// with the values a run writes under each BOM (the same under all, with functions and without; the BOM of 0.2.4 is this
// build's with that one pin).
//
// Shared: the CiliumNetworkPolicy sandbox-warming-deny-all differs in its two empty rule lists alone ([] to [{}], 0.2.6,
// sameButWarmingPolicy; Cilium updates the policy in place, no pod restarts), the DaemonSet node-setup differs in its
// runtime image alone (sameButRuntime) and the Deployment sandbox-proxy in its image alone (sameButProxyImage); every other object is the same bytes. From 0.2.2 the Role proxcloud-sandbox-prepull (list on the pods
// of the chart's namespace, and no other rule) and its RoleBinding to the portal's identity are new as well (RBAC
// alone). node-setup rolls one node at a time and sandbox-proxy one replica at a time, with the drain the old replicas
// have: a connection open through a replaced replica is cut once, and no sandbox ends.
//
// Separate: the values of pc-sandbox differ in the add-on's version alone, and with the values the add-on gives the
// chart inside pc-sandbox every move changes the warming deny-all, node-setup's runtime image and sandbox-proxy's
// image alone (mode separate renders no prepull Role: its cluster-wide rules hold the pod read already).
func TestSandboxChartMoveFrom022To024ChangesOnlyTheImages(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	cur := functionsBOM(t)
	newChart := cur.Feature(FeatureSandbox).Chart
	if newChart.Version != "0.2.7" {
		t.Fatalf("this build does not pin sandbox chart 0.2.7: %+v", cur.Feature(FeatureSandbox))
	}
	fns := sandboxRender(sharedSandbox())
	fns.Sandbox.Functions = &RenderFunctions{WakeURL: portalURL + "/api/v1/internal/functions", TokenVersion: "pr-0123456789abcdef"}
	newV, err := SandboxClusterValues(cur.BOM, sandboxRender(separateSandbox()))
	if err != nil {
		t.Fatal(err)
	}
	// What the cluster chart's add-on gives the sandbox chart inside pc-sandbox: these values and the mode
	// (deploy/charts/proxmox-kamaji-cluster/templates/addons.yaml).
	addon := maps.Clone(dig(newV, "addons", "sandbox", "values").(map[string]any))
	addon["mode"] = SandboxSeparate
	// The BOM of 0.15.0-rc.1: this build's with sandbox chart 0.2.4.
	rc1 := copyBOM(cur.BOM)
	rc1.Feature(FeatureSandbox).Chart = chart024
	images := []string{"CiliumNetworkPolicy/sandbox-warming-deny-all", "DaemonSet/node-setup", "Deployment/sandbox-proxy"}
	for release, want := range map[string]struct {
		chart string
		adds  []string
	}{"0.14.2": {"0.2.2", prepullRead}, "0.14.3": {"0.2.3", nil}, "0.15.0-rc.1": {"0.2.4", nil}} {
		old, ok := Lookup(previousSHA256[release])
		if release == "0.15.0-rc.1" {
			old, ok = Embedded{BOM: rc1}, true
		}
		if !ok || old.Feature(FeatureSandbox).Chart.Version != want.chart {
			t.Fatalf("this build does not embed the %s BOM with sandbox chart %s", release, want.chart)
		}
		old = syncOldWithCurrentKubernetes(t, old, cur) // the pair gate (bom0120)
		oldChart := old.Feature(FeatureSandbox).Chart
		if !slices.Contains(cur.Feature(FeatureSandbox).UpgradeFrom, oldChart.Version) {
			t.Errorf("this build's BOM does not move from sandbox chart %s", oldChart.Version)
		}
		for name, in := range map[string]RenderInput{"without functions": sandboxRender(sharedSandbox()), "with functions": fns} {
			name = release + " " + name
			before, after := sandboxAppValues(t, old.BOM, in), sandboxAppValues(t, cur.BOM, in)
			if !sameJSON(before, after) || (after["functions"] != nil) != (in.Sandbox.Functions != nil) {
				t.Fatalf("%s: the sandbox chart's values change with the BOM:\n%v\n%v", name, before, after)
			}
			was := byKindName(t, helm, pinnedChart(t, oldChart), "sandbox", sandboxNamespace, before)
			is := byKindName(t, helm, pinnedChart(t, newChart), "sandbox", sandboxNamespace, after)
			if diff := differing(was, is); !slices.Equal(diff, append(slices.Clone(images), want.adds...)) || len(is) != len(was)+len(want.adds) {
				t.Fatalf("%s: sandbox chart %s to %s changes %v, want the warming deny-all, node-setup, sandbox-proxy and %v alone (%d and %d objects)", name, oldChart.Version, newChart.Version, diff, want.adds, len(was), len(is))
			}
			sameButWarmingPolicy(t, name, was, is)
			sameButRuntime(t, name, was, is)
			sameButProxyImage(t, name, was, is)
			if want.adds == nil {
				continue
			}
			role, binding := is[prepullRead[0]], is[prepullRead[1]]
			rules, _ := json.Marshal(role["rules"])
			ref, _ := json.Marshal(binding["roleRef"])
			subjects, _ := json.Marshal(binding["subjects"])
			if string(rules) != `[{"apiGroups":[""],"resources":["pods"],"verbs":["list"]}]` || str(role, "metadata", "namespace") != sandboxNamespace || str(binding, "metadata", "namespace") != sandboxNamespace ||
				string(ref) != `{"apiGroup":"rbac.authorization.k8s.io","kind":"Role","name":"proxcloud-sandbox-prepull"}` ||
				string(subjects) != `[{"kind":"ServiceAccount","name":"proxcloud-sandbox","namespace":"`+sandboxNamespace+`"}]` {
				t.Errorf("%s: the prepull read is not one list of pods in %s for the portal's identity: rules %s, roleRef %s, subjects %s", name, sandboxNamespace, rules, ref, subjects)
			}
		}
		oldV, err := SandboxClusterValues(old.BOM, sandboxRender(separateSandbox()))
		if err != nil {
			t.Fatal(err)
		}
		moved := maps.Clone(newV)
		moved["addonCharts"] = maps.Clone(newV["addonCharts"].(map[string]any))
		sbx := maps.Clone(dig(newV, "addonCharts", "sandbox").(map[string]any))
		if dig(oldV, "addonCharts", "sandbox", "version") != oldChart.Version || sbx["version"] != newChart.Version {
			t.Fatalf("%s: the add-on's version: %v then %v", release, dig(oldV, "addonCharts", "sandbox"), sbx)
		}
		sbx["version"] = oldChart.Version
		moved["addonCharts"].(map[string]any)["sandbox"] = sbx
		if !sameJSON(oldV, moved) {
			t.Errorf("%s: the values of pc-sandbox change in more than the add-on's version:\n%v\n%v", release, oldV, newV)
		}
		wasSep := byKindName(t, helm, pinnedChart(t, oldChart), "sandbox", sandboxNamespace, addon)
		isSep := byKindName(t, helm, pinnedChart(t, newChart), "sandbox", sandboxNamespace, addon)
		if diff := differing(wasSep, isSep); !slices.Equal(diff, images) || isSep[prepullRead[0]] != nil || isSep["ClusterRole/proxcloud-sandbox"] == nil {
			t.Fatalf("separate: sandbox chart %s to %s changes %v, want the warming deny-all, node-setup and sandbox-proxy alone", oldChart.Version, newChart.Version, diff)
		}
		sameButWarmingPolicy(t, release+" separate", wasSep, isSep)
		sameButRuntime(t, release+" separate", wasSep, isSep)
		sameButProxyImage(t, release+" separate", wasSep, isSep)
	}
}

// The move a site of 0.15.0-rc.2 to 0.15.3 makes, whose BOM pins sandbox chart 0.2.5 (chart025), and that of a site of
// 0.16.0-rc.1 to 0.16.1, whose BOM pins 0.2.6, to this build's 0.2.7. From 0.2.6 the Deployment sandbox-proxy changes, in
// its image alone (sameButProxyImage): one replica at a time is replaced, with the drain the old ones have. From 0.2.5 the
// CiliumNetworkPolicy sandbox-warming-deny-all changes too, which gains one empty rule per direction in place of [] because
// Cilium rejects the empty lists (#857); it is updated in place. Every other object is the same bytes, so node-setup does
// not roll and running sandboxes stay. With placement separate the values of pc-sandbox differ in the add-on's version
// alone, and the add-on renders the same comparison inside pc-sandbox.
func TestSandboxChartMoveFrom025And026ReplacesOnlyTheProxy(t *testing.T) {
	helm := helmBin(t)
	const policy, proxy = "CiliumNetworkPolicy/sandbox-warming-deny-all", "Deployment/sandbox-proxy"
	fns := sandboxRender(sharedSandbox())
	fns.Sandbox.Functions = &RenderFunctions{WakeURL: portalURL + "/api/v1/internal/functions", TokenVersion: "pr-0123456789abcdef"}
	for release, from := range map[string]struct {
		chart string
		diff  []string
	}{"0.15.3": {"0.2.5", []string{policy, proxy}}, "0.16.1": {"0.2.6", []string{proxy}}} {
		old, ok := Lookup(previousSHA256[release])
		cur := functionsBOM(t)
		if !ok {
			t.Fatalf("this build does not embed the %s BOM", release)
		}
		old = syncOldWithCurrentKubernetes(t, old, cur) // the pair gate (bom0120)
		oldChart, newChart := old.Feature(FeatureSandbox).Chart, cur.Feature(FeatureSandbox).Chart
		if oldChart.Version != from.chart || !slices.Contains(cur.Feature(FeatureSandbox).UpgradeFrom, from.chart) || newChart.Version != "0.2.7" {
			t.Fatalf("this build does not move the %s BOM from sandbox chart %s to 0.2.7: %+v", release, from.chart, cur.Feature(FeatureSandbox))
		}
		compare := func(name string, before, after any) {
			t.Helper()
			was := byKindName(t, helm, pinnedChart(t, oldChart), "sandbox", sandboxNamespace, before)
			is := byKindName(t, helm, pinnedChart(t, newChart), "sandbox", sandboxNamespace, after)
			if diff := differing(was, is); !slices.Equal(diff, from.diff) || len(is) != len(was) {
				t.Fatalf("%s: sandbox chart %s to %s changes %v, want %v (%d and %d objects)", name, oldChart.Version, newChart.Version, diff, from.diff, len(was), len(is))
			}
			sameButProxyImage(t, name, was, is)
			if len(from.diff) > 1 {
				sameButWarmingPolicy(t, name, was, is)
			}
		}
		for name, in := range map[string]RenderInput{"without functions": sandboxRender(sharedSandbox()), "with functions": fns} {
			before, after := sandboxAppValues(t, old.BOM, in), sandboxAppValues(t, cur.BOM, in)
			if !sameJSON(before, after) || (before["functions"] != nil) != (in.Sandbox.Functions != nil) {
				t.Fatalf("%s %s: the sandbox chart's values change with the BOM:\n%v\n%v", release, name, before, after)
			}
			compare(release+" "+name, before, after)
		}
		oldV, err := SandboxClusterValues(old.BOM, sandboxRender(separateSandbox()))
		if err != nil {
			t.Fatal(err)
		}
		newV, err := SandboxClusterValues(cur.BOM, sandboxRender(separateSandbox()))
		if err != nil {
			t.Fatal(err)
		}
		addon := maps.Clone(dig(newV, "addons", "sandbox", "values").(map[string]any))
		addon["mode"] = SandboxSeparate
		compare(release+" separate", addon, addon)
		if dig(oldV, "addonCharts", "sandbox", "version") != oldChart.Version || dig(newV, "addonCharts", "sandbox", "version") != newChart.Version {
			t.Fatalf("the add-on's version: %v then %v", dig(oldV, "addonCharts", "sandbox"), dig(newV, "addonCharts", "sandbox"))
		}
		dig(newV, "addonCharts", "sandbox").(map[string]any)["version"] = oldChart.Version
		if !sameJSON(oldV, newV) {
			t.Errorf("%s: the values of pc-sandbox change in more than the add-on's version:\n%v\n%v", release, oldV, newV)
		}
	}
}

// The upgrade run of the move from 0.12.0 reaches what it must change, and builds nothing of functions. With placement
// shared the sandbox chart's Application is applied at the new version; with separate the cluster's Application is
// applied again with the add-on's new version (the run's last act of stage workload-platform), which is the only way
// the new chart reaches pc-sandbox. Functions are off until an operator ticks them: after the run there is no wake
// token, no Secret, no functions block in the chart's values and no record, and the run asked the portal nothing about
// functions. With shared, the tick (spec.sandbox.functions.enabled, which the save takes only now) plans one row, and
// the apply after it builds the function side. With separate the tick stays refused.
func TestUpgradeMovesTheSandboxChart(t *testing.T) {
	old := bom0120(t)
	for _, placement := range []string{SandboxShared, SandboxSeparate} {
		t.Run(placement, func(t *testing.T) {
			cur := functionsBOM(t)
			cur.Release = "0.13.0"
			from, to := refOf(old), refOf(cur)
			sb := sharedSandbox()
			if placement == SandboxSeparate {
				sb = separateSandbox()
				sb.System.Nodes = []string{"pve1"}
			}
			p := sandboxPlatform(t, RunApply, sb)
			fns := p.functions()
			p.mutate(func(run *Run, in *Installation, _ *Secrets) {
				run.BOM, in.Status.BOM = from, &from
				if placement == SandboxSeparate {
					routed(in)
				}
			})
			for _, name := range []string{"pc-sandbox-sandbox-pve1-x", "pc-sandbox-sandbox-system-pve1-x"} {
				m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
				m["status"] = map[string]any{"phase": "Running"}
				p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/"+name, m)
			}
			p.upTo(stageSeedPlatform)
			if end := p.until(30); end != "complete" {
				t.Fatalf("the installing run: %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
			}
			chartValues := func() map[string]any {
				path := []string{"spec", "source", "helm", "valuesObject"}
				if placement == SandboxSeparate {
					v, _ := dig(p.seed.obj(appsPath+SandboxClusterName), append(path, "addons", "sandbox", "values")...).(map[string]any)
					return v
				}
				v, _ := dig(p.seed.obj(sandboxApp), path...).(map[string]any)
				return v
			}
			installed := func() string {
				if placement == SandboxShared {
					return str(p.seed.obj(sandboxApp), "spec", "source", "targetRevision")
				}
				return str(p.seed.obj(appsPath+SandboxClusterName), "spec", "source", "helm", "valuesObject", "addonCharts", "sandbox", "version")
			}
			if installed() != "0.1.0" {
				t.Fatalf("installed with sandbox chart %q", installed())
			}
			valuesBefore := chartValues()
			if placement == SandboxSeparate { // where routed has put them, and the fake cluster made none
				p.size(p.seed, ClusterName, groupKamaji, "pve1", 1, 1)
				p.size(p.seed, ClusterName, GroupDBaaS, "pve1", 1, 1)
			}
			p.start(t, to.SHA256, "upgrade lab to "+cur.Release)
			if end := p.until(30); end != "complete" {
				t.Fatalf("the upgrade: %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
			}
			_, in, sec := p.state.snapshot()
			if installed() != cur.Feature(FeatureSandbox).Chart.Version || *in.Status.BOM != to {
				t.Fatalf("after the upgrade the sandbox chart is %q, the BOM %+v", installed(), in.Status.BOM)
			}
			// The move alone builds nothing of functions, and changes no value of the chart: the tick comes after it.
			if sec.FunctionWake != nil || in.Status.Sandbox.Functions != nil || p.wl.obj(wakeSecretPath) != nil || fns.token != "" || len(fns.calls) != 0 {
				t.Errorf("the upgrade built something of functions (calls %v)", fns.calls)
			}
			if v := chartValues(); len(v) == 0 || v["functions"] != nil || !sameJSON(v, valuesBefore) {
				t.Errorf("the upgrade changed the sandbox chart's values, or rendered functions: %v", v)
			}
			in.Spec.Sandbox.Functions = &SandboxFunctions{Enabled: true, PortalURL: portalURL}
			if placement == SandboxSeparate {
				in.Spec.Sandbox.Functions.PortalURL = "https://192.168.50.10:8443"
				if err := in.Validate(); err == nil || !strings.Contains(err.Error(), "offers functions with placement shared only") {
					t.Fatalf("separate, the tick after the upgrade: %v", err)
				}
				return
			}
			// Shared: the save takes the tick now, the plan has its one row, and the apply builds the function side.
			if err, probs := in.Validate(), in.SandboxProblems(); err != nil || probs != nil {
				t.Fatalf("the tick after the upgrade: %v %v", err, probs)
			}
			plan, err := PlanFor(in, "")
			if err != nil || len(plan.Blocking) != 0 || plan.Upgrade != nil || len(plan.Changes) != 1 || plan.Changes[0].Name != "sandbox-functions" || plan.Changes[0].To != "on ("+portalURL+")" {
				t.Fatalf("the plan of the tick: %+v %v", plan, err)
			}
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
				in.Spec.Sandbox.Functions = &SandboxFunctions{Enabled: true, PortalURL: portalURL}
			})
			p.newApply("pr-tick")
			if end := p.until(30); end != "complete" {
				t.Fatalf("the apply of the tick: %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
			}
			_, in, sec = p.state.snapshot()
			fn, _ := chartValues()["functions"].(map[string]any)
			if sec.FunctionWake == nil || fns.token != sec.FunctionWake.Token || p.wl.obj(wakeSecretPath) == nil || in.Status.Sandbox.Functions == nil ||
				fn["enabled"] != true || fn["wakeTokenVersion"] != "pr-tick" || installed() != cur.Feature(FeatureSandbox).Chart.Version {
				t.Fatalf("after the tick: status %+v, the chart's functions block %v, provider token set %v", in.Status.Sandbox.Functions, fn, fns.token != "")
			}
		})
	}
}

// deletes counts the DELETE requests the seed has taken.
func (f *fakeSeed) deletes() (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, w := range f.writes {
		if strings.HasPrefix(w, "DELETE ") {
			n++
		}
	}
	return n
}

// callsOfApply are the applies of the Application name, as <name>@<revision>.
func (f *fakeSeed) callsOfApply(name string) (out []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.applied {
		if strings.HasPrefix(a, name+"@") {
			out = append(out, a)
		}
	}
	return out
}

// The Check row functions-portal (spike S0-a): it verifies the certificate the portal serves at portalURL as
// sandbox-proxy will, with the system's roots and portalCA, for the URL's host. A certificate that names none of the
// portal's hosts (Traefik's default on a compose portal in TLS mode internal) fails whatever portalCA says, and so
// does one no root or portalCA signed; the row then names the way out. No certificate at all is a warning. The row
// is in the Check, which stage 1 of every apply runs, and only while functions are asked for.
func TestFunctionsPortalCheck(t *testing.T) {
	portal := httptest.NewTLSServer(http.NotFoundHandler()) // a certificate for 127.0.0.1 from its own authority
	t.Cleanup(portal.Close)
	portalCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: portal.Certificate().Raw}))
	certPEM, keyPEM, err := selfSignedWildcard("0123456789abcdef.traefik.default", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	traefik := httptest.NewUnstartedServer(http.NotFoundHandler())
	traefik.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	traefik.StartTLS()
	t.Cleanup(traefik.Close)
	gone := "https://127.0.0.1:1" // nothing listens on port 1, and no test server can take it
	spec := func(url, ca string) Spec {
		in := validInstallation(t)
		in.Spec.Sandbox = withFunctions(sharedSandbox(), url)
		in.Spec.Sandbox.Functions.PortalCA = ca
		return in.Spec
	}
	ctx := context.Background()
	for name, tc := range map[string]struct {
		spec   Spec
		status string
		want   []string
	}{
		"verified with portalCA":              {spec(portal.URL, portalCA), CheckOK, []string{"can verify"}},
		"no portalCA for a private authority": {spec(portal.URL, ""), CheckFail, []string{"cannot verify", "unknown authority", "acme-http", "portalCA"}},
		"a certificate for another name, its own CA given": {spec(traefik.URL, certPEM), CheckFail,
			[]string{"cannot verify", "127.0.0.1", "names 127.0.0.1", "TLS mode acme-http or acme-dns-cloudflare", "mode internal with its site CA portal-ca.crt"}},
		"nothing answers": {spec(gone, ""), CheckWarn, []string{"got no certificate", "sandbox system machines"}},
	} {
		c, ok := tc.spec.FunctionsPortalCheck(ctx)
		if !ok || c.ID != "functions-portal" || c.Status != tc.status {
			t.Errorf("%s: %+v", name, c)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(c.Message, w) {
				t.Errorf("%s: the row lacks %q: %s", name, w, c.Message)
			}
		}
		if refused := tc.spec.FunctionsPortalRefusal(ctx); (len(refused) == 1) != (tc.status == CheckFail) {
			t.Errorf("%s: the save's refusal %v", name, refused)
		}
	}
	off := spec(traefik.URL, "")
	off.Sandbox.Functions.Enabled = false
	if c, ok := off.FunctionsPortalCheck(ctx); ok {
		t.Errorf("functions not asked for: %+v", c)
	}
	// In the Check itself.
	in := validInstallation(t)
	in.Spec = spec(traefik.URL, certPEM)
	f := &preflightPVE{perms: map[string]map[string][]string{}, extra: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	pf := Preflight{Installation: in, Portal: &pve.Service{C: f.client(t, srv.URL, pve.DefaultPlatformTokenID), ServiceID: "svc-pve"}}
	var row *Check
	for _, c := range pf.Run(ctx) {
		if c.ID == "functions-portal" {
			row = &c
		}
	}
	if row == nil || row.Status != CheckFail {
		t.Fatalf("the Check's row: %+v", row)
	}
}
