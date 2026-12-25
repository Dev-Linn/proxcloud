// dbaasProvider.tsx — the form of a `dbaas` Managed Database provider (its shape: dbaasForm.ts), shared by
// the Add-provider dialog and the provider detail page so the two can never drift.
//
// config.provider === "dbaas": customer databases are ArgoCD Applications of the pinned
// `database-cluster` chart, applied to an ops-pre-built Kubernetes cluster that runs the DB
// operator suite; the secret is a kubeconfig for a proxcloud-scoped service account there. The
// database endpoint is a LoadBalancer Service on that cluster whose address MetalLB hands out of
// the provider's address pool (a services subnet tenants reach over their normal egress),
// restricted by source ranges. Backups go to any S3 endpoint (RustFS, Ceph RGW, …).

import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { type DbaasFormState, DBAAS_ENGINES } from "./dbaasForm"

export function DbaasProviderForm({
  form, setForm, mode = "create",
}: {
  form: DbaasFormState
  setForm: (f: DbaasFormState) => void
  // "edit" hides the fields that cannot change after creation and makes the kubeconfig optional.
  mode?: "create" | "edit"
}) {
  const edit = mode === "edit"
  return (
    <div className="grid gap-4">
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="db-name">Display name</Label>
          <Input id="db-name" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="Managed Databases AZ1" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="db-region">Region</Label>
          <Input id="db-region" value={form.region} onChange={(e) => setForm({ ...form, region: e.target.value })} placeholder="az1" disabled={edit} />
        </div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="db-kubeconfig">
          DB-cluster kubeconfig{edit ? " (leave blank to keep the current one)" : ""}
        </Label>
        <Textarea
          id="db-kubeconfig"
          className="min-h-28 font-mono text-xs"
          value={form.kubeconfig}
          onChange={(e) => setForm({ ...form, kubeconfig: e.target.value })}
          placeholder="apiVersion: v1&#10;kind: Config&#10;…"
          autoComplete="off"
        />
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="db-repo">Chart OCI repo</Label>
          <Input id="db-repo" className="font-mono" value={form.chartRepo} onChange={(e) => setForm({ ...form, chartRepo: e.target.value })} placeholder="ghcr.io/mutex-solutions/charts" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="db-chartver">Chart version (pinned)</Label>
          <Input id="db-chartver" className="font-mono" value={form.chartVersion} onChange={(e) => setForm({ ...form, chartVersion: e.target.value })} placeholder="x.y.z" />
          <p className="text-xs text-muted-foreground">
            The database-cluster chart version NEW databases pin (existing ones keep theirs).
          </p>
        </div>
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="db-argons">ArgoCD namespace</Label>
          <Input id="db-argons" value={form.argoNamespace} onChange={(e) => setForm({ ...form, argoNamespace: e.target.value })} placeholder="argocd" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="db-argoproj">ArgoCD AppProject</Label>
          <Input id="db-argoproj" value={form.argoProject} onChange={(e) => setForm({ ...form, argoProject: e.target.value })} placeholder="proxcloud-dbaas" />
        </div>
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="db-pool">LB address pool</Label>
          <Input id="db-pool" className="font-mono" value={form.lbAddressPool} onChange={(e) => setForm({ ...form, lbAddressPool: e.target.value })} placeholder="dbaas-services" autoComplete="off" />
          <p className="text-xs text-muted-foreground">
            The MetalLB IPAddressPool every database endpoint is allocated from — a services
            subnet tenants reach over their normal egress. Empty = any auto-assign pool. Kafka
            needs one address per broker plus the bootstrap.
          </p>
        </div>
        <div className="grid gap-2">
          <Label htmlFor="db-zonekey">Replica spread key (optional)</Label>
          <Input id="db-zonekey" className="font-mono" value={form.zoneKey} onChange={(e) => setForm({ ...form, zoneKey: e.target.value })} placeholder="topology.kubernetes.io/zone" autoComplete="off" />
          <p className="text-xs text-muted-foreground">
            Replicas of one database must land on different values of this node label (a hard
            rule). A one-node or one-zone site sets <code>kubernetes.io/hostname</code>.
          </p>
        </div>
      </div>
      <div className="grid gap-3 border p-3">
        <div>
          <Label className="text-sm font-medium">Backup object store (optional)</Label>
          <p className="text-xs text-muted-foreground">
            Any S3 endpoint — plain <code>http://</code> works. Every database on this location
            backs up here; customers never see it, they only turn backups on and pick a schedule.
            Leave the bucket empty to keep backups off.
          </p>
        </div>
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div className="grid gap-2">
            <Label htmlFor="db-bkendpoint">S3 endpoint</Label>
            <Input id="db-bkendpoint" className="font-mono" value={form.backupEndpoint} onChange={(e) => setForm({ ...form, backupEndpoint: e.target.value })} placeholder="https://s3.example.com" autoComplete="off" />
            <p className="text-xs text-muted-foreground">
              Must be reachable from the databases and, for MariaDB, from this portal, which lists the backups there.
            </p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor="db-bkbucket">Bucket</Label>
            <Input id="db-bkbucket" className="font-mono" value={form.backupBucket} onChange={(e) => setForm({ ...form, backupBucket: e.target.value })} placeholder="dbaas-backups" autoComplete="off" />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="db-bkprefix">Prefix (optional)</Label>
            <Input id="db-bkprefix" className="font-mono" value={form.backupPrefix} onChange={(e) => setForm({ ...form, backupPrefix: e.target.value })} placeholder="az1" autoComplete="off" />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="db-bkregion">Region (optional)</Label>
            <Input id="db-bkregion" className="font-mono" value={form.backupRegion} onChange={(e) => setForm({ ...form, backupRegion: e.target.value })} placeholder="us-east-1" autoComplete="off" />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="db-bkak">Access key</Label>
            <Input id="db-bkak" type="password" className="font-mono" value={form.backupAccessKey} onChange={(e) => setForm({ ...form, backupAccessKey: e.target.value })} placeholder={edit ? "unchanged" : ""} autoComplete="off" />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="db-bksk">Secret key</Label>
            <Input id="db-bksk" type="password" className="font-mono" value={form.backupSecretKey} onChange={(e) => setForm({ ...form, backupSecretKey: e.target.value })} placeholder={edit ? "unchanged" : ""} autoComplete="off" />
          </div>
          <div className="grid gap-2 sm:col-span-2">
            <Label htmlFor="db-bkca">CA Secret (optional)</Label>
            <Input id="db-bkca" className="font-mono" value={form.backupCaSecret} onChange={(e) => setForm({ ...form, backupCaSecret: e.target.value })} placeholder="s3-ca" autoComplete="off" />
            <p className="text-xs text-muted-foreground">
              Name of a Secret (key <code>ca.crt</code>) in each database namespace holding the
              endpoint's CA, for an endpoint behind a private CA.
            </p>
          </div>
        </div>
        <div className="flex items-center justify-between">
          <div>
            <Label htmlFor="db-bkpath" className="text-sm font-medium">Path-style addressing</Label>
            <div className="text-xs text-muted-foreground">
              Keep on for RustFS and Ceph RGW — a virtual-host request makes the gateway parse
              the bucket out of the hostname.
            </div>
          </div>
          <Switch id="db-bkpath" checked={form.backupPathStyle} onCheckedChange={(v) => setForm({ ...form, backupPathStyle: v })} />
        </div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="db-storageclasses">StorageClasses (comma-separated, optional)</Label>
        <Input id="db-storageclasses" className="font-mono" value={form.storageClasses} onChange={(e) => setForm({ ...form, storageClasses: e.target.value })} placeholder="proxmox-csi" />
        <p className="text-xs text-muted-foreground">
          StorageClasses offered for database volumes; empty = the cluster default only. The
          capacity tier (<code>capacity</code>, <code>capacity-*</code>) is never offered to databases.
        </p>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="db-engines">Engines (one “engine=versions” line each)</Label>
        <Textarea
          id="db-engines"
          className="min-h-20 font-mono text-xs"
          value={form.engines}
          onChange={(e) => setForm({ ...form, engines: e.target.value })}
          placeholder={"postgresql=16,17,18@1,3\nmysql=8.4\nmariadb=11.8\nferretdb=2.5\nkafka=4.3.0@3"}
        />
        <p className="text-xs text-muted-foreground">
          One line per engine, versions comma-separated. Known engines:{" "}
          <code>{DBAAS_ENGINES.join(", ")}</code>. Only listed engines/versions are offered to
          customers; a <code>valkey</code> line needs the beta switch below. Optional{" "}
          <code>@1,3</code> suffix sets the allowed instance counts (1–3; default: a single
          instance), e.g. <code>postgresql=17@1,3</code>.
        </p>
      </div>
      <div className="flex items-center justify-between border p-3">
        <div>
          <Label htmlFor="db-valkey" className="text-sm font-medium">Offer Valkey (beta)</Label>
          <div className="text-xs text-muted-foreground">
            The valkey operator is pre-GA — customers see a Beta badge and must acknowledge it.
          </div>
        </div>
        <Switch id="db-valkey" checked={form.valkeyEnabled} onCheckedChange={(on) => setForm({ ...form, valkeyEnabled: on })} />
      </div>
      <p className="text-xs text-muted-foreground">
        The kubeconfig belongs to a proxcloud service account on the pre-built DB cluster (operators,
        ArgoCD and the AppProject installed there by ops). Databases are delivered as ArgoCD
        Applications of the pinned chart.
      </p>
    </div>
  )
}
