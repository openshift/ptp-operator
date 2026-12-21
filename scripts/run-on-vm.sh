#!/bin/bash
set -euo pipefail

# Migration guard: SECURED was renamed to ENABLE_EVENT_AUTH.
if [[ -n "${SECURED:-}" ]]; then
  echo "ERROR: SECURED is no longer supported. Use ENABLE_EVENT_AUTH=true instead." >&2
  exit 1
fi

export DKMS_MODE="${DKMS_MODE:-false}"
# Stream child command output live (default: quiet, dump log only on failure).
# Override with --verbose or RUN_ON_VM_VERBOSE=true|1|yes.
RUN_ON_VM_VERBOSE="${RUN_ON_VM_VERBOSE:-false}"
TEST_MODES="oc,bc,dualnicbc,dualnicbcha,dualfollower,tgm,tgmoc,tgmbc,tbc"
RUN_PHASE="all"
REGISTRY_IP=""
TARBALL=""
KEEP_TMP=true
# Deploy the cluster + operator + daemon but skip the Ginkgo suite, for flows
# that drive their own workload against the deployed cluster (e.g. profiling).
NO_TESTS=false

while [[ "${1:-}" == --* ]]; do
    case "$1" in
        --dkms)    export DKMS_MODE=true; shift ;;
        --verbose) RUN_ON_VM_VERBOSE=true; shift ;;
        --mode)    TEST_MODES="$2"; shift 2 ;;
        --images)  RUN_PHASE="images"; shift ;;
        --deploy)  RUN_PHASE="deploy"; REGISTRY_IP="$2"; shift 2 ;;
        --load)    RUN_PHASE="load"; TARBALL="$2"; shift 2 ;;
        --no-tests) NO_TESTS=true; shift ;;
        --clean-tmp) KEEP_TMP=false; shift ;;
        *) echo "Unknown flag: $1"; exit 1 ;;
    esac
done

case "${RUN_ON_VM_VERBOSE}" in
  1|true|TRUE|yes|YES|on|ON) RUN_ON_VM_VERBOSE=true ;;
  *) RUN_ON_VM_VERBOSE=false ;;
esac
export RUN_ON_VM_VERBOSE

# Per-run temp directory shared by all child scripts.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PTP_RUN_DIR="${REPO_ROOT}/.local-runs/$(date +%Y%m%d-%H%M%S)"
mkdir -p "${PTP_RUN_DIR}"
cleanup_run_dir() {
  if [[ "${KEEP_TMP}" == false ]]; then
    rm -rf "${PTP_RUN_DIR}"
  else
    echo "Temp directory retained: ${PTP_RUN_DIR}"
  fi
}
trap cleanup_run_dir EXIT

RUN_ON_VM_LOG="${PTP_RUN_DIR}/run-on-vm.log"
: >"${RUN_ON_VM_LOG}"
exec > >(tee -a "${RUN_ON_VM_LOG}") 2>&1

VM_IP=$1
echo "run-on-vm: logging to ${RUN_ON_VM_LOG}"

COLOR_STEP='\033[1;36m'
COLOR_ERR='\033[1;31m'
COLOR_OK='\033[1;32m'
COLOR_GRAY='\033[90m'
COLOR_RESET='\033[0m'

RUN_ON_VM_STEP_HDR="${COLOR_STEP}STEP:${COLOR_RESET}"
RUN_ON_VM_STEP_CHILD_INDENT='  '
# run_quiet_with_log_dump_on_failure only prints on failure
RUN_ON_VM_PHASE_FAIL_PREFIX="${COLOR_ERR}FAIL "
RUN_ON_VM_PHASE_LOG_BEGIN_PREFIX="${COLOR_ERR}---- BEGIN "
RUN_ON_VM_PHASE_LOG_END_PREFIX="${COLOR_ERR}---- END "

# Same clock layout as Ginkgo's default GINKGO_TIME_FORMAT ("01/02/06 15:04:05.999", see onsi/ginkgo/v2/types).
log_ts() { date '+%m/%d/%y %H:%M:%S.%3N'; }

# Echo with indent only.
log_ind() { echo -e "${RUN_ON_VM_STEP_CHILD_INDENT}$*"; }

# Log the command, run it, print stdout/stderr with indent on each line.
run_ind() {
  local _rc
  "$@" 2>&1 | sed "s/^/${RUN_ON_VM_STEP_CHILD_INDENT}/"
  _rc=${PIPESTATUS[0]}
  return "${_rc}"
}

step() { echo -e "${COLOR_STEP}STEP:${COLOR_RESET} $* ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"; }

PTP_TOOLS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../ptp-tools" && pwd)"
_ptp_tool_images=()

# Populate _ptp_tool_images from ptp-tools/Makefile VALUES via `make print-values`.
read_ptp_tool_images() {
  local _img
  _ptp_tool_images=()
  while IFS= read -r _img; do
    [[ -n "${_img}" ]] && _ptp_tool_images+=("${_img}")
  done < <(make -C "${PTP_TOOLS_DIR}" -s print-values)
  if ((${#_ptp_tool_images[@]} == 0)); then
    echo "No image values from ${PTP_TOOLS_DIR}/Makefile (target print-values)" >&2
    return 1
  fi
}

# Run with stdout/stderr captured; no output on success, On failure, print the command log.
# With RUN_ON_VM_VERBOSE=true, stream output live (already teed to RUN_ON_VM_LOG).
run_quiet_with_log_dump_on_failure() {
  local log_tag="$1"
  shift

  local log_file
  log_file="$(mktemp "${PTP_RUN_DIR}/${log_tag// /_}.XXXXXX.log")"

  local rc
  if [[ "${RUN_ON_VM_VERBOSE}" == true ]]; then
    echo -e "${COLOR_GRAY}---- BEGIN ${log_tag} (verbose) ----${COLOR_RESET} ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
    set +e
    "$@" </dev/null
    rc=$?
    set -e
    echo -e "${COLOR_GRAY}---- END ${log_tag} (verbose, exit ${rc}) ----${COLOR_RESET} ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
    rm -f "${log_file}"
    return "${rc}"
  fi

  if "$@" >"${log_file}" 2>&1 </dev/null; then
    rc=0
  else
    rc=$?
  fi

  if [[ "${rc}" -eq 0 ]]; then
    rm -f "${log_file}"
    return 0
  fi

  echo -e "${COLOR_ERR}FAIL ${log_tag}:${COLOR_RESET} (exit code ${rc}) ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
  echo -e "${COLOR_ERR}  CMD:${COLOR_RESET} $*"
  echo -e "${COLOR_ERR}---- BEGIN ${log_tag} LOG ----${COLOR_RESET} ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
  cat "${log_file}"
  echo -e "${COLOR_ERR}---- END ${log_tag} LOG ----${COLOR_RESET} ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
  rm -f "${log_file}"
  return "${rc}"
}

# Dump the state of a workload and the namespace it lives in, for diagnosing a
# rollout that never became ready. Best-effort: every command is allowed to fail
# so one missing object does not hide the rest.
dump_rollout_diagnostics() {
  local kind="$1" name="$2" ns="$3"
  echo -e "${COLOR_ERR}---- BEGIN ${kind}/${name} diagnostics ----${COLOR_RESET} ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
  run_ind kubectl get "${kind}" "${name}" -n "${ns}" -o wide || true
  run_ind kubectl get pods -n "${ns}" -o wide || true
  run_ind kubectl describe "${kind}" "${name}" -n "${ns}" || true
  # Recent namespace events surface image-pull, scheduling and quota failures.
  run_ind kubectl get events -n "${ns}" --sort-by=.lastTimestamp || true
  echo -e "${COLOR_ERR}---- END ${kind}/${name} diagnostics ----${COLOR_RESET} ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"
}

declare -A STEP_ROWS_DONE

# Print the initial "LABELS <image>" list
run_step_rows_begin() {
  STEP_ROWS_LABELS=("$@")
  STEP_ROWS_COUNT=${#STEP_ROWS_LABELS[@]}
  STEP_ROWS_DONE=()
  STEP_ROWS_TTY_REDRAW=0
  STEP_ROWS_MAX_LABEL_LEN=0

  # stdout is teed to RUN_ON_VM_LOG; use /dev/tty for in-place redraw when interactive.
  # Skip in CI: /dev/tty may exist but cannot be opened (bash still errors on failed exec).
  if [[ -z "${CI:-}${GITHUB_ACTIONS:-}${GITLAB_CI:-}${BUILD_ID:-}" ]]; then
    set +e
    exec 9>/dev/tty 2>/dev/null
    local _tty_rc=$?
    set -e
    if ((_tty_rc == 0)); then
      STEP_ROWS_TTY_REDRAW=1
    fi
  fi

  for _line in "${STEP_ROWS_LABELS[@]}"; do
    [[ ${#_line} -gt $STEP_ROWS_MAX_LABEL_LEN ]] && STEP_ROWS_MAX_LABEL_LEN=${#_line}
  done

  if [[ "${STEP_ROWS_TTY_REDRAW}" == 1 ]]; then
    for _line in "${STEP_ROWS_LABELS[@]}"; do
      printf '  %-*s\n' "${STEP_ROWS_MAX_LABEL_LEN}" "${_line}" >&9
    done
  else
    for _line in "${STEP_ROWS_LABELS[@]}"; do
      printf '  %-*s\n' "${STEP_ROWS_MAX_LABEL_LEN}" "${_line}"
    done
  fi
}

# Marks a row as done if the command completed, otherwise print the row.
run_step_row_done() {
  local completed_label="$1"
  STEP_ROWS_DONE["${completed_label}"]=1

  if [[ "${STEP_ROWS_TTY_REDRAW}" == 1 ]]; then
    # Cursor is on the line after the block; move up to the first row of this block.
    printf '\033[%dA' "${STEP_ROWS_COUNT}" >&9
    local _line
    for _line in "${STEP_ROWS_LABELS[@]}"; do
      printf '\033[2K\r' >&9
      if [[ "${STEP_ROWS_DONE["${_line}"]:-0}" == 1 ]]; then
        printf '  %-*s %bOK%b\n' "${STEP_ROWS_MAX_LABEL_LEN}" "${_line}" "${COLOR_OK}" "${COLOR_RESET}" >&9
      else
        printf '  %-*s\n' "${STEP_ROWS_MAX_LABEL_LEN}" "${_line}" >&9
      fi
    done

  else
    printf '  %-*s %bOK%b %b@ %s%b\n' \
      "${STEP_ROWS_MAX_LABEL_LEN}" "${completed_label}" \
      "${COLOR_OK}" "${COLOR_RESET}" \
      "${COLOR_GRAY}" "$(log_ts)" "${COLOR_RESET}"
  fi
}

run_step_rows_end() {
  if [[ "${STEP_ROWS_TTY_REDRAW}" == 1 ]]; then
    exec 9>&-
    STEP_ROWS_TTY_REDRAW=0
  fi
}

# Parallel `make -s podman-<verb>-<img>` for each image tag, with the same step-row UI as sequential work:
# print "<row_prefix> <img>" lines, run all makes concurrently, mark each row OK on completion.
run_ptp_tools_parallel_make_step_rows() {
  local row_prefix="$1"
  local make_prefix="$2"
  local fifo_tag="$3"
  shift 3
  local -a images=("$@")
  local n=${#images[@]}

  local -a rows=()
  local _img
  for _img in "${images[@]}"; do
    rows+=("${row_prefix} ${_img}")
  done
  run_step_rows_begin "${rows[@]}"

  local fifo="${PTP_RUN_DIR}/ptp-${fifo_tag}-done-$$.fifo"
  rm -f "${fifo}"
  mkfifo "${fifo}"
  exec 8<> "${fifo}"

  local -a pids=()
  local _i
  for _i in "${!images[@]}"; do
    (
      _img="${images[$_i]}"
      if run_quiet_with_log_dump_on_failure "${make_prefix}-${_img}" make -s "${make_prefix}-${_img}"; then
        echo "${_img}" >&8
      else
        echo "FAIL:${_img}" >&8
      fi
    ) &
    pids+=($!)
  done

  local done_count=0
  local failed=0
  local line
  while ((done_count < n)); do
    IFS= read -r line <&8 || {
      failed=1
      break
    }
    if [[ "${line}" == FAIL:* ]]; then
      failed=1
      break
    fi
    ((done_count++)) || true
    run_step_row_done "${row_prefix} ${line}"
  done

  if ((failed)); then
    local _pid
    for _pid in "${pids[@]}"; do
      kill "${_pid}" 2>/dev/null || true
    done
    for _pid in "${pids[@]}"; do
      wait "${_pid}" 2>/dev/null || true
    done
    exec 8>&-
    rm -f "${fifo}"
    run_step_rows_end
    exit 1
  fi

  local _pid
  for _pid in "${pids[@]}"; do
    wait "${_pid}"
  done
  exec 8>&-
  rm -f "${fifo}"
  run_step_rows_end
}

# Podman image builds and exports must share one storage database. Running
# multiple build-and-save targets concurrently can leave a freshly committed
# image unavailable to `podman save` ("image not known"). Keep the image
# artifact phase deterministic on CI runners.
run_ptp_tools_sequential_make_step_rows() {
  local row_prefix="$1"
  local make_prefix="$2"
  shift 2
  local -a rows=()
  local _img
  for _img in "$@"; do
    rows+=("${row_prefix} ${_img}")
  done
  run_step_rows_begin "${rows[@]}"
  for _img in "$@"; do
    run_quiet_with_log_dump_on_failure "${make_prefix}-${_img}" \
      make -s "${make_prefix}-${_img}"
    run_step_row_done "${row_prefix} ${_img}"
  done
  run_step_rows_end
}

step "Switching to script directory"
cd "$(dirname "${BASH_SOURCE[0]}")"

log_ind "Now in: $(pwd) ${COLOR_GRAY}@ $(log_ts)${COLOR_RESET}"

export GOMAXPROCS=$(nproc)

step "Installing required tools"
run_quiet_with_log_dump_on_failure "install-tools" bash ./install-tools.sh

export BASHRCSOURCED=1
PS1="${PS1:-}" source ~/.bashrc

# Kill leftover gnss-sim from a previous run (match --api-port like configGNSS.sh)
pkill -f 'gnss-sim.*--api-port' || true

# ── Images phase (--images) ──────────────────────────────────────────
if [[ "$RUN_PHASE" == "images" ]]; then

    export IMG_PREFIX="$VM_IP/test"

    read_ptp_tool_images
    step "Building and saving ptp-tools images"
    cd "${PTP_TOOLS_DIR}"
    run_ptp_tools_sequential_make_step_rows BUILD podman-build-and-save "${_ptp_tool_images[@]}"
    cd -

    # Build the event-consumer image from redhat-cne/event-consumer source.
    # The published quay.io/redhat-cne/cloud-event-consumer:latest is built
    # by cloud-event-proxy's CI (examples/consumer.Dockerfile) and lacks
    # --auth-config support. Building from the event-consumer repo ensures
    # the binary matches the secured deployment manifests.
    EVENT_CONSUMER_REF="${EVENT_CONSUMER_REF:-main}"
    step "Building event-consumer image (ref: ${EVENT_CONSUMER_REF})"
    _ec_dir="$(mktemp -d "${PTP_RUN_DIR}/event-consumer.XXXXXX")"
    run_quiet_with_log_dump_on_failure "clone-event-consumer" \
      git clone --depth 1 --branch "${EVENT_CONSUMER_REF}" \
        https://github.com/redhat-cne/event-consumer "${_ec_dir}"
    run_quiet_with_log_dump_on_failure "build-event-consumer" \
      podman build -t "${IMG_PREFIX}:consumer" -f "${_ec_dir}/Dockerfile" "${_ec_dir}"
    mkdir -p /tmp/ptp-images
    run_quiet_with_log_dump_on_failure "save-event-consumer" \
      podman save -o /tmp/ptp-images/consumer.tar "${IMG_PREFIX}:consumer"

    tar cf /tmp/ptp-images.tar -C /tmp/ptp-images .
    echo "Images saved to /tmp/ptp-images.tar ($(du -h /tmp/ptp-images.tar | cut -f1))"

fi

# ── Images + deploy (default) ───────────────────────────────────────
if [[ "$RUN_PHASE" == "all" ]]; then

    step "Deleting existing kind cluster"
    run_quiet_with_log_dump_on_failure "kind-delete-cluster" kind delete cluster --name kind-netdevsim || true

    export IMG_PREFIX="$VM_IP/test"

    cd "${PTP_TOOLS_DIR}"
    read_ptp_tool_images

    step "Pruning unused podman storage"
    run_quiet_with_log_dump_on_failure "podman-system-prune" podman system prune -af || true

    # clean is included in build step
    step "Building ptp-tools images"
    run_ptp_tools_parallel_make_step_rows BUILD podman-build build "${_ptp_tool_images[@]}"

    cd -

    step "Building kustomize"
    cd ..
    run_quiet_with_log_dump_on_failure "make-kustomize" make kustomize
    cd -

    step "Creating local registry"
    run_quiet_with_log_dump_on_failure "create-local-registry" ./create-local-registry.sh "$VM_IP"

    cd ../ptp-tools
    run_ptp_tools_parallel_make_step_rows PUSH podman-push push "${_ptp_tool_images[@]}"
    cd -

    # Build and push the event-consumer image (same as the images phase).
    # A user-supplied CONSUMER_IMG skips this — the test will use whatever
    # image the user specified.
    if [[ -z "${CONSUMER_IMG:-}" ]]; then
      EVENT_CONSUMER_REF="${EVENT_CONSUMER_REF:-main}"
      step "Building event-consumer image (ref: ${EVENT_CONSUMER_REF})"
      _ec_dir="$(mktemp -d "${PTP_RUN_DIR}/event-consumer.XXXXXX")"
      run_quiet_with_log_dump_on_failure "clone-event-consumer" \
        git clone --depth 1 --branch "${EVENT_CONSUMER_REF}" \
          https://github.com/redhat-cne/event-consumer "${_ec_dir}"
      run_quiet_with_log_dump_on_failure "build-event-consumer" \
        podman build -t "${IMG_PREFIX}:consumer" -f "${_ec_dir}/Dockerfile" "${_ec_dir}"
      run_quiet_with_log_dump_on_failure "push-event-consumer" \
        podman push --tls-verify=false "${IMG_PREFIX}:consumer"
    fi

fi

# ── Load phase (--load) ─────────────────────────────────────────────
if [[ "$RUN_PHASE" == "load" ]]; then

    export IMG_PREFIX="$VM_IP/test"

    mkdir -p "${PTP_RUN_DIR}/ptp-images-load"
    tar xf "$TARBALL" -C "${PTP_RUN_DIR}/ptp-images-load"

    step "Retagging images for local registry"
    # Derive the tag list from ptp-tools/Makefile VALUES so it stays in sync
    # with what the build/save phase produced
    read_ptp_tool_images
    TAGS=("${_ptp_tool_images[@]}")
    for t in "${TAGS[@]}"; do
        podman load -i "${PTP_RUN_DIR}/ptp-images-load/$t.tar"
    done

    # Load event-consumer image if present in the tarball.
    if [[ -f "${PTP_RUN_DIR}/ptp-images-load/consumer.tar" ]]; then
        podman load -i "${PTP_RUN_DIR}/ptp-images-load/consumer.tar"
        TAGS+=("consumer")
    fi

    OLD_PREFIX=$(podman images --format '{{.Repository}}:{{.Tag}}' | grep ":${TAGS[0]}$" | head -1 | sed "s/:${TAGS[0]}$//")
    if [[ "$OLD_PREFIX" != "$IMG_PREFIX" ]]; then
        for t in "${TAGS[@]}"; do
            podman tag "$OLD_PREFIX:$t" "$IMG_PREFIX:$t"
        done
    fi

    step "Building kustomize"
    cd ..
    run_quiet_with_log_dump_on_failure "make-kustomize" make kustomize
    cd -

    step "Creating local registry"
    run_quiet_with_log_dump_on_failure "create-local-registry" ./create-local-registry.sh "$VM_IP"

    for t in "${TAGS[@]}"; do
        podman push --quiet "$IMG_PREFIX:$t" "docker://$IMG_PREFIX:$t"
    done

fi

# ── Deploy phase (--deploy or default) ──────────────────────────────
if [[ "$RUN_PHASE" == "all" || "$RUN_PHASE" == "deploy" ]]; then

    if [[ "$RUN_PHASE" == "deploy" ]]; then
        export IMG_PREFIX="${REGISTRY_IP}/test"
    else
        export IMG_PREFIX="${IMG_PREFIX:-$VM_IP/test}"
    fi

    step "Deleting existing kind cluster"
    run_quiet_with_log_dump_on_failure "kind-delete-cluster" kind delete cluster --name kind-netdevsim || true

    step "Starting kind cluster"
    run_step_rows_begin "Building kind cluster..."
    run_quiet_with_log_dump_on_failure "k8s-start" ./k8s-start.sh "$VM_IP"
    run_step_row_done "Building kind cluster..."
    run_step_rows_end

    step "Applying certificate manifests"
    run_quiet_with_log_dump_on_failure "kubectl-apply-certs" kubectl apply -f certs.yaml

    step "Waiting for TLS certificates to be ready"
    run_quiet_with_log_dump_on_failure "wait-cert-serving" ./retry.sh 60 5 kubectl wait certificate/serving-cert -n openshift-ptp --for=condition=Ready --timeout=5s
    run_quiet_with_log_dump_on_failure "wait-cert-daemon" ./retry.sh 60 5 kubectl wait certificate/serving-cert-daemon -n openshift-ptp --for=condition=Ready --timeout=5s

    step "Deploying ptp-operator manifests"
    cd "${PTP_TOOLS_DIR}"
    run_quiet_with_log_dump_on_failure "make-deploy-all" sh -c "make deploy-all || true"
    cd -

    step "Patching webhooks for cert-manager CA injection (kind)"
    run_quiet_with_log_dump_on_failure "retry-patch-webhook-ca" ./retry.sh 60 5 bash -c 'kubectl patch validatingwebhookconfiguration ptpconfig-validating-webhook-configuration --type=strategic --patch-file kind-webhook-ca-patch.yaml && kubectl wait -f kind-webhook-ca-patch.yaml --for=jsonpath={.webhooks[0].clientConfig.caBundle} --timeout=5s'
    # The event-auth MutatingWebhookConfiguration carries the OpenShift
    # service.beta.openshift.io/inject-cabundle annotation which is
    # ignored on Kind. Annotate it for cert-manager CA injection so the
    # API server trusts the operator's TLS certificate when calling the
    # webhook. Without this, DaemonSet pod creation fails with
    # "x509: certificate signed by unknown authority".
    run_quiet_with_log_dump_on_failure "retry-patch-event-webhook-ca" ./retry.sh 60 5 bash -c 'kubectl patch mutatingwebhookconfiguration ptp-event-mutating-webhook-configuration --type=strategic --patch-file kind-event-webhook-ca-patch.yaml && kubectl wait -f kind-event-webhook-ca-patch.yaml --for=jsonpath={.webhooks[0].clientConfig.caBundle} --timeout=5s'

    step "Waiting for ptp-operator rollout"
    run_quiet_with_log_dump_on_failure "kubectl-rollout-status" kubectl rollout status deployment ptp-operator -n openshift-ptp

    # deploy-all may fail to create default while the webhook has no CA yet; the
    # operator's one-shot createDefault also does not retry. Re-apply after CA
    # injection so the patch below has an object to update.
    step "Ensuring default ptpoperatorconfig exists"
    run_quiet_with_log_dump_on_failure "retry-apply-ptpoperatorconfig" ./retry.sh 60 5 kubectl apply -n openshift-ptp -f ../config/samples/ptp_v1_ptpoperatorconfig.yaml

    # Patch ptpoperatorconfig to start events (in case it is not configured yet )
    step "Patching ptpoperatorconfig for event publishing"
    run_quiet_with_log_dump_on_failure "retry-patch-ptpoperatorconfig" ./retry.sh 60 5 kubectl patch ptpoperatorconfig default -nopenshift-ptp --type=merge --patch '{"spec": {"ptpEventConfig": {"enableEventPublisher": true, "transportHost": "http://ptp-event-publisher-service-NODE_NAME.openshift-ptp.svc.cluster.local:9043", "storageType": "local-sc"}, "daemonNodeSelector": {"node-role.kubernetes.io/worker": ""}}}'

    # When ENABLE_EVENT_AUTH=true, enable mTLS + TokenReview on the event
    # publisher and provision the TLS certificates required by Kind (no
    # Service CA). The operator reads this same env var at runtime.
    #
    # Ordering matters: after the operator restarts with the new env var,
    # its reconciliation loop updates the DaemonSet template to include
    # event-auth volumes and labels, creates the ptp-event-publisher-auth
    # ConfigMap, and registers the admission webhook. The script must wait
    # for this reconciliation to complete BEFORE the DaemonSet rollout
    # check, otherwise kubectl rollout status passes against the stale
    # (pre-event-auth) template, and the operator's later update triggers
    # an un-waited second rollout that races with cert provisioning.
    #
    # Per-node TLS secrets are provisioned BEFORE the rollout so that
    # pods with event-auth volumes can mount them on first creation,
    # avoiding a separate restart.
    if [[ "${ENABLE_EVENT_AUTH:-false}" == "true" ]]; then
      step "Enabling secured event API (ENABLE_EVENT_AUTH=true)"
      run_quiet_with_log_dump_on_failure "set-enable-event-auth" \
        kubectl set env deployment/ptp-operator -n openshift-ptp ENABLE_EVENT_AUTH=true
      run_quiet_with_log_dump_on_failure "rollout-operator-secured" \
        kubectl rollout status deployment/ptp-operator -n openshift-ptp --timeout=120s

      # Wait for the operator's reconciliation to update the DaemonSet
      # with the event-auth pod label; until this appears the DaemonSet
      # still carries the old template and rollout-status passes instantly.
      step "Waiting for operator to reconcile DaemonSet with event auth"
      run_quiet_with_log_dump_on_failure "wait-ds-event-auth-label" \
        ./retry.sh 120 5 bash -c \
          'kubectl get ds linuxptp-daemon -n openshift-ptp -o "jsonpath={.spec.template.metadata.labels.ptp\.openshift\.io/event-auth}" | grep -qF true'

      # Provision per-node serving certificates and trust bundles before
      # the rollout so pods can mount them on first creation.
      step "Provisioning event auth certificates for Kind"
      run_quiet_with_log_dump_on_failure "provision-event-certs" \
        bash ./provision-event-certs.sh
    fi

    step "Waiting for linuxptp-daemon rollout"
    # Bound each rollout-status attempt with --timeout so it cannot block
    # forever (e.g. a DaemonSet pod stuck Pending/ImagePullBackOff); retry.sh
    # re-runs until its own budget is spent, covering the window where the
    # operator has not yet created the DaemonSet. On failure, dump the
    # DaemonSet, pods and events so the cause is visible without a re-run.
    if ! run_quiet_with_log_dump_on_failure "retry-rollout-status" \
        ./retry.sh 180 5 kubectl rollout status ds linuxptp-daemon -n openshift-ptp --timeout=30s; then
      dump_rollout_diagnostics ds linuxptp-daemon openshift-ptp
      exit 1
    fi

    step "Fixing Prometheus monitoring"
    run_quiet_with_log_dump_on_failure "fix-ptp-prometheus-monitoring" ./fix-ptp-prometheus-monitoring.sh

    step "Listing openshift-ptp pods"
    run_ind kubectl get pods -n openshift-ptp -o wide

    # Point tests at the event-consumer image built from source.
    # A user-supplied CONSUMER_IMG takes precedence.
    export CONSUMER_IMG="${CONSUMER_IMG:-${IMG_PREFIX}:consumer}"

    if [[ "$NO_TESTS" == true ]]; then
        step "Skipping Ginkgo suite (--no-tests): cluster deployed and ready"
    else
        ./run-tests.sh --kind serial --mode "$TEST_MODES" \
          --linuxptp-daemon-image "$IMG_PREFIX:lptpd" \
          --must-gather-image "$IMG_PREFIX:ptpmg" \
          --debug-image "$IMG_PREFIX:debug"
    fi

fi
