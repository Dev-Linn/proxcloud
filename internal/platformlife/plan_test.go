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
// 1.36.8 node image and kube-vip v1.3.2 and moves cert-manager v1.20.2 -> v1.21.3: every kept BOM before 0.16.0-rc.1
// sits on Kubernetes 1.36.6 or 1.35.10, so the pair gate refuses every pair that also plans cert-manager, and the
// allowed plans below hold the rows that move no third-party chart. 0.16.0-rc.1, 0.16.0 and 0.16.1 have every pin of
// this build's BOM: the release and workload/mariadb-operator, which this BOM adds (class added from every kept BOM, rendered only with
// mariadb in spec.databases.engines; the pair gate holds back moves, not additions). (When a pin release moves an allow-listed third-party chart, as cilium, cnpg, kamaji,
// kamaji-etcd or proxmox-csi on the platform cluster, tests to a BOM with this build's Kubernetes pins gain its rows
// as class chart and every pair that replaces machines refuses them with the gate's sentence: the checks below
// accept either without naming the chart, and allowed names the exact rows per release.) Every plan of another
// kept BOM carries the release line, the two rows of the machines roll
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
	gateway, engine := "workload/services-gateway", "workload/mariadb-operator"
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
			allowed[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{"seed/capi", "seed/pc-platform", barman, "workload/capi-tenant"}, stores, []string{"workload/platform", gateway, engine, sandbox})
		case strings.HasPrefix(release, "0.12.") || strings.HasPrefix(release, "0.13.") || strings.HasPrefix(release, "0.14.0"):
			// From 0.12.0-rc.1 the three platform chart rows move instead (seed/capi, workload/capi-tenant, workload/platform).
			allowed[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{"seed/capi", barman, "workload/capi-tenant"}, stores, []string{"workload/platform", gateway, engine, sandbox})
		case strings.HasPrefix(release, "0.14."):
			// From 0.14.1 the tenant chart already is 0.1.21: only the sandbox row.
			allowed[release] = slices.Concat(pins[:11], []string{platform}, pins[11:], []string{barman}, stores, []string{gateway, engine, sandbox})
		case release == "0.15.0-rc.1":
			// 0.15.0-rc.1 pins tenant chart 0.1.21 already: the database chart record, the plugin and the sandbox chart.
			allowed[release] = slices.Concat(pins, []string{barman}, stores, []string{gateway, engine, sandbox})
		case strings.HasPrefix(release, "0.16."):
			// 0.16.0-rc.1, 0.16.0 and 0.16.1 keep this build's pins: the release line and the component this BOM adds.
			allowed[release] = []string{"/release", engine}
		default:
			// From 0.15.0-rc.2 the pins are this build's but the Kubernetes ones and the sandbox chart: the pinned rows,
			// the plugin and the sandbox row.
			allowed[release] = slices.Concat(pins, []string{barman}, stores, []string{gateway, engine, sandbox})
		}
	}
	// The pair gate's sentence, naming what this BOM also changes and the pins the other upgrade must reach first.
	gate := "not supported by this release: a third-party chart moves only in an upgrade that changes no k3s, Kubernetes " +
		"version or node image, and this one also changes kubernetes.version, kubernetes.nodeImage, seed.k3s, images.kubeVip. First finish an " +
		"upgrade to a release with this one's Kubernetes version (" + cur.Kubernetes.Version + "), k3s (" + cur.Seed.K3s.Version +
		") and node image (" + cur.Kubernetes.NodeImage.Tag + "), with that release's build, then start this one"
	seen := 0
	for _, b := range prev {
		var rows, refusedOnly, thirdPartyRows []string
		for _, c := range Classify(b.BOM, cur) {
			row := c.Cluster + "/" + c.Name
			rows = append(rows, row)
			if thirdPartyRow(row) && c.Class != ClassAdded { // the pair gate holds a move back, not an addition
				thirdPartyRows = append(thirdPartyRows, row)
			}
			if c.Blocking != "" {
				refusedOnly = append(refusedOnly, row)
				if !thirdPartyRefused(c) || c.Blocking != gate {
					t.Errorf("%s: %s refused with %q, want only an allow-listed third-party row refused with the pair gate's sentence", b.Release, row, c.Blocking)
				}
			}
			if c.Name == "images.capmox" && (c.Class != ClassProviderImage || c.From != "" || c.To != cur.Images.CAPMOX || c.Stage != stageCluster || c.Blocking != "") {
				t.Errorf("%s: %s is class %s, %q to %q at stage %s (%q), want provider image from no image at stage cluster", b.Release, row, c.Class, c.From, c.To, c.Stage, c.Blocking)
			}
			if row == engine && (c.Class != ClassAdded || c.Blocking != "" || c.From != "" || c.Stage != stageWorkloadPlatform || !strings.Contains(c.Impact, "feature db-mariadb, spec.databases")) {
				t.Errorf("%s: %s is class %s from %q (%q, %q), want added, only for settings that ask for it", b.Release, row, c.Class, c.From, c.Blocking, c.Impact)
			}
			if thirdPartyRow(row) && row != engine && row != "seed/cert-manager" && row != "workload/cert-manager" &&
				(c.Blocking == "" && c.Class != ClassChart || c.From != comp(t, b.BOM, c.Cluster, c.Name).Chart.Version || c.To != comp(t, cur, c.Cluster, c.Name).Chart.Version) {
				t.Errorf("%s: %s is class %s and moves %s to %s, want chart from the BOM's version to this BOM's", b.Release, row, c.Class, c.From, c.To)
			}
			if row == "seed/cert-manager" || row == "workload/cert-manager" {
				if c.From != "v1.20.2" || c.To != "v1.21.3" {
					t.Errorf("%s: %s moves %s to %s", b.Release, row, c.From, c.To)
				}
				if c.Blocking == "" && c.Class != ClassChart {
					t.Errorf("%s: %s is class %s, want chart", b.Release, row, c.Class)
				}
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
		// Every pair a move that replaces machines plans: the gate refuses every allow-listed third-party row (today
		// both cert-manager rows), and the pair's rows begin with exactly the pinned rows of a pair that moves
		// Kubernetes and kube-vip (this BOM), the starting BOM's own rows coming after.
		if !slices.Equal(refusedOnly, thirdPartyRows) || !slices.Contains(refusedOnly, "seed/cert-manager") || !slices.Contains(refusedOnly, "workload/cert-manager") {
			t.Errorf("%s to %s refuses %q, want every allow-listed third-party row of the pair %q (the plan is %q)", b.Release, cur.Release, refusedOnly, thirdPartyRows, rows)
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

// The route the docs give the 12 kept BOMs the pair gate refuses on both cert-manager rows (those that pin v1.20.2):
// they upgrade to a release that pins v1.21.3 first, then to this BOM. From the three on Kubernetes 1.36.6 they move
// straight to 0.15.3; from the nine on 1.35.10 they move to 0.10.1 first, because a move to 0.15.3 would also change
// Kubernetes, k3s and the node image next to cert-manager and is refused like this one. This build is read as a
// release (0.16.0), so the development-BOM block does not mix in: the plan is refused on the allow-listed
// third-party rows the pair moves (today the two cert-manager rows).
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
		// Every allow-listed third-party row the pair moves is refused, and nothing else (unless the review of the
		// route below adds a non-third-party refusal, which no kept BOM has today).
		want := movedThirdParty(b.BOM, release.BOM)
		if !slices.Equal(refused, want) || !slices.Contains(refused, "seed/cert-manager") || !slices.Contains(refused, "workload/cert-manager") {
			t.Errorf("%s to this BOM is refused on %v, want the allow-listed third-party rows the pair moves %v (cert-manager's among them)", b.Release, refused, want)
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
		if ok, refused := allowed(bom(r), bom("0.10.2")); ok || len(refused) == 0 {
			t.Errorf("%s to 0.10.2 straight: allowed %v, refused %v; the route goes through 0.10.1", r, ok, refused)
		}
		if ok, refused := allowed(bom(r), bom("0.15.3")); ok || len(refused) == 0 {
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
	// PlanFor reports the refusal the operator sees: allowed false, the allow-listed third-party rows the pair moves
	// in Blocking (today the two cert-manager rows).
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
	err = startApply(run, in, release.SHA256, "upgrade lab to 0.16.0", "", SeedBackup{Seen: true}, RollRead{Read: true})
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
func newerThirdParty(b *BOM) {
	for _, m := range []struct{ cluster, name, version string }{
		{ClusterWorkload, "cilium", "1.18.17"},
		{ClusterWorkload, "cnpg", "0.29.2"},
		{ClusterWorkload, "kamaji", "26.12.3-edge"},
		{ClusterWorkload, "kamaji-etcd", "0.19.0"},
		{ClusterWorkload, "proxmox-csi", "0.5.17"},
	} {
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
	old := nextRelease(t, func(b *BOM) { newerThirdParty(b); newerCertManager(b) })
	cur, _ := Current()
	rows := map[string]PlanChange{}
	for _, c := range Classify(old.BOM, cur.BOM) {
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
	}
	// A chart not on the allow-list beside the allowed ones: refused, and named as not in the allow-list.
	old = nextRelease(t, func(b *BOM) {
		newerCilium(b)
		c := comp(t, b, ClusterWorkload, "metallb")
		c.Chart.Version, c.Chart.Digest, c.UpgradeFrom = "0.16.3", "sha256:"+strings.Repeat("f", 64), []string{"0.16.2"}
	})
	cur, _ = Current()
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
