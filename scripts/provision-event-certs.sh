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

# Publisher client cert and client CA are NOT created here: the test
# fixture (DeploySecuredConsumer) owns them. The auth-config template
# marks the client-certs volume as optional, so the operator starts
# without them.

# Seed the Service CA ConfigMap (inject-cabundle annotation is ignored
# on Kind) so the operator merge has an input.
kubectl create configmap ptp-event-publisher-service-ca -n "${NS}" \
  --from-literal="service-ca.crt=$(cat "${CA_DIR}/ca.crt")" \
  --dry-run=client -o yaml | kubectl apply -f -
echo "  Seeded Service CA ConfigMap"

# Wait for the operator to publish the seeded CA into
# ptp-event-publisher-ca-bundle. The operator watches
# ptp-event-publisher-service-ca and merges it into the bundle.
SEEDED_FINGERPRINT=$(openssl x509 -in "${CA_DIR}/ca.crt" -noout -fingerprint -sha256 2>/dev/null \
  | sed 's/.*=//')
echo "  Waiting for operator to merge CA (fingerprint: ${SEEDED_FINGERPRINT}) into ptp-event-publisher-ca-bundle..."

BUNDLE_TIMEOUT=120
BUNDLE_ELAPSED=0
while (( BUNDLE_ELAPSED < BUNDLE_TIMEOUT )); do
  BUNDLE_DATA=$(kubectl get configmap ptp-event-publisher-ca-bundle -n "${NS}" \
    -o jsonpath='{.data.ca-bundle\.crt}' 2>/dev/null || true)
  if [[ -n "${BUNDLE_DATA}" ]]; then
    # Check ALL PEM blocks in the bundle for the seeded cert fingerprint.
    FOUND_IN_BUNDLE=false
    while IFS= read -r -d '' cert; do
      FP=$(echo "${cert}" | openssl x509 -noout -fingerprint -sha256 2>/dev/null \
        | sed 's/.*=//' || true)
      if [[ "${FP}" == "${SEEDED_FINGERPRINT}" ]]; then
        FOUND_IN_BUNDLE=true
        break
      fi
    done < <(echo "${BUNDLE_DATA}" | awk '
      /-----BEGIN CERTIFICATE-----/ { cert=$0; next }
      /-----END CERTIFICATE-----/   { cert=cert"\n"$0; printf "%s\0", cert; next }
      cert!=""                       { cert=cert"\n"$0 }
    ')
    if [[ "${FOUND_IN_BUNDLE}" == "true" ]]; then
      echo "  Operator published seeded CA into ptp-event-publisher-ca-bundle"
      break
    fi
  fi
  sleep 5
  BUNDLE_ELAPSED=$((BUNDLE_ELAPSED + 5))
done

if (( BUNDLE_ELAPSED >= BUNDLE_TIMEOUT )); then
  echo "ERROR: operator did not publish seeded CA into ptp-event-publisher-ca-bundle within ${BUNDLE_TIMEOUT}s" >&2
  echo "  Expected fingerprint: ${SEEDED_FINGERPRINT}" >&2
  echo "  Bundle data: ${BUNDLE_DATA:-<empty>}" >&2
  exit 1
fi

echo "Event auth certificate provisioning complete"
