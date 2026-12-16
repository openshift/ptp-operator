#!/bin/bash
# provision-event-certs.sh
#
# Provisions TLS certificates for the secured PTP event API on a Kind
# cluster (where the OpenShift Service CA operator is not available).
#
# Creates:
#   - A self-signed CA for event authentication
#   - Per-node publisher serving cert Secrets
#   - Publisher CA bundle ConfigMap (merged CA)
#   - Publisher client cert Secret (for outbound callbacks)
#
# Prerequisites: kubectl configured for the Kind cluster, openssl.

set -euo pipefail

# Print the failing line on any unhandled error so silent exits are
# immediately diagnosable (the openssl commands redirect stderr to
# /dev/null, which otherwise swallows the root cause).
trap 'echo "FATAL: ${BASH_SOURCE[0]:-$0}:${LINENO}: command \"${BASH_COMMAND}\" exited with status $?" >&2' ERR

NS="${PTP_NAMESPACE:-openshift-ptp}"
CA_DIR="$(mktemp -d)"
trap 'rm -rf "${CA_DIR}"' EXIT

echo "Generating event auth CA in ${CA_DIR}"
openssl ecparam -genkey -name prime256v1 -noout -out "${CA_DIR}/ca.key" 2>/dev/null
openssl req -new -x509 -key "${CA_DIR}/ca.key" -out "${CA_DIR}/ca.crt" \
  -days 1 -subj "/O=ptp-operator-ci/CN=event-auth-ca" 2>/dev/null

# Discover worker nodes that the DaemonSet targets. Query nodes using
# the DaemonSet's nodeSelector labels so we create per-node secrets for
# ALL target nodes, even when some pods have not started yet (e.g. the
# operator just updated the DaemonSet template and the rollout has not
# completed). Falls back to DaemonSet pods if the label query fails.
NODE_NAMES=()

_ds_selector=$(kubectl get ds linuxptp-daemon -n "$NS" \
  -o go-template='{{range $k, $v := .spec.template.spec.nodeSelector}}{{$k}}={{$v}},{{end}}' 2>/dev/null \
  | sed 's/,$//' || true)

if [[ -n "$_ds_selector" ]]; then
  while IFS= read -r node; do
    [[ -z "$node" ]] && continue
    short="${node%%.*}"
    NODE_NAMES+=("$short")
  done < <(kubectl get nodes -l "$_ds_selector" \
    -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null)
fi

# Fallback: discover from running DaemonSet pods.
if [[ ${#NODE_NAMES[@]} -eq 0 ]]; then
  while IFS= read -r node; do
    [[ -z "$node" ]] && continue
    short="${node%%.*}"
    NODE_NAMES+=("$short")
  done < <(kubectl get pods -n "$NS" -l app=linuxptp-daemon \
    -o jsonpath='{range .items[*]}{.spec.nodeName}{"\n"}{end}' 2>/dev/null)
fi

if [[ ${#NODE_NAMES[@]} -eq 0 ]]; then
  echo "ERROR: no target nodes found for the linuxptp-daemon DaemonSet in ${NS}" >&2
  exit 1
fi
echo "Found ${#NODE_NAMES[@]} node(s): ${NODE_NAMES[*]}"

# Per-node publisher serving cert.
for short in "${NODE_NAMES[@]}"; do
  SVC="ptp-event-publisher-service-${short}"
  SECRET="ptp-event-publisher-server-tls-${short}"

  # Generate serving key + CSR with the Service DNS names as SANs.
  openssl ecparam -genkey -name prime256v1 -noout \
    -out "${CA_DIR}/${short}.key" 2>/dev/null

  cat > "${CA_DIR}/${short}.cnf" <<EOF
[req]
req_extensions = v3_req
distinguished_name = req_distinguished_name
prompt = no
[req_distinguished_name]
CN = ${short}
O = ptp-operator-ci
[v3_req]
subjectAltName = DNS:${SVC}.${NS}.svc,DNS:${SVC}.${NS}.svc.cluster.local
extendedKeyUsage = serverAuth
EOF

  openssl req -new -key "${CA_DIR}/${short}.key" \
    -out "${CA_DIR}/${short}.csr" -config "${CA_DIR}/${short}.cnf" 2>/dev/null

  openssl x509 -req -in "${CA_DIR}/${short}.csr" \
    -CA "${CA_DIR}/ca.crt" -CAkey "${CA_DIR}/ca.key" -CAcreateserial \
    -out "${CA_DIR}/${short}.crt" -days 1 \
    -extensions v3_req -extfile "${CA_DIR}/${short}.cnf" 2>/dev/null

  # Create or replace the Secret.
  kubectl create secret tls "${SECRET}" -n "${NS}" \
    --cert="${CA_DIR}/${short}.crt" --key="${CA_DIR}/${short}.key" \
    --dry-run=client -o yaml | kubectl apply -f -
  echo "  Created serving cert Secret ${SECRET}"
done

# Publisher client cert (for mTLS callbacks to consumers).
openssl ecparam -genkey -name prime256v1 -noout \
  -out "${CA_DIR}/pub-client.key" 2>/dev/null
openssl req -new -x509 -key "${CA_DIR}/pub-client.key" \
  -CA "${CA_DIR}/ca.crt" -CAkey "${CA_DIR}/ca.key" \
  -out "${CA_DIR}/pub-client.crt" -days 1 \
  -subj "/O=ptp-operator-ci/CN=publisher-client" 2>/dev/null

kubectl create secret tls ptp-event-publisher-client-tls -n "${NS}" \
  --cert="${CA_DIR}/pub-client.crt" --key="${CA_DIR}/pub-client.key" \
  --dry-run=client -o yaml | kubectl apply -f -
echo "  Created publisher client cert Secret"

# CA bundle ConfigMap: merge the event-auth CA into the bundle the
# operator reads. If the Service CA ConfigMap already has content
# (e.g. from cert-manager), concatenate.
EXISTING_CA=""
if kubectl get configmap ptp-event-publisher-ca-bundle -n "${NS}" &>/dev/null; then
  EXISTING_CA=$(kubectl get configmap ptp-event-publisher-ca-bundle -n "${NS}" \
    -o jsonpath='{.data.ca-bundle\.crt}' 2>/dev/null || true)
fi

MERGED_CA="${EXISTING_CA}"
if [[ -n "${MERGED_CA}" ]]; then
  MERGED_CA+=$'\n'
fi
MERGED_CA+="$(cat "${CA_DIR}/ca.crt")"

kubectl create configmap ptp-event-publisher-ca-bundle -n "${NS}" \
  --from-literal="ca-bundle.crt=${MERGED_CA}" \
  --dry-run=client -o yaml | kubectl apply -f -
echo "  Updated CA bundle ConfigMap"

# Also seed the Service CA ConfigMap (inject-cabundle annotation is
# ignored on Kind) so the operator merge has an input.
kubectl create configmap ptp-event-publisher-service-ca -n "${NS}" \
  --from-literal="service-ca.crt=$(cat "${CA_DIR}/ca.crt")" \
  --dry-run=client -o yaml | kubectl apply -f -
echo "  Seeded Service CA ConfigMap"

echo "Event auth certificate provisioning complete"
