package platformlife

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// installed is an installation named lab whose last apply was of ref (nil: never applied).
func installed(ref *BOMRef) *Installation {
	return &Installation{Name: "lab", Status: Status{BOM: ref}}
}

func TestPlanFor(t *testing.T) {
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := PlanFor(installed(nil), "")
	if err != nil || len(fresh.Blocking) != 0 || len(fresh.Changes) != len(cur.For(Spec{}).Components) || fresh.Target.SHA256 != cur.SHA256 || fresh.Upgrade != nil {
		t.Fatalf("a new installation installs every component: %+v %v", fresh, err)
	}
	for _, c := range fresh.Changes {
		if c.From != "" || c.To == "" || c.Cluster == "" {
			t.Fatalf("not an install: %+v", c)
		}
	}
	same, _ := PlanFor(installed(&BOMRef{Release: cur.Release, SHA256: cur.SHA256}), "")
	if len(same.Changes) != 0 || len(same.Blocking) != 0 || same.Upgrade != nil {
		t.Fatalf("installed = current: %+v", same)
	}
	old, _ := PlanFor(installed(&BOMRef{Release: "0.5.0", SHA256: strings.Repeat("0", 64)}), "")
	if len(old.Blocking) != 1 || !strings.HasPrefix(old.Blocking[0], CodeBOMUnsupported) || old.Upgrade != nil {
		t.Fatalf("a BOM this release does not embed: %+v", old)
	}
	// Both ways out are named, in the plan and in the 409 of a run, with what a removal needs first.
	for _, msg := range []string{old.Blocking[0], ErrBOMNotHere.Error()} {
		if !strings.Contains(msg, "release that installed the platform, or delete every tenant cluster and database, then remove managed services and install again") {
			t.Errorf("bom_unsupported does not name both ways out: %s", msg)
		}
	}
	// A target is this build's BOM or nothing.
	if _, err := PlanFor(installed(nil), strings.Repeat("2", 64)); !errors.Is(err, ErrBadTarget) {
		t.Errorf("a new installation with another target: %v", err)
	}
}

// A platform v0.8.0 installed, on a build whose own BOM is another one: an apply without a target stays on the
// installed BOM, so nothing changes and nothing blocks it; the plan names this build's BOM as newer and carries the
// plan of the move to it, which this pair does not allow (a development BOM, and every kind of pin differs).
func TestPlanForAPreviousBOM(t *testing.T) {
	old := newerBuild(t)
	cur, _ := Current()
	ref := BOMRef{Release: old.Release, SHA256: old.SHA256}
	p, err := PlanFor(installed(&ref), "")
	if err != nil || len(p.Changes) != 0 || len(p.Blocking) != 0 || p.Target != ref || p.Newer == nil ||
		*p.Newer != (BOMRef{Release: "9.9.9-dev", SHA256: cur.SHA256}) {
		t.Fatalf("plan %+v newer %+v: %v", p, p.Newer, err)
	}
	if u := p.Upgrade; u == nil || u.Allowed || u.Confirm != "" || u.From != ref || u.To != *p.Newer || len(u.Blocking) < 3 {
		t.Fatalf("the move to the newer BOM: %+v", p.Upgrade)
	}
	if same, _ := PlanFor(installed(&BOMRef{Release: cur.Release, SHA256: cur.SHA256}), ""); same.Newer != nil || same.Target.SHA256 != cur.SHA256 {
		t.Fatalf("installed = current names no newer BOM: %+v", same)
	}
	// A build of main between releases is not a previous BOM: 0.8.0-dev stays refused.
	if dev, _ := PlanFor(installed(&BOMRef{Release: "0.8.0-dev", SHA256: strings.Repeat("1", 64)}), ""); len(dev.Blocking) != 1 || dev.Newer != nil {
		t.Fatalf("a -dev BOM: %+v", dev)
	}
	// Only this build's BOM is a target.
	if _, err := PlanFor(installed(&ref), previousSHA256["0.8.1"]); !errors.Is(err, ErrBadTarget) {
		t.Errorf("a previous BOM as target: %v", err)
	}
}

// Every previous BOM against this build's: a pair plans the seed's k3s and a replacement of machines exactly when its
// k3s or Kubernetes pins differ. A previous BOM with this build's pins (a candidate main still equals) is the release
// line alone, record only; one with older pins that planned no roll would move the record and leave the cluster behind.
func TestPreviousBOMsMoveAsTheirPinsDiffer(t *testing.T) {
	cur := embedded(t)
	prev, err := Previous()
	if err != nil || len(prev) != len(previousSHA256) {
		t.Fatalf("previous BOMs: %d of %d, %v", len(prev), len(previousSHA256), err)
	}
	for _, b := range prev {
		changes := Classify(b.BOM, cur)
		if slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Blocking != "" }) {
			continue // refused as a whole: nothing is planned
		}
		k3s := slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Class == ClassSeed })
		if want := b.Seed.K3s.Version != cur.Seed.K3s.Version; k3s != want {
			t.Errorf("%s to %s: a seed k3s row = %v, the k3s pins differ = %v", b.Release, cur.Release, k3s, want)
		}
		if want := b.Kubernetes.Version != cur.Kubernetes.Version || b.Kubernetes.NodeImage != cur.Kubernetes.NodeImage; hasMachines(changes) != want {
			t.Errorf("%s to %s: machines rows = %v, the Kubernetes pins differ = %v", b.Release, cur.Release, hasMachines(changes), want)
		}
		same := *b.BOM
		same.Release = cur.Release
		if reflect.DeepEqual(&same, cur) && (len(changes) != 1 || changes[0].Name != "release" || changes[0].Class != ClassRecordOnly) {
			t.Errorf("%s to %s differ in the release line alone, and the plan is %+v", b.Release, cur.Release, changes)
		}
	}
}

// The answer for each previous BOM by name, while this build's BOM names Kubernetes 1.36.8, k3s v1.36.8+k3s1, the
// 1.36.8 node image and kube-vip v1.3.2 and moves cert-manager v1.20.2 -> v1.21.3: every kept BOM before
// 0.16.0-rc.1 sits on Kubernetes 1.36.6 or 1.35.10, so the pair gate refuses every pair that also plans cert-manager, and the
// allowed plans below hold the rows that move no third-party chart. 0.16.0-rc.1, 0.16.0 and 0.16.1 have every pin of
// this build's BOM: the release alone. Every plan of another kept BOM carries the release line, the two rows of the machines roll
// (kubernetes.version and kubernetes.nodeImage) and the five rows of the seed's k3s (seed.k3s, seed-k3s-job,
// seed-etcd-snapshot, seed-k3s-config, seed-k3s-binary) with images.kubeVip, which moves only together with a node
// image. Beyond those the rows differ per BOM: the tenant chart to 0.1.21 record only from every BOM below 0.14.1
// (the run writes it on the Kubernetes provider and touches no cluster); seed/pc-platform, the platform's own cluster
// chart to 0.1.19 as class chart, from 0.10.2-rc.1 to 0.11.1 (no machine is replaced, TestUpgradeRollsNoMachine);
// workload/sandbox, the sandbox chart to 0.2.6, class added from a BOM without it (which no run renders until the
// settings ask for sandboxes) and class chart from 0.12.0-rc.1 on, kept only where sandboxes are built
// (TestSandboxChartMovePlansByPlacement); and the three rows of the platform chart, moved from 0.1.3 to 0.1.4, from
// 0.12.0-rc.1 through 0.14.0. Every BOM not named below is refused by the pair gate on both cert-manager rows, with
// the gate's sentence naming this BOM's pins: cert-manager plans class chart on both clusters (v1.20.2 to v1.21.3)
// from a BOM on this build's Kubernetes pins only (0.16.0 onward); until then its upgrade waits for the BOM after
// this one. images.capmox is new in this BOM: class provider image from every kept BOM before 0.16.0-rc.1, none of
// which names one, and never refused. A newly kept BOM needs its line.
func TestPreviousBOMsMoveWithTheKubernetesBump(t *testing.T) {
	cur := embedded(t)
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	pins := []string{"/release", "/kubernetes.version", "/kubernetes.nodeImage", "/seed.k3s", "/seed-k3s-job",
		"/seed-etcd-snapshot", "/seed-k3s-config", "/seed-k3s-binary", "/images.kubeVip", "/images.clusterctl", "/images.capmox",
		"/tenantCharts.database"}
	barman, sandbox := "workload/barman-cloud", "workload/sandbox"
	stores := []string{"workload/objectstore", "workload/objectstore-internal"}
	gateway := "workload/services-gateway"
	platform := "/tenantCharts.kubernetes"
	own := []string{"seed/capi", "workload/capi-tenant", "workload/platform"}
	allowed := map[string][]string{}
	// From 0.10.2-rc.1 the platform's own cluster chart 0.1.19 moves too (seed/pc-platform); 0.10.1 is refused below.
	for _, release := range []string{
		"0.10.2-rc.1", "0.10.2", "0.11.0-rc.1", "0.11.0-rc.2", "0.11.0",
		"0.11.1-rc.1", "0.11.1-rc.2", "0.11.1-rc.3", "0.11.1-rc.4", "0.11.1-rc.5", "0.11.1",
		"0.12.0-rc.1", "0.12.0-rc.2", "0.12.0-rc.3", "0.12.0", "0.13.0-rc.1", "0.13.0-rc.2", "0.13.0", "0.14.0-rc.1", "0.14.0",
		"0.14.1-rc.1", "0.14.1", "0.14.2", "0.14.3",
		"0.15.0-rc.1", "0.15.0-rc.2", "0.15.0", "0.15.1", "0.15.2-rc.1", "0.15.2", "0.15.3-rc.1", "0.15.3",
		"0.16.0-rc.1", "0.16.0", "0.16.1",
	} {
		switch {
		case strings.HasPrefix(release, "0.10.") || strings.HasPrefix(release, "0.11."):
			allowed[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{"seed/capi", "seed/pc-platform", barman, "workload/capi-tenant"}, stores, []string{"workload/platform", gateway, sandbox})
		case strings.HasPrefix(release, "0.12.") || strings.HasPrefix(release, "0.13.") || strings.HasPrefix(release, "0.14.0"):
			// From 0.12.0-rc.1 the three platform chart rows move instead (seed/capi, workload/capi-tenant, workload/platform).
			allowed[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{"seed/capi", barman, "workload/capi-tenant"}, stores, []string{"workload/platform", gateway, sandbox})
		case strings.HasPrefix(release, "0.14."):
			// From 0.14.1 the tenant chart already is 0.1.21: only the sandbox row.
			allowed[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{barman}, stores, []string{gateway, sandbox})
		case release == "0.15.0-rc.1":
			// 0.15.0-rc.1 pins tenant chart 0.1.21 already: the database chart record, the plugin and the sandbox chart.
			allowed[release] = slices.Concat(pins, []string{barman}, stores, []string{gateway, sandbox})
		case strings.HasPrefix(release, "0.16."):
			// 0.16.0-rc.1, 0.16.0 and 0.16.1 keep this build's pins: the release line alone.
			allowed[release] = []string{"/release"}
		default:
			// From 0.15.0-rc.2 the pins are this build's but the Kubernetes ones and the sandbox chart: the pinned rows,
			// the plugin and the sandbox row.
			allowed[release] = slices.Concat(pins, []string{barman}, stores, []string{gateway, sandbox})
		}
	}
	// The pair gate's sentence, naming what this BOM also changes and the pins the other upgrade must reach first.
	gate := "not supported by this release: a third-party chart moves only in an upgrade that changes no k3s, Kubernetes " +
		"version or node image, and this one also changes kubernetes.version, kubernetes.nodeImage, seed.k3s, images.kubeVip. First finish an " +
		"upgrade to a release with this one's Kubernetes version (" + cur.Kubernetes.Version + "), k3s (" + cur.Seed.K3s.Version +
		") and node image (" + cur.Kubernetes.NodeImage.Tag + "), with that release's build, then start this one"
	seen := 0
	for _, b := range prev {
		var rows, refusedOnly []string
		for _, c := range Classify(b.BOM, cur) {
			row := c.Cluster + "/" + c.Name
			rows = append(rows, row)
			if c.Blocking != "" {
				refusedOnly = append(refusedOnly, row)
				if c.Name != "cert-manager" || c.Blocking != gate {
					t.Errorf("%s: %s refused with %q, want only cert-manager refused with the pair gate's sentence", b.Release, row, c.Blocking)
				}
			}
			if c.Name == "images.capmox" && (c.Class != ClassProviderImage || c.From != "" || c.To != cur.Images.CAPMOX || c.Stage != stageCluster || c.Blocking != "") {
				t.Errorf("%s: %s is class %s, %q to %q at stage %s (%q), want provider image from no image at stage cluster", b.Release, row, c.Class, c.From, c.To, c.Stage, c.Blocking)
			}
			if c.Name == "cert-manager" && (c.From != "v1.20.2" || c.To != "v1.21.3") {
				t.Errorf("%s: %s moves %s to %s", b.Release, row, c.From, c.To)
			}
			if c.Name == "cert-manager" && c.Blocking == "" && c.Class != ClassChart {
				t.Errorf("%s: %s is class %s, want chart", b.Release, row, c.Class)
			}
			if from := comp(t, b.BOM, ClusterSeed, ClusterName).Chart.Version; row == "seed/pc-platform" && (c.Class != ClassChart || c.From != from || c.To != "0.1.19" || c.Blocking != "") {
				t.Errorf("%s: %s is class %s and moves %s to %s (%q), want chart from %s to 0.1.19", b.Release, row, c.Class, c.From, c.To, c.Blocking, from)
			}
			if slices.Contains(own, row) {
				if from := comp(t, b.BOM, c.Cluster, c.Name).Chart.Version; c.Class != ClassChart || c.From != from || c.To != "0.1.4" || c.Blocking != "" {
					t.Errorf("%s: %s is class %s and moves %s to %s (%q), want chart from %s to 0.1.4", b.Release, row, c.Class, c.From, c.To, c.Blocking, from)
				}
			}
			if had := b.Feature(FeatureSandbox); row == "workload/sandbox" && (c.To != "0.2.6" || c.Blocking != "" ||
				(had == nil && (c.Class != ClassAdded || c.From != "" || !strings.Contains(c.Impact, "only when the settings ask for it"))) ||
				(had != nil && (c.Class != ClassChart || c.From != had.Chart.Version || !slices.Contains([]string{"0.1.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5"}, c.From) || c.Stage != stageWorkloadPlatform))) {
				t.Errorf("%s: %s is class %s, %s to %s (%q, %q), want added from a BOM without the chart and chart from 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4 or 0.2.5, to 0.2.6, not refused", b.Release, row, c.Class, c.From, c.To, c.Blocking, c.Impact)
			}
			if from := b.TenantCharts.Kubernetes.Version; c.Name == "tenantCharts.kubernetes" && (c.Class != ClassRecordOnly ||
				!strings.Contains(c.From, "/proxmox-kamaji-cluster:"+from+"@") || !strings.Contains(c.To, "/proxmox-kamaji-cluster:0.1.21@")) {
				t.Errorf("%s: %s is class %s and moves %s to %s, want record only from %s to 0.1.21", b.Release, row, c.Class, c.From, c.To, from)
			}
		}
		if want, ok := allowed[b.Release]; ok {
			seen++
			if !slices.Equal(rows, want) {
				t.Errorf("%s to %s plans %q, want %q", b.Release, cur.Release, rows, want)
			}
			continue
		}
		if b.Kubernetes.Version != "1.35.10" && b.Kubernetes.Version != "1.36.6" {
			t.Errorf("%s (Kubernetes %s) has no stated answer: add its rows to allowed", b.Release, b.Kubernetes.Version)
		}
		// Every pair a move that replaces machines plans: the gate refuses both cert-manager rows, and the pair's
		// rows begin with exactly the pinned rows of a pair that moves Kubernetes and kube-vip (this BOM), the
		// starting BOM's own rows coming after.
		if !slices.Equal(refusedOnly, []string{"seed/cert-manager", "workload/cert-manager"}) {
			t.Errorf("%s to %s refuses %q, want both cert-manager rows (the plan is %q)", b.Release, cur.Release, refusedOnly, rows)
		}
		// Rows begin with release..images.capmox and both tenant chart records; the plugin is among the starting BOM's rows.
		if len(rows) < 14 || !slices.Equal(rows[:13], slices.Concat(pins[:11], []string{platform, "/tenantCharts.database"})) || !slices.Contains(rows, barman) {
			t.Errorf("%s to %s plans %q, which does not begin with the pinned rows, the tenant charts and the plugin", b.Release, cur.Release, rows)
		}
	}
	if seen != len(allowed) {
		t.Errorf("%d of the %d BOMs named in allowed are embedded", seen, len(allowed))
	}
}

// The route the docs give the 12 kept BOMs the pair gate refuses on both cert-manager rows (those that pin v1.20.2):
// they upgrade to a release that pins v1.21.3 first, then to this BOM. From the three on Kubernetes 1.36.6 they move
// straight to 0.15.3; from the nine on 1.35.10 they move to 0.10.1 first, because a move to 0.15.3 would also change
// Kubernetes, k3s and the node image next to cert-manager and is refused like this one. This build is read as a
// release (0.16.0), so the development-BOM block does not mix in: the plan is refused on the two cert-manager rows.
func TestRefusedPreviousBOMsReachThisBOMThroughAReleaseThatPinsCertManager1213(t *testing.T) {
	cur := embedded(t)
	release := Embedded{SHA256: "this-release", BOM: copyBOM(cur)}
	release.Release = "0.16.0"
	overrideCurrent(t, release)
	allowed := func(from, to *BOM) (bool, []string) {
		var refused []string
		for _, c := range Classify(from, to) {
			if c.Blocking != "" {
				refused = append(refused, strings.TrimPrefix(c.Cluster+"/", "/")+c.Name)
			}
		}
		return len(refused) == 0, refused
	}
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	var on13510, on1366 []string
	for _, b := range prev {
		ok, refused := allowed(b.BOM, release.BOM)
		if ok {
			continue
		}
		if !slices.Equal(refused, []string{"seed/cert-manager", "workload/cert-manager"}) {
			t.Errorf("%s to this BOM is refused on %v, want the two cert-manager rows", b.Release, refused)
		}
		switch b.Kubernetes.Version {
		case "1.35.10":
			on13510 = append(on13510, b.Release)
		case "1.36.6":
			on1366 = append(on1366, b.Release)
		default:
			t.Errorf("%s (Kubernetes %s) refused: a new refused BOM needs its line in the route", b.Release, b.Kubernetes.Version)
		}
	}
	if len(on13510) != 9 || len(on1366) != 3 {
		t.Fatalf("refused BOMs: %d on 1.35.10 and %d on 1.36.6, want 9 and 3", len(on13510), len(on1366))
	}
	bom := func(release string) *BOM {
		b, ok := Lookup(previousSHA256[release])
		if !ok {
			t.Fatalf("this build does not embed the %s BOM", release)
		}
		return b.BOM
	}
	step := func(from, to *BOM) {
		t.Helper()
		if ok, refused := allowed(from, to); !ok {
			t.Fatalf("step refused on %v", refused)
		}
	}
	for _, r := range on13510 {
		step(bom(r), bom("0.10.1"))
		if ok, refused := allowed(bom(r), bom("0.10.2")); ok || len(refused) != 2 {
			t.Errorf("%s to 0.10.2 straight: allowed %v, refused %v; the route goes through 0.10.1", r, ok, refused)
		}
		if ok, refused := allowed(bom(r), bom("0.15.3")); ok || len(refused) != 2 {
			t.Errorf("%s to 0.15.3 straight: allowed %v, refused %v; the route goes through 0.10.1", r, ok, refused)
		}
		step(bom(r), bom("0.10.1"))
		step(bom("0.10.1"), bom("0.10.2"))
		step(bom("0.10.1"), bom("0.15.3"))
		step(bom("0.10.2"), bom("0.15.3"))
		step(bom("0.10.2"), release.BOM)
		step(bom("0.15.3"), release.BOM)
	}
	for _, r := range on1366 {
		step(bom(r), bom("0.15.3"))
		step(bom(r), bom("0.10.2"))
		step(bom("0.15.3"), release.BOM)
		step(bom("0.10.2"), release.BOM)
	}
	// PlanFor reports the refusal the operator sees: allowed false, the two cert-manager rows in Blocking.
	in := installed(&BOMRef{Release: "0.8.0", SHA256: previousSHA256["0.8.0"]})
	in.Spec.NodeImage.Mode = ImageBOM
	p, err := PlanFor(in, "")
	if err != nil || p.Upgrade == nil || p.Upgrade.Allowed || len(p.Upgrade.Blocking) != 2 ||
		!strings.HasPrefix(p.Upgrade.Blocking[0], "seed/cert-manager: "+later) || !strings.HasPrefix(p.Upgrade.Blocking[1], "workload/cert-manager: "+later) {
		t.Fatalf("PlanFor from 0.8.0 to a release: %+v, %v", p.Upgrade, err)
	}
	run := &Run{ID: "r"}
	err = startApply(run, in, release.SHA256, "upgrade lab to 0.16.0", "", SeedBackup{Seen: true}, RollRead{Read: true})
	var refused *UpgradeRefused
	if !errors.As(err, &refused) || len(refused.Reasons) != 2 ||
		!strings.HasPrefix(refused.Reasons[0], "seed/cert-manager: "+later) || !strings.HasPrefix(refused.Reasons[1], "workload/cert-manager: "+later) {
		t.Fatalf("starting the move from 0.8.0: %v, want UpgradeRefused on the two cert-manager rows", err)
	}
	if in.Status.TargetBOM != nil || run.BOM.Release != "" {
		t.Fatalf("a refused start records nothing: target %+v, run %+v", in.Status.TargetBOM, run)
	}
}

// nextRelease makes the build under test a release 0.9.0 whose BOM is the 0.8.1 BOM with edit applied, and answers the
// embedded 0.8.1 BOM: the pair an upgrade moves between. It starts from 0.8.1's file, not from the BOM on main, so
// the pair stays the same when main's pins move.
func nextRelease(t *testing.T, edit func(*BOM)) Embedded {
	t.Helper()
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	old, ok := Lookup(previousSHA256["0.8.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.8.1 BOM")
	}
	b := copyBOM(old.BOM)
	b.Release = "0.9.0"
	if edit != nil {
		edit(b)
	}
	overrideCurrent(t, Embedded{SHA256: cur.SHA256, BOM: b})
	return old
}

// ownCharts bumps the product's own charts as a release does: each new version lists the one it replaces.
func ownCharts(b *BOM) {
	for i := range b.Components {
		switch c := &b.Components[i]; c.Chart.Name {
		case "proxcloud-platform":
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "0.1.3", "sha256:"+strings.Repeat("c", 64), []string{"0.1.2"}
		case "proxmox-kamaji-cluster":
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "0.1.14", "sha256:"+strings.Repeat("d", 64), []string{"0.1.13"}
		}
	}
	b.TenantCharts.Kubernetes.Version, b.TenantCharts.Kubernetes.Digest = "0.1.14", "sha256:"+strings.Repeat("d", 64)
}

// newerCertManager moves both cert-manager entries as a release that read the upgrade notes and compared the render
// does: the next minor, listing the installed version in upgradeFrom (synthetic: no BOM pins v1.21.3 yet).
func newerCertManager(b *BOM) {
	for i := range b.Components {
		if c := &b.Components[i]; c.Name == "cert-manager" {
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "v1.21.3", "sha256:"+strings.Repeat("f", 64), []string{"v1.20.2"}
		}
	}
}

// The plan of 0.8.1 to a next release, as the operator reads it before starting: own charts alone are accepted, and
// cert-manager alone; another third-party chart or a node image next to them refuses the whole move, and so does a
// k3s or node image move next to cert-manager's. `go test ./internal/platformlife -run TestUpgradePlanGolden -update`
// rewrites the files.
func TestUpgradePlanGolden(t *testing.T) {
	for _, c := range []struct {
		name    string
		edit    func(*BOM)
		allowed bool
	}{
		{"0.9.0-release-only", nil, true},
		{"0.9.0-own-charts", ownCharts, true},
		{"0.9.0-seed-k3s", newerK3s("v1.35.11+k3s1"), true},
		{"0.9.0-third-party-chart", func(b *BOM) {
			ownCharts(b)
			comp(t, b, ClusterWorkload, "cilium").Chart.Version = "1.18.17"
		}, false},
		{"0.9.0-node-image", func(b *BOM) {
			ownCharts(b)
			b.Kubernetes.NodeImage.Tag, b.Kubernetes.NodeImage.Digest = "ubuntu-2604-k8s-1.35.10-20270101000000-000000000000", "sha256:"+strings.Repeat("e", 64)
		}, false},
		{"0.9.0-cert-manager", newerCertManager, true},
		{"0.9.0-cert-manager-with-k3s", func(b *BOM) { newerK3s("v1.35.11+k3s1")(b); newerCertManager(b) }, false},
		{"0.9.0-cert-manager-with-node-image", func(b *BOM) { // a rebuilt image of the same version, on the chart that can order the roll
			newerK8s(b)
			b.Kubernetes.Version, b.Kubernetes.NodeImage.Tag = "1.35.10", "ubuntu-2604-k8s-1.35.10-20270101000000-000000000000"
			newerCertManager(b)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := nextRelease(t, c.edit)
			ref := refOf(old)
			in := installed(&ref)
			in.Spec.NodeImage.Mode = ImageBOM // a roll takes the BOM's image
			p, err := PlanFor(in, "")
			if err != nil || p.Upgrade == nil || p.Upgrade.Allowed != c.allowed || p.Target != ref || len(p.Changes) != 0 {
				t.Fatalf("plan %+v upgrade %+v: %v", p, p.Upgrade, err)
			}
			if want := "upgrade lab to 0.9.0"; c.allowed != (p.Upgrade.Confirm == want) {
				t.Errorf("confirm %q", p.Upgrade.Confirm)
			}
			p.Upgrade.To.SHA256 = "" // of this build's BOM file, which is not the pair's
			raw, err := json.MarshalIndent(p.Upgrade, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden(t, filepath.Join("upgrade", "0.8.1-to-"+c.name, "plan.golden.json"), append(raw, '\n'))
		})
	}
}

// Every kind of entry this release does not move refuses the upgrade alone, with a reason that names the entry.
func TestClassifyRefuses(t *testing.T) {
	for name, edit := range map[string]func(*BOM){
		"kubernetes.version":   func(b *BOM) { b.Kubernetes.Version = "1.36.1" },
		"kubernetes.nodeImage": func(b *BOM) { b.Kubernetes.NodeImage.Digest = "sha256:" + strings.Repeat("e", 64) },
		"seed.image":           func(b *BOM) { b.Seed.Image.Digest = "sha256:" + strings.Repeat("e", 64) },
		"seed.k3s":             func(b *BOM) { b.Seed.K3s.Binary.SHA256 = strings.Repeat("e", 64) },
		"images.kubeVip":       func(b *BOM) { b.Images.KubeVip = "ghcr.io/kube-vip/kube-vip:v0.9.0@sha256:" + strings.Repeat("e", 64) },
		// A platform that runs our build of the proxmox provider does not move to a BOM without one.
		"images.capmox":              func(b *BOM) { b.Images.CAPMOX = "" },
		"capi.seed.infrastructure":   func(b *BOM) { b.CAPI.Seed.Infrastructure = "proxmox:v0.9.3" },
		"capi.workload.controlPlane": func(b *BOM) { b.CAPI.Workload.ControlPlane = "kamaji:v0.23.0" },
		"seed/argocd":                func(b *BOM) { comp(t, b, ClusterSeed, "argocd").Chart.Version = "10.14.1" },
		"workload/cnpg":              func(b *BOM) { comp(t, b, ClusterWorkload, "cnpg").Chart.Digest = "sha256:" + strings.Repeat("e", 64) },
		"workload/kamaji-etcd":       func(b *BOM) { comp(t, b, ClusterWorkload, "kamaji-etcd").Chart.Version = "0.18.2" },
		// upgradeFrom does not let a third-party chart move: only the allow-list does (thirdPartyMove).
		"workload/cilium": func(b *BOM) {
			c := comp(t, b, ClusterWorkload, "cilium")
			c.Chart.Version, c.UpgradeFrom = "1.18.17", []string{"1.18.16"}
		},
		// cert-manager moves under the rules of an own chart: a published version does not change, and the release
		// lists each version it checked.
		"seed/cert-manager": func(b *BOM) {
			comp(t, b, ClusterSeed, "cert-manager").Chart.Digest = "sha256:" + strings.Repeat("e", 64)
		},
		"workload/cert-manager": func(b *BOM) {
			c := comp(t, b, ClusterWorkload, "cert-manager")
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "v1.21.3", "sha256:"+strings.Repeat("f", 64), []string{"v1.20.3"}
		},
		// An own chart at a version the release did not list, moved to another wave, or with other values.
		"seed/pc-platform": func(b *BOM) { comp(t, b, ClusterSeed, ClusterName).Chart.Version = "0.1.14" },
		"workload/capi-tenant": func(b *BOM) {
			comp(t, b, ClusterWorkload, "capi-tenant").Chart.Digest = "sha256:" + strings.Repeat("e", 64)
		},
		"workload/platform": func(b *BOM) { comp(t, b, ClusterWorkload, "platform").Wave = 4 },
		"seed/capi":         func(b *BOM) { comp(t, b, ClusterSeed, "capi").Values = map[string]any{"a": 1} },
		"workload/metallb": func(b *BOM) {
			b.Components = slices.DeleteFunc(b.Components, func(c Component) bool { return c.Name == "metallb" })
		},
		"workload/new": func(b *BOM) {
			b.Components = append(b.Components, Component{Name: "new", Cluster: ClusterWorkload, Wave: 3, Install: InstallApplication, Namespace: "new",
				Chart: Chart{Repo: "ghcr.io/mutex-solutions/charts", Name: "new", Version: "0.1.0", Digest: "sha256:" + strings.Repeat("e", 64)}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			old := nextRelease(t, edit)
			if name == "images.capmox" { // the pin is on the installed side
				old.BOM = copyBOM(old.BOM)
				old.BOM.Images.CAPMOX = capmoxPin
				overridePrevious(t, old.Release, old)
			}
			cur, _ := Current()
			var refused []PlanChange
			for _, c := range Classify(old.BOM, cur.BOM) {
				if c.Class == ClassRefused {
					refused = append(refused, c)
				} else if c.Blocking != "" || c.Impact == "" {
					t.Errorf("a change that is not refused blocks, or says nothing of its effect: %+v", c)
				}
			}
			if len(refused) != 1 || strings.TrimPrefix(refused[0].Cluster+"/", "/")+refused[0].Name != name || !strings.HasPrefix(refused[0].Blocking, later) {
				t.Fatalf("refused: %+v", refused)
			}
			ref := refOf(old)
			_, up, err := move(installed(&ref), cur.SHA256)
			if err != nil || up.Allowed || up.Confirm != "" || len(up.Blocking) != 1 || !strings.HasPrefix(up.Blocking[0], name+": "+later) {
				t.Fatalf("move: %+v, %v", up, err)
			}
		})
	}
}

// capmoxPin is an images.capmox as a release holds it: our build of the provider version every kept BOM names.
const capmoxPin = "ghcr.io/mutex-solutions/proxcloud-capmox:v0.9.2-pc.1@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// The images of the Cluster API providers move at the provider versions the platform runs: images.capmox (the run
// sets it on the provider's Deployment) and images.clusterctl (the hook's image, which installs nothing at equal
// versions) are class provider image, block nothing, and the upgrade asks for its confirmation as any other. A
// provider version is still refused beside them (TestClassifyRefuses holds each alone).
func TestClassifyProviderImages(t *testing.T) {
	old := nextRelease(t, func(b *BOM) {
		b.Images.CAPMOX = capmoxPin
		b.Images.Clusterctl = strings.Replace(b.Images.Clusterctl, "@sha256:", "-9@sha256:", 1)
	})
	cur, _ := Current()
	rows := map[string]PlanChange{}
	for _, c := range Classify(old.BOM, cur.BOM) {
		rows[c.Name] = c
	}
	if len(rows) != 3 || rows["release"].Class != ClassRecordOnly {
		t.Fatalf("rows: %+v", rows)
	}
	for _, name := range []string{"images.capmox", "images.clusterctl"} {
		if c := rows[name]; c.Class != ClassProviderImage || c.Blocking != "" || c.Impact == "" || c.To == "" {
			t.Errorf("%s: %+v", name, c)
		}
	}
	c := rows["images.capmox"]
	if c.From != "" || c.To != capmoxPin || c.Stage != stageCluster {
		t.Errorf("images.capmox: %+v", c)
	}
	// The impact names what restarts, that the version stays, and the way back with the names of the manifest.
	for _, want := range []string{"capmox-system/capmox-controller-manager", "The provider version stays v0.9.2", "pve-manager 9.2.30", "No pod of a tenant restarts",
		"kubectl -n capmox-system set image deploy/capmox-controller-manager manager=ghcr.io/ionos-cloud/cluster-api-provider-proxmox:v0.9.2"} {
		if !strings.Contains(c.Impact, want) {
			t.Errorf("the impact of images.capmox does not say %q: %s", want, c.Impact)
		}
	}
	ref := refOf(old)
	if _, up, err := move(installed(&ref), cur.SHA256); err != nil || !up.Allowed || up.Confirm != "upgrade lab to 0.9.0" || len(up.Blocking) != 0 {
		t.Fatalf("move: %+v, %v", up, err)
	}

	// An unfinished upgrade whose target had no provider image is carried by a build whose BOM adds one: the roll
	// it began keeps its step. A provider version beside it is not carried.
	mid := Embedded{SHA256: "mid", BOM: copyBOM(old.BOM)}
	mid.BOM.Release = "0.8.2"
	if !carries(old, mid, cur) {
		t.Error("a BOM that only adds the provider images does not carry the unfinished upgrade")
	}
	other := Embedded{SHA256: "other", BOM: copyBOM(cur.BOM)}
	other.BOM.CAPI.Seed.Infrastructure = "proxmox:v0.9.3"
	if carries(old, mid, other) {
		t.Error("a BOM that changes a provider version carries the unfinished upgrade")
	}
}

// The allow-list is cert-manager's component name and chart name together: an entry with only one of the two, moved
// as cert-manager may move, is refused as any other third-party chart.
func TestOnlyCertManagerMoves(t *testing.T) {
	for name, rename := range map[string]func(*Component){
		"another component name": func(c *Component) { c.Name = "issuers" },
		"another chart name":     func(c *Component) { c.Chart.Name = "cert-manager-fork" },
	} {
		t.Run(name, func(t *testing.T) {
			old := nextRelease(t, newerCertManager)
			cur, _ := Current()
			from, curBOM := copyBOM(old.BOM), copyBOM(cur.BOM)
			for _, b := range []*BOM{from, curBOM} {
				for i := range b.Components {
					if c := &b.Components[i]; c.Cluster == ClusterWorkload && c.Name == "cert-manager" {
						rename(c)
					}
				}
			}
			classes := map[string]string{}
			for _, c := range Classify(from, curBOM) {
				classes[c.Cluster+"/"+c.Name] = c.Class + " " + c.Blocking
			}
			if classes["seed/cert-manager"] != ClassChart+" " {
				t.Errorf("seed/cert-manager: %q", classes["seed/cert-manager"])
			}
			renamed := classes["workload/issuers"] + classes["workload/cert-manager"]
			if !strings.HasPrefix(renamed, ClassRefused+" "+later+"a third-party chart is upgraded only by a later release") {
				t.Errorf("the renamed entry: %q", renamed)
			}
		})
	}
}

// move is the decision of StartRun. Without a target an apply stays on the installed BOM; with this build's BOM as
// target it starts the upgrade; once started every apply continues to the target and none goes back; a later release
// may replace the target when both the installed BOM and the unfinished target may move to its BOM.
func TestMove(t *testing.T) {
	old := nextRelease(t, ownCharts)
	cur, _ := Current()
	ref, target := refOf(old), refOf(cur)
	in := installed(&ref)
	if to, up, err := move(in, ""); err != nil || up != nil || to.SHA256 != old.SHA256 {
		t.Fatalf("no target: %+v %v", up, err)
	}
	if to, up, err := move(in, old.SHA256); err != nil || up != nil || to.SHA256 != old.SHA256 {
		t.Fatalf("the installed BOM as target: %+v %v", up, err)
	}
	if _, _, err := move(in, previousSHA256["0.8.0"]); !errors.Is(err, ErrBadTarget) {
		t.Fatalf("another embedded BOM as target: %v", err)
	}
	to, up, err := move(in, cur.SHA256)
	if err != nil || to.SHA256 != cur.SHA256 || !up.Allowed || up.InProgress || up.Confirm != "upgrade lab to 0.9.0" || up.From != ref || up.To != target {
		t.Fatalf("the upgrade: %+v %v", up, err)
	}
	// Started: Retry (no target) goes on to the target without a confirmation, and the way back is refused.
	in.Status.TargetBOM = &target
	if to, up, err := move(in, ""); err != nil || to.SHA256 != cur.SHA256 || !up.Allowed || !up.InProgress || up.Confirm != "" {
		t.Fatalf("Retry of a started upgrade: %+v %v", up, err)
	}
	var refused *UpgradeRefused
	if _, _, err := move(in, old.SHA256); !errors.As(err, &refused) || !strings.Contains(err.Error(), "does not go back") {
		t.Fatalf("back to the installed BOM: %v", err)
	}
	if p, err := PlanFor(in, ""); err != nil || p.Target != target || p.Upgrade == nil || !p.Upgrade.InProgress || p.Replacement != nil || len(p.Blocking) != 0 {
		t.Fatalf("the plan of a started upgrade: %+v %v", p, err)
	}

	// A release 0.9.1 replaces the unfinished target 0.9.0 (here: the embedded 0.8.0 BOM stands for it, being a BOM
	// this build embeds). Its charts must list the versions of both: the installed ones and the unfinished target's.
	mid, _ := Lookup(previousSHA256["0.8.0"])
	midRef := refOf(mid)
	in.Status.TargetBOM = &midRef
	if _, up, err := move(in, cur.SHA256); err != nil || !up.Allowed || up.InProgress || up.Confirm == "" {
		t.Fatalf("a later release over an unfinished target it may replace: %+v %v", up, err)
	}
	// The plan carries both: the unfinished move, which an apply without a target continues, and the move to this
	// build's BOM in its place, with the phrase that starts it.
	if p, err := PlanFor(in, ""); err != nil || p.Target != midRef || p.Upgrade == nil || !p.Upgrade.InProgress || p.Upgrade.To != midRef ||
		p.Replacement == nil || !p.Replacement.Allowed || p.Replacement.InProgress || p.Replacement.To != target || p.Replacement.Confirm != "upgrade lab to 0.9.0" {
		t.Fatalf("the plan over an unfinished target of an earlier build: %+v %v", p, err)
	}
	comp(t, cur.BOM, ClusterWorkload, "cilium").Chart.Version = "1.18.17"
	if _, up, err := move(in, cur.SHA256); err != nil || up.Allowed || len(up.Blocking) != 2 || !strings.HasPrefix(up.Blocking[1], "from the unfinished target 0.8.0: workload/cilium") {
		t.Fatalf("a later release that may not replace the target: %+v %v", up, err)
	}
	// Going on to a target already started is never refused, whatever the classifier says of the pair now.
	in.Status.TargetBOM = &target
	if _, up, err := move(in, ""); err != nil || !up.Allowed || !up.InProgress || len(up.Blocking) != 0 {
		t.Fatalf("Retry of a started upgrade the classifier would refuse now: %+v %v", up, err)
	}
}

// A development BOM is never a target: no later build embeds it (Previous holds releases only), so the platform could
// be applied by that one build alone. The pair on main is such a pair.
func TestADevelopmentBOMIsNoTarget(t *testing.T) {
	old := nextRelease(t, func(b *BOM) { b.Release = "0.9.0-dev" })
	cur, _ := Current()
	ref := refOf(old)
	_, up, err := move(installed(&ref), cur.SHA256)
	if err != nil || up.Allowed || len(up.Blocking) != 1 || !strings.Contains(up.Blocking[0], "development BOM") {
		t.Fatalf("%+v %v", up, err)
	}
}

// A release candidate's BOM is a release BOM, so it is a target: the build after it embeds it as a previous BOM
// (TestEveryReleaseHasItsPreviousBOM), and the candidate is how a lab drills the upgrade before the release.
func TestAReleaseCandidateIsATarget(t *testing.T) {
	old := nextRelease(t, func(b *BOM) { ownCharts(b); b.Release = "0.9.0-rc.1" })
	cur, _ := Current()
	ref := refOf(old)
	_, up, err := move(installed(&ref), cur.SHA256)
	if err != nil || !up.Allowed || len(up.Blocking) != 0 || up.Confirm != "upgrade lab to 0.9.0-rc.1" {
		t.Fatalf("%+v %v", up, err)
	}
}

// A platform installed before the rule existed (0.8.x): the plan of an apply and the plan of the upgrade both list the
// cluster firewall rule the run writes in stage 3 (production upgrade of 2026-11-19: the run wrote it, the plan did
// not name it). With the rule in place, or unreadable, the plan is the BOMs' alone; nothing is listed before an install.
func TestPlanListsTheAPIRuleARunWrites(t *testing.T) {
	old := nextRelease(t, nil)
	ref := refOf(old)
	in := validInstallation(t)
	in.ID, in.Status.BOM = "pi-1", &ref
	f := &preflightPVE{}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	portal := &pve.Service{C: f.client(t, srv.URL, pve.DefaultPlatformTokenID)}
	ctx := context.Background()
	plan := func(in *Installation) Plan {
		t.Helper()
		p, err := PlanFor(in, "")
		if err != nil {
			t.Fatal(err)
		}
		p.ListAPIAccess(ctx, in, portal)
		return p
	}

	p := plan(in)
	if len(p.Changes) != 1 || p.Changes[0].Name != "pve-api-rule" || p.Changes[0].Class != ClassSite || p.Changes[0].Stage != StageSeedVM ||
		!strings.Contains(p.Changes[0].To, pve.APIAccessComment(in.ID)) || len(p.Blocking) != 0 {
		t.Fatalf("the apply's plan: %+v", p.Changes)
	}
	if p.Upgrade == nil || !p.Upgrade.Allowed || len(p.Upgrade.Changes) != 2 || p.Upgrade.Changes[1] != p.Changes[0] {
		t.Fatalf("the upgrade's plan: %+v", p.Upgrade)
	}
	p.Upgrade.To.SHA256 = "" // of this build's BOM file, which is not the pair's
	raw, err := json.MarshalIndent(p.Upgrade, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, filepath.Join("upgrade", "0.8.1-to-0.9.0-release-only-no-api-rule", "plan.golden.json"), append(raw, '\n'))

	fresh := *in
	fresh.Status.BOM = nil
	if p := plan(&fresh); slices.ContainsFunc(p.Changes, func(c PlanChange) bool { return c.Name == "pve-api-rule" }) {
		t.Errorf("before the install: %+v", p.Changes)
	}
	f.extra = map[string]string{"/cluster/firewall/rules": "!"}
	if p := plan(in); len(p.Changes) != 0 || len(p.Upgrade.Changes) != 1 {
		t.Errorf("rules that cannot be read: %+v", p)
	}
	src, dest, port := in.APIAccess()
	b, _ := json.Marshal([]pve.FirewallRule{pve.APIAccessRule(in.ID, src, dest, port)})
	f.extra["/cluster/firewall/rules"] = string(b)
	if p := plan(in); len(p.Changes) != 0 || len(p.Upgrade.Changes) != 1 {
		t.Errorf("the rule in place: %+v", p)
	}
	if len(f.writes) != 0 {
		t.Errorf("the plan wrote: %v", f.writes)
	}
}

// The barman-cloud plugin is added as class added only when it lands in the cnpg component's own namespace from the
// BOM; another namespace (or a BOM without cnpg) refuses it, and the impact names the component's namespace.
func TestBarmanCloudAdditionRequiresCnpgNamespace(t *testing.T) {
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	// A target BOM without the plugin is the "before": an upgrade that adds it.
	base := copyBOM(cur.BOM)
	base.Components = slices.DeleteFunc(base.Components, func(c Component) bool { return c.Name == barmanCloud && c.Cluster == ClusterWorkload })
	added := func(t *testing.T, mutate func(*Component)) PlanChange {
		t.Helper()
		to := copyBOM(cur.BOM)
		mutate(comp(t, to, ClusterWorkload, barmanCloud))
		for _, c := range Classify(base, to) {
			if c.Name == barmanCloud && c.Cluster == ClusterWorkload {
				return c
			}
		}
		t.Fatalf("no plan row for %s", barmanCloud)
		return PlanChange{}
	}
	// The BOM's own component: added, and the impact names cnpg's namespace from the component.
	cnpgNS := comp(t, cur.BOM, ClusterWorkload, "cnpg").Namespace
	good := added(t, func(*Component) {})
	if good.Class != ClassAdded || !strings.Contains(good.Impact, cnpgNS) {
		t.Fatalf("barman-cloud added: %+v", good)
	}
	// Another namespace is not an addition this release knows: it refuses it.
	bad := added(t, func(c *Component) { c.Namespace = "other-ns" })
	if bad.Class != ClassRefused || bad.Blocking == "" {
		t.Fatalf("barman-cloud in another namespace: %+v", bad)
	}
	// A BOM whose cnpg lives elsewhere makes the plugin's namespace mismatch too.
	to := copyBOM(cur.BOM)
	comp(t, to, ClusterWorkload, "cnpg").Namespace = "elsewhere"
	refused := false
	for _, c := range Classify(base, to) {
		if c.Name == barmanCloud && c.Cluster == ClusterWorkload {
			refused = c.Class == ClassRefused
		}
	}
	if !refused {
		t.Fatal("barman-cloud outside cnpg's namespace was not refused")
	}
}

// The object store pair and the gateway that fronts them are the added rows of an upgrade to a BOM that declares them:
// class added, rendered only with spec.objectStore, and nothing else of the move restarts another component's pods.
// The waves put the stores after cilium and proxmox-csi and the gateway after both stores.
func TestObjectStoreAdditionsPlan(t *testing.T) {
	// This build is read as a release (0.16.0), so the development-BOM block does not mix in: the move is planned.
	curEmb, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	cur := copyBOM(curEmb.BOM)
	cur.Release = "0.16.0"
	overrideCurrent(t, Embedded{SHA256: curEmb.SHA256, BOM: cur})
	without := withoutStores(t, cur)
	// The "from" platform is one installed by a release before it, on the same Kubernetes pins.
	from := copyBOM(without)
	from.Release = "0.15.3"
	ref := BOMRef{Release: from.Release, SHA256: "before-stores"}
	overridePrevious(t, from.Release, Embedded{SHA256: ref.SHA256, BOM: from})
	in := installed(&ref)
	in.Spec.NodeImage.Mode = ImageBOM
	p, err := PlanFor(in, "")
	if err != nil || p.Upgrade == nil || !p.Upgrade.Allowed || len(p.Upgrade.Blocking) != 0 {
		t.Fatalf("the move to the store declaration: %+v, %v", p.Upgrade, err)
	}
	rows := map[string]PlanChange{}
	var added []string
	for _, c := range p.Upgrade.Changes {
		rows[c.Cluster+"/"+c.Name] = c
		if c.Class != ClassAdded {
			continue
		}
		added = append(added, c.Cluster+"/"+c.Name)
		if c.From != "" || c.To == "" || c.Stage != stageWorkloadPlatform || c.Wave == nil ||
			!strings.Contains(c.Impact, "only when the settings ask for it") || !strings.Contains(c.Impact, "spec.objectStore") ||
			!strings.Contains(c.Impact, "No pod of a tenant restarts and no machine is replaced") {
			t.Errorf("%s added: %+v", c.Cluster+"/"+c.Name, c)
		}
	}
	if len(added) != 3 || !slices.Contains(added, "workload/objectstore") || !slices.Contains(added, "workload/objectstore-internal") || !slices.Contains(added, "workload/services-gateway") {
		t.Fatalf("added rows %v, want the pair and the gateway", added)
	}
	cilium, csi := comp(t, without, ClusterWorkload, "cilium"), comp(t, without, ClusterWorkload, "proxmox-csi")
	tenant, internal, gateway := comp(t, cur, ClusterWorkload, objectStoreTenant), comp(t, cur, ClusterWorkload, objectStoreInternal), comp(t, cur, ClusterWorkload, servicesGateway)
	if tenant.Wave <= cilium.Wave || tenant.Wave <= csi.Wave || internal.Wave <= cilium.Wave || internal.Wave <= csi.Wave {
		t.Errorf("stores (waves %d, %d) must follow cilium (%d) and proxmox-csi (%d)", tenant.Wave, internal.Wave, cilium.Wave, csi.Wave)
	}
	if gateway.Wave <= max(tenant.Wave, internal.Wave) {
		t.Errorf("gateway wave %d must follow both stores (%d, %d)", gateway.Wave, tenant.Wave, internal.Wave)
	}
	// A gateway declaration without the stores is refused by Validate.
	bad := copyBOM(cur)
	bad.Components = slices.DeleteFunc(bad.Components, func(c Component) bool { return c.Feature == FeatureObjectStore })
	if err := bad.Validate(); err == nil {
		t.Fatal("a gateway with no stores validated")
	}
}
