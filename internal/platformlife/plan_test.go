package platformlife

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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

// thirdPartyRow reports whether row is of an allow-listed third-party chart (thirdPartyMoves), by its cluster and
// component name.
func thirdPartyRow(row string) bool {
	cluster, name, _ := strings.Cut(row, "/")
	return slices.ContainsFunc(thirdPartyMoves, func(m thirdPartyChart) bool { return m.cluster == cluster && m.name == name })
}

// thirdPartyRefused reports whether c is a refused row of an allow-listed third-party chart: the pair gate turns every
// third-party row of a pair that changes k3s, Kubernetes or the node image into one.
func thirdPartyRefused(c PlanChange) bool {
	return c.Blocking != "" && thirdPartyRow(c.Cluster+"/"+c.Name)
}

// The answer for each previous BOM by name, while this build's BOM names Kubernetes 1.36.8, k3s v1.36.8+k3s1, the
// 1.36.8 node image and kube-vip v1.3.2 (the pins of the 0.16.0 BOM) and moves eight third-party rows: cert-manager
// v1.21.3 -> v1.21.4 on both clusters, cilium 1.18.16 -> 1.19.12, proxmox-csi 0.5.15 -> 0.5.17, cnpg 0.29.1 -> 0.29.2,
// kamaji-crds and kamaji 26.11.2-edge -> 26.12.4-edge and kamaji-etcd 0.18.1 -> 0.19.0. barman-cloud stays at 0.8.1: a
// new plugin would restart every database with backups (its row is there only from a BOM that has none, class added). Only
// a BOM with this build's Kubernetes pins may make that move: 0.16.0-rc.1, 0.16.0 and 0.16.1. 0.17.0-rc.1, 0.17.0 and 0.17.1 have
// every pin of this build's BOM: the release alone. The plan of the three is
// the release, images.clusterctl and images.capmox (from -pc.1), the rows of the cluster and database charts, the eight rows as class chart, the platform chart's three, the services gateway, the sandbox chart and workload/mariadb-operator, which this BOM adds (class added from every
// kept BOM, rendered only with mariadb in spec.databases.engines; the pair gate holds back moves, not additions). Every
// other kept BOM is on Kubernetes 1.36.6 or 1.35.10 and is refused on exactly those rows: the pair gate's sentence names what else the pair changes and the pins the other upgrade must
// reach first, which are those of 0.16.0. The 12 that pin cert-manager v1.20.2 (0.8.0 to 0.10.1 and their candidates)
// are told on the two cert-manager rows that the release did not check a move from v1.20.2, and get the gate's sentence
// on the others.
//
// The other rows of a refused plan are the ones the pair has all the same, and rows names them per release: the release
// line, the two rows of the machines roll (kubernetes.version and kubernetes.nodeImage) and the five rows of the seed's
// k3s with images.kubeVip, images.clusterctl and images.capmox (class provider image, from no image). Beyond those they
// differ per BOM: the tenant chart to 0.2.1 record only and seed/pc-platform, the platform's
// own cluster chart to 0.2.1 as class chart (no machine is replaced, TestUpgradeRollsNoMachine), from every BOM; workload/sandbox, the sandbox chart to 0.2.7, class added
// from a BOM without it and class chart from 0.12.0-rc.1 on (TestSandboxChartMovePlansByPlacement); and the three rows of
// the platform chart, to 0.1.5, from every BOM. A newly kept BOM needs its line.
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
	gateway, engine := "workload/services-gateway", "workload/mariadb-operator"
	platform := "/tenantCharts.kubernetes"
	own := []string{"seed/capi", "workload/capi-tenant", "workload/platform"}
	// The platform cluster's rows of wave 0 and 1, in the BOM's order, and Kamaji's of wave 2 before the stores'.
	early := []string{"workload/cilium", "workload/cert-manager", "workload/cnpg", barman, "workload/proxmox-csi"}
	kamaji := []string{"workload/kamaji-crds", "workload/kamaji-etcd"}
	moves := slices.DeleteFunc(slices.Concat([]string{"seed/cert-manager"}, early, kamaji, []string{"workload/kamaji"}), func(r string) bool { return r == barman })
	stores = slices.Concat(kamaji, stores, []string{"workload/kamaji"})
	rows := map[string][]string{}
	// The platform's own cluster chart moves from every one of them; 0.10.1 is refused below.
	platformCluster := "seed/pc-platform"
	for _, release := range []string{
		"0.10.2-rc.1", "0.10.2", "0.11.0-rc.1", "0.11.0-rc.2", "0.11.0",
		"0.11.1-rc.1", "0.11.1-rc.2", "0.11.1-rc.3", "0.11.1-rc.4", "0.11.1-rc.5", "0.11.1",
		"0.12.0-rc.1", "0.12.0-rc.2", "0.12.0-rc.3", "0.12.0", "0.13.0-rc.1", "0.13.0-rc.2", "0.13.0", "0.14.0-rc.1", "0.14.0",
		"0.14.1-rc.1", "0.14.1", "0.14.2", "0.14.3",
		"0.15.0-rc.1", "0.15.0-rc.2", "0.15.0", "0.15.1", "0.15.2-rc.1", "0.15.2", "0.15.3-rc.1", "0.15.3",
		"0.16.0-rc.1", "0.16.0", "0.16.1", "0.17.0-rc.1", "0.17.0", "0.17.1",
	} {
		switch {
		case strings.HasPrefix(release, "0.17."):
			// 0.17.0-rc.1, 0.17.0 and 0.17.1 keep this build's pins: the release line alone.
			rows[release] = []string{"/release"}
		case strings.HasPrefix(release, "0.16."):
			// The Kubernetes pins are this build's: the release line, the two images of the machine provider, the tenant
			// charts, the third-party charts, the product's own charts, the component this BOM adds and the sandbox chart.
			rows[release] = slices.Concat([]string{"/release", "/images.clusterctl", "/images.capmox", platform, "/tenantCharts.database", "seed/cert-manager", "seed/capi", platformCluster},
				slices.DeleteFunc(slices.Clone(early), func(r string) bool { return r == barman }), []string{"workload/capi-tenant"}, kamaji, []string{"workload/kamaji", "workload/platform", gateway, engine, sandbox})
		default:
			rows[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{"seed/cert-manager", "seed/capi", platformCluster}, early, []string{"workload/capi-tenant"}, stores, []string{"workload/platform", gateway, engine, sandbox})
		}
	}
	// The pair gate's sentence, naming what this BOM also changes and the pins the other upgrade must reach first.
	gate := "not supported by this release: a third-party chart moves only in an upgrade that changes no k3s, Kubernetes " +
		"version or node image, and this one also changes kubernetes.version, kubernetes.nodeImage, seed.k3s, images.kubeVip. First finish an " +
		"upgrade to a release with this one's Kubernetes version (" + cur.Kubernetes.Version + "), k3s (" + cur.Seed.K3s.Version +
		") and node image (" + cur.Kubernetes.NodeImage.Tag + "), with that release's build, then start this one"
	seen := 0
	for _, b := range prev {
		var got, refused, moved []string
		for _, c := range Classify(b.BOM, cur) {
			row := c.Cluster + "/" + c.Name
			got = append(got, row)
			if thirdPartyRow(row) && c.Class != ClassAdded { // the pair gate holds a move back, not an addition (barman-cloud, mariadb-operator)
				moved = append(moved, row)
				if from, to := comp(t, b.BOM, c.Cluster, c.Name).Chart.Version, comp(t, cur, c.Cluster, c.Name).Chart.Version; c.From != from || c.To != to || c.Blocking == "" && c.Class != ClassChart {
					t.Errorf("%s: %s is class %s and moves %s to %s, want chart from %s to %s", b.Release, row, c.Class, c.From, c.To, from, to)
				}
			}
			if c.Blocking != "" {
				refused = append(refused, row)
				want := gate
				if c.Name == "cert-manager" && c.From == "v1.20.2" {
					want = "not supported by this release: version v1.20.2 is not in upgradeFrom of v1.21.4: the release did not check this move. " +
						"It checked the move from v1.21.3: first finish an upgrade to a release that pins such a version, with that release's build, then start this one"
				}
				if c.Blocking != want {
					t.Errorf("%s: %s refused with %q, want %q", b.Release, row, c.Blocking, want)
				}
			}
			if c.Name == "images.capmox" && (c.Class != ClassProviderImage || c.From != b.Images.CAPMOX || c.To != cur.Images.CAPMOX || c.Stage != stageCluster || c.Blocking != "") {
				t.Errorf("%s: %s is class %s, %q to %q at stage %s (%q), want provider image from %q at stage cluster", b.Release, row, c.Class, c.From, c.To, c.Stage, c.Blocking, b.Images.CAPMOX)
			}
			if row == engine && (c.Class != ClassAdded || c.Blocking != "" || c.From != "" || c.Stage != stageWorkloadPlatform || !strings.Contains(c.Impact, "feature db-mariadb, spec.databases")) {
				t.Errorf("%s: %s is class %s from %q (%q, %q), want added, only for settings that ask for it", b.Release, row, c.Class, c.From, c.Blocking, c.Impact)
			}
			if from := comp(t, b.BOM, ClusterSeed, ClusterName).Chart.Version; row == "seed/pc-platform" && (c.Class != ClassChart || c.From != from || c.To != "0.2.1" || c.Blocking != "") {
				t.Errorf("%s: %s is class %s and moves %s to %s (%q), want chart from %s to 0.2.1", b.Release, row, c.Class, c.From, c.To, c.Blocking, from)
			}
			if slices.Contains(own, row) {
				if from := comp(t, b.BOM, c.Cluster, c.Name).Chart.Version; c.Class != ClassChart || c.From != from || c.To != "0.1.5" || c.Blocking != "" {
					t.Errorf("%s: %s is class %s and moves %s to %s (%q), want chart from %s to 0.1.5", b.Release, row, c.Class, c.From, c.To, c.Blocking, from)
				}
			}
			if had := b.Feature(FeatureSandbox); row == "workload/sandbox" && (c.To != "0.2.7" || c.Blocking != "" ||
				(had == nil && (c.Class != ClassAdded || c.From != "" || !strings.Contains(c.Impact, "only when the settings ask for it"))) ||
				(had != nil && (c.Class != ClassChart || c.From != had.Chart.Version || !slices.Contains([]string{"0.1.0", "0.2.1", "0.2.2", "0.2.3", "0.2.4", "0.2.5", "0.2.6"}, c.From) || c.Stage != stageWorkloadPlatform))) {
				t.Errorf("%s: %s is class %s, %s to %s (%q, %q), want added from a BOM without the chart and chart from 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4, 0.2.5 or 0.2.6, to 0.2.7, not refused", b.Release, row, c.Class, c.From, c.To, c.Blocking, c.Impact)
			}
			if from := b.TenantCharts.Kubernetes.Version; c.Name == "tenantCharts.kubernetes" && (c.Class != ClassRecordOnly ||
				!strings.Contains(c.From, "/proxmox-kamaji-cluster:"+from+"@") || !strings.Contains(c.To, "/proxmox-kamaji-cluster:0.2.1@")) {
				t.Errorf("%s: %s is class %s and moves %s to %s, want record only from %s to 0.2.1", b.Release, row, c.Class, c.From, c.To, from)
			}
		}
		want := moves
		if strings.HasPrefix(b.Release, "0.17.") { // this build's pins
			want = nil
		}
		if !slices.Equal(moved, want) {
			t.Errorf("%s to %s moves the third-party rows %q, want %q", b.Release, cur.Release, moved, want)
		}
		if b.Kubernetes == cur.Kubernetes {
			if len(refused) != 0 {
				t.Errorf("%s to %s is refused on %q, and has this BOM's Kubernetes pins", b.Release, cur.Release, refused)
			}
		} else if !slices.Equal(refused, moves) {
			t.Errorf("%s to %s is refused on %q, want exactly %q", b.Release, cur.Release, refused, moves)
		}
		if want, ok := rows[b.Release]; ok {
			seen++
			if !slices.Equal(got, want) {
				t.Errorf("%s to %s plans %q, want %q", b.Release, cur.Release, got, want)
			}
			continue
		}
		if comp(t, b.BOM, ClusterSeed, "cert-manager").Chart.Version != "v1.20.2" {
			t.Errorf("%s (Kubernetes %s) has no stated answer: add its rows", b.Release, b.Kubernetes.Version)
		}
		// Rows begin with release..images.capmox and both tenant chart records; the plugin is among the starting BOM's rows.
		if len(got) < 14 || !slices.Equal(got[:13], slices.Concat(pins[:11], []string{platform, "/tenantCharts.database"})) || !slices.Contains(got, barman) {
			t.Errorf("%s to %s plans %q, which does not begin with the pinned rows, the tenant charts and the plugin", b.Release, cur.Release, got)
		}
	}
	if seen != len(rows) {
		t.Errorf("%d of the %d BOMs named in rows are embedded", seen, len(rows))
	}
}

// movedThirdParty is the rows "cluster/name" of the allow-listed third-party charts (thirdPartyMoves) whose chart
// version differs between from and to, in to's component order: the rows the pair gate turns into refused ones
// whenever the pair also has a seed or machines row.
func movedThirdParty(from, to *BOM) []string {
	var out []string
	for i := range to.Components {
		t := &to.Components[i]
		if !thirdPartyMove(t) {
			continue
		}
		for j := range from.Components {
			if f := &from.Components[j]; f.Cluster == t.Cluster && f.Name == t.Name && f.Chart.Version != t.Chart.Version {
				out = append(out, t.Cluster+"/"+t.Name)
			}
		}
	}
	return out
}

// The route the docs give every kept BOM this build refuses: to a BOM with this build's Kubernetes pins and the
// third-party charts this BOM moves from (0.16.0; 0.16.0-rc.1 here, which has its pins), then to this one. The 32 that
// pin cert-manager v1.21.3 (0.10.2-rc.1 to 0.15.3) move to 0.16.0 directly. The 12 that pin v1.20.2 upgrade to a
// release that pins v1.21.3 before it: the three on Kubernetes 1.36.6 straight to 0.15.3, the nine on 1.35.10 to 0.10.1
// first, because a move to 0.15.3 would also change Kubernetes, k3s and the node image next to cert-manager. This build
// is read as a release (0.17.0), so the development-BOM block does not mix in.
func TestRefusedPreviousBOMsReachThisBOMThrough0160(t *testing.T) {
	cur := embedded(t)
	release := Embedded{SHA256: "this-release", BOM: copyBOM(cur)}
	release.Release = "0.17.0"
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
	var on13510, on1366, pinned []string // pinned: cert-manager v1.21.3
	for _, b := range prev {
		ok, refused := allowed(b.BOM, release.BOM)
		if ok {
			continue
		}
		// Every allow-listed third-party row the pair moves is refused, and nothing else.
		want := movedThirdParty(b.BOM, release.BOM)
		if !slices.Equal(refused, want) || !slices.Contains(refused, "seed/cert-manager") || !slices.Contains(refused, "workload/cert-manager") {
			t.Errorf("%s to this BOM is refused on %v, want the allow-listed third-party rows the pair moves %v (cert-manager's among them)", b.Release, refused, want)
		}
		switch v := comp(t, b.BOM, ClusterSeed, "cert-manager").Chart.Version; {
		case v == "v1.21.3" && b.Kubernetes.Version == "1.36.6":
			pinned = append(pinned, b.Release)
		case b.Kubernetes.Version == "1.35.10":
			on13510 = append(on13510, b.Release)
		case b.Kubernetes.Version == "1.36.6":
			on1366 = append(on1366, b.Release)
		default:
			t.Errorf("%s (Kubernetes %s) refused: a new refused BOM needs its line in the route", b.Release, b.Kubernetes.Version)
		}
	}
	if len(on13510) != 9 || len(on1366) != 3 || len(pinned) != 32 {
		t.Fatalf("refused BOMs: %d on 1.35.10, %d on 1.36.6 and %d with cert-manager v1.21.3, want 9, 3 and 32", len(on13510), len(on1366), len(pinned))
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
	last := bom("0.16.0-rc.1")
	step(last, release.BOM)
	for _, r := range pinned {
		step(bom(r), last)
	}
	for _, r := range on13510 {
		if ok, refused := allowed(bom(r), bom("0.10.2")); ok || len(refused) == 0 {
			t.Errorf("%s to 0.10.2 straight: allowed %v, refused %v; the route goes through 0.10.1", r, ok, refused)
		}
		if ok, refused := allowed(bom(r), bom("0.15.3")); ok || len(refused) == 0 {
			t.Errorf("%s to 0.15.3 straight: allowed %v, refused %v; the route goes through 0.10.1", r, ok, refused)
		}
		step(bom(r), bom("0.10.1"))
		step(bom("0.10.1"), bom("0.10.2"))
		step(bom("0.10.1"), bom("0.15.3"))
	}
	for _, r := range on1366 {
		step(bom(r), bom("0.15.3"))
		step(bom(r), bom("0.10.2"))
		if ok, refused := allowed(bom(r), last); ok || len(refused) == 0 {
			t.Errorf("%s to 0.16.0 straight: allowed %v, refused %v; the route goes through 0.15.3", r, ok, refused)
		}
	}
	// PlanFor reports the refusal the operator sees: allowed false, the allow-listed third-party rows the pair moves
	// in Blocking.
	in := installed(&BOMRef{Release: "0.8.0", SHA256: previousSHA256["0.8.0"]})
	in.Spec.NodeImage.Mode = ImageBOM
	p, err := PlanFor(in, "")
	wantRefused := movedThirdParty(bom("0.8.0"), release.BOM)
	if err != nil || p.Upgrade == nil || p.Upgrade.Allowed || len(p.Upgrade.Blocking) != len(wantRefused) ||
		!slices.ContainsFunc(p.Upgrade.Blocking, func(b string) bool { return strings.HasPrefix(b, "seed/cert-manager: "+later) }) ||
		!slices.ContainsFunc(p.Upgrade.Blocking, func(b string) bool { return strings.HasPrefix(b, "workload/cert-manager: "+later) }) {
		t.Fatalf("PlanFor from 0.8.0 to a release: %+v, %v", p.Upgrade, err)
	}
	run := &Run{ID: "r"}
	err = startApply(run, in, release.SHA256, "upgrade lab to 0.17.0", "", SeedBackup{Seen: true}, RollRead{Read: true})
	var refused *UpgradeRefused
	if !errors.As(err, &refused) || len(refused.Reasons) != len(wantRefused) ||
		!slices.ContainsFunc(refused.Reasons, func(b string) bool { return strings.HasPrefix(b, "seed/cert-manager: "+later) }) ||
		!slices.ContainsFunc(refused.Reasons, func(b string) bool { return strings.HasPrefix(b, "workload/cert-manager: "+later) }) {
		t.Fatalf("starting the move from 0.8.0: %v, want UpgradeRefused on the allow-listed third-party rows %v", err, wantRefused)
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

// newerCilium moves the platform cluster's cilium as a release that read the pair and compared the render does: the
// next patch, listing the installed version in upgradeFrom.
func newerCilium(b *BOM) {
	c := compBOM(b, ClusterWorkload, "cilium")
	c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "1.18.17", "sha256:"+strings.Repeat("f", 64), []string{"1.18.16"}
}

// compBOM is b's component on cluster with name, without a *testing.T.
func compBOM(b *BOM, cluster, name string) *Component {
	for i := range b.Components {
		if c := &b.Components[i]; c.Cluster == cluster && c.Name == name {
			return c
		}
	}
	panic("no component " + cluster + "/" + name)
}

// newerThirdParty moves every allow-listed third-party chart except cert-manager, each to a synthetic next version
// listing the installed one in upgradeFrom: the move an upgrade makes when the BOM pins the charts' next versions.
// barman-cloud too, where b has it: the BOMs before 0.16.0 have not. mariadb-operator is not here: no kept BOM has it
// (TestDatabaseOperatorMove).
func newerThirdParty(b *BOM) {
	for _, m := range []struct{ cluster, name, version string }{
		{ClusterWorkload, "cilium", "1.18.17"},
		{ClusterWorkload, "cnpg", "0.29.2"},
		{ClusterWorkload, barmanCloud, "0.9.0"},
		{ClusterWorkload, "kamaji-crds", "26.12.3-edge"},
		{ClusterWorkload, "kamaji", "26.12.3-edge"},
		{ClusterWorkload, "kamaji-etcd", "0.19.0"},
		{ClusterWorkload, "proxmox-csi", "0.5.17"},
	} {
		if m.name == barmanCloud && !slices.ContainsFunc(b.Components, func(c Component) bool { return c.Name == barmanCloud }) {
			continue
		}
		c := compBOM(b, m.cluster, m.name)
		c.UpgradeFrom = []string{c.Chart.Version}
		c.Chart.Version, c.Chart.Digest = m.version, "sha256:"+strings.Repeat("f", 64)
	}
}

// The plan of 0.8.1 to a next release, as the operator reads it before starting: own charts alone are accepted, and
// an allow-listed third-party chart (thirdPartyMoves) at a version that lists the installed one in upgradeFrom;
// another third-party chart or a node image next to them refuses the whole move, and so does a k3s or node image move
// next to a third-party chart's. `go test ./internal/platformlife -run TestUpgradePlanGolden -update` rewrites the
// files.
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
			newerCilium(b)
		}, true},
		{"0.9.0-third-party-charts", func(b *BOM) {
			ownCharts(b)
			newerThirdParty(b)
		}, true},
		{"0.9.0-third-party-not-allowed", func(b *BOM) {
			ownCharts(b)
			c := comp(t, b, ClusterWorkload, "metallb")
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "0.16.3", "sha256:"+strings.Repeat("f", 64), []string{"0.16.2"}
		}, false},
		{"0.9.0-third-party-chart-with-k3s", func(b *BOM) { newerK3s("v1.35.11+k3s1")(b); newerCilium(b) }, false},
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
		// A third-party chart not on the allow-list (thirdPartyMoves) is refused whatever its entry lists.
		"workload/argocd": func(b *BOM) {
			c := comp(t, b, ClusterWorkload, "argocd")
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "10.14.1", "sha256:"+strings.Repeat("f", 64), []string{"10.14.0"}
		},
		// An allow-listed third-party chart moves under the rules of an own chart: the installed version must be in
		// upgradeFrom, and values change only by the pair's sanctioned delta (thirdPartyDeltas).
		"workload/cilium": func(b *BOM) {
			c := comp(t, b, ClusterWorkload, "cilium")
			c.Chart.Version, c.Chart.Digest = "1.18.17", "sha256:"+strings.Repeat("f", 64)
		},
		"workload/kamaji": func(b *BOM) {
			c := comp(t, b, ClusterWorkload, "kamaji")
			c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "26.12.3-edge", "sha256:"+strings.Repeat("f", 64), []string{"26.11.2-edge"}
			c.Values = map[string]any{"datastore": map[string]any{"defragmentation": map[string]any{"schedule": "0 3 * * 0"}}}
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
const capmoxPin = "ghcr.io/mutex-solutions/proxcloud-capmox:v0.9.2-pc.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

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
	// The release row is in every plan, so it carries what the run does whatever the BOMs hold (providerRoom).
	for _, want := range []string{"restarts the Cluster API providers for Proxmox and for Kamaji once", "under " + providerMemory, "start when none is being made"} {
		if !strings.Contains(rows["release"].Impact, want) {
			t.Errorf("the impact of the release does not say %q: %s", want, rows["release"].Impact)
		}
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
	// From one build to a later one: what the later one adds, and the way back to the one that runs.
	pc1, pc2 := copyBOM(cur.BOM), copyBOM(cur.BOM)
	pc1.Images.CAPMOX, pc2.Images.CAPMOX = "ghcr.io/mutex-solutions/proxcloud-capmox:v0.9.2-pc.1@sha256:1", "ghcr.io/mutex-solutions/proxcloud-capmox:v0.9.2-pc.2@sha256:2"
	if got := capmoxSwapImpact(pc1, pc2); !strings.Contains(got, "It also deletes no VM that is not the machine's") || !strings.Contains(got, "manager="+pc1.Images.CAPMOX+". ") {
		t.Errorf("the impact from build 1 to build 2: %s", got)
	}
	upstream := copyBOM(cur.BOM)
	upstream.Images.CAPMOX = ""
	if got := capmoxSwapImpact(upstream, pc1); strings.Contains(got, "It also deletes") || !strings.Contains(c.Impact, "It also deletes") {
		t.Errorf("only build 2 looks before it deletes: %s", got)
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

// The allow-list (thirdPartyMoves) is the cluster, the component name and the chart name together: an entry with
// another of the three, moved as the allow-listed chart may move, is refused as any other third-party chart.
func TestThirdPartyMoveAllowList(t *testing.T) {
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
	// A chart of the allow-list on the other cluster: cilium moves on the platform cluster only, not on the seed.
	old := nextRelease(t, newerCilium)
	cur, _ := Current()
	from, curBOM := copyBOM(old.BOM), copyBOM(cur.BOM)
	cilium := comp(t, curBOM, ClusterWorkload, "cilium")
	seedCopy := *cilium
	seedCopy.Cluster, seedCopy.Namespace = ClusterSeed, "kube-system"
	curBOM.Components = append(curBOM.Components, seedCopy)
	from.Components = append(from.Components, func() Component { c := seedCopy; c.Chart = comp(t, from, ClusterWorkload, "cilium").Chart; return c }())
	classes := map[string]string{}
	for _, c := range Classify(from, curBOM) {
		classes[c.Cluster+"/"+c.Name] = c.Class + " " + c.Blocking
	}
	if classes["workload/cilium"] != ClassChart+" " {
		t.Errorf("workload/cilium: %q", classes["workload/cilium"])
	}
	if got := classes["seed/cilium"]; !strings.HasPrefix(got, ClassRefused+" "+later+"a third-party chart is upgraded only by a later release") {
		t.Errorf("a seed cilium is not a move the allow-list names: %q", got)
	}
}

// Every allow-listed third-party chart (thirdPartyMoves) moves as class chart in its wave, by the rules of an own
// chart: the installed version in upgradeFrom. Each names itself in its impact; cert-manager keeps its measured one.
func TestThirdPartyMovesPlan(t *testing.T) {
	// From 0.16.0-rc.1, the first kept BOM with barman-cloud, with cert-manager put back to the version it moves from.
	kept, ok := Lookup(previousSHA256["0.16.0-rc.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.16.0-rc.1 BOM")
	}
	from, to := copyBOM(kept.BOM), copyBOM(kept.BOM)
	for _, cluster := range []string{ClusterSeed, ClusterWorkload} {
		comp(t, from, cluster, "cert-manager").Chart.Version = "v1.20.2"
	}
	newerThirdParty(to)
	newerCertManager(to)
	if err := to.Validate(); err != nil {
		t.Fatalf("the target BOM: %v", err)
	}
	rows := map[string]PlanChange{}
	for _, c := range Classify(from, to) {
		rows[c.Cluster+"/"+c.Name] = c
	}
	for _, m := range thirdPartyMoves {
		if m.name == "mariadb-operator" {
			continue // no earlier BOM has it, so no pair moves it yet: TestDatabaseOperatorMove
		}
		row := rows[m.cluster+"/"+m.name]
		if row.Class != ClassChart || row.Blocking != "" || row.From == "" || row.To == "" || row.Wave == nil ||
			row.Stage != map[string]string{ClusterSeed: stageSeedPlatform, ClusterWorkload: stageWorkloadPlatform}[m.cluster] {
			t.Errorf("%s/%s (%s): %+v", m.cluster, m.name, m.chart, row)
			continue
		}
		if m.chart == "cert-manager" && row.Impact != certManagerImpact {
			t.Errorf("%s/%s keeps its measured impact", m.cluster, m.name)
		}
		if m.chart != "cert-manager" && (!strings.HasPrefix(row.Impact, m.name+" moves to the new chart version.") || !strings.Contains(row.Impact, "no seed backup is needed")) {
			t.Errorf("%s/%s impact: %q", m.cluster, m.name, row.Impact)
		}
		// The row says itself what restarts (below), or names the release notes for it.
		_, says := thirdPartyRestarts[m.chart]
		if m.chart != "cert-manager" && strings.Contains(row.Impact, "What the move restarts, and what stops meanwhile, is in the notes of this release") == says {
			t.Errorf("%s/%s impact does not say what restarts: %q", m.cluster, m.name, row.Impact)
		}
	}
	// What an operator must know before confirming: which databases restart, that the CRDs go first and stay, and what
	// stops while Cilium and the CSI driver are replaced.
	for name, want := range map[string][]string{
		"cilium":      {"DNS lookups through Cilium's DNS proxy fail there"},
		"proxmox-csi": {"A mounted volume stays mounted"},
		"cnpg":        {"no pod is created again", "open connections stay", "with several instances, switches to a replica"},
		barmanCloud:   {"RESTARTS EVERY PostgreSQL and FerretDB database with backups turned on", "takes no writes for seconds", "applications must reconnect", "A database without backups does not restart"},
		"kamaji-crds": {"before the kamaji controller", "nothing restarts for this row", "never prunes"},
		"kamaji":      {"The Kamaji controller restarts", "after its CRDs (kamaji-crds) are in", "keep serving", "none restarts", "konnectivity"},
		"kamaji-etcd": {"first grows to three", "one at a time, each only when all are healthy", "On a site that keeps one member (etcdMembers: 1) the API server of EVERY tenant cluster fails", "Pods that run in the tenant clusters are not touched", "keeps its volume and etcd's users", "tell the tenants"},
	} {
		for _, w := range want {
			if got := rows["workload/"+name].Impact; !strings.Contains(got, w) {
				t.Errorf("the impact of %s does not say %q: %s", name, w, got)
			}
		}
	}
	if crds, kamaji := rows["workload/kamaji-crds"], rows["workload/kamaji"]; crds.Wave == nil || kamaji.Wave == nil || *crds.Wave >= *kamaji.Wave {
		t.Errorf("the controller would start without its CRDs: %+v, %+v", crds, kamaji)
	}
	// A chart not on the allow-list beside the allowed ones: refused, and named as not in the allow-list.
	old := nextRelease(t, func(b *BOM) {
		newerCilium(b)
		c := comp(t, b, ClusterWorkload, "metallb")
		c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "0.16.3", "sha256:"+strings.Repeat("f", 64), []string{"0.16.2"}
	})
	cur, _ := Current()
	var refused []PlanChange
	for _, c := range Classify(old.BOM, cur.BOM) {
		if c.Class == ClassRefused {
			refused = append(refused, c)
		}
	}
	if len(refused) != 1 || refused[0].Name != "metallb" || !strings.Contains(refused[0].Blocking, thirdPartyNames()) {
		t.Fatalf("refused: %+v", refused)
	}
}

// The impact of cnpg and docs/managed-services.md say that a database with several instances switches to a replica at a
// planned restart: an existing one because the run sets it (shortDatabaseStops), a new one because the database chart does.
func TestDatabasePrimaryUpdateMethod(t *testing.T) {
	for _, f := range []string{"postgresql/cluster.yaml", "ferretdb/cnpg-cluster.yaml"} {
		b, err := os.ReadFile("../../deploy/charts/database-cluster/templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(b), "primaryUpdate") != 1 || !strings.Contains(string(b), "\n  primaryUpdateMethod: switchover\n") {
			t.Errorf("%s updates the primary in another way: correct thirdPartyRestarts (plan.go) and docs/managed-services.md", f)
		}
	}
}

// The sanctioned values delta (thirdPartyDeltas) is a NEW mechanism, not an existing key: a third-party move changes
// no values unless the table has a row for the pair (cluster, component, chart, installed and target versions). With
// a row, the target entry must carry exactly the installed values with the delta laid over them (applyValuesDelta:
// a leaf replaces the installed one, so the next hop carries the next value; nil removes a key) and nothing else: a
// key the row does not name, or a value the row does not give, is refused.
func TestThirdPartyValuesDelta(t *testing.T) {
	seed, ok := Lookup(previousSHA256["0.8.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.8.1 BOM")
	}
	from := copyBOM(seed.BOM)
	fromCilium := comp(t, from, ClusterWorkload, "cilium")
	fromCilium.Values = map[string]any{"operator": map[string]any{"replicas": 1}}
	to := copyBOM(from)
	target := comp(t, to, ClusterWorkload, "cilium")
	target.Chart.Version, target.Chart.Digest, target.UpgradeFrom = "1.18.17", "sha256:"+strings.Repeat("f", 64), []string{"1.18.16"}
	target.Values = map[string]any{"operator": map[string]any{"replicas": 1}, "upgradeCompatibility": "1.18"}
	rowOf := func(name string, b *BOM) PlanChange {
		for _, c := range Classify(from, b) {
			if c.Cluster == ClusterWorkload && c.Name == name {
				return c
			}
		}
		t.Fatalf("no %s row", name)
		return PlanChange{}
	}
	// No row for the pair yet: the values change is refused.
	if c := rowOf("cilium", to); c.Class != ClassRefused || !strings.Contains(c.Blocking, "values changed") {
		t.Fatalf("without a delta row: %+v", c)
	}
	// With the row for this pair, the delta the target entry carries is allowed.
	saved := thirdPartyDeltas
	t.Cleanup(func() { thirdPartyDeltas = saved })
	ciliumRow := thirdPartyChart{ClusterWorkload, "cilium", "cilium"}
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.18.16", "1.18.17", map[string]any{"upgradeCompatibility": "1.18"}}}
	if c := rowOf("cilium", to); c.Class != ClassChart || c.Blocking != "" {
		t.Fatalf("with the delta row: %+v", c)
	}
	// A value the row does not name is still refused.
	other := copyBOM(to)
	comp(t, other, ClusterWorkload, "cilium").Values = map[string]any{"operator": map[string]any{"replicas": 1}, "upgradeCompatibility": "1.18", "extra": true}
	if c := rowOf("cilium", other); c.Class != ClassRefused {
		t.Errorf("a value not in the delta: %+v", c)
	}
	rowOfBOM := func(f, b *BOM, name string) PlanChange {
		for _, c := range Classify(f, b) {
			if c.Cluster == ClusterWorkload && c.Name == name {
				return c
			}
		}
		t.Fatalf("no %s row", name)
		return PlanChange{}
	}
	// A second hop: the installed entry carries the value the previous move's delta wrote ("1.18"), and this
	// pair's row lays "1.19" over it. The delta replaces the installed leaf; the move is allowed.
	hopFrom := copyBOM(to)
	hop := copyBOM(to)
	fromHop := comp(t, hopFrom, ClusterWorkload, "cilium")
	fromHop.Chart.Version, fromHop.Chart.Digest, fromHop.UpgradeFrom = "1.19.12", "sha256:"+strings.Repeat("d", 64), []string{"1.18.17"}
	next := comp(t, hop, ClusterWorkload, "cilium")
	next.Chart.Version, next.Chart.Digest, next.UpgradeFrom, next.Values = "1.20.6", "sha256:"+strings.Repeat("f", 64), []string{"1.19.12"}, map[string]any{"operator": map[string]any{"replicas": 1}, "upgradeCompatibility": "1.19"}
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.19.12", "1.20.6", map[string]any{"upgradeCompatibility": "1.19"}}}
	if c := rowOfBOM(hopFrom, hop, "cilium"); c.Class != ClassChart || c.Blocking != "" {
		t.Errorf("a second hop that replaces the installed upgradeCompatibility: %+v", c)
	}
	// The previous pair's row does not sanction this pair.
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.18.16", "1.18.17", map[string]any{"upgradeCompatibility": "1.18"}}}
	if c := rowOfBOM(hopFrom, hop, "cilium"); c.Class != ClassRefused {
		t.Errorf("the previous pair's delta on another pair: %+v", c)
	}
	// A nil in the delta removes an installed key: the target without it is allowed, with it is refused.
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.19.12", "1.20.6", map[string]any{"upgradeCompatibility": nil}}}
	if c := rowOfBOM(hopFrom, hop, "cilium"); c.Class != ClassRefused {
		t.Errorf("a nil delta with the key still in the target: %+v", c)
	}
	gone := copyBOM(hop)
	comp(t, gone, ClusterWorkload, "cilium").Values = map[string]any{"operator": map[string]any{"replicas": 1}}
	if c := rowOfBOM(hopFrom, gone, "cilium"); c.Class != ClassChart || c.Blocking != "" {
		t.Errorf("a delta that removes an installed key: %+v", c)
	}
	// A delta that removes the last installed key: the target entry carries no values (nil) or {}; both are allowed.
	only := copyBOM(from)
	comp(t, only, ClusterWorkload, "cilium").Values = map[string]any{"upgradeCompatibility": "1.18"}
	onlyTo := copyBOM(only)
	ot := comp(t, onlyTo, ClusterWorkload, "cilium")
	ot.Chart.Version, ot.Chart.Digest, ot.UpgradeFrom, ot.Values = "1.18.17", "sha256:"+strings.Repeat("f", 64), []string{"1.18.16"}, nil
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.18.16", "1.18.17", map[string]any{"upgradeCompatibility": nil}}}
	if c := rowOfBOM(only, onlyTo, "cilium"); c.Class != ClassChart || c.Blocking != "" {
		t.Errorf("a delta that removes the only installed key, target without values: %+v", c)
	}
	ot.Values = map[string]any{}
	if c := rowOfBOM(only, onlyTo, "cilium"); c.Class != ClassChart || c.Blocking != "" {
		t.Errorf("a delta that removes the only installed key, target with empty values: %+v", c)
	}
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.18.16", "1.18.17", map[string]any{"upgradeCompatibility": "1.18"}}}
	// A row for another installed version does not apply.
	thirdPartyDeltas = []thirdPartyDelta{{ciliumRow, "1.17.0", "1.18.17", map[string]any{"upgradeCompatibility": "1.18"}}}
	if c := rowOf("cilium", to); c.Class != ClassRefused {
		t.Errorf("a delta row for another installed version: %+v", c)
	}
	// A row for another chart does not apply, though the chart is on the allow-list.
	thirdPartyDeltas = []thirdPartyDelta{{thirdPartyChart{ClusterWorkload, "cnpg", "cloudnative-pg"}, "1.18.16", "1.18.17", map[string]any{"upgradeCompatibility": "1.18"}}}
	if c := rowOf("cilium", to); c.Class != ClassRefused {
		t.Errorf("a delta row of another chart: %+v", c)
	}
	// A chart not on the allow-list is never given a delta.
	thirdPartyDeltas = []thirdPartyDelta{{thirdPartyChart{ClusterWorkload, "metallb", "metallb"}, "0.16.2", "0.16.3", map[string]any{"a": 1}}}
	mb := copyBOM(from)
	metallb := comp(t, mb, ClusterWorkload, "metallb")
	metallb.Chart.Version, metallb.Chart.Digest, metallb.UpgradeFrom, metallb.Values = "0.16.3", "sha256:"+strings.Repeat("f", 64), []string{"0.16.2"}, map[string]any{"a": 1}
	if c := rowOf("metallb", mb); c.Class != ClassRefused {
		t.Errorf("a delta for a chart not on the allow-list: %+v", c)
	}
}

// The values change the Kamaji move needs (#1094: the chart's default limits, 200m CPU and 100Mi memory, restart the
// controller in a loop once a tenant cluster exists): a nested delta of resources and telemetry, for one pair of
// versions, over an installed entry without values and over one with nested values, whose other keys stay. The whole
// nested map must be the sanctioned one, and the Application then carries it next to the values the run adds.
func TestKamajiNestedValuesDelta(t *testing.T) {
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	// Decoded from YAML, as the BOM entry is: the types must equal the Go literal's of the row.
	const values = "{resources: {limits: {cpu: '1', memory: 1Gi}, requests: {cpu: 100m, memory: 128Mi}}, telemetry: {disabled: true}}"
	next := func(values, version string) *BOM {
		b := copyBOM(cur.BOM)
		for _, name := range []string{"kamaji-crds", "kamaji"} {
			c := comp(t, b, ClusterWorkload, name)
			c.UpgradeFrom = []string{c.Chart.Version}
			c.Chart.Version, c.Chart.Digest = version, "sha256:"+strings.Repeat("f", 64)
		}
		c := comp(t, b, ClusterWorkload, "kamaji")
		c.Values = nil
		if err := yaml.Unmarshal([]byte(values), &c.Values); err != nil {
			t.Fatal(err)
		}
		return b
	}
	from := copyBOM(cur.BOM)
	comp(t, from, ClusterWorkload, "kamaji").Values = nil // whatever main pins by then
	installed := comp(t, from, ClusterWorkload, "kamaji").Chart.Version
	rowOf := func(b *BOM) PlanChange {
		for _, c := range Classify(from, b) {
			if c.Cluster == ClusterWorkload && c.Name == "kamaji" {
				return c
			}
		}
		t.Fatal("no kamaji row")
		return PlanChange{}
	}
	const version = "99.1.1-edge"
	target := next(values, version)
	saved := thirdPartyDeltas
	t.Cleanup(func() { thirdPartyDeltas = saved })
	thirdPartyDeltas = nil
	if c := rowOf(target); c.Class != ClassRefused || !strings.Contains(c.Blocking, "values changed") {
		t.Fatalf("without a row: %+v", c)
	}
	thirdPartyDeltas = []thirdPartyDelta{{thirdPartyChart{ClusterWorkload, "kamaji", "kamaji"}, installed, version, map[string]any{
		"resources": map[string]any{"limits": map[string]any{"cpu": "1", "memory": "1Gi"}, "requests": map[string]any{"cpu": "100m", "memory": "128Mi"}},
		"telemetry": map[string]any{"disabled": true},
	}}}
	if c := rowOf(target); c.Class != ClassChart || c.Blocking != "" {
		t.Fatalf("with the row: %+v", c)
	}
	for name, b := range map[string]*BOM{
		"another nested leaf value": next(strings.Replace(values, "1Gi", "100Mi", 1), version),
		"a nested key too many":     next(strings.Replace(values, "disabled: true", "disabled: true, extra: 1", 1), version),
		"a nested key missing":      next(strings.Replace(values, ", memory: 128Mi", "", 1), version),
		"another pair of versions":  next(values, "99.1.2-edge"),
	} {
		if c := rowOf(b); c.Class != ClassRefused {
			t.Errorf("%s: %+v", name, c)
		}
	}
	// Over an installed entry that already carries nested values, the row names one leaf and its siblings, at every
	// level, stay: a target that lost one of them is refused.
	comp(t, from, ClusterWorkload, "kamaji").Values = map[string]any{"resources": map[string]any{
		"limits": map[string]any{"cpu": "200m", "memory": "100Mi"}, "requests": map[string]any{"cpu": "100m"}}}
	thirdPartyDeltas = []thirdPartyDelta{{thirdPartyChart{ClusterWorkload, "kamaji", "kamaji"}, installed, version, map[string]any{
		"resources": map[string]any{"limits": map[string]any{"memory": "1Gi"}},
	}}}
	if c := rowOf(next("{resources: {limits: {cpu: 200m, memory: 1Gi}, requests: {cpu: 100m}}}", version)); c.Class != ClassChart || c.Blocking != "" {
		t.Errorf("one leaf over installed nested values: %+v", c)
	}
	for _, lost := range []string{
		"{resources: {limits: {memory: 1Gi}, requests: {cpu: 100m}}}",
		"{resources: {limits: {cpu: 200m, memory: 1Gi}}}",
		"{resources: {limits: {memory: 1Gi}}}",
	} {
		if c := rowOf(next(lost, version)); c.Class != ClassRefused {
			t.Errorf("a target that lost an installed sibling, %s: %+v", lost, c)
		}
	}
	apps, err := Applications(target.For(Spec{}), renderInput())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(apps, func(a map[string]any) bool { return str(a, "metadata", "name") == ClusterName+"-kamaji" })
	got := dig(apps[i], "spec", "source", "helm", "valuesObject")
	if dig(got, "resources", "limits", "cpu") != "1" || dig(got, "resources", "requests", "memory") != "128Mi" || dig(got, "telemetry", "disabled") != true ||
		dig(got, "kamaji-etcd", "deploy") != false {
		t.Errorf("the Application's values: %v", got)
	}
}

// A third-party operator chart (the database engines' operators) marked with a feature is added to an installed
// platform as class added when it is on the allow-list (thirdPartyMoves), as a feature component of ours is; one not
// on the allow-list is still refused, and so is a third-party chart added without a feature.
func TestThirdPartyFeatureAddition(t *testing.T) {
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	const name = "mariadb-operator"
	to, from := cur.BOM, copyBOM(cur.BOM)
	from.Components = slices.DeleteFunc(from.Components, func(c Component) bool { return c.Name == name })
	rowOf := func(b *BOM) PlanChange {
		rows := Classify(from, b)
		if len(rows) != 1 || rows[0].Name != name {
			t.Fatalf("want one row for %s: %+v", name, rows)
		}
		return rows[0]
	}
	// On the allow-list: added, rendered only for its feature.
	if c := rowOf(to); c.Class != ClassAdded || c.Blocking != "" || c.From != "" || c.To != comp(t, to, ClusterWorkload, name).Chart.Version ||
		!strings.Contains(c.Impact, "only when the settings ask for it (feature db-mariadb, spec.databases)") {
		t.Fatalf("an allow-listed third-party feature chart added: %+v", c)
	}
	// Without a feature it is refused as any addition.
	unmarked := copyBOM(to)
	comp(t, unmarked, ClusterWorkload, name).Feature = ""
	if c := rowOf(unmarked); c.Class != ClassRefused {
		t.Errorf("an allow-listed third-party chart added without a feature: %+v", c)
	}
	// Not on the allow-list: refused.
	saved := thirdPartyMoves
	t.Cleanup(func() { thirdPartyMoves = saved })
	thirdPartyMoves = slices.DeleteFunc(slices.Clone(saved), func(m thirdPartyChart) bool { return m.name == name })
	if c := rowOf(to); c.Class != ClassRefused || !strings.Contains(c.Blocking, "added to an installed platform") {
		t.Fatalf("a third-party feature chart not on the allow-list: %+v", c)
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
