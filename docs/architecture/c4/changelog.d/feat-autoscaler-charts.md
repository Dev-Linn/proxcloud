## 2026-12-22: cluster autoscaler in the cluster chart

**What changed**
- New container "Cluster autoscaler", rendered by chart `proxmox-kamaji-cluster` 0.2.0 (`templates/autoscaler.yaml`)
  for a cluster with a node group that autoscales: the upstream image of the cluster's Kubernetes minor, one
  Deployment per cluster, next to that cluster's Cluster API objects. For a tenant cluster and the platform's separate sandbox cluster that is the platform cluster, for the platform cluster the seed. It reads the scaled cluster through its
  admin kubeconfig and changes `spec.replicas` of the cluster's MachineDeployments through the scale subresource with a
  ServiceAccount of its namespace; its Role has no `delete`. On the platform cluster a CiliumNetworkPolicy lets it reach DNS, the
  control planes of its namespace and the API server only.
- An autoscaled MachineDeployment is rendered without `spec.replicas`: the count belongs to the autoscaler and Cluster
  API's webhook, no longer to the Application.
- `proxcloud-capmox` `v0.9.2-pc.2` compares the VM's SMBIOS UUID (or its name) with the machine's before it deletes a VM,
  again on the client's last read before the delete (`DeleteVM` takes the comparison as an argument), and sends no second
  delete while a task runs on it.
- `test/autoscaler` and `autoscaler.yml`: the rendered autoscaler against the real Cluster API core in kind, every night.

**Why**
- Node groups had a fixed size: pods that did not fit waited for a person, and idle machines were paid for. The
  upstream autoscaler with Cluster API needs no code of ours to add and remove machines, and removing one takes the way
  of an upgrade: drain, detach, delete.
- Machines that come and go make a reused VM number likely, and the provider deleted by number alone.

**Diagrams updated:** C2b (Proxmox cluster and storage tiers): the edge from the services cluster to itself for the autoscalers, and the
table row "Cluster autoscaler".
