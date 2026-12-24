package templateupdates

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

func osPayload() VMPayload {
	return VMPayload{Version: 1, Package: "proxcloud-vm-debian-13", Tag: "debian-13-os-20261111000000-aaaaaaaaaaaa", Digest: dg('9'),
		OS: "debian-13", Variant: "os", BuildVersion: "20261111000000", ServiceID: "svc", Node: "pve1"}
}

func k8sPayload() VMPayload {
	return VMPayload{Version: 1, Package: "proxcloud-vm-ubuntu-2604-k8s", Tag: "ubuntu-2604-k8s-1.35.10-20261112010203-cccccccccccc", Digest: dg('8'),
		OS: "ubuntu-2604", Variant: "kubernetes", KubernetesVersion: "1.35.10", BuildVersion: "20261112010203", ServiceID: "svc", Node: "pve1"}
}

// Publish turns a staged import into exactly the tags pve.DiscoverTemplates and build.py read, with
// the catalog tags leading (installer selectors sort by the tag string); idempotent.
func TestPublishedTagsOS(t *testing.T) {
	p := osPayload()
	got := publishedTags(TemplateTags(p), p)
	if !strings.HasPrefix(got, "proxcloud;pc-public;pc-img-debian-13;pc-v-202611110000;") {
		t.Fatalf("lead: %s", got)
	}
	if !sameTags(got, "proxcloud;pc-public;pc-img-debian-13;pc-v-202611110000;pc-src-999999999999;pc-tu-import") {
		t.Fatalf("published tags: %s", got)
	}
	if publishedTags(got, p) != got {
		t.Fatal("publish is not idempotent")
	}
	rows := pve.DiscoverTemplates([]pve.ClusterResource{{Type: "qemu", VMID: 9300, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Tags: got}})
	if len(rows) != 1 || rows[0].Slug != "debian-13" || rows[0].Copies["pve1"].Version != "202611110000" {
		t.Fatalf("discovery: %+v", rows)
	}
}

// A Kubernetes node image is never a tenant catalog entry, staged or published.
func TestPublishedTagsK8sNeverInTenantCatalog(t *testing.T) {
	p := k8sPayload()
	got := publishedTags(TemplateTags(p), p)
	if strings.Contains(got, "pc-public") || strings.Contains(got, "pc-img-") || !hasTagValue(got, TagK8sPublished) || !hasTagValue(got, "pc-v-202611120102") {
		t.Fatalf("k8s published tags: %s", got)
	}
	if rows := pve.DiscoverTemplates([]pve.ClusterResource{{Type: "qemu", VMID: 9300, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Tags: got}}); len(rows) != 0 {
		t.Fatalf("k8s image in the tenant catalog: %+v", rows)
	}
	if !isPublished(got, "kubernetes") || isPublished(got, "os") {
		t.Fatal("isPublished")
	}
}

// Withdraw takes the template out of every catalog and every pc-img- selector, keeps it, and is
// sticky: pc-public put back by hand does not bring it back into DiscoverTemplates.
func TestWithdrawnTags(t *testing.T) {
	p := osPayload()
	pub := publishedTags(TemplateTags(p), p)
	w := withdrawnTags(pub)
	if strings.Contains(w, "pc-public") || strings.Contains(w, "pc-img-") || !hasTagValue(w, pve.TagTemplateWithdrawn) || !hasTagValue(w, TagImport) || !hasTagValue(w, "pc-src-999999999999") {
		t.Fatalf("withdrawn: %s", w)
	}
	if withdrawnTags(w) != w {
		t.Fatal("withdraw is not idempotent")
	}
	readded := w + ";pc-public;pc-img-debian-13"
	if rows := pve.DiscoverTemplates([]pve.ClusterResource{{Type: "qemu", VMID: 9300, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Tags: readded}}); len(rows) != 0 {
		t.Fatalf("a withdrawn template re-entered the catalog: %+v", rows)
	}
	// A legacy import (no marker) gets the marker on withdraw, so build.py never prunes it.
	legacy := "proxcloud;pc-src-999999999999;pc-img-debian-13;pc-v-202611110000;pc-public"
	if lw := withdrawnTags(legacy); !hasTagValue(lw, TagImport) {
		t.Fatalf("legacy withdraw: %s", lw)
	}
}

// Fallback: after the newest version is withdrawn, DiscoverTemplates serves the previous one.
func TestWithdrawFallsBackToPreviousVersion(t *testing.T) {
	p := osPayload()
	newest := publishedTags(TemplateTags(p), p)
	older := "proxcloud;pc-public;pc-img-debian-13;pc-v-202611010000"
	rows := []pve.ClusterResource{
		{Type: "qemu", VMID: 9200, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Tags: older},
		{Type: "qemu", VMID: 9300, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Tags: newest, Name: TemplateName(p)},
	}
	if d := pve.DiscoverTemplates(rows); d[0].VMID != 9300 {
		t.Fatalf("before: %+v", d)
	}
	if lineDefault(rows, p, "pve1") != 9300 {
		t.Fatal("lineDefault before")
	}
	rows[1].Tags = withdrawnTags(newest)
	if d := pve.DiscoverTemplates(rows); len(d) != 1 || d[0].VMID != 9200 {
		t.Fatalf("after: %+v", d)
	}
	if lineDefault(rows, p, "pve1") != 9200 {
		t.Fatal("lineDefault after")
	}
}

func TestServesLineAndCopyOf(t *testing.T) {
	p := osPayload()
	row := func(vmid int, pool, tags, name string, tpl int) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", VMID: vmid, Node: "pve1", Template: tpl, Pool: pool, Tags: tags, Name: name}
	}
	pub := publishedTags(TemplateTags(p), p)
	cases := []struct {
		r            pve.ClusterResource
		serves, copy bool
	}{
		{row(1, pve.TemplatePool, pub, TemplateName(p), 1), true, true},
		{row(2, pve.TemplatePool, TemplateTags(p), TemplateName(p), 1), false, true},                      // staged
		{row(3, "pc-tenant", pub, TemplateName(p), 1), false, false},                                      // tenant pool
		{row(4, pve.TemplatePool, pub, TemplateName(p), 0), false, false},                                 // not a template (a clone)
		{row(5, pve.TemplatePool, "proxcloud;pc-public;pc-img-debian-13;pc-v-1", "pc-x", 1), true, false}, // pipeline version
		{row(6, pve.TemplatePool, "proxcloud;pc-public;pc-img-debian-12;pc-v-1", "pc-x", 1), false, false},
		{row(7, pve.TemplatePool, withdrawnTags(pub), TemplateName(p), 1), false, true},
	}
	for _, c := range cases {
		if servesLine(c.r, p) != c.serves || copyOf(c.r, p) != c.copy {
			t.Errorf("vm %d: serves=%v copy=%v", c.r.VMID, servesLine(c.r, p), copyOf(c.r, p))
		}
	}
	k := k8sPayload()
	pipe := row(8, pve.TemplatePool, "proxcloud;pc-k8s;pc-k8s-1-35-10;pc-k8s-os-ubuntu-2604", "ubuntu-2604-kube-v1.35.10", 1)
	other := row(9, pve.TemplatePool, "proxcloud;pc-k8s;pc-k8s-1-34-1;pc-k8s-os-ubuntu-2604", "ubuntu-2604-kube-v1.34.1", 1)
	imp := row(10, pve.TemplatePool, publishedTags(TemplateTags(k), k), TemplateName(k), 1)
	if !servesLine(pipe, k) || servesLine(other, k) || !servesLine(imp, k) {
		t.Fatal("k8s line")
	}
	if v := versionsMapValue([]pve.ClusterResource{pipe, other, imp, {Type: "qemu", VMID: 11, Node: "pve2", Template: 1, Pool: pve.TemplatePool, Tags: imp.Tags, Name: imp.Name}}, k); v != "pve1=10,pve2=11" {
		t.Fatalf("versions map value %q", v)
	}
}

// Two OS lines of one Kubernetes version whose names start alike: ubuntu-2604 and ubuntu-2604-nvidia. The import of the
// second is newer and must not serve the first: not as its default, in its versions line, in the installed list, or as
// "what is left" when the first's last image is withdrawn.
func TestImportedNodeImageOfAnOSWithALongerName(t *testing.T) {
	plain := k8sPayload()
	nvidia := plain
	nvidia.OS, nvidia.BuildVersion, nvidia.Digest = "ubuntu-2604-nvidia", "20261201000000", dg('7')
	row := func(vmid int, node string, p VMPayload) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", VMID: vmid, Node: node, Template: 1, Pool: pve.TemplatePool, Tags: publishedTags(TemplateTags(p), p), Name: TemplateName(p)}
	}
	rows := []pve.ClusterResource{row(10, "pve1", plain), row(20, "pve1", nvidia), row(21, "pve2", nvidia)}

	if a, b := lineDefault(rows, plain, "pve1"), lineDefault(rows, nvidia, "pve1"); a != 10 || b != 20 {
		t.Errorf("defaults on pve1 = %d and %d, want 10 and 20", a, b)
	}
	if a, b := KubernetesVersionsValue(rows, plain.OS, "1.35.10"), KubernetesVersionsValue(rows, nvidia.OS, "1.35.10"); a != "pve1=10" || b != "pve1=20,pve2=21" {
		t.Errorf("versions lines = %q and %q", a, b)
	}
	if pl := planWithdraw(rows, plain); !pl.lastOnProvider {
		t.Errorf("withdraw of the only plain image: %+v, want the last on the provider", pl)
	}
	if missing := nodesMissingLine(rows, plain); len(missing) != 0 {
		t.Errorf("nodes that lack the plain image: %v, want none: pve2 has images of the other OS only", missing)
	}
	line := &VMLine{OS: plain.OS, Variant: "kubernetes", KubernetesVersion: "1.35.10"}
	if inst, ok := installedFor(line, rows[0]); !ok || inst.Version != plain.BuildVersion {
		t.Errorf("the plain image in its own line: %+v %v", inst, ok)
	}
	if inst, ok := installedFor(line, rows[1]); ok {
		t.Errorf("the other OS's image is listed in the plain line: %+v", inst)
	}
}

func TestMarkWithdrawn(t *testing.T) {
	d := &Discovery{VM: []VMLine{{Line: "a", Latest: &VerifiedVM{Candidate: Candidate{Digest: dg('1')}}, UpdateAvailable: true}, {Line: "b", Latest: &VerifiedVM{Candidate: Candidate{Digest: dg('2')}}, UpdateAvailable: true}}}
	MarkWithdrawn(d, map[string]BlockedDigest{dg('1'): {Digest: dg('1'), Reason: "bad"}})
	if d.VM[0].LatestWithdrawn == nil || d.VM[0].UpdateAvailable || d.VM[1].LatestWithdrawn != nil || !d.VM[1].UpdateAvailable {
		t.Fatalf("%+v", d.VM)
	}
}

func TestEditTagsKeepsOrderNoDuplicates(t *testing.T) {
	if got := editTags("a;b;c;b", []string{"b"}, []string{"d", "a"}); got != "a;c;d" {
		t.Fatalf("got %q", got)
	}
}

// Staged imports are seen as installed versions of their line (by name, no pc-img- tag).
func TestInstalledForStagedImport(t *testing.T) {
	p := osPayload()
	row := &VMLine{OS: "debian-13", Variant: "os"}
	inst, ok := installedFor(row, pve.ClusterResource{Type: "qemu", Template: 1, Pool: pve.TemplatePool, VMID: 9300, Node: "pve1", Name: TemplateName(p), Tags: TemplateTags(p)})
	if !ok || inst.Version != "202611110000" || inst.Published || inst.SourceDigest != "999999999999" {
		t.Fatalf("%+v %v", inst, ok)
	}
	inst, ok = installedFor(row, pve.ClusterResource{Type: "qemu", Template: 1, Pool: pve.TemplatePool, VMID: 9300, Node: "pve1", Name: TemplateName(p), Tags: withdrawnTags(publishedTags(TemplateTags(p), p))})
	if !ok || !inst.Withdrawn || inst.Published {
		t.Fatalf("withdrawn %+v %v", inst, ok)
	}
}

// Hardening: a Kubernetes publish strips pc-public / pc-img-* put on by hand.
func TestPublishedTagsK8sStripsCatalogTags(t *testing.T) {
	p := k8sPayload()
	got := publishedTags(TemplateTags(p)+";pc-public;pc-img-ubuntu-2604", p)
	if strings.Contains(got, "pc-public") || strings.Contains(got, "pc-img-") {
		t.Fatalf("k8s publish kept catalog tags: %s", got)
	}
}

// planWithdraw: per-provider "last version" and per-node "losing the last copy".
func TestPlanWithdraw(t *testing.T) {
	p := osPayload()
	pub := publishedTags(TemplateTags(p), p)
	row := func(vmid int, node, tags, name string) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", VMID: vmid, Node: node, Template: 1, Pool: pve.TemplatePool, Tags: tags, Name: name}
	}
	older := "proxcloud;pc-public;pc-img-debian-13;pc-v-202611010000"
	// Copies on pve1 and pve2; an older version only on pve1 → pve2 loses its last copy.
	pl := planWithdraw([]pve.ClusterResource{row(1, "pve1", pub, TemplateName(p)), row(2, "pve2", pub, TemplateName(p)), row(3, "pve1", older, "pc-x")}, p)
	if pl.lastOnProvider || len(pl.copies) != 2 || pl.publishedCopies != 2 || len(pl.nodesLosingLast) != 1 || pl.nodesLosingLast[0] != "pve2" {
		t.Fatalf("plan %+v", pl)
	}
	// Only copies → last on the provider (node loss not reported separately).
	pl = planWithdraw([]pve.ClusterResource{row(1, "pve1", pub, TemplateName(p))}, p)
	if !pl.lastOnProvider || len(pl.nodesLosingLast) != 0 {
		t.Fatalf("plan %+v", pl)
	}
	// Staged copy only: nothing published is lost.
	pl = planWithdraw([]pve.ClusterResource{row(1, "pve1", TemplateTags(p), TemplateName(p))}, p)
	if pl.lastOnProvider || pl.publishedCopies != 0 || len(pl.copies) != 1 {
		t.Fatalf("plan %+v", pl)
	}
}

// templateGone runs once nextid said some guest holds the receipt's VMID. The template counts as
// deleted only when this token sees that guest and it is plainly another VM. /cluster/resources lists
// only the guests the token has VM.Audit on (through pc-* and pc-templates), so a VMID missing from
// the rows is hidden (moved out of pc-templates, or the token lost its rights), not free.
func TestTemplateGoneNeedsProof(t *testing.T) {
	p := osPayload()
	const vmid = 9210
	other := pve.ClusterResource{Type: "qemu", VMID: 101, Node: "pve1", Name: "tenant-vm", Tags: "proxcloud"}
	for name, c := range map[string]struct {
		rows []pve.ClusterResource
		gone bool
	}{
		"hidden from token":   {[]pve.ClusterResource{other}, false},
		"token sees no VM":    {[]pve.ClusterResource{}, false},
		"vmid reused":         {[]pve.ClusterResource{other, {Type: "qemu", VMID: vmid, Node: "pve1", Name: "pc-ghcr-debian-13-os-20261201000000", Tags: "pc-src-111111111111"}}, true},
		"vmid reused by lxc":  {[]pve.ClusterResource{{Type: "lxc", VMID: vmid, Node: "pve2", Name: "ct1"}}, true},
		"unread (nil)":        {nil, false},
		"still the template":  {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p), Tags: TemplateTags(p)}}, false},
		"out of pc-templates": {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Template: 1, Pool: "pc-p1", Name: TemplateName(p), Tags: TemplateTags(p)}}, false},
		"renamed":             {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Name: "renamed", Tags: TemplateTags(p)}}, false},
		"tags stripped":       {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Template: 1, Name: TemplateName(p)}}, false},
		"migrated":            {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve2", Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p), Tags: TemplateTags(p)}}, false},
		"node down":           {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Name: "something", NodeDown: true}}, false},
		"blank row":           {[]pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Status: "unknown"}}, false},
	} {
		if err := templateGone(c.rows, Receipt{ID: "a", Payload: p, VMID: vmid}, nil); (err == nil) != c.gone {
			t.Errorf("%s: gone=%v, err=%v", name, err == nil, err)
		}
	}
	// Stage 2 imports one artifact on several nodes, and every import takes the lowest free VMID from
	// 9200. Once this receipt's template (pve2) is deleted, a later import of the same artifact on pve1
	// can take its VMID. That row is the sibling's template: the sibling was enqueued after this
	// receipt's last write, so this receipt's VM had left the VMID by then. Only a finished, unmarked
	// receipt of the same provider recorded at exactly the row's node and VMID proves it.
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rec := Receipt{ID: "a", Payload: p, VMID: vmid, UpdatedAt: t0}
	rec.Payload.Node = "pve2"
	row := []pve.ClusterResource{{Type: "qemu", VMID: vmid, Node: "pve1", Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p), Tags: TemplateTags(p)}}
	for name, c := range map[string]struct {
		edit func(*Receipt)
		gone bool
	}{
		"sibling's template":      {func(*Receipt) {}, true},
		"sibling enqueued before": {func(o *Receipt) { o.CreatedAt = t0.Add(-time.Minute) }, false},
		"sibling marked gone":     {func(o *Receipt) { o.TemplateGone = true }, false},
		"sibling on pve3":         {func(o *Receipt) { o.Payload.Node = "pve3" }, false},
		"sibling elsewhere":       {func(o *Receipt) { o.Payload.ServiceID = "svc2" }, false},
		"sibling at 9211":         {func(o *Receipt) { o.VMID = vmid + 1 }, false},
		"the receipt itself":      {func(o *Receipt) { o.ID = rec.ID }, false},
	} {
		sib := Receipt{ID: "b", Payload: p, VMID: vmid, CreatedAt: t0.Add(time.Minute), Step: StepSucceeded}
		c.edit(&sib)
		if err := templateGone(row, rec, []Receipt{rec, sib}); (err == nil) != c.gone {
			t.Errorf("%s: gone=%v, err=%v", name, err == nil, err)
		}
	}
}

// A receipt holds a cluster row only when its import finished and the row is that import's template: the VM id of a
// failed import, or of a template deleted by hand, goes to the next VM, which can be another portal's.
func TestReceiptHolds(t *testing.T) {
	p := VMPayload{ServiceID: "svc", Node: "pve3", Digest: "sha256:0123456789abcdef", OS: "ubuntu-2604", Variant: "os", BuildVersion: "202611161812"}
	row := pve.ClusterResource{Type: "qemu", Node: "pve3", VMID: 9216, Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p),
		Tags: "pc-img-ubuntu-2604;pc-public;pc-src-0123456789ab"}
	rec := Receipt{VMID: 9216, Step: StepSucceeded, Payload: p}
	if !rec.Holds(row) {
		t.Fatal("a finished import does not hold its template")
	}
	templated := rec
	templated.Step = StepTemplated
	if !templated.Holds(row) {
		t.Error("a templated import does not hold its template")
	}
	for name, change := range map[string]func(r *Receipt, row *pve.ClusterResource){
		"failed":        func(r *Receipt, _ *pve.ClusterResource) { r.Step = StepFailed },
		"creating":      func(r *Receipt, _ *pve.ClusterResource) { r.Step = StepCreating },
		"imported":      func(r *Receipt, _ *pve.ClusterResource) { r.Step = StepImported },
		"no step":       func(r *Receipt, _ *pve.ClusterResource) { r.Step = "" },
		"template gone": func(r *Receipt, _ *pve.ClusterResource) { r.TemplateGone = true },
		"no vmid":       func(r *Receipt, row *pve.ClusterResource) { r.VMID, row.VMID = 0, 0 },
		"other vmid":    func(_ *Receipt, row *pve.ClusterResource) { row.VMID = 9217 },
		"other node":    func(_ *Receipt, row *pve.ClusterResource) { row.Node = "pve1" },
		"other name":    func(_ *Receipt, row *pve.ClusterResource) { row.Name = "pc-ghcr-ubuntu-2404-os-202611010000" },
		"other digest": func(_ *Receipt, row *pve.ClusterResource) {
			row.Tags = "pc-img-ubuntu-2604;pc-public;pc-src-ffffffffffff"
		},
		"other pool":      func(_ *Receipt, row *pve.ClusterResource) { row.Pool = "" },
		"no template":     func(_ *Receipt, row *pve.ClusterResource) { row.Template = 0 },
		"no digest (old)": func(r *Receipt, _ *pve.ClusterResource) { r.Payload.Digest = "" },
	} {
		r, w := rec, row
		change(&r, &w)
		if r.Holds(w) {
			t.Errorf("%s: the receipt holds the row", name)
		}
	}
}

// atBootPVE is the Proxmox the start-at-boot pass sees: cluster rows, pool pc-templates and one config per VM id.
type atBootPVE struct {
	LifecyclePVE
	rows   []pve.ClusterResource
	cfgs   map[int]pve.VMConfig
	writes []string
}

func (f *atBootPVE) ClusterResources(context.Context, string) ([]pve.ClusterResource, error) {
	return f.rows, nil
}

func (f *atBootPVE) GetPool(context.Context, string) (*pve.PoolInfo, error) {
	pool := &pve.PoolInfo{}
	for _, r := range f.rows {
		if r.Pool == pve.TemplatePool {
			pool.Members = append(pool.Members, pve.PoolMember{Type: r.Type, VMID: r.VMID, Node: r.Node})
		}
	}
	return pool, nil
}

func (f *atBootPVE) GetVMConfig(_ context.Context, _ string, vmid int) (pve.VMConfig, error) {
	return f.cfgs[vmid], nil
}

func (f *atBootPVE) SetVMConfig(_ context.Context, node string, vmid int, params map[string]string, _ ...string) (pve.UPID, error) {
	f.writes = append(f.writes, fmt.Sprintf("%s/%d onboot=%s vga=%s digest=%s", node, vmid, params["onboot"], params["vga"], params["digest"]))
	if params["onboot"] != "" {
		f.cfgs[vmid]["onboot"] = float64(1) // as the API's JSON reads
	}
	if params["vga"] != "" {
		f.cfgs[vmid]["vga"] = params["vga"]
	}
	return "", nil
}

func (f *atBootPVE) WaitTask(context.Context, pve.UPID) error { return nil }

// The sync sets onboot on a Kubernetes node template that an import of this portal for this provider holds and that
// lacks it (one imported before v0.9.0), and vga std on a template of either variant whose display is a serial port
// (one imported before v0.10.0), once and in one write. An OS template gets no onboot. A template of another provider
// or of nobody's receipt (the site's own, another portal's, a pipeline build), a withdrawn import and a VM that took
// a deleted template's id are not written.
func TestSyncImportedTemplates(t *testing.T) {
	k8s, osP := k8sPayload(), osPayload()
	other := k8sPayload()
	other.ServiceID = "svc2"
	other.Digest = dg('7')
	tpl := func(vmid int, p VMPayload) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", VMID: vmid, Node: p.Node, Template: 1, Pool: pve.TemplatePool, Name: TemplateName(p), Tags: publishedTags(TemplateTags(p), p)}
	}
	cfg := func(r pve.ClusterResource) pve.VMConfig {
		return pve.VMConfig{"name": r.Name, "tags": r.Tags, "template": 1, "digest": "d" + fmt.Sprint(r.VMID), "vga": "serial0", "serial0": "socket"}
	}
	foreign := tpl(9216, k8s) // the same artifact imported by another portal: no receipt here
	withdrawn := tpl(9217, k8s)
	withdrawn.Tags = withdrawnTags(withdrawn.Tags) // this portal's import, withdrawn: kept as it is
	fake := &atBootPVE{rows: []pve.ClusterResource{tpl(9212, k8s), tpl(9213, osP), tpl(9214, other), foreign, withdrawn,
		{Type: "qemu", VMID: 9215, Node: "pve1", Pool: "pc-p1", Name: "web", Tags: "proxcloud"}}, cfgs: map[int]pve.VMConfig{}}
	for _, r := range fake.rows {
		fake.cfgs[r.VMID] = cfg(r)
	}
	recs := []Receipt{
		{ID: "a", VMID: 9212, Step: StepSucceeded, Payload: k8s},
		{ID: "b", VMID: 9213, Step: StepSucceeded, Payload: osP},
		{ID: "c", VMID: 9214, Step: StepSucceeded, Payload: other},
		{ID: "d", VMID: 9215, Step: StepSucceeded, Payload: k8s}, // its template was deleted, the id is a tenant's server now
		{ID: "e", VMID: 9216, Step: StepFailed, Payload: k8s},    // an import that failed after it took an id
		{ID: "f", VMID: 9217, Step: StepSucceeded, Payload: k8s},
	}
	for pass := 1; pass <= 2; pass++ {
		if err := SyncImportedTemplates(context.Background(), fake, recs, "svc"); err != nil {
			t.Fatal(err)
		}
		want := []string{"pve1/9212 onboot=1 vga=std digest=d9212", "pve1/9213 onboot= vga=std digest=d9213"}
		if !slices.Equal(fake.writes, want) {
			t.Fatalf("pass %d wrote %v, want %v, once", pass, fake.writes, want)
		}
	}
	if fake.cfgs[9212]["serial0"] != "socket" || fake.cfgs[9217]["vga"] != "serial0" {
		t.Fatalf("the serial port must stay and a withdrawn template is not written: %v %v", fake.cfgs[9212], fake.cfgs[9217])
	}
	// The template changed between the list and the read (renamed by hand): no proof, no write.
	fake.writes, fake.cfgs[9212] = nil, pve.VMConfig{"name": "mine", "tags": fake.rows[0].Tags, "template": 1, "vga": "serial0"}
	if err := SyncImportedTemplates(context.Background(), fake, recs, "svc"); err == nil || len(fake.writes) != 0 {
		t.Fatalf("a template that is no longer the import's: err %v, wrote %v", err, fake.writes)
	}
}
