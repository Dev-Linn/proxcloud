#!/usr/bin/env bash
# Stage 50, second half: everything the services cluster runs. Idempotent, every step is an upgrade
# --install or an apply. Reads its settings from the environment (50-services-cluster.yml sets them).
set -euo pipefail

: "${KUBECONFIG:?}" "${METALLB_RANGE:?}" "${PVE_API_URL:?}"
: "${CSI_TOKEN_ID:?}" "${CSI_TOKEN_SECRET:?}" "${REGION:?}" "${STORAGE:?}"
: "${CILIUM_VERSION:?}" "${CERT_MANAGER_VERSION:?}" "${METALLB_VERSION:?}" "${CSI_VERSION:?}" "${ARGOCD_VERSION:?}" "${CNPG_VERSION:?}"
: "${CAPI_VERSION:?}" "${CAPMOX_VERSION:?}" "${CAPMOX_IMAGE:?}" "${IPAM_VERSION:?}" "${KAMAJI_CP_VERSION:?}" "${CAAPH_VERSION:?}"
: "${KAMAJI_IMAGE_TAG:?}" "${KAMAJI_ETCD_VERSION:?}" "${KAMAJI_ETCD_IMAGE_TAG:?}" "${ETCD_DEFRAG_IMAGE:?}" "${KAMAJI_ETCD_HOLD:?}" "${KAMAJI_ETCD_CPU?}" "${BARMAN_PLUGIN_VERSION:?}"
BUNDLE="$(cd "$(dirname "$0")" && pwd)"
: "${CHART_REPO:?}"

log() { echo "== $*"; }
# A young API server drops connections while the CNI comes up: an install is retried, and is idempotent.
up() {
  for _ in 1 2 3 4; do
    helm upgrade --install "$@" --wait --timeout 10m && return 0
    sleep 30
  done
  return 1
}

log cni
up cilium cilium --repo https://helm.cilium.io --version "$CILIUM_VERSION" -n kube-system \
  --set operator.replicas=1 --set hubble.enabled=false --set ipam.mode=kubernetes

kubectl wait nodes --all --for=condition=Ready --timeout=600s

log cert-manager
up cert-manager cert-manager --repo https://charts.jetstack.io --version "$CERT_MANAGER_VERSION" \
  -n cert-manager --create-namespace --set crds.enabled=true

log metallb
up metallb metallb --repo https://metallb.github.io/metallb --version "$METALLB_VERSION" \
  -n metallb-system --create-namespace --set speaker.frr.enabled=false --set frrk8s.enabled=false
kubectl label ns metallb-system pod-security.kubernetes.io/enforce=privileged --overwrite
kubectl apply -f - <<EOF
apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata: {name: services, namespace: metallb-system}
spec:
  addresses: ["$METALLB_RANGE"]
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata: {name: services, namespace: metallb-system}
spec:
  ipAddressPools: [services]
EOF

log proxmox-csi
kubectl create ns csi-proxmox --dry-run=client -o yaml | kubectl apply -f -
kubectl label ns csi-proxmox pod-security.kubernetes.io/enforce=privileged --overwrite
cat > /tmp/pc-csi.yaml <<EOF
features: {provider: capmox}
clusters:
  - url: ${PVE_API_URL%/}/api2/json
    insecure: true
    token_id: "$CSI_TOKEN_ID"
    token_secret: "$CSI_TOKEN_SECRET"
    region: "$REGION"
EOF
kubectl -n csi-proxmox create secret generic proxmox-csi-plugin --from-file=config.yaml=/tmp/pc-csi.yaml \
  --dry-run=client -o yaml | kubectl apply -f -
rm -f /tmp/pc-csi.yaml
up proxmox-csi oci://ghcr.io/sergelogvinov/charts/proxmox-csi-plugin --version "$CSI_VERSION" -n csi-proxmox \
  --set existingConfigSecret=proxmox-csi-plugin \
  --set "storageClass[0].name=std" --set "storageClass[0].storage=$STORAGE" --set "storageClass[0].fstype=ext4" \
  --set "storageClass[0].reclaimPolicy=Delete" \
  --set-string 'storageClass[0].annotations.storageclass\.kubernetes\.io/is-default-class=true' \
  --set 'node.tolerations[0].operator=Exists'

log cluster api
# Empty on purpose: a manager-level credential silently wins over every ProxmoxCluster.credentialsRef,
# which is what makes CAPMOX answer "not authorized to access endpoint" with the wrong token.
export PROXMOX_URL="" PROXMOX_TOKEN="" PROXMOX_SECRET=""
export EXP_CLUSTER_RESOURCE_SET=true
if ! kubectl get deploy -n capi-system capi-controller-manager >/dev/null 2>&1; then
  clusterctl init --core "cluster-api:$CAPI_VERSION" --bootstrap "kubeadm:$CAPI_VERSION" \
    --control-plane "kamaji:$KAMAJI_CP_VERSION" --infrastructure "proxmox:$CAPMOX_VERSION" \
    --ipam "in-cluster:$IPAM_VERSION" --addon "helm:$CAAPH_VERSION" --wait-providers
fi
# The same provider version at this release's image (versions.yml, capmox_image): the upstream v0.9.2 image deletes no
# machine on pve-manager 9.2.30 and later. Outside the install above, so an older cluster gets it too; an equal image
# changes nothing. A pending pin (no tag has published the build yet) leaves the upstream image.
case "$CAPMOX_IMAGE" in
  *@sha256:*)
    kubectl -n capmox-system set image deploy/capmox-controller-manager "manager=$CAPMOX_IMAGE"
    kubectl -n capmox-system rollout status deploy/capmox-controller-manager --timeout=300s ;;
esac
# Upstream's 128Mi kills these two when the cluster holds many Secrets, which both keep in memory (#1094; the value is
# providerMemory of internal/platformlife/capmox.go). Only upstream's own limit is replaced.
room() { # NAMESPACE DEPLOYMENT CONTAINER
  [ "$(kubectl -n "$1" get deploy "$2" -o jsonpath="{.spec.template.spec.containers[?(@.name=='$3')].resources.limits.memory}")" != 128Mi ] ||
    kubectl -n "$1" set resources "deploy/$2" -c "$3" --limits=memory=512Mi
}
room capmox-system capmox-controller-manager manager
room kamaji-system capi-kamaji-controller-manager controller

log kamaji
up kamaji-crds kamaji-crds --repo https://clastix.github.io/charts --version 0.0.0+latest -n kamaji-system --create-namespace
# kamaji-etcd and kamaji get the values of the platform BOM (deploy/platform/platform-bom.yaml says why; bom_test.go).
# A new cluster gets three members, with the CPU, the memory and the spread a platform run gives them (etcdValues of
# internal/platformlife). A store with one member stays as it is (KAMAJI_ETCD_HOLD, stage 50): its restart stops the API of
# every tenant cluster, and nothing here grows it. A change of the pods of three members needs a check of their health
# between two of them, which helm does not make: so they keep the CPU request they have, also none (KAMAJI_ETCD_CPU).
[ "$KAMAJI_ETCD_HOLD" != no ] ||
up kamaji-etcd kamaji-etcd --repo https://clastix.github.io/charts --version "$KAMAJI_ETCD_VERSION" \
  -n kamaji-system --set replicas=3 ${KAMAJI_ETCD_CPU:+--set "resources.requests.cpu=$KAMAJI_ETCD_CPU"} --set resources.requests.memory=256Mi \
  --set-json 'topologySpreadConstraints=[{"labelSelector":{"matchLabels":{"app.kubernetes.io/instance":"kamaji-etcd","app.kubernetes.io/name":"kamaji-etcd"}},"maxSkew":1,"topologyKey":"kubernetes.io/hostname","whenUnsatisfiable":"ScheduleAnyway"}]' \
  --set datastore.enabled=true --set datastore.name=default \
  --set image.repository=quay.io/coreos/etcd --set image.tag="$KAMAJI_ETCD_IMAGE_TAG" \
  --set 'datastore.defragmentation.schedule=0 3 * * 0' --set datastore.defragmentation.timeZone=Etc/UTC \
  --set 'datastore.defragmentation.rule=dbSizeFree > 200*1024*1024 && dbSize + dbSizeInUse < dbQuota*0.9' \
  --set datastore.defragmentation.image="$ETCD_DEFRAG_IMAGE"
up kamaji kamaji --repo https://clastix.github.io/charts --version 0.0.0+latest -n kamaji-system \
  --set image.tag="$KAMAJI_IMAGE_TAG" --set kamaji-etcd.deploy=false --set defaultDatastoreName=default \
  --set-string resources.limits.cpu=1 --set resources.limits.memory=1Gi \
  --set resources.requests.cpu=100m --set resources.requests.memory=128Mi --set telemetry.disabled=true

log argocd
up argocd oci://ghcr.io/argoproj/argo-helm/argo-cd --version "$ARGOCD_VERSION" -n argocd --create-namespace \
  --set dex.enabled=false --set notifications.enabled=false --set applicationSet.replicas=0 \
  --set 'configs.params.server\.insecure=true'

log database operators
# A database of a chart before 0.6.1 has CloudNativePG's default smartShutdownTimeout: at its next restart it takes no new
# connection for 180 seconds while open ones are waited for. This restarts nothing. An operator that is down refuses it, and the upgrade below may be what repairs that.
if kubectl get crd clusters.postgresql.cnpg.io >/dev/null 2>&1; then
  kubectl get clusters.postgresql.cnpg.io -A -l app.kubernetes.io/managed-by=proxcloud \
    -o jsonpath='{range .items[?(@.spec.smartShutdownTimeout==180)]}{.metadata.namespace} {.metadata.name}{"\n"}{end}' |
    while read -r ns name; do
      kubectl -n "$ns" patch clusters.postgresql.cnpg.io "$name" --type merge -p '{"spec":{"smartShutdownTimeout":5}}' ||
        echo "WARNING: database $ns/$name can be away for over three minutes when it restarts"
    done
fi
# In-place updates: a new operator replaces its instance manager inside the running database pods and restarts none. The
# value must be a string: a boolean in the ConfigMap is refused, and the operator then restarts every database.
up cnpg cloudnative-pg --repo https://cloudnative-pg.github.io/charts --version "$CNPG_VERSION" -n cnpg-system --create-namespace \
  --set-string config.data.ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES=true
kubectl apply --server-side -f "https://github.com/cloudnative-pg/plugin-barman-cloud/releases/download/$BARMAN_PLUGIN_VERSION/manifest.yaml"

log registry and charts
kubectl apply -f "$BUNDLE/registry.yml"
kubectl -n proxcloud-registry rollout status deploy/pc-registry --timeout=180s
kubectl -n proxcloud-registry port-forward svc/pc-registry 15000:5000 >/dev/null 2>&1 &
pf=$!
trap 'kill $pf 2>/dev/null || true' EXIT
sleep 3
for chart in "$BUNDLE"/charts/*; do
  helm package "$chart" -d /tmp/pc-charts >/dev/null
done
for pkg in /tmp/pc-charts/*.tgz; do
  helm push "$pkg" oci://127.0.0.1:15000/charts --plain-http
done
rm -rf /tmp/pc-charts

log guardrails
for f in "$BUNDLE"/manifests/*.yaml; do
  case "$f" in
    *health*) kubectl -n argocd patch configmap argocd-cm --type merge --patch-file "$f" ;;
    *) sed "s#ghcr.io/mutex-solutions/charts#$CHART_REPO#" "$f" | kubectl apply -f - ;;
  esac
done
kubectl apply -f - <<EOF
apiVersion: v1
kind: Secret
metadata:
  name: proxcloud-charts-creds
  namespace: argocd
  labels: {argocd.argoproj.io/secret-type: repository}
stringData:
  type: helm
  name: proxcloud-charts
  url: $CHART_REPO
  enableOCI: "true"
  insecureOCIForceHttp: "true"
EOF
kubectl -n argocd rollout restart statefulset -l app.kubernetes.io/name=argocd-application-controller
