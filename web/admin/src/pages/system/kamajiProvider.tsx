// kamajiProvider.tsx — the form of a `kamaji` Managed Kubernetes provider (its shape: kamajiForm.ts), shared by
// the Add-provider dialog and the provider detail page so the two can never drift.
//
// config.provider === "kamaji": customer clusters are ArgoCD Applications of the pinned kamaji
// cluster chart, applied to the provider's Kamaji MANAGEMENT cluster; the secret is a kubeconfig for
// a proxcloud-scoped service account there. Worker VMs, and everything they cost, land in the
// project's own compute service — so a project needs BOTH this service and a Proxmox one.

import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Textarea } from "@/components/ui/textarea"
import type { KamajiFormState } from "./kamajiForm"

export function KamajiProviderForm({
  form, setForm, mode = "create",
}: {
  form: KamajiFormState
  setForm: (f: KamajiFormState) => void
  // "edit" hides the fields that cannot change after creation and makes the kubeconfig optional.
  mode?: "create" | "edit"
}) {
  const edit = mode === "edit"
  return (
    <div className="grid gap-4">
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="km-name">Display name</Label>
          <Input id="km-name" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="Managed Kubernetes AZ1" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="km-region">Region</Label>
          <Input id="km-region" value={form.region} onChange={(e) => setForm({ ...form, region: e.target.value })} placeholder="az1" disabled={edit} />
        </div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="km-kubeconfig">
          Management-cluster kubeconfig{edit ? " (leave blank to keep the current one)" : ""}
        </Label>
        <Textarea
          id="km-kubeconfig"
          className="min-h-28 font-mono text-xs"
          value={form.kubeconfig}
          onChange={(e) => setForm({ ...form, kubeconfig: e.target.value })}
          placeholder="apiVersion: v1&#10;kind: Config&#10;…"
          autoComplete="off"
        />
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="km-repo">Chart OCI repo</Label>
          <Input id="km-repo" className="font-mono" value={form.chartRepo} onChange={(e) => setForm({ ...form, chartRepo: e.target.value })} placeholder="ghcr.io/mutex-solutions/charts" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="km-chartname">Chart name</Label>
          <Input id="km-chartname" className="font-mono" value={form.chartName} onChange={(e) => setForm({ ...form, chartName: e.target.value })} placeholder="kamaji-cluster" />
        </div>
      </div>
      {form.removedKeys.length > 0 ? (
        <p className="text-xs text-muted-foreground">
          This provider still stores {form.removedKeys.map((k) => <code key={k} className="mr-1">{k}</code>)}which no
          longer do anything: tenant block volumes go through the CSI gateway. Saving removes them.
        </p>
      ) : null}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="km-pveapi">PVE API for CAPMOX</Label>
          <Input id="km-pveapi" className="font-mono" value={form.pveApiUrl} onChange={(e) => setForm({ ...form, pveApiUrl: e.target.value })} placeholder="https://192.0.2.11:8006" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="km-mtu">Worker MTU</Label>
          <Input id="km-mtu" type="number" value={form.workerMtu} onChange={(e) => setForm({ ...form, workerMtu: e.target.value })} />
        </div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="km-chartver">Chart version (pinned)</Label>
        <Input id="km-chartver" className="font-mono" value={form.chartVersion} onChange={(e) => setForm({ ...form, chartVersion: e.target.value })} placeholder="x.y.z" />
        <p className="text-xs text-muted-foreground">
          The cluster chart version NEW clusters pin (existing clusters keep theirs). Published
          versions: the chart registry above, or the chart repo&apos;s release tags.
        </p>
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="km-argons">ArgoCD namespace</Label>
          <Input id="km-argons" value={form.argoNamespace} onChange={(e) => setForm({ ...form, argoNamespace: e.target.value })} placeholder="argocd" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="km-argoproj">ArgoCD AppProject</Label>
          <Input id="km-argoproj" value={form.argoProject} onChange={(e) => setForm({ ...form, argoProject: e.target.value })} placeholder="proxcloud-k8s" />
        </div>
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="km-datastore">Kamaji DataStore</Label>
          <Input id="km-datastore" value={form.dataStoreName} onChange={(e) => setForm({ ...form, dataStoreName: e.target.value })} placeholder="default" />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="km-dns">DNS zone (optional)</Label>
          <Input id="km-dns" value={form.dnsZone} onChange={(e) => setForm({ ...form, dnsZone: e.target.value })} placeholder="k8s.example.com" />
        </div>
      </div>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div className="grid gap-2">
          <Label htmlFor="km-rootdisk">Default node disk (GiB)</Label>
          <Input id="km-rootdisk" type="number" min={1} value={form.rootVolumeGiB} onChange={(e) => setForm({ ...form, rootVolumeGiB: e.target.value })} />
        </div>
        <div className="grid gap-2">
          <Label htmlFor="km-cidrs">Default API allowlist (CIDRs, comma-separated)</Label>
          <Input id="km-cidrs" className="font-mono" value={form.allowedCidrs} onChange={(e) => setForm({ ...form, allowedCidrs: e.target.value })} placeholder="10.0.0.0/8,203.0.113.4/32" />
        </div>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="km-flavors">Flavor allowlist (optional, one flavor id per line)</Label>
        {/* IDs, not names: the create wizard sends the flavor's id and the backend matches on it. */}
        <Textarea
          id="km-flavors"
          className="min-h-20 font-mono text-xs"
          value={form.flavors}
          onChange={(e) => setForm({ ...form, flavors: e.target.value })}
          placeholder="gp.small&#10;gpu.4090"
        />
        <p className="text-xs text-muted-foreground">
          Flavor <em>ids</em> from the Proxmox flavor catalog, not display names. Only these are
          offered for worker pools; empty = every flavor.
        </p>
      </div>
      <div className="grid gap-2">
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <div className="grid gap-2">
            <Label htmlFor="km-lb-net">Load balancer public network (optional)</Label>
            <Input id="km-lb-net" className="font-mono" value={form.lbPublicNetworkId} onChange={(e) => setForm({ ...form, lbPublicNetworkId: e.target.value })} placeholder="vmbr1" />
          </div>
          <div className="grid gap-2">
            <Label htmlFor="km-lb-flavor">Load balancer flavor id</Label>
            <Input id="km-lb-flavor" className="font-mono" value={form.lbFlavorId} onChange={(e) => setForm({ ...form, lbFlavorId: e.target.value })} placeholder="lb-small" />
          </div>
        </div>
        <p className="text-xs text-muted-foreground">
          <code>config.cluster.loadBalancer</code>: a Service of type LoadBalancer gets a public address of this public
          network (a plain bridge with a gateway, on the workers' Proxmox provider), on two appliance VMs of this flavor per
          cluster, billed to the tenant. Both or neither; empty = MetalLB only. New clusters get it by default when the
          portal also has the gateway URL and controller image and the chart is 0.1.17 or later; an existing cluster gets it
          class-only from its Load balancer button below.
          {!form.lbPublicNetworkId.trim() !== !form.lbFlavorId.trim() ? <span className="text-destructive"> Set both, or clear both.</span> : null}
        </p>
      </div>
      <div className="grid gap-2">
        <Label htmlFor="km-versions">Kubernetes versions (one “version=node-image-id” per line)</Label>
        <Textarea
          id="km-versions"
          className="min-h-20 font-mono text-xs"
          value={form.versions}
          onChange={(e) => setForm({ ...form, versions: e.target.value })}
          placeholder={"1.35.4=<template/image id>\n1.35.4@nvidia=<template/image id>"}
        />
        <p className="text-xs text-muted-foreground">
          <code>1.35.4=&lt;template/image id&gt;</code> sets the version's default node image. Add image
          <em> variants</em> of the same version — a GPU build, say — as
          <code> 1.35.4@nvidia=&lt;template/image id&gt;</code>; customers pick a variant per node group and
          upgrades keep each pool on its variant. A variant needs its version's default line too.
        </p>
      </div>
      <p className="text-xs text-muted-foreground">
        The kubeconfig belongs to a proxcloud service account on the Kamaji management cluster (ArgoCD +
        AppProject installed there). Only versions listed here are offered to customers.
      </p>
    </div>
  )
}
