#!/bin/bash
set -x
set -euo pipefail

VM_IP=$1

# Create a "3.4.2" registry tag for the prometheus image.
# Prefer skopeo: `podman tag` + `podman push` can fail when the image was built
# as a manifest list (non-CI default) if podman pruned the underlying blobs.
if command -v skopeo >/dev/null 2>&1; then
    skopeo copy --src-tls-verify=false --dest-tls-verify=false \
        "docker://${VM_IP}/test:prometheus" "docker://${VM_IP}/test:3.4.2"
elif command -v podman >/dev/null 2>&1; then
    echo "skopeo not found; falling back to podman pull/tag/push"
    podman pull --tls-verify=false "${VM_IP}/test:prometheus"
    podman tag "${VM_IP}/test:prometheus" "${VM_IP}/test:3.4.2"
    podman push --tls-verify=false "${VM_IP}/test:3.4.2"
else
    echo "ERROR: need skopeo or podman to retag prometheus image" >&2
    exit 127
fi

helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo add stable https://charts.helm.sh/stable
helm repo update
kubectl create namespace openshift-monitoring

helm install kind-prometheus prometheus-community/kube-prometheus-stack --namespace openshift-monitoring \
--set prometheus.service.nodePort=30000 \
--set prometheus.service.type=NodePort \
--set grafana.service.nodePort=31000 \
--set grafana.service.type=NodePort \
--set alertmanager.service.nodePort=32000 \
--set alertmanager.service.type=NodePort \
--set prometheus-node-exporter.service.nodePort=32001 \
--set prometheus-node-exporter.service.type=NodePort \
--set prometheus.prometheusSpec.image.registry="$VM_IP" \
--set prometheus.prometheusSpec.image.repository=test \
--set prometheus.prometheusSpec.image.tag=3.4.2 \
--set prometheus.prometheusSpec.image.pullPolicy=Always \
--set prometheusOperator.admissionWebhooks.patch.image.registry="$VM_IP" \
--set prometheusOperator.admissionWebhooks.patch.image.repository=test/kube-webhook-certgen \
--set prometheusOperator.admissionWebhooks.patch.image.tag=1.11.2 \
--timeout 15m

